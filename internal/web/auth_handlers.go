package web

import (
	"context"
	"josjis/internal/actions"
	"net/http"
	"time"

	"josjis/internal/accounts"
	"josjis/internal/auth"
	"josjis/internal/session"
	"josjis/internal/store"
	"josjis/internal/validate"
)

const (
	lockAfter   = 5                // failures before an account is locked
	maxLockTime = 60 * time.Minute // upper limit of the lock
)

// lockDuration doubles from one minute with every failure past the threshold.
func lockDuration(failures int) time.Duration {
	if failures < lockAfter {
		return 0
	}
	d := time.Minute
	for i := lockAfter; i < failures && d < maxLockTime; i++ {
		d *= 2
	}
	if d > maxLockTime {
		d = maxLockTime
	}
	return d
}

// One message for every credential problem, so responses do not reveal which
// accounts exist or which are locked.
const badCredentials = "invalid username, password or code"

func (s *Server) setCookie(w http.ResponseWriter, name, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name: name, Value: value, Path: "/", MaxAge: maxAge,
		HttpOnly: true, Secure: s.cfg.CookieSecure, SameSite: http.SameSiteStrictMode,
	})
}

func (s *Server) clearCookie(w http.ResponseWriter, name string) {
	s.setCookie(w, name, "", -1)
}

func (s *Server) audit(ctx context.Context, actor, action, target, ip, result, detail string) {
	if _, err := s.cfg.DB.AuditAppend(ctx, actor, action, target, ip, result, detail); err != nil {
		s.cfg.Log.Error("audit write failed", "err", err)
	}
}

type loginRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	defer s.releaseSoon()
	ip := clientIP(r)
	if !s.ipLimit.Allow(ip) {
		w.Header().Set("Retry-After", "30")
		writeError(w, http.StatusTooManyRequests, "too many attempts, wait a moment")
		return
	}
	var req loginRequest
	if !decode(w, r, &req) {
		return
	}
	ctx := r.Context()
	if validate.PanelUsername(req.Username) != nil || len(req.Password) == 0 || len(req.Password) > auth.MaxPasswordBytes {
		// Burn the same time as a real check.
		_, _, _ = auth.VerifyPassword("x", s.dummyHash)
		writeError(w, http.StatusUnauthorized, badCredentials)
		return
	}
	if !s.userLimit.Allow(req.Username) {
		w.Header().Set("Retry-After", "30")
		writeError(w, http.StatusTooManyRequests, "too many attempts, wait a moment")
		return
	}

	user, err := s.cfg.DB.UserByName(ctx, req.Username)
	hash := s.dummyHash
	if err == nil {
		hash = user.PassHash
	}
	ok, rehash, verr := auth.VerifyPassword(req.Password, hash)
	now := s.cfg.DB.Now().Unix()
	locked := err == nil && user.LockedUntil > now
	if err != nil || verr != nil || !ok || locked || user.Disabled {
		if err == nil && !locked && !user.Disabled {
			n, _ := s.cfg.DB.RecordFailure(ctx, user.ID, now+int64(lockDuration(user.FailedCount+1).Seconds()))
			s.audit(ctx, req.Username, "login", "password", ip, "denied", "")
			if n+0 == lockAfter {
				s.audit(ctx, req.Username, "account.lock", "", ip, "denied", "too many failures")
				s.notifier.Notify("account.locked", req.Username, "Account "+req.Username+" was locked after repeated wrong passwords (from "+ip+").")
			}
		} else if err != nil {
			s.audit(ctx, "unknown", "login", "password", ip, "denied", "no such user")
		} else {
			s.audit(ctx, req.Username, "login", "password", ip, "denied", "locked or disabled")
		}
		writeError(w, http.StatusUnauthorized, badCredentials)
		return
	}
	if !user.TOTPEnabled {
		s.audit(ctx, user.Username, "login", "password", ip, "denied", "no second factor configured")
		writeError(w, http.StatusForbidden, "this account has no second factor; finish setup on the server")
		return
	}
	if rehash {
		if nh, err := auth.HashPassword(req.Password); err == nil {
			_ = s.cfg.DB.SetPassHash(ctx, user.ID, nh)
		}
	}
	token, _, err := s.cfg.Sessions.Create(ctx, user.ID, session.KindPending, ip, r.UserAgent())
	if err != nil {
		s.cfg.Log.Error("create pending session", "err", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	s.setCookie(w, s.pendName, token, int(s.cfg.Sessions.Pending.Seconds()))
	s.audit(ctx, user.Username, "login", "password", ip, "ok", "second factor required")
	keys, _ := s.cfg.DB.ListPasskeys(ctx, user.ID)
	writeJSON(w, http.StatusOK, map[string]any{"mfa_required": true, "passkeys": len(keys) > 0})
}

type codeRequest struct {
	Code string `json:"code"`
}

// pending loads the password-verified session and its user.
func (s *Server) pending(w http.ResponseWriter, r *http.Request) (*session.Session, *store.User, string, bool) {
	token := s.cookieValue(r, s.pendName)
	sess, err := s.cfg.Sessions.Lookup(r.Context(), token, r.UserAgent())
	if err != nil || sess.Kind != session.KindPending {
		writeError(w, http.StatusUnauthorized, "sign in again")
		return nil, nil, "", false
	}
	user, err := s.cfg.DB.UserByID(r.Context(), sess.UserID)
	if err != nil || user.Disabled {
		writeError(w, http.StatusUnauthorized, "sign in again")
		return nil, nil, "", false
	}
	return sess, user, token, true
}

func (s *Server) failSecondFactor(w http.ResponseWriter, r *http.Request, user *store.User, token, how string) {
	s.failSecondFactorDetail(w, r, user, token, how, "")
}

// failSecondFactorDetail counts a failed second factor (a wrong code or a
// passkey that did not verify) towards the lock. detail goes to the audit log only.
func (s *Server) failSecondFactorDetail(w http.ResponseWriter, r *http.Request, user *store.User, token, how, detail string) {
	ctx := r.Context()
	now := s.cfg.DB.Now().Unix()
	n, _ := s.cfg.DB.RecordFailure(ctx, user.ID, now+int64(lockDuration(user.FailedCount+1).Seconds()))
	s.audit(ctx, user.Username, "login", how, clientIP(r), "denied", detail)
	if n >= lockAfter {
		// Too many wrong codes ends the pending session so the password must be entered again.
		_ = s.cfg.Sessions.Revoke(ctx, token)
		s.clearCookie(w, s.pendName)
	}
	writeError(w, http.StatusUnauthorized, badCredentials)
}

func (s *Server) finishLogin(w http.ResponseWriter, r *http.Request, user *store.User, pendingToken, how string) {
	ctx := r.Context()
	_ = s.cfg.Sessions.Revoke(ctx, pendingToken)
	// A brand new token is issued after the second factor, so a token an
	// attacker may have seen earlier is never promoted (session fixation).
	token, sess, err := s.cfg.Sessions.Create(ctx, user.ID, session.KindFull, clientIP(r), r.UserAgent())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	_ = s.cfg.DB.ResetFailures(ctx, user.ID)
	s.clearCookie(w, s.pendName)
	s.setCookie(w, s.cookieName, token, int(s.cfg.Sessions.Absolute.Seconds()))
	s.audit(ctx, user.Username, "login", how, clientIP(r), "ok", "")
	writeJSON(w, http.StatusOK, map[string]any{
		"user": map[string]string{"username": user.Username, "role": string(user.Role)},
		"csrf": sess.CSRF,
	})
}

func (s *Server) handleTOTP(w http.ResponseWriter, r *http.Request) {
	ip := clientIP(r)
	if !s.ipLimit.Allow(ip) {
		w.Header().Set("Retry-After", "30")
		writeError(w, http.StatusTooManyRequests, "too many attempts, wait a moment")
		return
	}
	var req codeRequest
	if !decode(w, r, &req) {
		return
	}
	_, user, token, ok := s.pending(w, r)
	if !ok {
		return
	}
	if !s.userLimit.Allow(user.Username) || user.LockedUntil > s.cfg.DB.Now().Unix() {
		w.Header().Set("Retry-After", "30")
		writeError(w, http.StatusUnauthorized, badCredentials)
		return
	}
	secret, err := s.cfg.Box.Open(user.TOTPSecret, accounts.TOTPContext(user.ID))
	if err != nil {
		s.cfg.Log.Error("cannot open totp secret", "user", user.Username)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	step, valid := auth.VerifyTOTP(secret, req.Code, s.cfg.DB.Now(), user.TOTPLastStep)
	if !valid {
		s.failSecondFactor(w, r, user, token, "totp")
		return
	}
	// Recording the step is atomic: of two concurrent requests with the same
	// code, only one can win.
	won, err := s.cfg.DB.AdvanceTOTPStep(r.Context(), user.ID, step)
	if err != nil || !won {
		s.failSecondFactor(w, r, user, token, "totp")
		return
	}
	s.finishLogin(w, r, user, token, "totp")
}

func (s *Server) handleRecovery(w http.ResponseWriter, r *http.Request) {
	ip := clientIP(r)
	if !s.ipLimit.Allow(ip) {
		w.Header().Set("Retry-After", "30")
		writeError(w, http.StatusTooManyRequests, "too many attempts, wait a moment")
		return
	}
	var req codeRequest
	if !decode(w, r, &req) {
		return
	}
	_, user, token, ok := s.pending(w, r)
	if !ok {
		return
	}
	if !s.userLimit.Allow(user.Username) || user.LockedUntil > s.cfg.DB.Now().Unix() {
		w.Header().Set("Retry-After", "30")
		writeError(w, http.StatusUnauthorized, badCredentials)
		return
	}
	used, err := s.cfg.DB.UseRecoveryCode(r.Context(), user.ID, auth.HashRecoveryCode(req.Code))
	if err != nil || !used {
		s.failSecondFactor(w, r, user, token, "recovery")
		return
	}
	left, _ := s.cfg.DB.RecoveryCodesLeft(r.Context(), user.ID)
	s.audit(r.Context(), user.Username, "recovery.use", "", ip, "ok", "codes left: "+itoa(left))
	s.finishLogin(w, r, user, token, "recovery")
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	_ = s.cfg.Sessions.Revoke(r.Context(), s.cookieValue(r, s.cookieName))
	s.clearCookie(w, s.cookieName)
	s.audit(r.Context(), userFrom(r).Username, "logout", "", clientIP(r), "ok", "")
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}

// handleReauth confirms the second factor again for the current session.
// Sensitive agent actions only run within a few minutes of this. A TOTP code
// that was already used (for example at sign-in) is refused, so the user waits
// for the next one.
func (s *Server) handleReauth(w http.ResponseWriter, r *http.Request) {
	ip := clientIP(r)
	user, sess := userFrom(r), sessionFrom(r)
	if !s.ipLimit.Allow(ip) || !s.userLimit.Allow(user.Username) || user.LockedUntil > s.cfg.DB.Now().Unix() {
		w.Header().Set("Retry-After", "30")
		writeError(w, http.StatusTooManyRequests, "too many attempts, wait a moment")
		return
	}
	var req codeRequest
	if !decode(w, r, &req) {
		return
	}
	secret, err := s.cfg.Box.Open(user.TOTPSecret, accounts.TOTPContext(user.ID))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	step, valid := auth.VerifyTOTP(secret, req.Code, s.cfg.DB.Now(), user.TOTPLastStep)
	if valid {
		won, err := s.cfg.DB.AdvanceTOTPStep(r.Context(), user.ID, step)
		valid = err == nil && won
	}
	if !valid {
		now := s.cfg.DB.Now().Unix()
		n, _ := s.cfg.DB.RecordFailure(r.Context(), user.ID, now+int64(lockDuration(user.FailedCount+1).Seconds()))
		s.audit(r.Context(), user.Username, "reauth", "", ip, "denied", "")
		if n >= lockAfter {
			_ = s.cfg.Sessions.RevokeID(r.Context(), sess.ID)
		}
		writeError(w, http.StatusUnauthorized, "invalid code")
		return
	}
	_ = s.cfg.DB.ResetFailures(r.Context(), user.ID)
	at := s.cfg.DB.Now().Unix()
	if err := s.cfg.DB.SetReauth(r.Context(), sess.ID, at); err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	s.audit(r.Context(), user.Username, "reauth", "", ip, "ok", "")
	writeJSON(w, http.StatusOK, map[string]any{"valid_for": int(actions.ReauthWindow.Seconds())})
}
