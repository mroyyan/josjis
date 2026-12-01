package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

type fakeCaller struct {
	calls []string
	err   error
	big   bool
}

func (f *fakeCaller) Do(ctx context.Context, method, path string, body, out any) error {
	f.calls = append(f.calls, method+" "+path)
	if f.err != nil {
		return f.err
	}
	var v any = map[string]any{"ok": true, "path": path}
	if f.big {
		v = map[string]any{"blob": strings.Repeat("x", 100<<10)}
	}
	b, _ := json.Marshal(v)
	return json.Unmarshal(b, out)
}

func session(t *testing.T, c Caller, o Options, lines ...string) []map[string]any {
	t.Helper()
	var out bytes.Buffer
	if err := Serve(context.Background(), strings.NewReader(strings.Join(lines, "\n")+"\n"), &out, c, o); err != nil {
		t.Fatal(err)
	}
	var res []map[string]any
	for _, l := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		if l == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatalf("not JSON: %q", l)
		}
		res = append(res, m)
	}
	return res
}

const init1 = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`

func toolNames(m map[string]any) []string {
	var n []string
	for _, t := range m["result"].(map[string]any)["tools"].([]any) {
		n = append(n, t.(map[string]any)["name"].(string))
	}
	return n
}

func TestInitializeNegotiatesAndAdvertisesOnlyTools(t *testing.T) {
	r := session(t, &fakeCaller{}, Options{Version: "1.2.3"}, init1, `{"jsonrpc":"2.0","method":"notifications/initialized"}`, `{"jsonrpc":"2.0","id":2,"method":"ping"}`)
	if len(r) != 2 {
		t.Fatalf("a notification must get no answer: %d answers", len(r))
	}
	res := r[0]["result"].(map[string]any)
	if res["protocolVersion"] != "2025-03-26" || res["serverInfo"].(map[string]any)["version"] != "1.2.3" {
		t.Fatalf("%v", res)
	}
	caps := res["capabilities"].(map[string]any)
	if len(caps) != 1 || caps["tools"] == nil {
		t.Fatalf("capabilities %v: only tools are offered", caps)
	}
	if r[0]["id"].(float64) != 1 || r[1]["id"].(float64) != 2 {
		t.Fatal("ids are not echoed")
	}
	// An unknown version gets ours.
	r = session(t, &fakeCaller{}, Options{}, `{"jsonrpc":"2.0","id":"a","method":"initialize","params":{"protocolVersion":"1999-01-01"}}`)
	if r[0]["result"].(map[string]any)["protocolVersion"] != latest || r[0]["id"] != "a" {
		t.Fatalf("%v", r[0])
	}
}

func TestWriteToolsExistOnlyWhenAllowed(t *testing.T) {
	list := `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`
	ro := toolNames(session(t, &fakeCaller{}, Options{}, list)[0])
	rw := toolNames(session(t, &fakeCaller{}, Options{AllowWrite: true}, list)[0])
	has := func(n []string, s string) bool {
		for _, x := range n {
			if x == s {
				return true
			}
		}
		return false
	}
	if has(ro, "restart_service") || !has(rw, "restart_service") || len(rw) != len(ro)+1 {
		t.Fatalf("read-only %v, with writes %v", ro, rw)
	}
	for _, n := range rw {
		for _, bad := range []string{"exec", "shell", "run_command", "install", "delete", "drop", "reveal", "password", "secret", "token", "firewall_add"} {
			if strings.Contains(n, bad) {
				t.Errorf("tool %s sounds dangerous", n)
			}
		}
	}
	// Without the flag a call to the write tool is refused before any request.
	f := &fakeCaller{}
	r := session(t, f, Options{}, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"restart_service","arguments":{"service":"nginx"}}}`)
	if r[0]["error"] == nil || len(f.calls) != 0 {
		t.Fatalf("a write tool ran without --allow-write: %v %v", r[0], f.calls)
	}
}

func TestToolsCallTheRightEndpointsAndEscapeArguments(t *testing.T) {
	f := &fakeCaller{}
	calls := []string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_sites"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"service_status","arguments":{"service":"nginx"}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"site_deployments","arguments":{"domain":"blog.example.com"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"hardening_check","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"restart_service","arguments":{"service":"mariadb"}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"server_status"}}`,
	}
	r := session(t, f, Options{AllowWrite: true}, calls...)
	want := []string{"GET /api/v1/sites", "GET /api/v1/services/nginx", "GET /api/v1/sites/blog.example.com/deployments", "GET /api/v1/security/hardening", "POST /api/v1/services/mariadb/restart", "GET /api/v1/system", "GET /api/v1/settings"}
	if strings.Join(f.calls, "|") != strings.Join(want, "|") {
		t.Fatalf("calls %v", f.calls)
	}
	for _, m := range r {
		res := m["result"].(map[string]any)
		if res["isError"] == true || res["content"].([]any)[0].(map[string]any)["type"] != "text" {
			t.Fatalf("%v", m)
		}
	}
}

func TestHostileArgumentsNeverReachThePanel(t *testing.T) {
	f := &fakeCaller{}
	bad := []string{
		`{"name":"service_status","arguments":{"service":"nginx/../../users"}}`, `{"name":"service_status","arguments":{"service":"ng inx"}}`, `{"name":"service_status","arguments":{"service":"nginx?x=1"}}`,
		`{"name":"service_status","arguments":{"service":""}}`, `{"name":"service_status","arguments":{}}`, `{"name":"service_status","arguments":{"service":5}}`,
		`{"name":"service_status","arguments":{"service":"nginx","extra":"x"}}`, `{"name":"site_deployments","arguments":{"domain":"../../x"}}`, `{"name":"site_deployments","arguments":{"domain":"a b.com"}}`,
		`{"name":"list_sites","arguments":{"path":"/api/v1/users"}}`, `{"name":"restart_service","arguments":{"service":"nginx; reboot"}}`,
	}
	var lines []string
	for i, b := range bad {
		lines = append(lines, `{"jsonrpc":"2.0","id":`+string(rune('1'+i%9))+`,"method":"tools/call","params":`+b+`}`)
	}
	r := session(t, f, Options{AllowWrite: true}, lines...)
	if len(f.calls) != 0 {
		t.Fatalf("hostile input reached the panel: %v", f.calls)
	}
	for _, m := range r {
		isErr := m["error"] != nil
		if !isErr {
			if res, ok := m["result"].(map[string]any); !ok || res["isError"] != true {
				t.Errorf("not refused: %v", m)
			}
		}
	}
}

func TestProtocolErrorsAreAnsweredAndNeverCrashTheServer(t *testing.T) {
	r := session(t, &fakeCaller{}, Options{},
		`not json`, `[{"jsonrpc":"2.0","id":1,"method":"ping"}]`, `{"jsonrpc":"1.0","id":2,"method":"ping"}`, `{"jsonrpc":"2.0","id":3}`,
		`{"jsonrpc":"2.0","id":4,"method":"resources/list"}`, `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"nosuch"}}`, `{"jsonrpc":"2.0","id":6,"method":"tools/call","params":"oops"}`,
		`{"jsonrpc":"2.0","method":"unknown/notification"}`, `{"jsonrpc":"2.0","id":7,"method":"ping"}`)
	codes := []float64{-32700, -32600, -32600, -32600, -32601, -32602, -32602}
	for i, c := range codes {
		if r[i]["error"] == nil || r[i]["error"].(map[string]any)["code"].(float64) != c {
			t.Errorf("answer %d: %v, want code %v", i, r[i], c)
		}
	}
	if len(r) != 8 || r[7]["result"] == nil || r[7]["id"].(float64) != 7 {
		t.Fatalf("the server stopped answering: %v", r[len(r)-1])
	}
}

func TestPanelErrorsBecomeToolErrorsAndHugeAnswersAreTruncated(t *testing.T) {
	r := session(t, &fakeCaller{err: errors.New("this token may not do that")}, Options{}, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_sites"}}`)
	res := r[0]["result"].(map[string]any)
	if res["isError"] != true || !strings.Contains(res["content"].([]any)[0].(map[string]any)["text"].(string), "may not do that") {
		t.Fatalf("%v", r[0])
	}
	r = session(t, &fakeCaller{big: true}, Options{}, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_sites"}}`)
	text := r[0]["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if len(text) > maxResult+32 || !strings.HasSuffix(text, "[truncated]") {
		t.Fatalf("not truncated: %d bytes", len(text))
	}
}

func TestEveryReadToolIsMarkedReadOnlyAndHasASchema(t *testing.T) {
	for _, tl := range tools() {
		if tl.InputSchema["type"] != "object" || tl.Description == "" {
			t.Errorf("%s: schema or description missing", tl.Name)
		}
		ro := tl.Annotations["readOnlyHint"] == true
		if tl.write == ro {
			t.Errorf("%s: write=%v but readOnlyHint=%v", tl.Name, tl.write, ro)
		}
	}
}
