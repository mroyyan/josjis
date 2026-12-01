package web

import (
	"encoding/json"
	"net/http"
	"strconv"
)

type hardeningCheck struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Status string `json:"status"`
	Detail string `json:"detail"`
}

// handlePermissions shows everything the agent is allowed to do.
func (s *Server) handlePermissions(w http.ResponseWriter, r *http.Request) {
	res, ok := s.callAgent(w, r, "permissions.list", nil)
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(res)
}

// handleHardening joins the agent's server checks with the panel's own. It
// only reports; changing anything stays with the owner.
func (s *Server) handleHardening(w http.ResponseWriter, r *http.Request) {
	res, ok := s.callAgent(w, r, "hardening.check", nil)
	if !ok {
		return
	}
	var out struct {
		Checks []hardeningCheck `json:"checks"`
	}
	if json.Unmarshal(res, &out) != nil {
		writeError(w, http.StatusBadGateway, "the agent answered in an unexpected way")
		return
	}
	panel := []hardeningCheck{}
	if s.cfg.CookieSecure {
		panel = append(panel, hardeningCheck{"panel-https", "Panel uses HTTPS", "ok", "Sign-in and sessions travel encrypted."})
	} else {
		panel = append(panel, hardeningCheck{"panel-https", "Panel uses HTTPS", "warn", "The panel is served over plain HTTP. Keep it on localhost or a private network, or put HTTPS in front of it."})
	}
	users, err := s.cfg.DB.ListUsers(r.Context())
	if err == nil {
		without := 0
		for _, u := range users {
			if !u.TOTPEnabled && !u.Disabled {
				without++
			}
		}
		if without == 0 {
			panel = append(panel, hardeningCheck{"panel-2fa", "Second factor for every account", "ok", strconv.Itoa(len(users)) + " account(s), all protected by an authenticator."})
		} else {
			panel = append(panel, hardeningCheck{"panel-2fa", "Second factor for every account", "warn", strconv.Itoa(without) + " account(s) have no authenticator and cannot sign in."})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"checks": append(panel, out.Checks...)})
}

func (s *Server) handleCrowdSec(w http.ResponseWriter, r *http.Request) {
	res, ok := s.callAgent(w, r, "crowdsec.status", nil)
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(res)
}
