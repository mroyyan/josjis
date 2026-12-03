package actions

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

// ---- the check straight to PHP-FPM before a switch (phase 2)

// fcgiAnswer is a pool that reads one request and writes answer, recording
// the parameters it was sent.
func fcgiAnswer(t *testing.T, answer []byte, got map[string]string) func(context.Context, string) (net.Conn, error) {
	t.Helper()
	return func(ctx context.Context, sock string) (net.Conn, error) {
		got["__socket"] = sock
		c, s := net.Pipe()
		go func() {
			defer s.Close()
			readFCGIRequest(s, got)
			_, _ = s.Write(answer)
		}()
		return c, nil
	}
}

// readFCGIRequest reads records until the empty stdin and decodes the params.
func readFCGIRequest(r io.Reader, got map[string]string) {
	var params []byte
	for {
		var h [8]byte
		if _, err := io.ReadFull(r, h[:]); err != nil {
			return
		}
		n, pad := int(binary.BigEndian.Uint16(h[4:6])), int(h[6])
		body := make([]byte, n+pad)
		if _, err := io.ReadFull(r, body); err != nil {
			return
		}
		if h[1] == fcgiParams {
			params = append(params, body[:n]...)
		}
		if h[1] == fcgiStdin && n == 0 {
			break
		}
	}
	rd := func(b []byte) (int, []byte) {
		if b[0] < 128 {
			return int(b[0]), b[1:]
		}
		return int(binary.BigEndian.Uint32(b[:4]) &^ (1 << 31)), b[4:]
	}
	for len(params) > 0 {
		var kl, vl int
		kl, params = rd(params)
		vl, params = rd(params)
		got[string(params[:kl])] = string(params[kl : kl+vl])
		params = params[kl+vl:]
	}
}

func stdout(s string) []byte { return fcgiRecord(fcgiStdout, []byte(s)) }
func endReq() []byte         { return fcgiRecord(fcgiEndRequest, make([]byte, 8)) }

func TestTheCheckBeforeTheSwitchAsksTheNewReleaseThroughTheSitesPool(t *testing.T) {
	e, fs, _ := phpRig(t, `{"domain":"shop.example.com","kind":"php","preset":"laravel","releases":true,"web_dir":"public","links":["storage",".env"],"health_path":"/up","tls":true}`)
	laravelBuild(fs, phpBase+"/releases/20261201-110000")
	s := readSite(t, fs, "shop.example.com")
	old := fcgiDial
	defer func() { fcgiDial = old }()
	got := map[string]string{}
	fcgiDial = fcgiAnswer(t, append(append(fcgiRecord(fcgiStderr, []byte("PHP Notice: x")), stdout("Status: 503 Service Unavailable\r\nContent-Type: text/html\r\n\r\n<html>")...), endReq()...), got)
	h := fcgiPreCheck(context.Background(), e, s, "20261201-110000")
	if h.passed || !h.Checked || h.Status != 503 {
		t.Fatalf("%+v", h)
	}
	rel := phpBase + "/releases/20261201-110000"
	want := map[string]string{"SCRIPT_FILENAME": rel + "/public/index.php", "DOCUMENT_ROOT": rel + "/public", "REQUEST_URI": "/up", "HTTP_HOST": "shop.example.com",
		"HTTPS": "on", "REQUEST_METHOD": "GET", "SERVER_PORT": "443", "__socket": siteSocket("shop.example.com")}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}
	// No Status header is 200, as PHP does.
	fcgiDial = fcgiAnswer(t, append(stdout("Content-Type: text/html\n\nok"), endReq()...), map[string]string{})
	if h := fcgiPreCheck(context.Background(), e, s, "20261201-110000"); !h.passed || h.Status != 200 || h.ReachedPHP != "yes" {
		t.Fatalf("%+v", h)
	}
	// Not checked, and the switch goes on: no socket, a plain site, no index.php.
	fcgiDial = func(context.Context, string) (net.Conn, error) { return nil, io.EOF }
	if h := fcgiPreCheck(context.Background(), e, s, "20261201-110000"); !h.passed || h.Checked || !strings.Contains(h.Note, "socket") {
		t.Fatalf("%+v", h)
	}
	plain := s
	plain.Preset, plain.WebDir = "", ""
	if h := fcgiPreCheck(context.Background(), e, plain, "20261201-110000"); !h.passed || h.Checked {
		t.Fatalf("%+v", h)
	}
	delete(fs.files, rel+"/public/index.php")
	if h := fcgiPreCheck(context.Background(), e, s, "20261201-110000"); !h.passed || h.Checked {
		t.Fatalf("%+v", h)
	}
}

func TestAHostilePoolAnswerIsNeverMoreThanNoAnswer(t *testing.T) {
	big := strings.Repeat("X-Junk: "+strings.Repeat("a", 1000)+"\r\n", 40)
	cases := map[string][]byte{
		"nothing":               nil,
		"not FastCGI":           []byte("HTTP/1.1 200 OK\r\n\r\n"),
		"binary":                {0x01, 0x06, 0xff, 0xff, 0xff, 0xff, 0xff, 0x00, 0x13, 0x37},
		"end before output":     endReq(),
		"headers never end":     append(stdout(big), stdout(big)...),
		"a status of letters":   append(stdout("Status: abc\r\n\r\n"), endReq()...),
		"a status out of range": append(stdout("Status: 999\r\n\r\n"), endReq()...),
		"a truncated record":    stdout("Status: 200")[:10],
		"many empty records":    bytes.Repeat(fcgiRecord(fcgiStderr, nil), fcgiMaxRecords+1),
	}
	for name, ans := range cases {
		code, err := readFCGIStatus(bytes.NewReader(ans))
		if err == nil {
			t.Errorf("%s: read as %d", name, code)
		}
	}
	// A body far larger than the limit is never read: the status comes first.
	ans := append(stdout("Status: 200\r\n\r\n"), bytes.Repeat(stdout(strings.Repeat("b", 60000)), 100)...)
	if code, err := readFCGIStatus(bytes.NewReader(ans)); err != nil || code != 200 {
		t.Fatalf("%d %v", code, err)
	}
	// Too much before the headers end is refused.
	flood := bytes.Repeat(fcgiRecord(fcgiStderr, bytes.Repeat([]byte("e"), 60000)), 20)
	if _, err := readFCGIStatus(bytes.NewReader(flood)); err == nil {
		t.Fatal("a flood of stderr was read to its end")
	}
}

func TestASlowPoolIsCutAtTheDeadline(t *testing.T) {
	e, fs, _ := phpRig(t, laravelSite)
	laravelBuild(fs, phpBase+"/releases/20261201-110000")
	s := readSite(t, fs, "shop.example.com")
	oldD, oldT := fcgiDial, fcgiTimeout
	defer func() { fcgiDial, fcgiTimeout = oldD, oldT }()
	fcgiTimeout = 200 * time.Millisecond
	fcgiDial = func(ctx context.Context, sock string) (net.Conn, error) {
		c, srv := net.Pipe()
		go func() {
			readFCGIRequest(srv, map[string]string{})
			// One byte every 50 ms, forever (until the agent hangs up).
			for {
				if _, err := srv.Write([]byte{1}); err != nil {
					return
				}
				time.Sleep(50 * time.Millisecond)
			}
		}()
		return c, nil
	}
	start := time.Now()
	h := fcgiPreCheck(context.Background(), e, s, "20261201-110000")
	if !h.passed || h.Checked || time.Since(start) > 3*time.Second {
		t.Fatalf("%+v after %v", h, time.Since(start))
	}
}

func TestA500BeforeTheSwitchSwitchesNothing(t *testing.T) {
	e, fs, r := phpRig(t, laravelSite)
	if _, err := activate(t, e, fs, "20261201-103002"); err != nil {
		t.Fatal(err)
	}
	old := preSwitchCheck
	defer func() { preSwitchCheck = old }()
	preSwitchCheck = func(context.Context, *Env, Site, string) phpHealth {
		return phpHealth{Checked: true, Status: 500, Note: "the release answered 500"}
	}
	r.calls = nil
	_, err := activate(t, e, fs, "20261201-110000")
	if err == nil || !strings.Contains(err.Error(), "before the switch; nothing was switched") {
		t.Fatalf("%v", err)
	}
	if s := readSite(t, fs, "shop.example.com"); s.Release != "20261201-103002" || fs.links[phpBase+"/current"] != "releases/20261201-103002" {
		t.Fatalf("%+v %v", s, fs.links)
	}
	if r.count("nginx") != 0 {
		t.Fatalf("the web server was touched: %v", r.calls)
	}
	if fs.dirs[phpBase+"/releases/20261201-110000"] {
		t.Fatal("the refused release was kept")
	}
}

func FuzzFCGIStatus(f *testing.F) {
	f.Add(append(stdout("Status: 503 x\r\n\r\n"), endReq()...))
	f.Add(stdout("Content-Type: a\n\n"))
	f.Add(endReq())
	f.Add([]byte{1, 6, 0, 1, 0xff, 0xff, 0xff, 0})
	f.Fuzz(func(t *testing.T, b []byte) {
		code, err := readFCGIStatus(bytes.NewReader(b))
		if err == nil && (code < 100 || code > 599) {
			t.Fatalf("status %d", code)
		}
	})
}
