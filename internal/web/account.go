package web

import (
	"errors"
	"net/http"

	"josjis/internal/accounts"
	"josjis/internal/auth"
	"josjis/internal/store"
	"josjis/internal/validate"
)

// mustChangeAllowed are the only calls a flagged account may make until it
// has chosen its own password.
var mustChangeAllowed = map[string]bool{
	"GET /api/v1/me":                true,
	"GET /api/v1/settings":          true,
	"POST /api/v1/auth/logout":      true,
	"POST /api/v1/account/password": true,
	"POST /api/v1/auth/reauth":      true,
}

type passwordRequest struct {
	Current string `json:"current"`
	New     string `json:"new"`
}

// handleChangePassword changes the caller's own password. The current
// password is required, every other session is ended.
func (s *Server) handleChangePassword(w http.ResponseWriter, r *http.Request) {
	defer s.releaseSoon()
	user, sess, ip := userFrom(r), sessionFrom(r), clientIP(r)
	var req passwordRequest
	if !decode(w, r, &req) {
		return
	}
	// The same path as the other password confirmations: rate limited, a wrong password counts
	// towards the lock (and too many end the session), and the password checks are bounded.
	if !s.confirmPassword(w, r, user, sess, "account.password", req.Current) {
		return
	}
	if req.New == req.Current {
		writeError(w, http.StatusBadRequest, "choose a different password")
		return
	}
	if err := auth.CheckPassword(req.New, user.Username); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	hash, err := auth.HashPassword(req.New)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	if err := s.cfg.DB.SetPassword(r.Context(), user.ID, hash, false); err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	_ = s.cfg.DB.DeleteOtherSessions(r.Context(), user.ID, sess.ID)
	tokens, _ := s.cfg.DB.RevokeUserTokens(r.Context(), user.ID)
	s.audit(r.Context(), user.Username, "account.password", "", ip, "ok", "other sessions ended, "+itoa(int(tokens))+" API tokens revoked")
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// handleRegenerateRecovery replaces the caller's recovery codes. A recent
// second factor confirmation is required, the new codes are shown once.
func (s *Server) handleRegenerateRecovery(w http.ResponseWriter, r *http.Request) {
	user, ip := userFrom(r), clientIP(r)
	if !s.needReauth(w, r) {
		return
	}
	plain, hashes, err := auth.NewRecoveryCodes()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	if err := s.cfg.DB.ReplaceRecoveryCodes(r.Context(), user.ID, hashes); err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	s.audit(r.Context(), user.Username, "account.recovery", "", ip, "ok", "codes replaced")
	writeJSON(w, http.StatusOK, map[string]any{"codes": plain})
}

func (s *Server) handleAccountInfo(w http.ResponseWriter, r *http.Request) {
	user := userFrom(r)
	left, _ := s.cfg.DB.RecoveryCodesLeft(r.Context(), user.ID)
	keys, _ := s.cfg.DB.ListPasskeys(r.Context(), user.ID)
	writeJSON(w, http.StatusOK, map[string]any{
		"username": user.Username, "role": string(user.Role), "mfa": user.TOTPEnabled,
		"passkeys": len(keys), "passkey_login": user.PasskeyLogin,
		"recovery_left": left, "must_change": user.MustChange, "created": user.CreatedAt,
	})
}

func (s *Server) handleSessionList(w http.ResponseWriter, r *http.Request) {
	user, cur := userFrom(r), sessionFrom(r)
	rows, err := s.cfg.DB.ListSessions(r.Context(), user.ID, s.cfg.DB.Now().Unix())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	type row struct {
		ID       string `json:"id"`
		Created  int64  `json:"created"`
		LastSeen int64  `json:"last_seen"`
		IP       string `json:"ip"`
		Current  bool   `json:"current"`
	}
	out := make([]row, 0, len(rows))
	for _, x := range rows {
		out = append(out, row{x.ID, x.CreatedAt, x.LastSeen, x.IP, x.ID == cur.ID})
	}
	writeJSON(w, http.StatusOK, map[string]any{"sessions": out})
}

// handleSessionRevoke ends one of the caller's own sessions. Other users'
// sessions are indistinguishable from missing ones.
func (s *Server) handleSessionRevoke(w http.ResponseWriter, r *http.Request) {
	user, cur := userFrom(r), sessionFrom(r)
	id := r.PathValue("id")
	if id == cur.ID {
		writeError(w, http.StatusBadRequest, "use sign out for the current session")
		return
	}
	ok, err := s.cfg.DB.DeleteSessionOf(r.Context(), user.ID, id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	if !ok {
		writeError(w, http.StatusNotFound, "no such session")
		return
	}
	s.audit(r.Context(), user.Username, "session.revoke", "", clientIP(r), "ok", "")
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleSessionRevokeOthers(w http.ResponseWriter, r *http.Request) {
	user, cur := userFrom(r), sessionFrom(r)
	if err := s.cfg.DB.DeleteOtherSessions(r.Context(), user.ID, cur.ID); err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	s.audit(r.Context(), user.Username, "session.revoke", "others", clientIP(r), "ok", "")
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

type userCreateRequest struct {
	Username string `json:"username"`
	Role     string `json:"role"`
}

func credentialsJSON(pw string, c *accounts.Created) map[string]any {
	return map[string]any{
		"password": pw, "otpauth": c.OTPAuthURI, "secret": c.SecretBase32, "recovery_codes": c.RecoveryCodes,
	}
}

// handleUserCreate lets an administrator add an account. The one-time
// password, authenticator secret and recovery codes are shown once; the new
// user must change the password at the first sign-in.
func (s *Server) handleUserCreate(w http.ResponseWriter, r *http.Request) {
	defer s.releaseSoon()
	admin, ip := userFrom(r), clientIP(r)
	var req userCreateRequest
	if !decode(w, r, &req) {
		return
	}
	if !s.needReauth(w, r) {
		return
	}
	role := store.Role(req.Role)
	if validate.PanelUsername(req.Username) != nil || role.Rank() == 0 {
		writeError(w, http.StatusBadRequest, "invalid username or role")
		return
	}
	pw, err := accounts.TempPassword()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	c, err := accounts.Create(r.Context(), s.cfg.DB, s.cfg.Box, s.cfg.Issuer, req.Username, pw, role)
	if errors.Is(err, store.ErrExists) {
		writeError(w, http.StatusConflict, "that username is taken")
		return
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, "could not create the account")
		return
	}
	_ = s.cfg.DB.SetMustChange(r.Context(), c.ID, true)
	s.audit(r.Context(), admin.Username, "user.create", req.Username, ip, "ok", "role "+req.Role)
	writeJSON(w, http.StatusCreated, credentialsJSON(pw, c))
}

type userUpdateRequest struct {
	Role     string `json:"role"`
	Disabled bool   `json:"disabled"`
}

func (s *Server) targetUser(w http.ResponseWriter, r *http.Request) (*store.User, bool) {
	name := r.PathValue("name")
	if validate.PanelUsername(name) != nil {
		writeError(w, http.StatusNotFound, "no such user")
		return nil, false
	}
	u, err := s.cfg.DB.UserByName(r.Context(), name)
	if err != nil {
		writeError(w, http.StatusNotFound, "no such user")
		return nil, false
	}
	return u, true
}

// handleUserUpdate changes role or disabled state. Administrators cannot
// change themselves, and the last active administrator is protected.
func (s *Server) handleUserUpdate(w http.ResponseWriter, r *http.Request) {
	admin, ip := userFrom(r), clientIP(r)
	var req userUpdateRequest
	if !decode(w, r, &req) {
		return
	}
	if !s.needReauth(w, r) {
		return
	}
	u, ok := s.targetUser(w, r)
	if !ok {
		return
	}
	if u.ID == admin.ID {
		writeError(w, http.StatusBadRequest, "you cannot change your own role or disable yourself")
		return
	}
	err := s.cfg.DB.UpdateUser(r.Context(), u.ID, store.Role(req.Role), req.Disabled)
	switch {
	case errors.Is(err, store.ErrLastAdmin):
		writeError(w, http.StatusConflict, "this is the last active administrator")
		return
	case err != nil:
		writeError(w, http.StatusBadRequest, "could not update the account")
		return
	}
	s.audit(r.Context(), admin.Username, "user.update", u.Username, ip, "ok", "role "+req.Role)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// handleUserReset issues new credentials for a user who lost their device or
// password. The old ones stop working immediately.
func (s *Server) handleUserReset(w http.ResponseWriter, r *http.Request) {
	defer s.releaseSoon()
	admin, ip := userFrom(r), clientIP(r)
	if !s.needReauth(w, r) {
		return
	}
	u, ok := s.targetUser(w, r)
	if !ok {
		return
	}
	if u.ID == admin.ID {
		writeError(w, http.StatusBadRequest, "change your own password and codes on your account page")
		return
	}
	pw, c, err := accounts.Reset(r.Context(), s.cfg.DB, s.cfg.Box, s.cfg.Issuer, u)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	tokens, _ := s.cfg.DB.RevokeUserTokens(r.Context(), u.ID)
	s.audit(r.Context(), admin.Username, "user.reset", u.Username, ip, "ok", "credentials replaced, sessions ended, "+itoa(int(tokens))+" API tokens revoked")
	writeJSON(w, http.StatusOK, credentialsJSON(pw, c))
}
