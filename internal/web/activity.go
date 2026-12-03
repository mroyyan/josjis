package web

import (
	"net/http"
	"strconv"
	"strings"

	"josjis/internal/store"
	"josjis/internal/validate"
)

// The Activity tab of a site: the audit entries about that site, newest first.
// Only the time, who, what (in plain words) and the result are shown, never
// the parameters or details of an entry, nor the address it came from.

func init() {
	extraRoutes = append(extraRoutes, func(s *Server, mux *http.ServeMux) {
		mux.Handle("GET /api/v1/sites/{domain}/activity", s.api(store.RoleOperator, "sites:read", http.HandlerFunc(s.handleSiteActivity)))
	})
}

const (
	activityDefault = 50
	activityMax     = 200
)

// oneNumber reads a query value that must appear at most once and be a whole
// number in [min, max]. present is false when it is absent.
func oneNumber(q map[string][]string, name string, min, max int64) (n int64, present, ok bool) {
	v, has := q[name]
	if !has {
		return 0, false, true
	}
	if len(v) != 1 || v[0] == "" || len(v[0]) > 19 {
		return 0, true, false
	}
	for _, c := range v[0] {
		if c < '0' || c > '9' {
			return 0, true, false
		}
	}
	n, err := strconv.ParseInt(v[0], 10, 64)
	if err != nil || n < min || n > max {
		return 0, true, false
	}
	return n, true, true
}

func (s *Server) handleSiteActivity(w http.ResponseWriter, r *http.Request) {
	d := r.PathValue("domain")
	if validate.Domain(d) != nil {
		writeError(w, http.StatusNotFound, "no such site")
		return
	}
	q := r.URL.Query()
	limit, has, ok := oneNumber(q, "limit", 1, activityMax)
	if !ok {
		writeError(w, http.StatusBadRequest, "limit must be a number from 1 to "+strconv.Itoa(activityMax))
		return
	}
	if !has {
		limit = activityDefault
	}
	before, _, ok := oneNumber(q, "before", 1, 1<<62)
	if !ok {
		writeError(w, http.StatusBadRequest, "before must be a sequence number")
		return
	}
	list, err := s.cfg.DB.AuditForSite(r.Context(), d, before, int(limit))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	type row struct {
		Seq    int64  `json:"seq"`
		TS     int64  `json:"ts"`
		Actor  string `json:"actor"`
		Action string `json:"action"`
		Text   string `json:"text"`
		Result string `json:"result"`
	}
	out := make([]row, 0, len(list))
	for _, e := range list {
		out = append(out, row{e.Seq, e.TS, e.Actor, e.Action, activityText(e.Action), e.Result})
	}
	res := map[string]any{"entries": out}
	if len(out) == int(limit) {
		res["next"] = out[len(out)-1].Seq
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, res)
}

// activityWords says what an audit action did, in plain words. Site changes
// recorded by scopeServe are named "site.METHOD:rest of the route".
var activityWords = map[string]string{
	"deploy.run":        "Deployed a new release",
	"deploy.auto":       "Deployed after a push",
	"release.run":       "Ran a release command (migration or cache)",
	"release.switch":    "Switched to a prepared release",
	"wordpress.install": "Installed WordPress",
	"wordpress.update":  "Updated WordPress",
	"wordpress.verify":  "Checked the WordPress files",
	"wordpress.plugins": "Checked the WordPress plugins",
	"site.scan":         "Scanned for malware",
	"wp.change":         "Changed WordPress (plugin, theme, user or setting)",
	"wp.clone":          "Cloned the site",
	"wp.snapshot":       "Took a snapshot",
	"tls.issue":         "Requested a certificate",
	"backup.create":     "Backed up the site",
	"backup.verify":     "Checked a backup",
	"backup.restore":    "Restored a backup",
	"remote.push":       "Copied a backup off the server",
	"webhook.set":       "Turned on deploy on push",
	"webhook.clear":     "Turned off deploy on push",
	"env.set":           "Set an environment variable",
	"env.delete":        "Removed an environment variable",
	"env.reveal":        "Revealed an environment variable",

	"site.DELETE:":             "Removed the site",
	"site.POST:options":        "Changed PHP and isolation settings",
	"site.POST:wpcron":         "Changed how WordPress cron runs",
	"site.POST:codemode":       "Changed the code mode",
	"site.POST:isolate":        "Took the site offline (isolated)",
	"site.POST:unisolate":      "Brought the site back online",
	"site.POST:rotate":         "Changed the database password and keys",
	"site.POST:hosts":          "Changed other names and redirects",
	"site.POST:deploy-key":     "Made a deploy key",
	"site.POST:rollback":       "Rolled back to an earlier release",
	"site.POST:app/restart":    "Restarted the app",
	"site.POST:wp/change":      "Changed WordPress (plugin, theme, user or setting)",
	"site.POST:wp/login":       "Opened a one-time WordPress login",
	"site.POST:tasks":          "Saved a scheduled task",
	"site.DELETE:tasks/{id}":   "Removed a scheduled task",
	"site.POST:tasks/{id}/run": "Ran a scheduled task",
	"site.POST:files/read":     "Opened a file",
	"site.POST:files/write":    "Saved a file",
	"site.POST:files/upload":   "Uploaded a file",
	"site.POST:files/mkdir":    "Made a folder",
	"site.POST:files/delete":   "Deleted files",
	"site.POST:files/rename":   "Renamed a file",
	"site.POST:files/copy":     "Copied files",
	"site.POST:files/chmod":    "Changed file permissions",
	"site.POST:files/zip":      "Made a zip file",
	"site.POST:files/extract":  "Extracted an archive",
}

func activityText(action string) string {
	if t, ok := activityWords[action]; ok {
		return t
	}
	if rest, ok := strings.CutPrefix(action, "site."); ok {
		if m, r, ok := strings.Cut(rest, ":"); ok && r != "" {
			verb := "Changed"
			if m == "DELETE" {
				verb = "Removed"
			}
			return verb + " " + strings.ReplaceAll(r, "/", " ")
		}
	}
	return action
}
