package web

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"

	"josjis/internal/session"
	"josjis/internal/store"
	"josjis/internal/webauthn"
)

// Passkeys (WebAuthn). The verification lives in internal/webauthn; this file
// holds the HTTP side and applies the same limits and lockout as the
// authenticator code step.

var b64 = base64.RawURLEncoding

// errPasskeyHost explains why passkeys cannot be used at the address the panel
// was opened with.
var errPasskeyHost = errors.New("passkeys need the panel to be opened by a host name, not an IP address, and over HTTPS (or at localhost)")

// passkeyScope turns the scheme and host of the panel into the WebAuthn origin
// and relying party id. Browsers refuse IP addresses as relying party ids and
// refuse WebAuthn outside secure contexts, so the panel does the same.
func passkeyScope(scheme, hostport string) (rpID, origin string, err error) {
	host := strings.ToLower(hostport)
	name := host
	if h, _, serr := net.SplitHostPort(host); serr == nil {
		name = h
	}
	name = strings.Trim(name, "[]")
	if name == "" || net.ParseIP(name) != nil || strings.ContainsAny(name, " /\\@") {
		return "", "", errPasskeyHost
	}
	if scheme != "https" && name != "localhost" && !strings.HasSuffix(name, ".localhost") {
		return "", "", errPasskeyHost
	}
	return name, scheme + "://" + host, nil
}

// ParsePublicOrigin checks the --public-origin setting: scheme and host (and
// port) of the address people use to reach the panel, for example
// https://panel.example.com. It returns the normalised origin.
func ParsePublicOrigin(v string) (string, error) {
	u, err := url.Parse(v)
	if err != nil || u.Host == "" || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
		return "", fmt.Errorf("public origin %q must look like https://panel.example.com", v)
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		return "", fmt.Errorf("public origin %q must start with https:// (or http:// for localhost)", v)
	}
	host := u.Host
	// A browser leaves the default port out of the origin and of the Host header, so it is left out here too.
	if (u.Scheme == "https" && u.Port() == "443") || (u.Scheme == "http" && u.Port() == "80") {
		host = u.Hostname()
		if strings.Contains(host, ":") {
			host = "[" + host + "]"
		}
	}
	// An https IP address is a valid origin (the public mode by IP address): the panel works, only passkeys
	// are unavailable there (rpFor refuses them at request time, since browsers refuse an IP as relying party id).
	if h := strings.Trim(u.Hostname(), "[]"); u.Scheme == "https" && net.ParseIP(h) != nil {
		return "https://" + strings.ToLower(host), nil
	}
	if _, o, err := passkeyScope(u.Scheme, host); err != nil {
		return "", err
	} else {
		return o, nil
	}
}

// rpFor returns the relying party id and origin for a request. They come from
// the configuration: the explicit public origin if one is set, otherwise the
// Host header, which the host check has already matched against the list of
// hosts the panel was started with. The scheme is never taken from a header.
func (s *Server) rpFor(r *http.Request) (rpID, origin string, err error) {
	if s.cfg.PublicOrigin != "" {
		u, perr := url.Parse(s.cfg.PublicOrigin)
		if perr != nil || !strings.EqualFold(u.Host, r.Host) {
			return "", "", fmt.Errorf("open the panel at %s to use passkeys", s.cfg.PublicOrigin)
		}
		return passkeyScope(u.Scheme, u.Host)
	}
	if !s.hosts[strings.ToLower(r.Host)] {
		return "", "", errPasskeyHost
	}
	scheme := "http"
	if s.cfg.CookieSecure {
		scheme = "https"
	}
	return passkeyScope(scheme, r.Host)
}

type passkeyJSON struct {
	ID         int64    `json:"id"`
	Name       string   `json:"name"`
	Created    int64    `json:"created"`
	LastUsed   int64    `json:"last_used"`
	Synced     bool     `json:"synced"`
	Transports []string `json:"transports"`
	Usable     bool     `json:"usable"` // registered for the address in use now
}

func passkeyView(p store.Passkey, rpID string) passkeyJSON {
	t := []string{}
	if p.Transports != "" {
		t = strings.Split(p.Transports, ",")
	}
	return passkeyJSON{p.ID, p.Name, p.CreatedAt, p.LastUsed, p.Synced, t, p.RPID == rpID}
}

var allowedTransports = map[string]bool{"usb": true, "nfc": true, "ble": true, "internal": true, "hybrid": true, "smart-card": true}

func cleanTransports(in []string) string {
	var out []string
	seen := map[string]bool{}
	for _, t := range in {
		if allowedTransports[t] && !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	return strings.Join(out, ",")
}

func cleanName(n string) (string, bool) {
	n = strings.TrimSpace(n)
	if n == "" {
		return "", true
	}
	if utf8.RuneCountInString(n) > 40 {
		return "", false
	}
	for _, c := range n {
		if unicode.IsControl(c) {
			return "", false
		}
	}
	return n, true
}

// confirmPassword checks the password a sensitive passkey change asks for, with
// the limits of the reauthentication code: attempts are rate limited, a wrong
// password is a failure that counts towards the lock, and too many end the session.
func (s *Server) confirmPassword(w http.ResponseWriter, r *http.Request, user *store.User, sess *session.Session, action, password string) bool {
	ip := clientIP(r)
	if !s.ipLimit.AllowAddr(ip) || !s.userAllowed(user.Username, ip) || s.accountLocked(r.Context(), user, ip) {
		w.Header().Set("Retry-After", "30")
		writeError(w, http.StatusTooManyRequests, "too many attempts, wait a moment")
		return false
	}
	ok, _, err := s.verifyPassword(r.Context(), password, user.PassHash)
	if errors.Is(err, errHashBusy) {
		hashBusy(w) // nothing was checked: not a failed attempt
		return false
	}
	if err == nil && ok {
		return true
	}
	locked := s.countFailure(r.Context(), user, ip)
	s.audit(r.Context(), user.Username, action, "", ip, "denied", "wrong password")
	if locked {
		_ = s.cfg.Sessions.RevokeID(r.Context(), sess.ID)
	}
	writeError(w, http.StatusForbidden, "the password is wrong")
	return false
}

// handlePasskeyList shows the caller's passkeys and settings.
func (s *Server) handlePasskeyList(w http.ResponseWriter, r *http.Request) {
	user := userFrom(r)
	list, err := s.cfg.DB.ListPasskeys(r.Context(), user.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	rpID, _, rerr := s.rpFor(r)
	out := make([]passkeyJSON, 0, len(list))
	for _, p := range list {
		out = append(out, passkeyView(p, rpID))
	}
	resp := map[string]any{"passkeys": out, "max": store.MaxPasskeys, "login": user.PasskeyLogin, "available": rerr == nil, "refuse_synced": s.refuseSynced(r.Context())}
	if rerr != nil {
		resp["reason"] = rerr.Error()
	}
	writeJSON(w, http.StatusOK, resp)
}

type passkeyBeginRequest struct {
	Password string `json:"password"`
	Name     string `json:"name"`
}

// handlePasskeyRegisterBegin starts adding a passkey. It needs a fresh second
// factor and the password.
func (s *Server) handlePasskeyRegisterBegin(w http.ResponseWriter, r *http.Request) {
	defer s.releaseSoon()
	user, sess := userFrom(r), sessionFrom(r)
	var req passkeyBeginRequest
	if !decode(w, r, &req) {
		return
	}
	if !s.needReauth(w, r) || !s.confirmPassword(w, r, user, sess, "account.passkey.add", req.Password) {
		return
	}
	name, ok := cleanName(req.Name)
	if !ok {
		writeError(w, http.StatusBadRequest, "the name is too long or has odd characters")
		return
	}
	rpID, origin, err := s.rpFor(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	existing, err := s.cfg.DB.ListPasskeys(r.Context(), user.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	if len(existing) >= store.MaxPasskeys {
		writeError(w, http.StatusConflict, fmt.Sprintf("you can have %d passkeys at most; remove one first", store.MaxPasskeys))
		return
	}
	if name == "" {
		name = fmt.Sprintf("Passkey %d", len(existing)+1)
	}
	handle, err := s.cfg.DB.PasskeyHandle(r.Context(), user.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	ch, err := s.ceremonies.Issue(webauthn.Ceremony{Kind: "register", UserID: user.ID, SessionID: sess.ID, Name: name, RPID: rpID, Origin: origin})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	exclude := []map[string]any{}
	for _, p := range existing {
		exclude = append(exclude, map[string]any{"type": "public-key", "id": b64.EncodeToString(p.CredID)})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"rp":        map[string]string{"id": rpID, "name": s.cfg.Issuer},
		"user":      map[string]string{"id": b64.EncodeToString(handle), "name": user.Username, "displayName": user.Username},
		"challenge": b64.EncodeToString(ch),
		"pubKeyCredParams": []map[string]any{
			{"type": "public-key", "alg": webauthn.AlgES256},
			{"type": "public-key", "alg": webauthn.AlgEdDSA},
		},
		"timeout":                int(webauthn.CeremonyTTL.Milliseconds()),
		"excludeCredentials":     exclude,
		"authenticatorSelection": map[string]string{"residentKey": "preferred", "userVerification": "required"},
		"attestation":            "none",
		"name":                   name,
	})
}

type passkeyCreateRequest struct {
	ClientData  string   `json:"client_data"`
	Attestation string   `json:"attestation"`
	Transports  []string `json:"transports"`
}

func decodeB64(vals ...string) ([][]byte, bool) {
	out := make([][]byte, len(vals))
	for i, v := range vals {
		b, err := b64.DecodeString(strings.TrimRight(v, "="))
		if err != nil {
			return nil, false
		}
		out[i] = b
	}
	return out, true
}

// handlePasskeyRegisterFinish verifies the new credential and stores its public key.
func (s *Server) handlePasskeyRegisterFinish(w http.ResponseWriter, r *http.Request) {
	user, sess, ip := userFrom(r), sessionFrom(r), clientIP(r)
	var req passkeyCreateRequest
	if !decode(w, r, &req) {
		return
	}
	if !s.needReauth(w, r) {
		return
	}
	fail := func(detail string) {
		s.audit(r.Context(), user.Username, "account.passkey.add", "", ip, "denied", detail)
		writeError(w, http.StatusBadRequest, "the passkey could not be verified; start again")
	}
	raw, ok := decodeB64(req.ClientData, req.Attestation)
	if !ok {
		fail("bad encoding")
		return
	}
	ch, err := webauthn.ChallengeOf(raw[0])
	if err != nil {
		fail(err.Error())
		return
	}
	// Taking the challenge uses it up, whatever happens next.
	cer, ok := s.ceremonies.Take(ch)
	if !ok || !cer.Bound("register", user.ID, sess.ID) {
		fail("challenge unknown, used or expired")
		return
	}
	rpID, origin, err := s.rpFor(r)
	if err != nil || rpID != cer.RPID || origin != cer.Origin {
		fail("address changed")
		return
	}
	cred, err := webauthn.ParseAttestation(raw[0], raw[1], webauthn.Expect{RPID: rpID, Origin: origin, Challenge: ch, RequireUV: true})
	if err != nil {
		fail(err.Error())
		return
	}
	p := store.Passkey{
		UserID: user.ID, CredID: cred.ID, PublicKey: cred.PublicKey, Alg: cred.Alg, SignCount: cred.SignCount,
		Name: cer.Name, RPID: rpID, Transports: cleanTransports(req.Transports), Synced: cred.BackupEligible,
	}
	id, err := s.cfg.DB.AddPasskey(r.Context(), p)
	switch {
	case errors.Is(err, store.ErrExists):
		fail("credential already registered")
		return
	case errors.Is(err, store.ErrPasskeyLimit):
		writeError(w, http.StatusConflict, fmt.Sprintf("you can have %d passkeys at most; remove one first", store.MaxPasskeys))
		return
	case err != nil:
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	s.audit(r.Context(), user.Username, "account.passkey.add", p.Name, ip, "ok", "")
	p.ID = id
	writeJSON(w, http.StatusCreated, passkeyView(p, rpID))
}

type passwordOnly struct {
	Password string `json:"password"`
}

// handlePasskeyDelete removes one of the caller's passkeys (fresh second factor
// and the password). Passkeys of other users look like missing ones.
func (s *Server) handlePasskeyDelete(w http.ResponseWriter, r *http.Request) {
	user, sess, ip := userFrom(r), sessionFrom(r), clientIP(r)
	var req passwordOnly
	if !decode(w, r, &req) {
		return
	}
	if !s.needReauth(w, r) || !s.confirmPassword(w, r, user, sess, "account.passkey.delete", req.Password) {
		return
	}
	var id int64
	if _, err := fmt.Sscan(r.PathValue("id"), &id); err != nil {
		writeError(w, http.StatusNotFound, "no such passkey")
		return
	}
	ok, err := s.cfg.DB.DeletePasskey(r.Context(), user.ID, id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	if !ok {
		writeError(w, http.StatusNotFound, "no such passkey")
		return
	}
	s.audit(r.Context(), user.Username, "account.passkey.delete", "", ip, "ok", "")
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

type passkeyLoginRequest struct {
	Enabled  bool   `json:"enabled"`
	Password string `json:"password"`
}

// handlePasskeyLoginSetting turns passwordless sign-in on or off. Turning it on
// makes a passkey alone enough to sign in, so it needs the same proof as adding
// a passkey; turning it off only makes the account stricter.
func (s *Server) handlePasskeyLoginSetting(w http.ResponseWriter, r *http.Request) {
	user, sess, ip := userFrom(r), sessionFrom(r), clientIP(r)
	var req passkeyLoginRequest
	if !decode(w, r, &req) {
		return
	}
	if req.Enabled && s.refuseSynced(r.Context()) {
		list, lerr := s.cfg.DB.ListPasskeys(r.Context(), user.ID)
		if lerr != nil {
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		ok := false
		for _, p := range list {
			ok = ok || !p.Synced
		}
		if len(list) > 0 && !ok {
			writeError(w, http.StatusConflict, "the administrator refuses synced passkeys for passwordless sign-in, and all your passkeys are synced; add a hardware security key or a device-bound passkey first")
			return
		}
	}
	if req.Enabled && (!s.needReauth(w, r) || !s.confirmPassword(w, r, user, sess, "account.passkey.login", req.Password)) {
		return
	}
	err := s.cfg.DB.SetPasskeyLogin(r.Context(), user.ID, req.Enabled)
	if errors.Is(err, store.ErrNoPasskey) {
		writeError(w, http.StatusConflict, "add a passkey first")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	s.audit(r.Context(), user.Username, "account.passkey.login", "", ip, "ok", fmt.Sprintf("passwordless %v", req.Enabled))
	writeJSON(w, http.StatusOK, map[string]bool{"login": req.Enabled})
}

// ---- Sign in --------------------------------------------------------------------

func assertionOptions(rpID string, ch []byte, allow []store.Passkey) map[string]any {
	list := []map[string]any{}
	for _, p := range allow {
		e := map[string]any{"type": "public-key", "id": b64.EncodeToString(p.CredID)}
		if p.Transports != "" {
			e["transports"] = strings.Split(p.Transports, ",")
		}
		list = append(list, e)
	}
	return map[string]any{
		"challenge": b64.EncodeToString(ch), "rpId": rpID, "timeout": int(webauthn.CeremonyTTL.Milliseconds()),
		"userVerification": "required", "allowCredentials": list,
	}
}

// handlePasskeyOptions starts the passkey step after the password.
func (s *Server) handlePasskeyOptions(w http.ResponseWriter, r *http.Request) {
	ip := clientIP(r)
	if !s.ipLimit.AllowAddr(ip) {
		w.Header().Set("Retry-After", "30")
		writeError(w, http.StatusTooManyRequests, "too many attempts, wait a moment")
		return
	}
	sess, user, _, ok := s.pending(w, r)
	if !ok {
		return
	}
	if !s.userAllowed(user.Username, ip) || s.accountLocked(r.Context(), user, ip) {
		w.Header().Set("Retry-After", "30")
		writeError(w, http.StatusUnauthorized, badCredentials)
		return
	}
	rpID, origin, err := s.rpFor(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	all, err := s.cfg.DB.ListPasskeys(r.Context(), user.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	var usable []store.Passkey
	for _, p := range all {
		if p.RPID == rpID {
			usable = append(usable, p)
		}
	}
	if len(usable) == 0 {
		writeError(w, http.StatusBadRequest, "no passkey is registered for this address; use your authenticator code")
		return
	}
	ch, err := s.ceremonies.Issue(webauthn.Ceremony{Kind: "login", UserID: user.ID, SessionID: sess.ID, RPID: rpID, Origin: origin})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, assertionOptions(rpID, ch, usable))
}

// handlePasskeyOptionsDiscoverable starts passwordless sign-in. No account is
// named: the authenticator offers the passkeys it holds for this site.
func (s *Server) handlePasskeyOptionsDiscoverable(w http.ResponseWriter, r *http.Request) {
	if !s.ipLimit.AllowAddr(clientIP(r)) {
		w.Header().Set("Retry-After", "30")
		writeError(w, http.StatusTooManyRequests, "too many attempts, wait a moment")
		return
	}
	rpID, origin, err := s.rpFor(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	ch, err := s.ceremonies.Issue(webauthn.Ceremony{Kind: "discoverable", RPID: rpID, Origin: origin})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, assertionOptions(rpID, ch, nil))
}

type passkeyAssertRequest struct {
	CredentialID      string `json:"credential_id"`
	ClientData        string `json:"client_data"`
	AuthenticatorData string `json:"authenticator_data"`
	Signature         string `json:"signature"`
	UserHandle        string `json:"user_handle"`
}

// errUncounted marks a refusal that happens before the signature is looked at
// (passwordless sign-in is off, the account is locked): like a locked account
// at the code step, it does not add to the failure count.
var errUncounted = errors.New("not counted")

// verifyPasskey checks a sign-in response end to end: the challenge (single
// use, bound to the right session or to nobody), the credential, the owner, the
// signature and the sign counter. kind is "login" with a known user (after the
// password) or "discoverable" with none. When the credential identifies a user
// that user is returned even on failure, so the caller can count the failure.
func (s *Server) verifyPasskey(r *http.Request, req *passkeyAssertRequest, user *store.User, sessID string) (*store.User, string, error) {
	discoverable := user == nil
	raw, ok := decodeB64(req.ClientData, req.AuthenticatorData, req.Signature, req.CredentialID, req.UserHandle)
	if !ok {
		return user, "bad encoding", errors.New("bad request")
	}
	cd, ad, sig, credID, handle := raw[0], raw[1], raw[2], raw[3], raw[4]
	ch, err := webauthn.ChallengeOf(cd)
	if err != nil {
		return user, "malformed client data", err
	}
	// Using the challenge up comes first: a failed answer cannot be retried
	// with the same challenge, and a replayed one finds nothing.
	cer, ok := s.ceremonies.Take(ch)
	if !ok {
		return user, "challenge unknown, used or expired", errors.New("challenge")
	}
	rpID, origin, err := s.rpFor(r)
	if err != nil || rpID != cer.RPID || origin != cer.Origin {
		return user, "address changed", errors.New("address")
	}
	pk, err := s.cfg.DB.PasskeyByCredID(r.Context(), credID)
	if err != nil {
		return user, "unknown credential", errors.New("credential")
	}
	if user != nil {
		if !cer.Bound("login", user.ID, sessID) {
			return user, "challenge belongs to another session", errors.New("binding")
		}
		if pk.UserID != user.ID {
			return user, "credential of another user", errors.New("owner")
		}
	} else {
		if !cer.Bound("discoverable", 0, "") {
			return nil, "wrong ceremony", errors.New("binding")
		}
		u, err := s.cfg.DB.UserByID(r.Context(), pk.UserID)
		if err != nil {
			return nil, "unknown credential", errors.New("credential")
		}
		user = u
		if user.Disabled || !user.PasskeyLogin {
			return user, "passwordless sign-in is off", errUncounted
		}
		h, err := s.cfg.DB.PasskeyHandle(r.Context(), user.ID)
		if err != nil || len(handle) == 0 || string(h) != string(handle) {
			return user, "user handle mismatch", errUncounted
		}
		if !s.userAllowed(user.Username, clientIP(r)) || s.accountLocked(r.Context(), user, clientIP(r)) {
			return user, "locked or rate limited", errUncounted
		}
	}
	if pk.RPID != rpID {
		return user, "passkey of another address", errors.New("rp")
	}
	a, err := webauthn.VerifyAssertion(pk.PublicKey, pk.Alg, cd, ad, sig, webauthn.Expect{RPID: rpID, Origin: origin, Challenge: ch, RequireUV: true})
	if err != nil {
		return user, err.Error(), err
	}
	// The backup-eligible flag is fixed for a credential's life (WebAuthn 6.3.3). One that differs from
	// what was stored at registration is a different or tampered authenticator, and letting it
	// through would let a device-bound credential switch its own clone detection off.
	if a.BackupEligible != pk.Synced {
		return user, "the passkey's backup flag changed since it was added", errors.New("backup flag")
	}
	synced := pk.Synced
	if discoverable && synced && s.refuseSynced(r.Context()) {
		return user, "synced passkeys are refused for passwordless sign-in", errUncounted
	}
	anomaly, err := webauthn.CheckCounterFor(pk.SignCount, a.SignCount, synced)
	if err != nil {
		return user, "sign counter did not increase: the passkey may have been copied", err
	}
	newCount := a.SignCount
	if anomaly {
		if pk.SignCount > newCount {
			newCount = pk.SignCount // never move the stored counter backwards
		}
		s.audit(r.Context(), user.Username, "account.passkey.counter", pk.Name, clientIP(r), "ok", fmt.Sprintf("synced passkey reported counter %d, stored %d: accepted", a.SignCount, pk.SignCount))
	}
	won, err := s.cfg.DB.UsePasskey(r.Context(), pk.ID, pk.SignCount, newCount)
	if err != nil || !won {
		return user, "assertion already used", errors.New("replay")
	}
	return user, "", nil
}

// handlePasskey is the second step after the password, with a passkey instead
// of an authenticator code. Failures count exactly like wrong codes.
func (s *Server) handlePasskey(w http.ResponseWriter, r *http.Request) {
	ip := clientIP(r)
	if !s.ipLimit.AllowAddr(ip) {
		w.Header().Set("Retry-After", "30")
		writeError(w, http.StatusTooManyRequests, "too many attempts, wait a moment")
		return
	}
	var req passkeyAssertRequest
	if !decode(w, r, &req) {
		return
	}
	sess, user, token, ok := s.pending(w, r)
	if !ok {
		return
	}
	if !s.userAllowed(user.Username, ip) || s.accountLocked(r.Context(), user, ip) {
		w.Header().Set("Retry-After", "30")
		writeError(w, http.StatusUnauthorized, badCredentials)
		return
	}
	if _, why, err := s.verifyPasskey(r, &req, user, sess.ID); err != nil {
		s.failSecondFactorDetail(w, r, user, token, "passkey", why)
		return
	}
	s.finishLogin(w, r, user, token, "passkey")
}

// handlePasskeyLogin signs in with a discoverable passkey alone. The user
// verification the passkey proves (PIN or biometric) stands for the second
// factor, and the passkey itself for the password.
func (s *Server) handlePasskeyLogin(w http.ResponseWriter, r *http.Request) {
	ip := clientIP(r)
	if !s.ipLimit.AllowAddr(ip) {
		w.Header().Set("Retry-After", "30")
		writeError(w, http.StatusTooManyRequests, "too many attempts, wait a moment")
		return
	}
	var req passkeyAssertRequest
	if !decode(w, r, &req) {
		return
	}
	user, why, err := s.verifyPasskey(r, &req, nil, "")
	if err != nil {
		if user == nil {
			s.auditAnon(r.Context(), "unknown", "login", "passkey-passwordless", ip, why)
			writeError(w, http.StatusUnauthorized, badCredentials)
			return
		}
		if errors.Is(err, errUncounted) {
			s.audit(r.Context(), user.Username, "login", "passkey-passwordless", ip, "denied", why)
			writeError(w, http.StatusUnauthorized, badCredentials)
			return
		}
		s.failSecondFactorDetail(w, r, user, "", "passkey-passwordless", why)
		return
	}
	s.finishLogin(w, r, user, "", "passkey-passwordless")
}

// ---- Policy: refuse synced passkeys for passwordless sign-in --------------------

const passkeyRefuseSyncedKey = "passkeys.refuse_synced"

// refuseSynced reports the administrator's setting (off by default).
func (s *Server) refuseSynced(ctx context.Context) bool {
	b, err := s.cfg.DB.GetSetting(ctx, passkeyRefuseSyncedKey)
	return err == nil && string(b) == "1"
}

func init() {
	extraRoutes = append(extraRoutes, func(s *Server, mux *http.ServeMux) {
		mux.Handle("PUT /api/v1/account/passkeys/policy", s.authed(store.RoleAdmin, http.HandlerFunc(s.handlePasskeyPolicy)))
	})
}

// handlePasskeyPolicy turns "refuse synced passkeys for passwordless sign-in" on or off for the panel.
func (s *Server) handlePasskeyPolicy(w http.ResponseWriter, r *http.Request) {
	var req struct {
		RefuseSynced bool `json:"refuse_synced"`
	}
	if !decode(w, r, &req) {
		return
	}
	// Turning the policy off weakens sign-in, so it needs a fresh second factor; turning it on does not.
	if !req.RefuseSynced && !s.needReauth(w, r) {
		return
	}
	var err error
	if req.RefuseSynced {
		err = s.cfg.DB.SetSetting(r.Context(), passkeyRefuseSyncedKey, []byte("1"))
	} else {
		err = s.cfg.DB.DeleteSetting(r.Context(), passkeyRefuseSyncedKey)
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	s.audit(r.Context(), userFrom(r).Username, "account.passkey.policy", "", clientIP(r), "ok", fmt.Sprintf("refuse synced %v", req.RefuseSynced))
	writeJSON(w, http.StatusOK, map[string]bool{"refuse_synced": req.RefuseSynced})
}
