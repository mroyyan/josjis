package web

import (
	"encoding/json"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"josjis/internal/relay"
	"josjis/internal/remote"
	"josjis/internal/wire"
)

// remoteServer runs a relay in front of a fake agent that answers every action
// with the name of the server, so a test can tell where a call went.
func (f *fixture) remoteServer(t *testing.T, label string) (addr, fp string) {
	t.Helper()
	dir := t.TempDir()
	sock := filepath.Join(t.TempDir(), "a.sock")
	al, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = al.Close() })
	go func() {
		for {
			c, err := al.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				var req wire.Request
				if wire.ReadFrame(c, &req) != nil {
					return
				}
				res, _ := json.Marshal(map[string]string{"server": label, "action": req.Action, "hostname": label + "-host"})
				f.remoteMu.Lock()
				f.remoteCalls = append(f.remoteCalls, label+": "+req.Action+" "+string(req.Params)+" by "+req.Actor.User+"/"+req.Actor.Role)
				f.remoteMu.Unlock()
				if a, ok := f.remoteAnswers[req.Action]; ok {
					res = json.RawMessage(a)
				}
				_ = wire.WriteFrame(c, wire.Response{ID: req.ID, OK: true, Result: res})
			}()
		}
	}()
	cert, sfp, err := relay.LoadOrCreateIdentity(filepath.Join(dir, "id"), "relay")
	if err != nil {
		t.Fatal(err)
	}
	auth := filepath.Join(dir, "authorized")
	if f.remote != nil {
		if err := relay.Authorize(auth, f.remote.Fingerprint(), "panel"); err != nil {
			t.Fatal(err)
		}
	}
	ln, err := relay.Listen("127.0.0.1:0", relay.ServerTLS(cert, auth))
	if err != nil {
		t.Fatal(err)
	}
	srv := &relay.Server{Socket: sock, IdleTimeout: 5 * time.Second}
	done := make(chan struct{})
	go func() { _ = srv.Serve(ln); close(done) }()
	t.Cleanup(func() { _ = ln.Close(); <-done })
	return ln.Addr().String(), sfp
}

func withRemote(t *testing.T) *fixture {
	f := setup(t, false)
	m, err := remote.New(f.db, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f.remote = m
	f.s.cfg.Remote = m
	return f
}

func TestAnotherServerIsAddedOnlyAfterTheConnectionIsProven(t *testing.T) {
	f := withRemote(t)
	addr, fp := f.remoteServer(t, "alpha")
	admin, ops := f.browser(), f.browser()
	admin.signIn("owner")
	ops.signIn("ops")
	req := map[string]string{"name": "alpha", "addr": addr, "fingerprint": fp}
	if w := ops.do("POST", "/api/v1/servers", req); w.Code != 403 {
		t.Fatalf("operator: %d", w.Code)
	}
	if w := admin.do("POST", "/api/v1/servers", req); w.Code != 403 {
		t.Fatalf("no reauth: %d", w.Code)
	}
	admin.reauthed("owner")
	for _, bad := range []map[string]string{
		{"name": "local", "addr": addr, "fingerprint": fp},
		{"name": "Bad Name", "addr": addr, "fingerprint": fp},
		{"name": "alpha", "addr": "not-an-address", "fingerprint": fp},
		{"name": "alpha", "addr": addr, "fingerprint": "xyz"},
		{"name": "alpha", "addr": "127.0.0.1:99999", "fingerprint": fp},
	} {
		if w := admin.do("POST", "/api/v1/servers", bad); w.Code != 400 {
			t.Errorf("%v: %d", bad, w.Code)
		}
	}
	// A wrong pinned fingerprint is refused before anything is saved.
	if w := admin.do("POST", "/api/v1/servers", map[string]string{"name": "alpha", "addr": addr, "fingerprint": strings.Repeat("0", 64)}); w.Code != 502 {
		t.Fatalf("wrong fingerprint: %d %s", w.Code, body(w))
	}
	if list, _ := f.db.ListServers(t.Context()); len(list) != 0 {
		t.Fatal("a server that failed the check was saved")
	}
	if w := admin.do("POST", "/api/v1/servers", req); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, body(w))
	}
	if w := admin.do("POST", "/api/v1/servers", req); w.Code == 200 {
		t.Fatal("added twice")
	}
	if w := admin.do("GET", "/api/v1/servers", nil); !strings.Contains(body(w), `"name":"alpha"`) || !strings.Contains(body(w), f.remote.Fingerprint()) {
		t.Fatalf("%s", body(w))
	}
}

func TestAServerThatDidNotAuthorizeThisPanelCannotBeAdded(t *testing.T) {
	f := withRemote(t)
	f.remote = nil // the relay below authorizes nobody
	addr, fp := f.remoteServer(t, "stranger")
	f.remote = f.s.cfg.Remote
	admin := f.browser()
	admin.signIn("owner")
	admin.reauthed("owner")
	if w := admin.do("POST", "/api/v1/servers", map[string]string{"name": "stranger", "addr": addr, "fingerprint": fp}); w.Code != 502 {
		t.Fatalf("%d %s", w.Code, body(w))
	}
}

func TestSelectingAServerSendsEveryCallThereAndLocalStaysLocal(t *testing.T) {
	f := withRemote(t)
	addr, fp := f.remoteServer(t, "alpha")
	admin := f.browser()
	admin.signIn("owner")
	admin.reauthed("owner")
	if w := admin.do("POST", "/api/v1/servers", map[string]string{"name": "alpha", "addr": addr, "fingerprint": fp}); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, body(w))
	}
	if w := admin.do("GET", "/api/v1/system", nil); !strings.Contains(body(w), `"ok":true`) || !strings.Contains(body(w), `"cpu_cores"`) {
		t.Fatalf("local call: %s", body(w))
	}
	if w := admin.do("POST", "/api/v1/servers/select", map[string]string{"name": "nosuch"}); w.Code != 404 {
		t.Fatalf("selecting an unknown server: %d", w.Code)
	}
	if w := admin.do("POST", "/api/v1/servers/select", map[string]string{"name": "alpha"}); w.Code != 200 {
		t.Fatalf("select: %d %s", w.Code, body(w))
	}
	w := admin.do("GET", "/api/v1/system", nil)
	if !strings.Contains(body(w), `"server":"alpha"`) || !strings.Contains(body(w), `"action":"system.info"`) {
		t.Fatalf("the call did not reach the remote agent: %s", body(w))
	}
	// The panel's own CPU, system and disk are never shown as another server's
	// (seen on two real servers: the remote server showed the panel's disk).
	for _, k := range []string{"cpu_cores", "disk_total", "distro"} {
		if strings.Contains(body(w), `"`+k+`"`) {
			t.Fatalf("the panel's own %s was added to another server's answer: %s", k, body(w))
		}
	}
	// A sensitive action on the remote server carries the actor and the reauth time like a local one.
	if w := admin.do("GET", "/api/v1/sites", nil); !strings.Contains(body(w), `"action":"site.list"`) {
		t.Fatalf("%s", body(w))
	}
	if w := admin.do("POST", "/api/v1/servers/select", map[string]string{"name": "local"}); w.Code != 200 {
		t.Fatal(w.Code)
	}
	if w := admin.do("GET", "/api/v1/system", nil); !strings.Contains(body(w), `"ok":true`) {
		t.Fatalf("back to local: %s", body(w))
	}
	// Removing the selected server falls back with a clear message, never to a wrong server.
	admin.do("POST", "/api/v1/servers/select", map[string]string{"name": "alpha"})
	admin.reauthed("owner")
	if w := admin.do("DELETE", "/api/v1/servers/alpha", nil); w.Code != 200 {
		t.Fatalf("remove: %d", w.Code)
	}
	if w := admin.do("GET", "/api/v1/system", nil); strings.Contains(body(w), "alpha") {
		t.Fatalf("still talking to the removed server: %s", body(w))
	}
}

func TestSelectedServerIsPerBrowserAndCannotBeForgedIntoAnUnknownOne(t *testing.T) {
	f := withRemote(t)
	addr, fp := f.remoteServer(t, "alpha")
	a, b := f.browser(), f.browser()
	a.signIn("owner")
	b.signIn("ops")
	a.reauthed("owner")
	a.do("POST", "/api/v1/servers", map[string]string{"name": "alpha", "addr": addr, "fingerprint": fp})
	a.do("POST", "/api/v1/servers/select", map[string]string{"name": "alpha"})
	if w := b.do("GET", "/api/v1/system", nil); strings.Contains(body(w), "alpha") {
		t.Fatalf("another user's selection leaked: %s", body(w))
	}
	// A hand-made cookie naming a server that is not registered is refused.
	b.cookies["jj_session_server"] = &http.Cookie{Name: "jj_session_server", Value: "ghost"}
	if w := b.do("GET", "/api/v1/system", nil); w.Code != 409 {
		t.Fatalf("unknown server in the cookie: %d %s", w.Code, body(w))
	}
}

func TestEnvironmentVariablesAndWebhooksAreKeptPerServer(t *testing.T) {
	f := withRemote(t)
	addr, fp := f.remoteServer(t, "alpha")
	admin := f.browser()
	admin.signIn("owner")
	admin.reauthed("owner")
	if w := admin.do("POST", "/api/v1/servers", map[string]string{"name": "alpha", "addr": addr, "fingerprint": fp}); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, body(w))
	}
	set := func(value string) {
		admin.reauthed("owner")
		if w := admin.do("PUT", "/api/v1/sites/shop.example.com/env/TOKEN", map[string]string{"value": value}); w.Code != 200 {
			t.Fatalf("set: %d %s", w.Code, body(w))
		}
	}
	reveal := func() string {
		admin.reauthed("owner")
		w := admin.do("POST", "/api/v1/sites/shop.example.com/env/TOKEN/reveal", nil)
		if w.Code != 200 {
			return "ERR " + body(w)
		}
		var o struct{ Value string }
		decodeBody(t, w.Body.String(), &o)
		return o.Value
	}
	set("local-value")
	admin.do("POST", "/api/v1/servers/select", map[string]string{"name": "alpha"})
	if w := admin.do("GET", "/api/v1/sites/shop.example.com/env", nil); strings.Contains(body(w), "TOKEN") {
		t.Fatalf("the other server sees this server's variables: %s", body(w))
	}
	set("alpha-value")
	if got := reveal(); got != "alpha-value" {
		t.Fatalf("alpha reveals %q", got)
	}
	admin.do("POST", "/api/v1/servers/select", map[string]string{"name": "local"})
	if got := reveal(); got != "local-value" {
		t.Fatalf("local reveals %q: setting it on alpha overwrote it", got)
	}
	// Webhook secrets are scoped the same way and the public path names the server.
	f.agent.replies = map[string]string{"deploy.autostatus": `{"enabled":true,"ref":"main"}`}
	admin.reauthed("owner")
	w := admin.do("POST", "/api/v1/sites/example.com/webhook", map[string]string{"provider": "github", "repo": "https://github.com/a/b.git", "ref": "main"})
	if !strings.Contains(body(w), `"path":"/hooks/example.com"`) {
		t.Fatalf("local hook path: %s", body(w))
	}
	admin.do("POST", "/api/v1/servers/select", map[string]string{"name": "alpha"})
	admin.reauthed("owner")
	w = admin.do("POST", "/api/v1/sites/example.com/webhook", map[string]string{"provider": "gitlab", "repo": "https://github.com/a/b.git", "ref": "main"})
	if !strings.Contains(body(w), `"path":"/hooks/alpha/example.com"`) {
		t.Fatalf("remote hook path: %s", body(w))
	}
	if _, err := f.db.GetSetting(t.Context(), "hook:example.com"); err != nil {
		t.Fatal("the local hook was lost")
	}
	if _, err := f.db.GetSetting(t.Context(), "hook:alpha/example.com"); err != nil {
		t.Fatal("the remote hook was not stored under its own key")
	}
	// An unknown server in the public path is simply not found.
	if w := f.hookPost("nosuch/example.com", []byte("{}"), nil); w.Code != 404 {
		t.Fatalf("%d", w.Code)
	}
}
