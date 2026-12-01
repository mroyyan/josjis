package web

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"josjis/internal/wire"
)

// memAgent plays the transfer actions of one server.
type memAgent struct {
	parts     map[string][]byte
	packFiles []byte
	packDB    []byte
	imported  string
	discarded []string
	failOn    string
	order     []string
}

func newMemAgent() *memAgent { return &memAgent{parts: map[string][]byte{}} }

func (m *memAgent) Do(ctx context.Context, action string, params any, actor wire.Actor, reauth int64) (json.RawMessage, error) {
	b, _ := json.Marshal(params)
	var p map[string]any
	_ = json.Unmarshal(b, &p)
	m.order = append(m.order, action)
	if m.failOn == action {
		return nil, errors.New("boom")
	}
	key := func(part any) string { return p["id"].(string) + "/" + part.(string) }
	switch action {
	case "transfer.pack":
		meta := map[string]any{"domain": p["domain"], "kind": "php", "files_size": len(m.packFiles)}
		if m.packDB != nil {
			meta["db"] = "wpabcdef12"
		}
		m.parts["id/files"], m.parts["id/db"] = m.packFiles, m.packDB
		return json.Marshal(map[string]any{"id": "0123456789abcdef0123456789abcdef", "meta": meta})
	case "transfer.read":
		src := m.parts["id/"+p["part"].(string)]
		off, n := int(p["offset"].(float64)), int(p["length"].(float64))
		end := off + n
		if off > len(src) {
			off = len(src)
		}
		if end > len(src) {
			end = len(src)
		}
		return json.Marshal(map[string]any{"data": base64.StdEncoding.EncodeToString(src[off:end]), "eof": end-off < n})
	case "transfer.write":
		k := key(p["part"])
		data, _ := base64.StdEncoding.DecodeString(p["data"].(string))
		if int(p["offset"].(float64)) != len(m.parts[k]) && int(p["offset"].(float64)) != 0 {
			return nil, errors.New("out of order")
		}
		if p["offset"].(float64) == 0 {
			m.parts[k] = nil
		}
		m.parts[k] = append(m.parts[k], data...)
		return json.RawMessage(`{"ok":true}`), nil
	case "transfer.import":
		m.imported = p["domain"].(string)
		return json.RawMessage(`{"domain":"` + m.imported + `"}`), nil
	case "transfer.discard":
		m.discarded = append(m.discarded, p["id"].(string))
		return json.RawMessage(`{}`), nil
	}
	return nil, errors.New("unexpected " + action)
}

func TestTransferCopiesEveryPartInOrderAndCleansUp(t *testing.T) {
	src, dst := newMemAgent(), newMemAgent()
	src.packFiles = bytes.Repeat([]byte("f"), 3*transferChunk+123)
	src.packDB = bytes.Repeat([]byte("d"), transferChunk) // an exact multiple: the last piece is empty
	out, err := runTransfer(context.Background(), src, dst, wire.Actor{User: "owner", Role: "admin"}, 5, "blog.example.com")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(dst.parts["0123456789abcdef0123456789abcdef/files"], src.packFiles) {
		t.Fatalf("files differ: %d vs %d bytes", len(dst.parts["0123456789abcdef0123456789abcdef/files"]), len(src.packFiles))
	}
	if !bytes.Equal(dst.parts["0123456789abcdef0123456789abcdef/db"], src.packDB) {
		t.Fatal("database differs")
	}
	if !strings.Contains(string(dst.parts["0123456789abcdef0123456789abcdef/meta"]), `"domain":"blog.example.com"`) {
		t.Fatalf("meta: %s", dst.parts["0123456789abcdef0123456789abcdef/meta"])
	}
	if dst.imported != "blog.example.com" || !strings.Contains(string(out), "blog.example.com") {
		t.Fatalf("%q %s", dst.imported, out)
	}
	last := dst.order[len(dst.order)-2:]
	if last[0] != "transfer.import" || last[1] != "transfer.discard" {
		t.Fatalf("import must come last, then the packs are removed: %v", dst.order)
	}
	if len(src.discarded) != 1 || len(dst.discarded) != 1 {
		t.Fatalf("both servers must discard the pack: %v %v", src.discarded, dst.discarded)
	}
}

func TestTransferFailuresStopEarlyAndStillRemoveThePacks(t *testing.T) {
	for _, step := range []struct{ side, action string }{{"src", "transfer.read"}, {"dst", "transfer.write"}, {"dst", "transfer.import"}, {"src", "transfer.pack"}} {
		src, dst := newMemAgent(), newMemAgent()
		src.packFiles = []byte("data")
		if step.side == "src" {
			src.failOn = step.action
		} else {
			dst.failOn = step.action
		}
		if _, err := runTransfer(context.Background(), src, dst, wire.Actor{User: "owner", Role: "admin"}, 5, "blog.example.com"); err == nil {
			t.Errorf("%s %s: expected failure", step.side, step.action)
		}
		if step.action != "transfer.pack" && (len(src.discarded) != 1 || len(dst.discarded) != 1) {
			t.Errorf("%s %s: the packs were not removed (%v %v)", step.side, step.action, src.discarded, dst.discarded)
		}
		if step.action != "transfer.import" && dst.imported != "" {
			t.Errorf("%s %s: imported anyway", step.side, step.action)
		}
	}
}

func TestTransferRoutePrechecks(t *testing.T) {
	f := withRemote(t)
	admin, ops := f.browser(), f.browser()
	admin.signIn("owner")
	ops.signIn("ops")
	req := map[string]string{"from": "local", "to": "alpha", "domain": "blog.example.com"}
	if w := ops.do("POST", "/api/v1/transfers", req); w.Code != 403 {
		t.Fatalf("operator: %d", w.Code)
	}
	for _, b := range []map[string]string{
		{"from": "local", "to": "local", "domain": "blog.example.com"}, {"from": "local", "to": "ghost", "domain": "blog.example.com"},
		{"from": "local", "to": "alpha", "domain": "../x"}, {"from": "local", "to": "alpha", "domain": ""},
	} {
		if w := admin.do("POST", "/api/v1/transfers", b); w.Code != 400 {
			t.Errorf("%v: %d", b, w.Code)
		}
	}
	addr, fp := f.remoteServer(t, "alpha")
	admin.reauthed("owner")
	admin.do("POST", "/api/v1/servers", map[string]string{"name": "alpha", "addr": addr, "fingerprint": fp})
	fresh := f.browser()
	fresh.signIn("owner")
	if w := fresh.do("POST", "/api/v1/transfers", req); w.Code != 403 {
		t.Fatalf("no reauth: %d %s", w.Code, body(w))
	}
	w := admin.do("POST", "/api/v1/transfers", req)
	if w.Code != 202 {
		t.Fatalf("%d %s", w.Code, body(w))
	}
	id := jobID(t, body(w))
	for i := 0; ; i++ {
		jw := admin.do("GET", "/api/v1/jobs/"+id, nil)
		if !strings.Contains(body(jw), `"state":"running"`) {
			break
		}
		if i > 300 {
			t.Fatal("job never finished")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !strings.Contains(strings.Join(auditActions(t, f), ","), "site.transfer") {
		t.Fatal("not audited")
	}
}
