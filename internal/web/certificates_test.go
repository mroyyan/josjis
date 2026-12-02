package web

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestCertificateRoutesRolesAndSecrets(t *testing.T) {
	f := setup(t, false)
	anon, viewer, op, admin := f.browser(), f.browser(), f.browser(), f.browser()
	viewer.signIn("reader")
	op.signIn("ops")
	admin.signIn("owner")
	const key = "-----BEGIN PRIVATE KEY-----\nTOP-SECRET-KEY-MATERIAL\n-----END PRIVATE KEY-----\n"
	const token = "CfTokenSecretValue_0123456789abcdef"
	upload := map[string]string{"cert": "-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n", "key": key}

	type call struct {
		method, path string
		body         any
	}
	writes := []call{
		{"POST", "/api/v1/sites/example.com/certificate", upload},
		{"POST", "/api/v1/sites/example.com/certificate/letsencrypt", nil},
		{"PUT", "/api/v1/dns/cloudflare", map[string]string{"token": token}},
		{"DELETE", "/api/v1/dns/cloudflare", nil},
	}
	for _, c := range append(writes, call{"GET", "/api/v1/certificates", nil}) {
		if w := anon.do(c.method, c.path, c.body); w.Code != 401 {
			t.Errorf("anonymous %s %s: %d", c.method, c.path, w.Code)
		}
	}
	if w := viewer.do("GET", "/api/v1/certificates", nil); w.Code != 403 {
		t.Errorf("viewer overview: %d", w.Code)
	}
	if w := op.do("GET", "/api/v1/certificates", nil); w.Code != 200 {
		t.Errorf("operator overview: %d", w.Code)
	}
	for _, c := range writes {
		if w := op.do(c.method, c.path, c.body); w.Code != 403 {
			t.Errorf("operator %s %s: %d", c.method, c.path, w.Code)
		}
	}
	before := len(f.agent.calls)
	for _, c := range writes {
		w := admin.do(c.method, c.path, c.body)
		if w.Code != 200 {
			t.Errorf("admin %s %s: %d %s", c.method, c.path, w.Code, body(w))
		}
		if strings.Contains(body(w), "SECRET") || w.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s: the answer %q", c.path, body(w))
		}
	}
	got := strings.Join(f.agent.calls[before:], "\n")
	for _, want := range []string{"cert.upload {", `cert.use_letsencrypt {"domain":"example.com"} by owner/admin`, "dns.cloudflare.set {", "dns.cloudflare.clear null by owner/admin"} {
		if !strings.Contains(got, want) {
			t.Errorf("agent calls lack %q:\n%s", want, got)
		}
	}
	// A hostile domain never reaches the agent.
	if w := admin.do("POST", "/api/v1/sites/..%2Fetc/certificate", upload); w.Code == 200 {
		t.Errorf("path trick: %d", w.Code)
	}
	// A body larger than a chain and a key is refused by the panel.
	if w := admin.do("POST", "/api/v1/sites/example.com/certificate", map[string]string{"cert": strings.Repeat("A", certUploadBody), "key": ""}); w.Code != 400 {
		t.Errorf("huge upload: %d", w.Code)
	}
	// The key and the token never reach the panel's audit log.
	list, _ := f.db.AuditList(context.Background(), 500)
	dump, _ := json.Marshal(list)
	if strings.Contains(string(dump), "TOP-SECRET") || strings.Contains(string(dump), token) {
		t.Fatal("a secret reached the audit log")
	}
	// HTTPS through Cloudflare is passed on; other methods are refused here.
	before = len(f.agent.calls)
	if w := admin.do("POST", "/api/v1/sites/example.com/tls", map[string]any{"email": "me@example.com", "agree": true, "method": "dns-evil\nx"}); w.Code != 400 {
		t.Errorf("bad method: %d", w.Code)
	}
	if len(f.agent.calls) != before {
		t.Error("a bad method reached the agent")
	}
}

func TestCertificateAlertsAreSentOncePerStep(t *testing.T) {
	w := &certWatch{}
	row := func(d string, days int, na int64, src string) certRow {
		st := "ok"
		if days < 21 {
			st = "expiring"
		}
		if days < 0 {
			st = "expired"
		}
		return certRow{Domain: d, Status: st, Source: src, DaysLeft: days, NotAfter: na}
	}
	cases := []struct {
		list []certRow
		want []string
	}{
		{[]certRow{row("a.example.com", 30, 100, "letsencrypt"), row("b.example.com", 13, 200, "custom"), {Domain: "c.example.com", Status: "managed"}, {Domain: "d.example.com", Status: "none"}}, []string{"b.example.com <14"}},
		{[]certRow{row("a.example.com", 29, 100, "letsencrypt"), row("b.example.com", 12, 200, "custom")}, nil},
		{[]certRow{row("a.example.com", 13, 100, "letsencrypt"), row("b.example.com", 6, 200, "custom")}, []string{"a.example.com <14", "b.example.com <7"}},
		{[]certRow{row("a.example.com", 13, 100, "letsencrypt"), row("b.example.com", 2, 200, "custom")}, []string{"b.example.com <3"}},
		// b is missing from one answer (unreadable): nothing is forgotten or repeated.
		{[]certRow{row("a.example.com", 12, 100, "letsencrypt"), {Domain: "b.example.com", Status: "unreadable"}}, nil},
		{[]certRow{row("a.example.com", 12, 100, "letsencrypt"), row("b.example.com", 1, 200, "custom")}, nil},
		{[]certRow{row("a.example.com", 11, 100, "letsencrypt"), row("b.example.com", -1, 200, "custom")}, []string{"b.example.com expired"}},
		{[]certRow{row("a.example.com", 11, 100, "letsencrypt"), row("b.example.com", -2, 200, "custom")}, nil},
		// a is renewed and later runs short again: that is a new certificate.
		{[]certRow{row("a.example.com", 89, 300, "letsencrypt")}, nil},
		{[]certRow{row("a.example.com", 10, 300, "letsencrypt")}, []string{"a.example.com <14"}},
	}
	for i, c := range cases {
		var got []string
		for _, a := range w.due(c.list, "vps") {
			got = append(got, a.subject)
			if !strings.Contains(a.text, "vps") {
				t.Errorf("text %q", a.text)
			}
		}
		if fmt.Sprint(got) != fmt.Sprint(c.want) {
			t.Errorf("round %d: %v, want %v", i, got, c.want)
		}
	}
	for k := range w.sent {
		if strings.Contains(k, "|100|") {
			t.Errorf("the renewed certificate is still remembered: %s", k)
		}
	}
}

func TestCheckCertsAsksTheAgentAsTheMonitor(t *testing.T) {
	f := setup(t, false)
	f.agent.replies = map[string]string{"cert.list": `{"certificates":[{"domain":"a.example.com","status":"expiring","source":"custom","days_left":5,"not_after":1800000000},{"domain":"b.example.com","status":"ok","days_left":60,"not_after":1900000000}]}`}
	var sent []string
	notify := func(event, subject, text string) { sent = append(sent, event+" "+subject) }
	w := &certWatch{}
	f.s.checkCerts(context.Background(), w, notify)
	f.s.checkCerts(context.Background(), w, notify)
	if fmt.Sprint(sent) != "[cert.expiring a.example.com <7]" {
		t.Fatalf("sent %v", sent)
	}
	if !strings.Contains(strings.Join(f.agent.calls, "\n"), "cert.list null by monitor/operator") {
		t.Fatalf("calls %v", f.agent.calls)
	}
	// A broken answer sends nothing.
	f.agent.replies["cert.list"] = `{"certificates":"x"}`
	sent = nil
	f.s.checkCerts(context.Background(), &certWatch{}, notify)
	if len(sent) != 0 {
		t.Fatal(sent)
	}
}
