package web

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"josjis/internal/actions"
	"josjis/internal/ratelimit"
	"josjis/internal/store"
	"josjis/internal/validate"
)

// Deploying a build made in CI (docs/artifact-deploy-design.md).
//
// An artifact key is a per-site secret ("jja_...") that is good for exactly one
// request: PUT /api/v1/sites/{domain}/artifacts/{sha256}. It is not an API
// token (those start with "jj_" and are refused here), it opens no other route
// (artifactKey is the only guard that reads it, and authed and api never accept
// it), and the upload only stores an inert .tar.gz in the panel's own folder:
// nothing is unpacked or run, and the site keeps serving the old release. An
// administrator then activates the waiting build with a fresh second factor
// (the agent's artifact.activate), which is the only way a build goes live.

const (
	artifactKeyPrefix      = "jja_"
	defaultArtifactKeyDays = 90
	maxArtifactKeyDays     = 365
	maxArtifactKeysSite    = 10
	maxWaitingPerSite      = 5
	maxBranchLen           = 100
	// A slow upload of a large build may take a while; the server's usual 10
	// second read limit is lifted for this one route only.
	artifactUploadTime = 15 * time.Minute
)

type artifactState struct {
	limit *ratelimit.Limiter // uploads per key and per address
	sem   chan struct{}      // uploads running at once
	mu    sync.Mutex         // the staging folder
	auto  sync.WaitGroup     // activations after an upload (tests wait for them)
}

func newArtifactState() artifactState {
	return artifactState{limit: ratelimit.New(20, 6, 10000), sem: make(chan struct{}, 2)}
}

const keyArtifactKey ctxKey = 101

func artifactKeyFrom(r *http.Request) *store.ArtifactKey {
	k, _ := r.Context().Value(keyArtifactKey).(*store.ArtifactKey)
	return k
}

func (s *Server) artifactMax() int64 {
	if s.cfg.ArtifactMaxBytes > 0 {
		return s.cfg.ArtifactMaxBytes
	}
	return actions.ArtifactMaxUpload
}

// artifactDir is where a site's waiting builds are kept (the panel's own data
// folder, mode 0700). Empty when the panel was started without a data folder.
func (s *Server) artifactDir(domain string) string {
	if s.cfg.DataDir == "" || validate.Domain(domain) != nil {
		return ""
	}
	return filepath.Join(s.cfg.DataDir, "artifacts", domain)
}

// artifactKeyAuth is the guard of the upload route: a Bearer artifact key for
// the site in the path, nothing else. Failures look alike and draw from the
// sign-in budget of the address, as bad API tokens do.
func (s *Server) artifactKey(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ip := clientIP(r)
		if !s.apiLimit.AllowAddr(ip) {
			w.Header().Set("Retry-After", "10")
			writeError(w, http.StatusTooManyRequests, "too many requests")
			return
		}
		h := r.Header.Get("Authorization")
		if h == "" {
			w.Header().Set("WWW-Authenticate", "Bearer")
			writeError(w, http.StatusUnauthorized, "an artifact key is needed")
			return
		}
		tok, ok := strings.CutPrefix(h, "Bearer ")
		if !ok || !strings.HasPrefix(tok, artifactKeyPrefix) || len(tok) > 100 {
			s.badToken(w, ip)
			return
		}
		rec, err := s.cfg.DB.ArtifactKeyByHash(r.Context(), hashToken(tok))
		now := s.cfg.DB.Now().Unix()
		if err != nil || rec.Revoked || now >= rec.ExpiresAt {
			s.badToken(w, ip)
			return
		}
		if subtle.ConstantTimeCompare([]byte(rec.Domain), []byte(r.PathValue("domain"))) != 1 {
			s.audit(r.Context(), "key:"+rec.Name, "artifact.denied", r.PathValue("domain"), ip, "denied", "key is for "+rec.Domain)
			writeError(w, http.StatusForbidden, "this key is for another site")
			return
		}
		if !s.artifacts.limit.Allow("k"+strconv.FormatInt(rec.ID, 10)) || !s.artifacts.limit.Allow("i"+ip) {
			w.Header().Set("Retry-After", "30")
			writeError(w, http.StatusTooManyRequests, "too many uploads, wait a moment")
			return
		}
		next.ServeHTTP(w, r.WithContext(contextWithKey(r, rec)))
	})
}

func contextWithKey(r *http.Request, k *store.ArtifactKey) context.Context {
	return context.WithValue(r.Context(), keyArtifactKey, k)
}

type artifactMeta struct {
	SHA256   string `json:"sha256"`
	Size     int64  `json:"size"`
	Files    int    `json:"files"`
	Bytes    int64  `json:"bytes"`
	Uploaded int64  `json:"uploaded"`
	Key      string `json:"key"`
	Branch   string `json:"branch,omitempty"`
}

// handleArtifactUpload takes a build from CI. The body is streamed to a
// private temporary file while its SHA-256 is computed; only if the hash equals
// the one in the address, and a check of every member passes, does it get its
// final name. Nothing is unpacked.
func (s *Server) handleArtifactUpload(w http.ResponseWriter, r *http.Request) {
	key := artifactKeyFrom(r)
	domain, sha := r.PathValue("domain"), r.PathValue("sha256")
	ip := clientIP(r)
	fail := func(status int, msg string) {
		s.audit(r.Context(), "key:"+key.Name, "artifact.upload", domain, ip, "refused", sha+": "+msg)
		writeError(w, status, msg)
	}
	if !actions.ArtifactSHARe.MatchString(sha) {
		writeError(w, http.StatusBadRequest, "the address must end in the 64 lowercase hexadecimal characters of the SHA-256 of the file")
		return
	}
	branch := r.URL.Query().Get("branch")
	if branch != "" && (len(branch) > maxBranchLen || validate.GitRef(branch) != nil) {
		writeError(w, http.StatusBadRequest, "the branch name is not valid")
		return
	}
	dir := s.artifactDir(domain)
	if dir == "" {
		writeError(w, http.StatusServiceUnavailable, "this panel keeps no data folder for builds")
		return
	}
	max := s.artifactMax()
	if r.ContentLength > max {
		fail(http.StatusRequestEntityTooLarge, "the file is larger than the "+strconv.FormatInt(max>>20, 10)+" MiB limit")
		return
	}
	select {
	case s.artifacts.sem <- struct{}{}:
		defer func() { <-s.artifacts.sem }()
	default:
		w.Header().Set("Retry-After", "30")
		writeError(w, http.StatusTooManyRequests, "other uploads are running, try again shortly")
		return
	}
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Now().Add(artifactUploadTime))
	_ = rc.SetWriteDeadline(time.Now().Add(artifactUploadTime + time.Minute))

	// On record before anything is written, as every API change is.
	if _, err := s.cfg.DB.AuditAppend(r.Context(), "key:"+key.Name, "artifact.upload", domain, ip, "started", sha); err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		fail(http.StatusInternalServerError, "the build could not be stored")
		return
	}
	s.expireWaiting(domain, dir)
	if waiting := s.waitingArtifacts(dir); len(waiting) >= maxWaitingPerSite && !hasArtifact(waiting, sha) {
		fail(http.StatusConflict, "there are already "+strconv.Itoa(maxWaitingPerSite)+" builds waiting for this site; an administrator must activate or discard some")
		return
	}
	var rnd [8]byte
	_, _ = rand.Read(rnd[:])
	part := filepath.Join(dir, ".part-"+hex.EncodeToString(rnd[:]))
	f, err := os.OpenFile(part, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		fail(http.StatusInternalServerError, "the build could not be stored")
		return
	}
	defer os.Remove(part) // a no-op once it has been renamed
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), http.MaxBytesReader(w, r.Body, max))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		var mb *http.MaxBytesError
		if errors.As(err, &mb) {
			fail(http.StatusRequestEntityTooLarge, "the file is larger than the "+strconv.FormatInt(max>>20, 10)+" MiB limit")
		} else {
			fail(http.StatusBadRequest, "the upload was not received completely")
		}
		return
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != sha {
		fail(http.StatusBadRequest, "the SHA-256 of the body does not match the hash in the address")
		return
	}
	rf, err := os.Open(part)
	if err != nil {
		fail(http.StatusInternalServerError, "the build could not be checked")
		return
	}
	sum, err := actions.ScanArtifact(rf)
	rf.Close()
	if err != nil {
		var ae *actions.Error
		msg := "the archive was refused"
		if errors.As(err, &ae) {
			msg = ae.Message
		}
		fail(http.StatusUnprocessableEntity, msg)
		return
	}
	s.artifacts.mu.Lock()
	defer s.artifacts.mu.Unlock()
	s.expireWaiting(domain, dir)
	if waiting := s.waitingArtifacts(dir); len(waiting) >= maxWaitingPerSite && !hasArtifact(waiting, sha) {
		fail(http.StatusConflict, "there are already "+strconv.Itoa(maxWaitingPerSite)+" builds waiting for this site; an administrator must activate or discard some")
		return
	}
	if err := os.Rename(part, filepath.Join(dir, sha+".tar.gz")); err != nil {
		fail(http.StatusInternalServerError, "the build could not be stored")
		return
	}
	meta := artifactMeta{SHA256: sha, Size: n, Files: sum.Files, Bytes: sum.Bytes, Uploaded: s.cfg.DB.Now().Unix(), Key: key.Name, Branch: branch}
	mb, _ := json.Marshal(meta)
	if err := writeFileAtomic(filepath.Join(dir, sha+".json"), mb); err != nil {
		_ = os.Remove(filepath.Join(dir, sha+".tar.gz"))
		fail(http.StatusInternalServerError, "the build could not be stored")
		return
	}
	_ = s.cfg.DB.TouchArtifactKey(r.Context(), key.ID, s.cfg.DB.Now().Unix())
	s.audit(r.Context(), "key:"+key.Name, "artifact.upload", domain, ip, "ok", "sha256 "+sha+", "+strconv.FormatInt(n, 10)+" bytes, "+strconv.Itoa(sum.Files)+" files"+branchNote(branch))
	writeJSON(w, http.StatusCreated, map[string]any{"sha256": sha, "size": n, "files": sum.Files, "bytes": sum.Bytes, "branch": branch, "state": "waiting"})
	// The one place a build can go live with no person present: only a build
	// tagged with a branch, and the agent decides (autoActivate).
	if branch != "" && s.cfg.Agent != nil {
		s.artifacts.auto.Add(1)
		go func(ag Agent, keyName string) {
			defer s.artifacts.auto.Done()
			s.autoActivate(ag, domain, sha, branch, keyName, ip)
		}(s.cfg.Agent, key.Name)
	}
}

func branchNote(b string) string {
	if b == "" {
		return ""
	}
	return ", branch " + b
}

func writeFileAtomic(path string, data []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func hasArtifact(list []artifactMeta, sha string) bool {
	for _, m := range list {
		if m.SHA256 == sha {
			return true
		}
	}
	return false
}

// waitingArtifacts reads a site's staging folder. An archive without a matching
// record, or the other way round, is not listed (and cannot be activated: the
// agent looks for the archive by name and checks its hash itself).
func (s *Server) waitingArtifacts(dir string) []artifactMeta {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []artifactMeta
	for _, e := range ents {
		name := e.Name()
		sha, ok := strings.CutSuffix(name, ".json")
		if !ok || !actions.ArtifactSHARe.MatchString(sha) || !e.Type().IsRegular() {
			continue
		}
		fi, err := os.Lstat(filepath.Join(dir, sha+".tar.gz"))
		if err != nil || !fi.Mode().IsRegular() {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, name))
		var m artifactMeta
		if err != nil || json.Unmarshal(b, &m) != nil || m.SHA256 != sha {
			continue
		}
		m.Size = fi.Size()
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Uploaded > out[j].Uploaded })
	return out
}

// waitingArtifactLife is how long a build that nobody activated keeps one of a site's slots.
const waitingArtifactLife = 7 * 24 * time.Hour

// expireWaiting removes builds that have waited longer than waitingArtifactLife, so abandoned
// uploads (or a key's junk) cannot hold every slot of a site for good. It runs when an upload
// finds the slots in use.
func (s *Server) expireWaiting(domain, dir string) {
	now := s.cfg.DB.Now().Unix()
	for _, m := range s.waitingArtifacts(dir) {
		if now-m.Uploaded > int64(waitingArtifactLife.Seconds()) {
			s.removeArtifact(domain, m.SHA256)
		}
	}
}

// removeArtifact deletes a waiting build and its record.
func (s *Server) removeArtifact(domain, sha string) {
	dir := s.artifactDir(domain)
	if dir == "" || !actions.ArtifactSHARe.MatchString(sha) {
		return
	}
	_ = os.Remove(filepath.Join(dir, sha+".tar.gz"))
	_ = os.Remove(filepath.Join(dir, sha+".json"))
}

// ---- what an administrator and operators see and do ------------------------------

// artifactSite checks the site in the path and that this server holds it: a
// waiting build is a file in this panel's folder.
func (s *Server) artifactSite(w http.ResponseWriter, r *http.Request) (string, bool) {
	d, ok := s.deploySite(w, r)
	if !ok {
		return "", false
	}
	if s.selectedServer(r) != "" {
		writeError(w, http.StatusConflict, "builds from CI are kept on the server that holds the site; choose this server in the header")
		return "", false
	}
	return d, true
}

func (s *Server) handleArtifactList(w http.ResponseWriter, r *http.Request) {
	d, ok := s.artifactSite(w, r)
	if !ok {
		return
	}
	list := s.waitingArtifacts(s.artifactDir(d))
	if list == nil {
		list = []artifactMeta{}
	}
	out := map[string]any{"artifacts": list, "max_bytes": s.artifactMax()}
	auto := autoState{}
	if s.cfg.Agent != nil {
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
		var err error
		if auto, err = s.autoStatus(ctx, s.cfg.Agent, d, actorOf(r)); err != nil {
			out["auto_error"] = true
		}
	}
	out["auto"] = auto
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleArtifactDiscard(w http.ResponseWriter, r *http.Request) {
	d, ok := s.artifactSite(w, r)
	if !ok {
		return
	}
	sha := r.PathValue("sha256")
	if !actions.ArtifactSHARe.MatchString(sha) {
		writeError(w, http.StatusNotFound, "no such build")
		return
	}
	s.artifacts.mu.Lock()
	defer s.artifacts.mu.Unlock()
	if !hasArtifact(s.waitingArtifacts(s.artifactDir(d)), sha) {
		writeError(w, http.StatusNotFound, "no such build")
		return
	}
	s.removeArtifact(d, sha)
	s.audit(r.Context(), userFrom(r).Username, "artifact.discard", d, clientIP(r), "ok", sha)
	writeJSON(w, http.StatusOK, map[string]string{"sha256": sha, "result": "discarded"})
}

// handleArtifactActivate is the human decision: unpack the waiting build into a
// new release and switch to it, as a background task, with a fresh second factor.
func (s *Server) handleArtifactActivate(w http.ResponseWriter, r *http.Request) {
	d, ok := s.artifactSite(w, r)
	if !ok {
		return
	}
	sha := r.PathValue("sha256")
	if !actions.ArtifactSHARe.MatchString(sha) || !hasArtifact(s.waitingArtifacts(s.artifactDir(d)), sha) {
		writeError(w, http.StatusNotFound, "no such build is waiting for this site")
		return
	}
	// An optional body: {"prepare": true} stops a PHP release before its switch.
	var req struct {
		Prepare bool `json:"prepare"`
	}
	if r.ContentLength != 0 {
		if !decode(w, r, &req) {
			return
		}
	}
	after := func(out json.RawMessage) (json.RawMessage, json.RawMessage, string) {
		s.artifacts.mu.Lock()
		s.removeArtifact(d, sha)
		s.artifacts.mu.Unlock()
		return out, nil, ""
	}
	params := map[string]any{"domain": d, "sha256": sha}
	detail := sha
	if req.Prepare {
		params["prepare"] = true
		detail += " (prepare only)"
	}
	s.startAgentJobWith(w, r, "artifact.activate", d, params, detail, true, 16*time.Minute, after)
}

type artifactKeyView struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	Prefix   string `json:"prefix"`
	By       string `json:"created_by"`
	Created  int64  `json:"created"`
	LastUsed int64  `json:"last_used"`
	Expires  int64  `json:"expires"`
	Active   bool   `json:"active"`
}

func (s *Server) handleArtifactKeyList(w http.ResponseWriter, r *http.Request) {
	d, ok := s.artifactSite(w, r)
	if !ok {
		return
	}
	list, err := s.cfg.DB.ListArtifactKeys(r.Context(), d)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	now := s.cfg.DB.Now().Unix()
	out := make([]artifactKeyView, 0, len(list))
	for _, k := range list {
		out = append(out, artifactKeyView{k.ID, k.Name, k.Prefix, k.CreatedBy, k.CreatedAt, k.LastUsed, k.ExpiresAt, !k.Revoked && k.ExpiresAt > now})
	}
	writeJSON(w, http.StatusOK, map[string]any{"keys": out})
}

type artifactKeyRequest struct {
	Name        string `json:"name"`
	ExpiresDays int    `json:"expires_days"`
}

func (s *Server) handleArtifactKeyCreate(w http.ResponseWriter, r *http.Request) {
	d, ok := s.artifactSite(w, r)
	if !ok {
		return
	}
	user, sess := userFrom(r), sessionFrom(r)
	now := s.cfg.DB.Now()
	if sess.ReauthAt == 0 || now.Unix()-sess.ReauthAt > int64(actions.ReauthWindow.Seconds()) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "confirm with your second factor first", "code": actions.CodeReauth})
		return
	}
	var req artifactKeyRequest
	if !decode(w, r, &req) {
		return
	}
	if !tokenNameRe.MatchString(req.Name) {
		writeError(w, http.StatusBadRequest, "the name must be 1 to 40 letters, digits, spaces, dots, dashes or underscores")
		return
	}
	days := req.ExpiresDays
	if days == 0 {
		days = defaultArtifactKeyDays
	}
	if days < 1 || days > maxArtifactKeyDays {
		writeError(w, http.StatusBadRequest, "expiry must be between 1 and "+strconv.Itoa(maxArtifactKeyDays)+" days")
		return
	}
	// Only a static site, an app or a PHP site in release mode takes a build;
	// ask the agent, as the staging pages do.
	ag, ok := s.agentFor(w, r)
	if !ok {
		return
	}
	sites, err := s.stageSites(r, ag)
	if err != nil {
		writeError(w, http.StatusBadGateway, "the agent could not list the sites")
		return
	}
	site, found := findStageSite(sites, d)
	if !found {
		writeError(w, http.StatusNotFound, "no such site")
		return
	}
	if site.Kind != "static" && site.Kind != "app" && !(site.Kind == "php" && site.Releases) {
		writeError(w, http.StatusBadRequest, "builds from CI are for static sites, apps and PHP sites in release mode")
		return
	}
	if n, err := s.cfg.DB.CountActiveArtifactKeys(r.Context(), d); err != nil || n >= maxArtifactKeysSite {
		writeError(w, http.StatusConflict, "this site already has "+strconv.Itoa(maxArtifactKeysSite)+" active keys; revoke one first")
		return
	}
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	tok := artifactKeyPrefix + base64.RawURLEncoding.EncodeToString(b[:])
	exp := now.Add(time.Duration(days) * 24 * time.Hour).Unix()
	id, err := s.cfg.DB.CreateArtifactKey(r.Context(), d, req.Name, tok[:len(artifactKeyPrefix)+4], hashToken(tok), user.Username, exp)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	s.audit(r.Context(), user.Username, "artifact.key.create", d, clientIP(r), "ok", req.Name)
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, map[string]any{"id": id, "key": tok, "prefix": tok[:len(artifactKeyPrefix)+4], "domain": d, "expires": exp})
}

func (s *Server) handleArtifactKeyRevoke(w http.ResponseWriter, r *http.Request) {
	d, ok := s.artifactSite(w, r)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		writeError(w, http.StatusNotFound, "no such key")
		return
	}
	done, err := s.cfg.DB.RevokeArtifactKey(r.Context(), d, id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	if !done {
		writeError(w, http.StatusNotFound, "no such key")
		return
	}
	s.audit(r.Context(), userFrom(r).Username, "artifact.key.revoke", d, clientIP(r), "ok", strconv.FormatInt(id, 10))
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// forgetArtifacts drops what the panel keeps for a removed site: its keys stop
// working and its waiting builds are deleted.
func (s *Server) forgetArtifacts(ctx context.Context, domain string) {
	_ = s.cfg.DB.RevokeArtifactKeysOf(ctx, domain)
	if dir := s.artifactDir(domain); dir != "" {
		_ = os.RemoveAll(dir)
	}
}

func init() {
	extraRoutes = append(extraRoutes, func(s *Server, mux *http.ServeMux) {
		mux.Handle("PUT /api/v1/sites/{domain}/artifacts/{sha256}", s.artifactKey(http.HandlerFunc(s.handleArtifactUpload)))
		mux.Handle("GET /api/v1/sites/{domain}/artifacts", s.api(store.RoleOperator, "deployments:read", http.HandlerFunc(s.handleArtifactList)))
		mux.Handle("PUT /api/v1/sites/{domain}/artifacts/auto", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleArtifactAuto)))
		mux.Handle("DELETE /api/v1/sites/{domain}/artifacts/{sha256}", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleArtifactDiscard)))
		mux.Handle("POST /api/v1/sites/{domain}/artifacts/{sha256}/activate", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleArtifactActivate)))
		mux.Handle("GET /api/v1/sites/{domain}/artifact-keys", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleArtifactKeyList)))
		mux.Handle("POST /api/v1/sites/{domain}/artifact-keys", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleArtifactKeyCreate)))
		mux.Handle("DELETE /api/v1/sites/{domain}/artifact-keys/{id}", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleArtifactKeyRevoke)))
	})
}
