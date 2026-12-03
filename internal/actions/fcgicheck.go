package actions

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"strconv"
	"strings"
	"time"
)

// The check before the switch of a PHP release (docs/php-deploy-design.md,
// section 7, phase 2): the agent speaks FastCGI to the site's own PHP-FPM
// socket and asks the NEW release's front controller for the health path,
// before any visitor can reach it. It is one request, the same thing a
// visitor's request does (PHP-FPM runs the release's index.php as the site's
// user, under the pool's settings); it runs no command.
//
// The answer comes from the site's code, so the reader below is written for
// hostile input: every read is bounded (record count, total bytes, the size
// of the headers kept), the body is never kept, the connection has a deadline,
// and anything it does not understand is "no answer", never a panic. It is
// fuzzed (FuzzFCGIStatus).
//
// Only a definite status of 500 or more stops a switch. No answer, an answer
// it cannot read, a plain PHP site (no single front controller) or a release
// without index.php in its web folder count as "not checked" and the switch
// goes on: the HTTP check after the switch, proven on a real server, still
// puts the previous release back when the site does not answer.

const (
	fcgiVersion      = 1
	fcgiBeginRequest = 1
	fcgiEndRequest   = 3
	fcgiParams       = 4
	fcgiStdin        = 5
	fcgiStdout       = 6
	fcgiStderr       = 7
	fcgiResponder    = 1

	fcgiMaxRecords = 4096
	fcgiMaxTotal   = 1 << 20 // bytes read from the pool at most
	fcgiMaxHead    = 16 << 10
)

// fcgiDial connects to a PHP-FPM socket; a variable so tests can answer.
var fcgiDial = func(ctx context.Context, sock string) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(ctx, "unix", sock)
}

// preSwitchCheck is the check before a switch; a variable so tests can replace it.
var preSwitchCheck = fcgiPreCheck

var errFCGINoAnswer = errors.New("no answer")

// fcgiTimeout bounds the whole check; a variable so a test of a slow answer is quick.
var fcgiTimeout = 15 * time.Second

// fcgiPreCheck asks the release's front controller through the site's pool.
func fcgiPreCheck(ctx context.Context, env *Env, s Site, id string) phpHealth {
	skip := func(why string) phpHealth {
		return phpHealth{Checked: false, Note: "not checked before the switch: " + why, passed: true}
	}
	if s.Preset != "laravel" && s.Preset != "front-controller" {
		return skip("a plain PHP site has no single front controller")
	}
	if !releaseIDRe.MatchString(id) || id == "initial" {
		return skip("the release name is not valid")
	}
	x := s
	x.Release = id
	docRoot, ok := x.releaseDocRoot()
	if !ok {
		return skip("the web folder is not known")
	}
	script := docRoot + "/index.php"
	if !env.Files.Exists(script) {
		return skip("the release has no index.php in its web folder")
	}
	p := s.HealthPath
	if p == "" || !healthPathRe.MatchString(p) {
		p = "/"
	}
	port := "80"
	params := [][2]string{
		{"GATEWAY_INTERFACE", "CGI/1.1"},
		{"SERVER_SOFTWARE", "josjis-check"},
		{"SERVER_PROTOCOL", "HTTP/1.1"},
		{"REQUEST_METHOD", "GET"},
		{"SCRIPT_FILENAME", script},
		{"SCRIPT_NAME", "/index.php"},
		{"DOCUMENT_ROOT", docRoot},
		{"DOCUMENT_URI", "/index.php"},
		{"REQUEST_URI", p},
		{"QUERY_STRING", ""},
		{"CONTENT_TYPE", ""},
		{"CONTENT_LENGTH", ""},
		{"REMOTE_ADDR", "127.0.0.1"},
		{"REMOTE_PORT", "0"},
		{"SERVER_ADDR", "127.0.0.1"},
		{"SERVER_NAME", s.Domain},
		{"HTTP_HOST", s.Domain},
		{"HTTP_USER_AGENT", "josjis-check"},
	}
	if s.TLS {
		port = "443"
		params = append(params, [2]string{"HTTPS", "on"}, [2]string{"REQUEST_SCHEME", "https"})
	} else {
		params = append(params, [2]string{"REQUEST_SCHEME", "http"})
	}
	params = append(params, [2]string{"SERVER_PORT", port})
	cctx, cancel := context.WithTimeout(ctx, fcgiTimeout)
	defer cancel()
	conn, err := fcgiDial(cctx, phpSocket(s))
	if err != nil {
		return skip("the site's PHP-FPM socket did not answer")
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(fcgiTimeout))
	if _, err := conn.Write(fcgiRequest(params)); err != nil {
		return skip("the request could not be sent to PHP-FPM")
	}
	code, err := readFCGIStatus(conn)
	if err != nil {
		return skip("PHP-FPM gave no answer that could be read")
	}
	h := phpHealth{Checked: true, Status: code, ReachedPHP: "yes", passed: code < 500}
	if code >= 500 {
		h.Note = "the release answered " + strconv.Itoa(code) + " through PHP-FPM before the switch"
	}
	return h
}

// fcgiRecord frames one record of request 1.
func fcgiRecord(typ byte, content []byte) []byte {
	pad := (8 - len(content)%8) % 8
	b := make([]byte, 8, 8+len(content)+pad)
	b[0], b[1] = fcgiVersion, typ
	binary.BigEndian.PutUint16(b[2:4], 1)
	binary.BigEndian.PutUint16(b[4:6], uint16(len(content)))
	b[6] = byte(pad)
	b = append(b, content...)
	return append(b, make([]byte, pad)...)
}

// fcgiLen encodes a name or value length of a FastCGI pair.
func fcgiLen(n int) []byte {
	if n < 128 {
		return []byte{byte(n)}
	}
	b := make([]byte, 4)
	binary.BigEndian.PutUint32(b, uint32(n)|1<<31)
	return b
}

// fcgiRequest is a whole GET request: begin, the parameters, an empty stdin.
func fcgiRequest(params [][2]string) []byte {
	var out bytes.Buffer
	out.Write(fcgiRecord(fcgiBeginRequest, []byte{0, fcgiResponder, 0, 0, 0, 0, 0, 0}))
	var pb bytes.Buffer
	for _, kv := range params {
		pb.Write(fcgiLen(len(kv[0])))
		pb.Write(fcgiLen(len(kv[1])))
		pb.WriteString(kv[0])
		pb.WriteString(kv[1])
	}
	body := pb.Bytes()
	for len(body) > 0 {
		n := min(len(body), 65528)
		out.Write(fcgiRecord(fcgiParams, body[:n]))
		body = body[n:]
	}
	out.Write(fcgiRecord(fcgiParams, nil))
	out.Write(fcgiRecord(fcgiStdin, nil))
	return out.Bytes()
}

// readFCGIStatus reads FastCGI records until the response headers are
// complete and returns the HTTP status they give (200 when they give none, as
// PHP does). Everything it reads is bounded; the body is discarded.
func readFCGIStatus(r io.Reader) (int, error) {
	var hdr [8]byte
	head := make([]byte, 0, 1024)
	total := 0
	for n := 0; n < fcgiMaxRecords; n++ {
		if _, err := io.ReadFull(r, hdr[:]); err != nil {
			return 0, errFCGINoAnswer
		}
		if hdr[0] != fcgiVersion {
			return 0, errors.New("not a FastCGI answer")
		}
		clen, pad := int(binary.BigEndian.Uint16(hdr[4:6])), int(hdr[6])
		total += 8 + clen + pad
		if total > fcgiMaxTotal {
			return 0, errors.New("the answer is too large")
		}
		switch hdr[1] {
		case fcgiStdout:
			room := fcgiMaxHead - len(head)
			keep := min(clen, room)
			if keep > 0 {
				buf := make([]byte, keep)
				if _, err := io.ReadFull(r, buf); err != nil {
					return 0, errFCGINoAnswer
				}
				head = append(head, buf...)
			}
			if _, err := io.CopyN(io.Discard, r, int64(clen-keep+pad)); err != nil {
				return 0, errFCGINoAnswer
			}
			if end := headerEnd(head); end >= 0 {
				return cgiStatus(head[:end])
			}
			if len(head) >= fcgiMaxHead {
				return 0, errors.New("the headers are too large")
			}
		case fcgiEndRequest:
			if len(head) == 0 {
				return 0, errFCGINoAnswer
			}
			return cgiStatus(head)
		default: // stderr and anything else: read past it
			if _, err := io.CopyN(io.Discard, r, int64(clen+pad)); err != nil {
				return 0, errFCGINoAnswer
			}
		}
	}
	return 0, errors.New("too many records")
}

// headerEnd is where the header block ends (before its blank line), or -1.
func headerEnd(b []byte) int {
	i, j := bytes.Index(b, []byte("\r\n\r\n")), bytes.Index(b, []byte("\n\n"))
	switch {
	case i < 0:
		return j
	case j < 0:
		return i
	}
	return min(i, j)
}

// cgiStatus reads the Status header of a CGI header block: "Status: 503
// Service Unavailable". No Status header means 200.
func cgiStatus(head []byte) (int, error) {
	for _, line := range strings.Split(string(head), "\n") {
		name, value, ok := strings.Cut(strings.TrimRight(line, "\r"), ":")
		if !ok || !strings.EqualFold(strings.TrimSpace(name), "status") {
			continue
		}
		v := strings.TrimSpace(value)
		if len(v) < 3 {
			return 0, errors.New("a status that is not a number")
		}
		code, err := strconv.Atoi(v[:3])
		if err != nil || code < 100 || code > 599 {
			return 0, errors.New("a status that is not a number")
		}
		return code, nil
	}
	return 200, nil
}
