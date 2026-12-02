package actions

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type wpmRunner struct {
	wpRunner
	out    map[string]string // substring of a command -> its output
	failOn string
}

func (r *wpmRunner) Run(ctx context.Context, bin string, args ...string) ([]byte, error) {
	return r.RunInput(ctx, bin, nil, args...)
}

func (r *wpmRunner) RunInput(ctx context.Context, bin string, in []byte, args ...string) ([]byte, error) {
	if bin == dpkgQuery {
		return []byte(r.dpkg), nil
	}
	c := bin + " " + strings.Join(args, " ")
	r.calls = append(r.calls, c)
	if in != nil {
		r.stdin = append(r.stdin, string(in))
	}
	if r.failOn != "" && strings.Contains(c, r.failOn) {
		return []byte("Error: nope, it did not work\nmore"), fmt.Errorf("boom")
	}
	for k, v := range r.out {
		if strings.Contains(c, k) {
			return []byte(v), nil
		}
	}
	return nil, nil
}

func wpmEnv() (*Env, *memFS, *wpmRunner) {
	e, fs, base := wpEnv(true)
	r := &wpmRunner{wpRunner: *base, out: map[string]string{}}
	e.Run = r
	fs.files["/var/www/blog.example.com/public/wp-config.php"] = []byte("<?php")
	fs.files[wpcliPath] = []byte(fakePhar)
	return e, fs, r
}

func wpCall(d *Def, e *Env, body string) (any, error) {
	return d.Run(context.Background(), e, json.RawMessage(body))
}

func TestWPReadRunsFixedCommandsAsTheSiteUser(t *testing.T) {
	e, _, r := wpmEnv()
	r.out[" plugin list "] = `[{"name":"akismet","status":"active","update":"none","version":"5.3"}]`
	res, err := wpCall(WPRead, e, `{"domain":"blog.example.com","what":"plugins"}`)
	if err != nil {
		t.Fatal(err)
	}
	m := res.(map[string]any)
	if m["installed"] != true || !strings.Contains(string(m["data"].(json.RawMessage)), "akismet") {
		t.Fatalf("%v", m)
	}
	last := r.calls[len(r.calls)-1]
	for _, want := range []string{"--property=User=" + siteUser("blog.example.com"), "--property=PrivateNetwork=yes", "plugin list --fields=name,title,status,update,version --format=json"} {
		if !strings.Contains(last, want) {
			t.Errorf("missing %q in %s", want, last)
		}
	}
	// Looking for updates is the one read that needs the network.
	r.calls = nil
	r.out[" core check-update "] = ""
	if _, err := wpCall(WPRead, e, `{"domain":"blog.example.com","what":"updates"}`); err != nil {
		t.Fatal(err)
	}
	if c := r.calls[len(r.calls)-1]; strings.Contains(c, "PrivateNetwork=yes") || !strings.Contains(c, "AF_INET") {
		t.Fatalf("updates had no network: %s", c)
	}
	for _, bad := range []string{`{"domain":"blog.example.com","what":"options"}`, `{"domain":"blog.example.com","what":"info","x":1}`, `{"domain":"other.example.com","what":"info"}`, `{"domain":"../x","what":"info"}`} {
		if _, err := wpCall(WPRead, e, bad); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	// A PHP site without WordPress is a normal answer.
	e2, fs2, _ := wpmEnv()
	delete(fs2.files, "/var/www/blog.example.com/public/wp-config.php")
	res, err = wpCall(WPRead, e2, `{"domain":"blog.example.com","what":"info"}`)
	if err != nil || res.(map[string]any)["installed"] != false {
		t.Fatalf("%v %v", res, err)
	}
	if WPRead.MinRole != RoleOperator || WPRead.Sensitive {
		t.Error("role")
	}
}

func TestWPChangeAcceptsOnlyKnownOperationsWithValidNames(t *testing.T) {
	e, _, r := wpmEnv()
	good := map[string]string{
		`{"domain":"blog.example.com","op":"plugin-activate","slug":"akismet"}`:        "plugin activate akismet",
		`{"domain":"blog.example.com","op":"plugin-update","slug":"akismet"}`:          "plugin update akismet",
		`{"domain":"blog.example.com","op":"plugin-update-all"}`:                       "plugin update --all",
		`{"domain":"blog.example.com","op":"theme-install","slug":"twentytwentyfive"}`: "theme install twentytwentyfive",
		`{"domain":"blog.example.com","op":"setting-maintenance","on":true}`:           "maintenance-mode activate",
		`{"domain":"blog.example.com","op":"setting-indexing","on":false}`:             "option update blog_public 0",
	}
	for body, want := range good {
		r.calls = nil
		if _, err := wpCall(WPChange, e, body); err != nil {
			t.Fatalf("%s: %v", body, err)
		}
		if c := r.calls[len(r.calls)-1]; !strings.Contains(c, " "+want) {
			t.Errorf("%s ran %s", body, c)
		}
	}
	bad := []string{
		`{"domain":"blog.example.com","op":"plugin-activate","slug":"../etc"}`, `{"domain":"blog.example.com","op":"plugin-activate","slug":"-x"}`,
		`{"domain":"blog.example.com","op":"plugin-activate","slug":"a b"}`, `{"domain":"blog.example.com","op":"plugin-activate"}`,
		`{"domain":"blog.example.com","op":"eval","slug":"x"}`, `{"domain":"blog.example.com","op":"plugin-install","slug":"x","password":"aaaaaaaaaaaaaa"}`,
		`{"domain":"blog.example.com","op":"plugin-update-all","slug":"x"}`, `{"domain":"blog.example.com","op":"setting-indexing","slug":"x"}`,
		`{"domain":"blog.example.com","op":"user-password","user_id":0,"password":"correct-horse-battery"}`,
		`{"domain":"blog.example.com","op":"user-password","user_id":1,"password":"short"}`,
		`{"domain":"other.example.com","op":"plugin-activate","slug":"akismet"}`, `{"domain":"blog.example.com","op":"plugin-activate","slug":"akismet","x":1}`,
	}
	for _, b := range bad {
		r.calls, r.stdin = nil, nil
		if _, err := wpCall(WPChange, e, b); err == nil {
			t.Errorf("accepted %s", b)
		}
		if len(r.calls) != 0 {
			t.Errorf("%s ran %v", b, r.calls)
		}
	}
	if WPChange.MinRole != RoleAdmin || !WPChange.Sensitive {
		t.Error("role")
	}
}

func TestWPChangeNetworkOnlyWhereNeededAndPasswordsOnStdin(t *testing.T) {
	e, _, r := wpmEnv()
	_, _ = wpCall(WPChange, e, `{"domain":"blog.example.com","op":"plugin-deactivate","slug":"akismet"}`)
	if c := r.calls[len(r.calls)-1]; !strings.Contains(c, "PrivateNetwork=yes") {
		t.Errorf("deactivating needs no network: %s", c)
	}
	_, _ = wpCall(WPChange, e, `{"domain":"blog.example.com","op":"plugin-install","slug":"akismet"}`)
	if c := r.calls[len(r.calls)-1]; strings.Contains(c, "PrivateNetwork=yes") {
		t.Errorf("installing needs the network: %s", c)
	}
	r.calls, r.stdin = nil, nil
	if _, err := wpCall(WPChange, e, `{"domain":"blog.example.com","op":"user-password","user_id":7,"password":"correct-horse-battery"}`); err != nil {
		t.Fatal(err)
	}
	for _, c := range r.calls {
		if strings.Contains(c, "correct-horse-battery") {
			t.Fatalf("the password is on a command line: %s", c)
		}
	}
	if len(r.stdin) != 1 || r.stdin[0] != "correct-horse-battery\n" || !strings.Contains(r.calls[len(r.calls)-1], "user update 7 --prompt=user_pass") {
		t.Fatalf("%v %v", r.stdin, r.calls)
	}
}

func TestWPChangeRefusesCodeChangesWhenTheCodeIsReadOnlyAndReportsFailures(t *testing.T) {
	e, fs, r := wpmEnv()
	fs.files["/var/www/blog.example.com/public/"+readOnlyMarker] = []byte("1\n")
	for _, op := range []string{"plugin-install", "plugin-update", "plugin-delete", "theme-install"} {
		r.calls = nil
		if _, err := wpCall(WPChange, e, fmt.Sprintf(`{"domain":"blog.example.com","op":%q,"slug":"akismet"}`, op)); err == nil || !strings.Contains(err.Error(), "read-only") {
			t.Errorf("%s: %v", op, err)
		}
		if len(r.calls) != 0 {
			t.Errorf("%s ran %v", op, r.calls)
		}
	}
	// Switching a plugin on or off only touches the database, so it is allowed.
	if _, err := wpCall(WPChange, e, `{"domain":"blog.example.com","op":"plugin-activate","slug":"akismet"}`); err != nil {
		t.Fatal(err)
	}
	e2, _, r2 := wpmEnv()
	r2.failOn = " plugin delete "
	_, err := wpCall(WPChange, e2, `{"domain":"blog.example.com","op":"plugin-delete","slug":"akismet"}`)
	if err == nil || !strings.Contains(err.Error(), "nope, it did not work") || strings.Contains(err.Error(), "more") {
		t.Fatalf("err %v", err)
	}
}

func TestWPLoginTokensAreHashedShortLivedAndNeverOnTheCommandLine(t *testing.T) {
	e, _, r := wpmEnv()
	ts, pub, uids := loginSites(t)
	e.Sites = ts
	res, err := wpCall(WPLogin, e, `{"domain":"blog.example.com","user_id":3}`)
	if err != nil {
		t.Fatal(err)
	}
	m := res.(map[string]any)
	token, _ := m["token"].(string)
	if len(token) != 40 || m["expires_in"] != 120 {
		t.Fatalf("%v", m)
	}
	for _, c := range r.calls {
		if strings.Contains(c, token) {
			t.Fatalf("the token is on a command line: %s", c)
		}
	}
	last := r.calls[len(r.calls)-1]
	if !strings.Contains(last, "option update josjis_login ") || !strings.HasSuffix(last, ":3") {
		t.Fatalf("stored %s", last)
	}
	pb, err := os.ReadFile(filepath.Join(pub, "wp-content/mu-plugins/josjis-login.php"))
	if err != nil {
		t.Fatal(err)
	}
	plugin := string(pb)
	for _, want := range []string{"hash_equals", "delete_option('josjis_login')", "time() > (int) $p[1]", "wp_set_auth_cookie"} {
		if !strings.Contains(plugin, want) {
			t.Errorf("the login helper lacks %q", want)
		}
	}
	if len(*uids) == 0 || (*uids)[0] != 0 {
		t.Error("the login helper must belong to root so the site cannot rewrite it")
	}
	for _, bad := range []string{`{"domain":"blog.example.com","user_id":0}`, `{"domain":"blog.example.com"}`, `{"domain":"other.example.com","user_id":1}`, `{"domain":"blog.example.com","user_id":1,"x":1}`} {
		if _, err := wpCall(WPLogin, e, bad); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	e2, _, r2 := wpmEnv()
	r2.failOn = " user get "
	if res, err := wpCall(WPLogin, e2, `{"domain":"blog.example.com","user_id":99}`); err == nil || res != nil {
		t.Fatal("a login link was made for a user that does not exist")
	}
	if WPLogin.MinRole != RoleAdmin || !WPLogin.Sensitive {
		t.Error("role")
	}
}

func TestWPCLIEchoingASecretNeverReachesTheAnswer(t *testing.T) {
	e, _, r := wpmEnv()
	echo := "wp user update '7' --user_pass='correct-horse-battery'"
	r.out[" user update "] = echo
	res, err := wpCall(WPChange, e, `{"domain":"blog.example.com","op":"user-password","user_id":7,"password":"correct-horse-battery"}`)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := json.Marshal(res); strings.Contains(string(b), "correct-horse-battery") {
		t.Fatalf("the password is in the answer: %s", b)
	}
	e2, _, r2 := wpmEnv()
	r2.failOn = " user update "
	// A failure message that echoes the password is cleaned too.
	r3 := &echoFail{wpmRunner: *r2}
	e2.Run = r3
	_, err = wpCall(WPChange, e2, `{"domain":"blog.example.com","op":"user-password","user_id":7,"password":"correct-horse-battery"}`)
	if err == nil || strings.Contains(err.Error(), "correct-horse-battery") {
		t.Fatalf("err %v", err)
	}
	// The same for a failed WordPress install.
	e4, _, r4 := wpEnv(true)
	e4.Run = &echoInstallFail{wpRunner: *r4}
	_, err = wp(e4, "blog.example.com")
	if err == nil || strings.Contains(err.Error(), "correct-horse-battery") {
		t.Fatalf("err %v", err)
	}
	_ = r
}

type echoFail struct{ wpmRunner }

func (r *echoFail) RunInput(ctx context.Context, bin string, in []byte, args ...string) ([]byte, error) {
	if bin != dpkgQuery && strings.Contains(strings.Join(args, " "), " user update ") {
		return []byte("wp user update '7' --user_pass='correct-horse-battery'\nError: nope"), fmt.Errorf("boom")
	}
	return r.wpmRunner.RunInput(ctx, bin, in, args...)
}
func (r *echoFail) Run(ctx context.Context, bin string, args ...string) ([]byte, error) {
	return r.RunInput(ctx, bin, nil, args...)
}

type echoInstallFail struct{ wpRunner }

func (r *echoInstallFail) RunInput(ctx context.Context, bin string, in []byte, args ...string) ([]byte, error) {
	if bin != dpkgQuery && strings.Contains(strings.Join(args, " "), " core install ") {
		return []byte("wp core install --admin_password='correct-horse-battery'"), fmt.Errorf("boom")
	}
	return r.wpRunner.RunInput(ctx, bin, in, args...)
}
func (r *echoInstallFail) Run(ctx context.Context, bin string, args ...string) ([]byte, error) {
	return r.RunInput(ctx, bin, nil, args...)
}

// rootAsUser records the owner asked for and does not chown, so the real
// os.Root code runs in a test without being root.
type rootAsUser struct {
	SiteRoot
	uids *[]int
}

func (r rootAsUser) Write(p string, d []byte, uid, gid int, m fs.FileMode, ow bool) error {
	*r.uids = append(*r.uids, uid)
	return r.SiteRoot.Write(p, d, -1, -1, m, ow)
}

func (r rootAsUser) Mkdir(p string, uid, gid int, m fs.FileMode) error {
	return r.SiteRoot.Mkdir(p, -1, -1, m)
}

type loginSitesT struct {
	tempSites
	uids *[]int
}

func (l loginSitesT) OpenRoot(dir string) (SiteRoot, error) {
	r, err := l.tempSites.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	return rootAsUser{r, l.uids}, nil
}

func loginSites(t *testing.T) (SiteFiles, string, *[]int) {
	t.Helper()
	base := t.TempDir()
	pub := filepath.Join(base, "blog.example.com", "public")
	if err := os.MkdirAll(filepath.Join(pub, "wp-content"), 0o755); err != nil {
		t.Fatal(err)
	}
	uids := &[]int{}
	return loginSitesT{tempSites{base}, uids}, pub, uids
}

// A hacked plugin replaces mu-plugins with a link to a folder outside the site:
// the agent, which writes as root, must not follow it.
func TestWPLoginDoesNotWriteThroughALinkOutOfTheSite(t *testing.T) {
	e, _, _ := wpmEnv()
	ts, pub, _ := loginSites(t)
	e.Sites = ts
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(pub, "wp-content", "mu-plugins")); err != nil {
		t.Fatal(err)
	}
	if _, err := wpCall(WPLogin, e, `{"domain":"blog.example.com","user_id":3}`); err == nil {
		t.Error("the login went ahead through a link")
	}
	if ents, _ := os.ReadDir(outside); len(ents) != 0 {
		t.Fatalf("root wrote outside the site: %v", ents)
	}
}
