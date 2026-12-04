package web

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"josjis/internal/agentclient"
	"josjis/internal/validate"
	"josjis/internal/wire"
)

// maxHookBody is the largest webhook payload read; GitHub and GitLab push payloads are far smaller.
// maxHookInflight is how many deliveries may be read and checked at once, in all, so a flood of
// big bodies cannot hold the panel's memory.
const (
	maxHookBody     = 1 << 20
	maxHookInflight = 4
)

// hookSignatureShape says whether a GitHub signature header has the shape of one (sha256= and 64
// hexadecimal digits): a cheap check that needs no body.
func hookSignatureShape(h string) bool {
	const p = "sha256="
	if len(h) != len(p)+64 || !strings.HasPrefix(h, p) {
		return false
	}
	_, err := hex.DecodeString(h[len(p):])
	return err == nil
}

func hookKey(key string) string     { return "hook:" + key }
func hookContext(key string) string { return "hook:" + key }

type hookSecret struct {
	Provider string `json:"provider"`
	Secret   string `json:"secret"`
}

func (s *Server) loadHook(ctx context.Context, key string) (hookSecret, bool) {
	b, err := s.cfg.DB.GetSetting(ctx, hookKey(key))
	if err != nil {
		return hookSecret{}, false
	}
	plain, err := s.cfg.Box.Open(b, hookContext(key))
	if err != nil {
		return hookSecret{}, false
	}
	var h hookSecret
	if json.Unmarshal(plain, &h) != nil || h.Secret == "" {
		return hookSecret{}, false
	}
	return h, true
}

type hookSetup struct {
	Provider string `json:"provider"`
	Repo     string `json:"repo"`
	Ref      string `json:"ref"`
	Dir      string `json:"dir"`
}

// handleHookStatus says whether auto-deploy is on. The secret is never shown again.
func (s *Server) handleHookStatus(w http.ResponseWriter, r *http.Request) {
	d, ok := s.deploySite(w, r)
	if !ok {
		return
	}
	res, ok := s.callAgent(w, r, "deploy.autostatus", map[string]string{"domain": d})
	if !ok {
		return
	}
	var st map[string]any
	_ = json.Unmarshal(res, &st)
	if st == nil {
		st = map[string]any{}
	}
	if h, ok := s.loadHook(r.Context(), s.scoped(r, d)); ok {
		st["provider"] = h.Provider
	}
	st["path"] = "/hooks/" + s.scoped(r, d)
	writeJSON(w, http.StatusOK, st)
}

// handleHookSet turns auto-deploy on (or rotates its secret). The agent
// records what may be deployed; the panel keeps the secret, sealed.
func (s *Server) handleHookSet(w http.ResponseWriter, r *http.Request) {
	d, ok := s.deploySite(w, r)
	if !ok {
		return
	}
	var req hookSetup
	if !decode(w, r, &req) {
		return
	}
	if req.Provider != "github" && req.Provider != "gitlab" {
		writeError(w, http.StatusBadRequest, "the provider must be github or gitlab")
		return
	}
	if validate.RepoURL(req.Repo) != nil || validate.GitRef(req.Ref) != nil || (req.Dir != "" && validate.RelPath(req.Dir) != nil) {
		writeError(w, http.StatusBadRequest, "check the repository address, the branch and the folder")
		return
	}
	if !s.needReauth(w, r) {
		return
	}
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	secret := hex.EncodeToString(raw[:])
	if _, ok := s.callAgent(w, r, "deploy.autoset", map[string]any{"domain": d, "repo": req.Repo, "ref": req.Ref, "dir": req.Dir, "enabled": true}); !ok {
		return
	}
	plain, _ := json.Marshal(hookSecret{Provider: req.Provider, Secret: secret})
	sealed, err := s.cfg.Box.Seal(plain, hookContext(s.scoped(r, d)))
	if err == nil {
		err = s.cfg.DB.SetSetting(r.Context(), hookKey(s.scoped(r, d)), sealed)
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	s.audit(r.Context(), userFrom(r).Username, "webhook.set", d, clientIP(r), "ok", req.Provider+" "+req.Ref)
	writeJSON(w, http.StatusOK, map[string]any{"provider": req.Provider, "path": "/hooks/" + s.scoped(r, d), "secret": secret})
}

func (s *Server) handleHookClear(w http.ResponseWriter, r *http.Request) {
	d, ok := s.deploySite(w, r)
	if !ok {
		return
	}
	if !s.needReauth(w, r) {
		return
	}
	if _, ok := s.callAgent(w, r, "deploy.autoset", map[string]any{"domain": d, "enabled": false}); !ok {
		return
	}
	_ = s.cfg.DB.DeleteSetting(r.Context(), hookKey(s.scoped(r, d)))
	s.audit(r.Context(), userFrom(r).Username, "webhook.clear", d, clientIP(r), "ok", "")
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// hookGuard remembers recent delivery ids and bounds how many deployments wait.
type hookGuard struct {
	mu       sync.Mutex
	seen     map[string]time.Time
	waiting  atomic.Int32
	inflight atomic.Int32 // deliveries being read and checked
}

func (g *hookGuard) fresh(id string, now time.Time) bool {
	if id == "" {
		return true
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.seen == nil {
		g.seen = map[string]time.Time{}
	}
	for k, t := range g.seen {
		if now.Sub(t) > time.Hour {
			delete(g.seen, k)
		}
	}
	if _, dup := g.seen[id]; dup {
		return false
	}
	if len(g.seen) > 500 {
		g.seen = map[string]time.Time{}
	}
	g.seen[id] = now
	return true
}

// MaxTrustedProxyHops is the largest value --trusted-proxy-hops accepts.
const MaxTrustedProxyHops = 10

// ParseTrustedProxyHops validates the --trusted-proxy-hops flag.
func ParseTrustedProxyHops(n int) (int, error) {
	if n < 1 || n > MaxTrustedProxyHops {
		return 0, fmt.Errorf("--trusted-proxy-hops must be a number from 1 to %d, got %d", MaxTrustedProxyHops, n)
	}
	return n, nil
}

// hookClientIP is the address of whoever sent the webhook or opened the status page. The documented
// setup puts a reverse proxy on this machine in front, so every request arrives from loopback; in
// that case the visitor is taken from X-Forwarded-For, counting from the right: with the default of
// one trusted hop it is the last entry (the address the local proxy saw), with N hops it is the Nth
// from the right, which is how it works behind a CDN plus a local proxy (client, CDN) with N=2. The
// entries to the right of that were added by proxies the administrator trusts, so a sender cannot
// forge the one picked; entries further left are never used. When the header has fewer entries than
// that, or the entry is not an address, the request shares the "proxied-unknown" bucket. From anywhere that is
// not loopback the header is ignored. Without this, one noisy sender would use up the shared rate
// limit and block real deliveries.
func (s *Server) hookClientIP(r *http.Request) string {
	return visitorAddrTrusted(r, s.cfg.TrustedProxyHops, s.cfg.TrustedProxies)
}

func hookClientIPHops(r *http.Request, hops int) string { return visitorAddr(r, hops) }

func verifyGitHub(secret string, body []byte, header string) bool {
	const p = "sha256="
	if !strings.HasPrefix(header, p) {
		return false
	}
	got, err := hex.DecodeString(header[len(p):])
	if err != nil {
		return false
	}
	m := hmac.New(sha256.New, []byte(secret))
	m.Write(body)
	return hmac.Equal(m.Sum(nil), got)
}

func verifyGitLab(secret, header string) bool {
	return subtle.ConstantTimeCompare([]byte(secret), []byte(header)) == 1
}

// handleHook receives a push notification from GitHub or GitLab. Anyone on the
// internet may send one, so nothing is trusted until the signature or token
// checks out, and every failure looks like "no such site". A valid push to the
// configured branch redeploys exactly what the administrator set up.
func (s *Server) handleHook(w http.ResponseWriter, r *http.Request) {
	ip := s.hookClientIP(r)
	if !s.hookLimit.AllowAddr(ip) {
		w.Header().Set("Retry-After", "30")
		writeError(w, http.StatusTooManyRequests, "too many requests")
		return
	}
	d := r.PathValue("domain")
	notFound := func() { writeError(w, http.StatusNotFound, "not found") }
	if validate.Domain(d) != nil {
		notFound()
		return
	}
	// /hooks/{server}/{domain} deploys on another server; /hooks/{domain} on this one.
	key, ag := d, s.cfg.Agent
	if srv := r.PathValue("server"); srv != "" {
		if s.cfg.Remote == nil {
			notFound()
			return
		}
		c, err := s.cfg.Remote.Client(r.Context(), srv)
		if err != nil {
			notFound()
			return
		}
		key, ag = srv+"/"+d, c
	}
	hs, ok := s.loadHook(r.Context(), key)
	if !ok {
		notFound()
		return
	}
	// What can be checked without the body is checked first, and every failure looks like "no such site".
	var event, delivery string
	valid := false
	switch hs.Provider {
	case "github":
		if !hookSignatureShape(r.Header.Get("X-Hub-Signature-256")) {
			s.cfg.Log.Warn("webhook refused", "site", d, "ip", ip)
			notFound()
			return
		}
		event, delivery = r.Header.Get("X-GitHub-Event"), r.Header.Get("X-GitHub-Delivery")
	case "gitlab":
		// The token is the whole proof: nothing is read for a wrong one.
		if !verifyGitLab(hs.Secret, r.Header.Get("X-Gitlab-Token")) {
			s.cfg.Log.Warn("webhook refused", "site", d, "ip", ip)
			notFound()
			return
		}
		valid = true
		event, delivery = r.Header.Get("X-Gitlab-Event"), r.Header.Get("X-Gitlab-Event-UUID")
	default:
		notFound()
		return
	}
	if r.ContentLength > maxHookBody {
		writeError(w, http.StatusRequestEntityTooLarge, "payload too large")
		return
	}
	if s.hooks.inflight.Add(1) > maxHookInflight {
		s.hooks.inflight.Add(-1)
		w.Header().Set("Retry-After", "10")
		writeError(w, http.StatusServiceUnavailable, "too many deliveries at once")
		return
	}
	defer s.hooks.inflight.Add(-1)
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxHookBody))
	if err != nil {
		writeError(w, http.StatusRequestEntityTooLarge, "payload too large")
		return
	}
	if hs.Provider == "github" {
		valid = verifyGitHub(hs.Secret, body, r.Header.Get("X-Hub-Signature-256"))
	}
	if !valid {
		s.cfg.Log.Warn("webhook refused", "site", d, "ip", ip)
		notFound()
		return
	}
	if event == "ping" {
		writeJSON(w, http.StatusOK, map[string]string{"result": "pong"})
		return
	}
	if event != "push" && event != "Push Hook" && event != "Tag Push Hook" {
		writeJSON(w, http.StatusAccepted, map[string]string{"result": "ignored"})
		return
	}
	var p struct {
		Ref     string `json:"ref"`
		Deleted bool   `json:"deleted"`
		After   string `json:"after"` // a deleted branch has an all-zero id here
	}
	if json.Unmarshal(body, &p) != nil || p.Ref == "" {
		writeError(w, http.StatusBadRequest, "invalid payload")
		return
	}
	if p.After != "" && strings.Trim(p.After, "0") == "" {
		p.Deleted = true
	}
	// The delivery id is a header the signature does not cover, so a replayed body could carry a new one.
	// The body itself is signed (GitHub) or at least identical (GitLab): it is what is remembered.
	sum := sha256.Sum256(body)
	now := s.cfg.DB.Now()
	if !s.hooks.fresh(delivery, now) || !s.hooks.fresh("body:"+key+":"+hex.EncodeToString(sum[:]), now) {
		writeJSON(w, http.StatusOK, map[string]string{"result": "duplicate"})
		return
	}
	if ag == nil {
		writeError(w, http.StatusServiceUnavailable, "the agent is not configured")
		return
	}
	// A deleted branch takes its previews with it: only previews made for exactly
	// this site and branch, by an administrator, and only on the site's own signed hook.
	if branch, isBranch := strings.CutPrefix(p.Ref, "refs/heads/"); p.Deleted && isBranch {
		n := s.previewBranchDeleted(r.Context(), ag, d, branch, ip)
		writeJSON(w, http.StatusAccepted, map[string]any{"result": "deleted branch ignored", "previews_removed": n})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	res, err := ag.Do(ctx, "deploy.autostatus", map[string]string{"domain": d}, wire.Actor{User: "webhook", Role: "operator", IP: ip}, 0)
	var st struct {
		Enabled bool   `json:"enabled"`
		Ref     string `json:"ref"`
	}
	if err != nil || json.Unmarshal(res, &st) != nil || !st.Enabled {
		notFound()
		return
	}
	if p.Deleted || (p.Ref != "refs/heads/"+st.Ref && p.Ref != "refs/tags/"+st.Ref) {
		writeJSON(w, http.StatusAccepted, map[string]string{"result": "other branch ignored"})
		return
	}
	if s.hooks.waiting.Add(1) > 4 {
		s.hooks.waiting.Add(-1)
		writeError(w, http.StatusTooManyRequests, "too many deployments waiting")
		return
	}
	go s.runHookDeploy(ag, d, hs.Provider, ip)
	writeJSON(w, http.StatusAccepted, map[string]string{"result": "deploying"})
}

// runHookDeploy waits for the single task slot (a deployment may already be
// running) and then redeploys.
func (s *Server) runHookDeploy(ag Agent, domain, provider, ip string) {
	defer s.hooks.waiting.Add(-1)
	deadline := time.Now().Add(10 * time.Minute)
	for {
		jb, ok := s.jobs.begin("deploy.auto", domain, s.cfg.DB.Now())
		if ok {
			s.deployFromHook(ag, jb.ID, domain, provider, ip)
			return
		}
		if time.Now().After(deadline) {
			s.audit(context.Background(), "webhook", "deploy.auto", domain, ip, "failed", "another task kept the slot busy")
			s.notifier.Notify("job.failed", "deploy.auto:"+domain, "Automatic deployment of "+domain+" was skipped: another task kept the server busy for 10 minutes.")
			return
		}
		time.Sleep(5 * time.Second)
	}
}

func (s *Server) deployFromHook(ag Agent, jobID, domain, provider, ip string) {
	ctx, cancel := context.WithTimeout(context.Background(), 7*time.Minute)
	defer cancel()
	s.audit(ctx, "webhook", "deploy.auto", domain, ip, "started", provider)
	out, err := ag.Do(ctx, "deploy.auto", map[string]string{"domain": domain}, wire.Actor{User: "webhook", Role: "operator", IP: ip}, 0)
	msg := ""
	if err != nil {
		var re *agentclient.RemoteError
		if errors.As(err, &re) {
			msg = re.Message
		} else {
			msg = "the agent is not reachable"
		}
	}
	res := "ok"
	if msg != "" {
		res = "failed"
	}
	s.audit(ctx, "webhook", "deploy.auto", domain, ip, res, provider)
	s.jobs.finish(jobID, s.cfg.DB.Now(), msg, out)
}
