// Package panelclient is the command line's and the MCP server's way of
// talking to a panel over its HTTP API. It has no more power than a browser:
// it signs in with a password and an authenticator code, or it uses an API
// token, and it asks for a fresh code when the panel wants one.
package panelclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// maxResponse bounds what is read back from the panel.
const maxResponse = 4 << 20

// Error is a refusal from the panel.
type Error struct {
	Status  int
	Code    string
	Message string
}

func (e *Error) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("the panel answered %d", e.Status)
	}
	return e.Message
}

// Client talks to one panel.
type Client struct {
	Base  string
	Token string // API token; when empty the session is used
	HTTP  *http.Client
	// Prompt asks the person for something (an authenticator code). Nil means
	// nobody can be asked, and the request fails instead.
	Prompt func(what string) (string, error)

	cookies map[string]string
	// changed is set when the panel sets or clears a cookie; loadedAt is when
	// the saved session was made, so saving it again does not extend its life.
	changed  bool
	loadedAt int64
	csrf     string
}

// ErrInsecure is returned for a plain-http address that leaves this machine or its network.
var ErrInsecure = errors.New("refusing to send credentials over plain http to a public address; use https, or a tunnel to 127.0.0.1")

// ValidateBase checks the panel address. Credentials only go over http to
// loopback or private addresses (the panel's own default), never to the open internet.
func ValidateBase(base string, allowInsecure bool) (string, error) {
	u, err := url.Parse(strings.TrimRight(base, "/"))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("the panel address must look like http://127.0.0.1:8888 or https://panel.example.com")
	}
	if u.Scheme == "http" && !allowInsecure {
		h := u.Hostname()
		if h != "localhost" && !strings.HasSuffix(h, ".localhost") {
			a, err := netip.ParseAddr(h)
			if err != nil || !(a.IsLoopback() || a.IsPrivate() || a.IsLinkLocalUnicast()) {
				return "", ErrInsecure
			}
		}
	}
	return u.Scheme + "://" + u.Host, nil
}

// New creates a client. token may be empty (session mode).
func New(base, token string, allowInsecure bool) (*Client, error) {
	b, err := ValidateBase(base, allowInsecure)
	if err != nil {
		return nil, err
	}
	return &Client{
		Base: b, Token: token, cookies: map[string]string{},
		HTTP: &http.Client{
			Timeout: 90 * time.Second,
			// A panel never redirects an API call; following one could carry credentials elsewhere.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			Transport:     &http.Transport{Proxy: nil, MaxResponseHeaderBytes: 64 << 10},
		},
	}, nil
}

func (c *Client) send(ctx context.Context, method, path string, body any) (int, []byte, error) {
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.Base+path, rdr)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("User-Agent", "josjis-cli")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Requested-With", "josjis")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	} else {
		var parts []string
		for k, v := range c.cookies {
			parts = append(parts, k+"="+v)
		}
		if len(parts) > 0 {
			req.Header.Set("Cookie", strings.Join(parts, "; "))
		}
		if method != http.MethodGet && c.csrf != "" {
			req.Header.Set("X-CSRF-Token", c.csrf)
			req.Header.Set("Origin", c.Base)
		}
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("could not reach the panel at %s: %w", c.Base, unwrapURL(err))
	}
	defer resp.Body.Close()
	for _, ck := range resp.Cookies() {
		old, had := c.cookies[ck.Name]
		if ck.MaxAge < 0 || ck.Value == "" {
			delete(c.cookies, ck.Name)
			c.changed = c.changed || had
		} else {
			c.cookies[ck.Name] = ck.Value
			c.changed = c.changed || !had || old != ck.Value
		}
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil {
		return 0, nil, err
	}
	if len(b) > maxResponse {
		return 0, nil, errors.New("the panel's answer is unexpectedly large")
	}
	return resp.StatusCode, b, nil
}

func unwrapURL(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}

func asError(status int, b []byte) *Error {
	var e struct {
		Error string `json:"error"`
		Code  string `json:"code"`
	}
	_ = json.Unmarshal(b, &e)
	return &Error{Status: status, Code: e.Code, Message: e.Error}
}

// Do makes one API call and decodes the JSON answer into out (which may be
// nil). When the panel asks for a fresh authenticator code, the person is
// asked once and the call is repeated.
func (c *Client) Do(ctx context.Context, method, path string, body, out any) error {
	status, b, err := c.send(ctx, method, path, body)
	if err != nil {
		return err
	}
	if status == http.StatusForbidden && asError(status, b).Code == "reauth_required" && c.Token == "" {
		if err := c.Reauth(ctx); err != nil {
			return err
		}
		if status, b, err = c.send(ctx, method, path, body); err != nil {
			return err
		}
	}
	if status < 200 || status > 299 {
		return asError(status, b)
	}
	if out != nil && len(bytes.TrimSpace(b)) > 0 {
		if err := json.Unmarshal(b, out); err != nil {
			return errors.New("the panel's answer was not understood")
		}
	}
	return nil
}

// Reauth confirms the authenticator code for the session.
func (c *Client) Reauth(ctx context.Context) error {
	if c.Prompt == nil {
		return &Error{Status: 403, Code: "reauth_required", Message: "this needs a fresh authenticator code and nobody can be asked here"}
	}
	code, err := c.Prompt("Authenticator code")
	if err != nil {
		return err
	}
	status, b, err := c.send(ctx, "POST", "/api/v1/auth/reauth", map[string]string{"code": strings.TrimSpace(code)})
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return asError(status, b)
	}
	return nil
}

// Login signs in with a password and an authenticator code.
func (c *Client) Login(ctx context.Context, user, password, code string) error {
	c.Token = ""
	c.cookies = map[string]string{}
	status, b, err := c.send(ctx, "POST", "/api/v1/auth/login", map[string]string{"username": user, "password": password})
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return asError(status, b)
	}
	status, b, err = c.send(ctx, "POST", "/api/v1/auth/totp", map[string]string{"code": strings.TrimSpace(code)})
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return asError(status, b)
	}
	var out struct {
		CSRF string `json:"csrf"`
	}
	if json.Unmarshal(b, &out) != nil || out.CSRF == "" {
		return errors.New("the panel did not complete the sign-in")
	}
	c.csrf = out.CSRF
	return nil
}

// WaitJob follows a background task until it ends and returns its result.
func (c *Client) WaitJob(ctx context.Context, id string, tick func(state string)) (json.RawMessage, error) {
	res, _, err := c.WaitJobSecret(ctx, id, tick)
	return res, err
}

// WaitJobSecret is WaitJob that also returns the secret an administrator is
// handed once when the task ends (the password of a new staging copy or
// preview). The panel shows it on the first read of the finished task only, so
// the caller that polls must keep it.
func (c *Client) WaitJobSecret(ctx context.Context, id string, tick func(state string)) (json.RawMessage, json.RawMessage, error) {
	for {
		var j struct {
			State  string          `json:"state"`
			Error  string          `json:"error"`
			Result json.RawMessage `json:"result"`
			Secret json.RawMessage `json:"secret"`
		}
		if err := c.Do(ctx, "GET", "/api/v1/jobs/"+url.PathEscape(id), nil, &j); err != nil {
			return nil, nil, err
		}
		if tick != nil {
			tick(j.State)
		}
		switch j.State {
		case "running":
			select {
			case <-ctx.Done():
				return nil, nil, ctx.Err()
			case <-time.After(2 * time.Second):
			}
		case "ok":
			return j.Result, j.Secret, nil
		default:
			if j.Error == "" {
				j.Error = "the task failed"
			}
			return nil, nil, errors.New(j.Error)
		}
	}
}

// ---- saved session ---------------------------------------------------------

type saved struct {
	Base    string            `json:"base"`
	Cookies map[string]string `json:"cookies"`
	CSRF    string            `json:"csrf"`
	At      int64             `json:"at"`
}

// SessionPath is where the signed-in session is kept.
func SessionPath() (string, error) {
	if d := os.Getenv("JOSJIS_CONFIG_DIR"); d != "" {
		return filepath.Join(d, "session.json"), nil
	}
	if d := os.Getenv("XDG_CONFIG_HOME"); d != "" {
		return filepath.Join(d, "josjis", "session.json"), nil
	}
	h, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(h, ".config", "josjis", "session.json"), nil
}

// SaveSession writes the session cookie to a private file. Anyone who can
// read it can act as you until it expires (30 minutes idle, 12 hours at most).
func (c *Client) SaveSession() error {
	p, err := SessionPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	b, _ := json.Marshal(saved{Base: c.Base, Cookies: c.cookies, CSRF: c.csrf, At: time.Now().Unix()})
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// LoadSession restores a saved session; it reports whether one existed for this panel.
func (c *Client) LoadSession() bool {
	p, err := SessionPath()
	if err != nil {
		return false
	}
	fi, err := os.Stat(p)
	if err != nil || fi.Mode().Perm()&0o077 != 0 {
		return false // a session file others can read is not trusted
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return false
	}
	var s saved
	if json.Unmarshal(b, &s) != nil || s.Base != c.Base || len(s.Cookies) == 0 || time.Now().Unix()-s.At > 12*3600 {
		return false
	}
	c.cookies, c.csrf, c.loadedAt = s.Cookies, s.CSRF, s.At
	return true
}

// SaveIfChanged keeps what the panel changed in the session (such as which
// server is selected) without making the session look newer than it is.
func (c *Client) SaveIfChanged() error {
	if !c.changed || c.Token != "" || c.loadedAt == 0 {
		return nil
	}
	p, err := SessionPath()
	if err != nil {
		return err
	}
	b, _ := json.Marshal(saved{Base: c.Base, Cookies: c.cookies, CSRF: c.csrf, At: c.loadedAt})
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	c.changed = false
	return os.Rename(tmp, p)
}

// ForgetSession removes the saved session.
func ForgetSession() error {
	p, err := SessionPath()
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// SavedBase returns the panel a saved session belongs to, if any.
func SavedBase() string {
	p, err := SessionPath()
	if err != nil {
		return ""
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	var s saved
	_ = json.Unmarshal(b, &s)
	return s.Base
}

// Upload sends a file with PUT and a Bearer key, for the one route that takes
// an artifact key. The key goes in the Authorization header only, never in the
// address; the file is streamed, so a large build is not held in memory. The
// answer is the panel's JSON, or an Error with its message.
func (c *Client) Upload(ctx context.Context, path, key string, r io.Reader, size int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, c.Base+path, r)
	if err != nil {
		return nil, err
	}
	req.ContentLength = size
	req.Header.Set("User-Agent", "josjis-cli")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/gzip")
	req.Header.Set("Authorization", "Bearer "+key)
	hc := *c.HTTP
	hc.Timeout = 0 // a large build takes longer than an API call; the context bounds it
	resp, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("could not reach the panel at %s: %w", c.Base, unwrapURL(err))
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, asError(resp.StatusCode, b)
	}
	return b, nil
}
