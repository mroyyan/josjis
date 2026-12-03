package web

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"

	"josjis/internal/store"
	"josjis/internal/validate"
)

// Staging for static, PHP and app sites (docs/staging-generic-design.md). The
// copy, the push and the undo are background tasks on the agent
// (site.stage, site.push, site.push.undo); this file maps the routes to them and
// does the one thing only the panel can: the environment lives sealed in the
// panel's database, so the panel hands the agent the variables to copy or push
// and, when the task has succeeded, records them for the site they went to.
//
//   - A copy: the panel decrypts the live variables, leaves out those marked
//     live-only (or takes the replacement the caller typed), and the agent writes
//     the copy's environment file, with the new database connection in it. The
//     task's answer carries the copy's variables; they are sealed and stored for
//     the new site, and the password of the copy is kept out of the task's
//     result: the administrator who asked reads it once.
//   - A push: only ticked variables are taken from staging, over the live ones.
//     The live variables as they were are kept, sealed, so an undo can put the
//     panel's record back with the agent's file.

const stageEnvUndoKey = "stage-env-undo:"

type stageRequest struct {
	Target   string `json:"target"`
	Database *struct {
		Engine string `json:"engine"`
		Name   string `json:"name"`
	} `json:"database"`
	DBVars struct {
		Name     string `json:"name"`
		User     string `json:"user"`
		Password string `json:"password"`
		URL      string `json:"url"`
	} `json:"db_vars"`
	LiveOnly    []string          `json:"live_only"`
	Replace     map[string]string `json:"replace"`
	Unprotected bool              `json:"unprotected"`
}

type pushRequest struct {
	Files    bool     `json:"files"`
	Keep     []string `json:"keep"`
	Env      []string `json:"env"`
	Database string   `json:"database"`
	// SchemaToken is the token of the schema plan shown (GET .../push/schema);
	// a "schema" push carries it and runs only that plan.
	SchemaToken string `json:"schema_token"`
}

var schemaTokenRe = regexp.MustCompile(`^[0-9a-f]{64}$`)

type undoRequest struct {
	Database bool   `json:"database"`
	Confirm  string `json:"confirm"`
}

// stageSite is the part of a site's record the staging pages need.
type stageSite struct {
	Domain    string `json:"domain"`
	Kind      string `json:"kind"`
	Runtime   string `json:"runtime"`
	StagingOf string `json:"staging_of"`
	Isolated  bool   `json:"isolated"`
	StageDB   *struct {
		Engine  string            `json:"engine"`
		Live    string            `json:"live"`
		Staging string            `json:"staging"`
		Vars    map[string]string `json:"vars"`
	} `json:"stage_db"`
	StageLiveOnly []string        `json:"stage_live_only"`
	LastPush      json.RawMessage `json:"last_push"`
	Maintenance   bool            `json:"maintenance"`
	// Releases says a PHP site is in release mode: it takes builds from CI.
	Releases bool `json:"releases"`
}

func (st stageSite) locked() map[string]string {
	out := map[string]string{}
	for _, n := range st.StageLiveOnly {
		out[n] = "live-only"
	}
	if st.StageDB != nil {
		for _, n := range st.StageDB.Vars {
			if n != "" {
				out[n] = "database"
			}
		}
	}
	return out
}

func (s *Server) stageSites(r *http.Request, ag Agent) ([]stageSite, error) {
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	res, err := ag.Do(ctx, "site.list", nil, actorOf(r), sessionFrom(r).ReauthAt)
	if err != nil {
		return nil, err
	}
	var out struct {
		Sites []stageSite `json:"sites"`
	}
	if err := json.Unmarshal(res, &out); err != nil {
		return nil, err
	}
	return out.Sites, nil
}

func findStageSite(list []stageSite, domain string) (stageSite, bool) {
	for _, s := range list {
		if s.Domain == domain {
			return s, true
		}
	}
	return stageSite{}, false
}

// envMap decrypts a site's variables.
func (s *Server) envMap(ctx context.Context, key string) (map[string]string, error) {
	vars, err := s.cfg.DB.EnvVars(ctx, key)
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(vars))
	for _, v := range vars {
		b, err := s.cfg.Box.Open(v.Sealed, envContext(key, v.Name))
		if err != nil {
			return nil, err
		}
		out[v.Name] = string(b)
	}
	return out, nil
}

// envPut seals and stores variables for a site.
func (s *Server) envPut(ctx context.Context, key string, vars map[string]string) error {
	for name, val := range vars {
		if validate.EnvName(name) != nil || validate.EnvValue(val) != nil {
			continue
		}
		sealed, err := s.cfg.Box.Seal([]byte(val), envContext(key, name))
		if err != nil {
			return err
		}
		if err := s.cfg.DB.SetEnvVar(ctx, key, name, sealed); err != nil {
			return err
		}
	}
	return nil
}

// envReplace makes the panel's variables for a site exactly vars.
func (s *Server) envReplace(ctx context.Context, key string, vars map[string]string) error {
	cur, err := s.cfg.DB.EnvVars(ctx, key)
	if err != nil {
		return err
	}
	for _, v := range cur {
		if _, keep := vars[v.Name]; !keep {
			if _, err := s.cfg.DB.DeleteEnvVar(ctx, key, v.Name); err != nil {
				return err
			}
		}
	}
	return s.envPut(ctx, key, vars)
}

func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// ---- the plan --------------------------------------------------------------------

// handleStagePlan describes what the Staging tab can do for a site: for a live
// site, the variables (names only, and whether one mentions the site's own
// address), its copies and the last push; for a staging copy, how each variable
// differs from the live site's and which ones can never be pushed. Values never
// leave the panel.
func (s *Server) handleStagePlan(w http.ResponseWriter, r *http.Request) {
	d, ok := s.deploySite(w, r)
	if !ok {
		return
	}
	ag, ok := s.agentFor(w, r)
	if !ok {
		return
	}
	list, err := s.stageSites(r, ag)
	if err != nil {
		writeError(w, http.StatusBadGateway, "the agent could not list the sites")
		return
	}
	me, found := findStageSite(list, d)
	if !found {
		writeError(w, http.StatusNotFound, "no such site")
		return
	}
	eligible := (me.Kind == "static" || me.Kind == "php" || me.Kind == "app") && !me.Isolated
	out := map[string]any{"domain": d, "kind": me.Kind, "runtime": me.Runtime, "eligible": eligible, "isolated": me.Isolated, "maintenance": me.Maintenance}
	mine, err := s.envMap(r.Context(), s.scoped(r, d))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	type row struct {
		Name      string `json:"name"`
		HasDomain bool   `json:"has_domain,omitempty"`
		InStaging bool   `json:"in_staging,omitempty"`
		InLive    bool   `json:"in_live,omitempty"`
		Status    string `json:"status,omitempty"`
		Locked    string `json:"locked,omitempty"`
	}
	rows := []row{}
	if me.StagingOf == "" {
		out["role"] = "live"
		for _, n := range sortedKeys(mine) {
			rows = append(rows, row{Name: n, HasDomain: strings.Contains(mine[n], d)})
		}
		copies := []map[string]any{}
		for _, c := range list {
			if c.StagingOf == d {
				copies = append(copies, map[string]any{"domain": c.Domain, "database": c.StageDB != nil})
			}
		}
		out["copies"] = copies
		if len(me.LastPush) > 0 && string(me.LastPush) != "null" {
			out["last_push"] = me.LastPush
		}
	} else {
		out["role"] = "staging"
		out["live"] = me.StagingOf
		out["database"] = me.StageDB
		live, err := s.envMap(r.Context(), s.scoped(r, me.StagingOf))
		if err != nil {
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		lk := me.locked()
		names := map[string]bool{}
		for n := range mine {
			names[n] = true
		}
		for n := range live {
			names[n] = true
		}
		all := make([]string, 0, len(names))
		for n := range names {
			all = append(all, n)
		}
		sort.Strings(all)
		for _, n := range all {
			rw := row{Name: n, Locked: lk[n]}
			mv, inS := mine[n]
			lv, inL := live[n]
			rw.InStaging, rw.InLive = inS, inL
			switch {
			case inS && !inL:
				rw.Status = "new"
			case inS && mv != lv:
				rw.Status = "changed"
			case inS:
				rw.Status = "same"
			default:
				rw.Status = "live only"
			}
			rows = append(rows, rw)
		}
		if lsite, ok := findStageSite(list, me.StagingOf); ok {
			out["live_maintenance"] = lsite.Maintenance
			if len(lsite.LastPush) > 0 && string(lsite.LastPush) != "null" {
				out["last_push"] = lsite.LastPush
			}
		}
	}
	out["vars"] = rows
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleStagePairs(w http.ResponseWriter, r *http.Request) {
	if res, ok := s.callAgent(w, r, "site.pairs", nil); ok {
		writeRaw(w, res)
	}
}

// ---- the copy --------------------------------------------------------------------

func (s *Server) handleStage(w http.ResponseWriter, r *http.Request) {
	d, ok := s.deploySite(w, r)
	if !ok {
		return
	}
	var req stageRequest
	if !decodeLimit(w, r, &req, 256*1024) {
		return
	}
	if validate.Domain(req.Target) != nil || req.Target == d {
		writeError(w, http.StatusBadRequest, "give a different, valid domain for the copy")
		return
	}
	if len(req.LiveOnly) > maxEnvPerSite || len(req.Replace) > maxEnvPerSite {
		writeError(w, http.StatusBadRequest, "too many variables")
		return
	}
	for _, n := range req.LiveOnly {
		if validate.EnvName(n) != nil {
			writeError(w, http.StatusBadRequest, "a live-only name is not valid")
			return
		}
	}
	for n, v := range req.Replace {
		if validate.EnvName(n) != nil || validate.EnvValue(v) != nil {
			writeError(w, http.StatusBadRequest, "a replacement is not valid")
			return
		}
	}
	ctx := r.Context()
	liveKey, stgKey := s.scoped(r, d), s.scoped(r, req.Target)
	live, err := s.envMap(ctx, liveKey)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	liveOnly := map[string]bool{}
	for _, n := range req.LiveOnly {
		if _, ok := live[n]; !ok {
			writeError(w, http.StatusBadRequest, n+" is not a variable of this site")
			return
		}
		liveOnly[n] = true
	}
	for n := range req.Replace {
		if _, ok := live[n]; !ok {
			writeError(w, http.StatusBadRequest, n+" is not a variable of this site")
			return
		}
	}
	vars := map[string]string{}
	for n, v := range live {
		rep, replaced := req.Replace[n]
		switch {
		case replaced:
			vars[n] = rep
		case liveOnly[n]:
			// left out: the copy gets no value
		default:
			vars[n] = v
		}
	}
	params := map[string]any{"domain": d, "target": req.Target, "vars": vars, "live_only": nonNilStrings(req.LiveOnly), "unprotected": req.Unprotected}
	if req.Database != nil {
		params["database"] = map[string]string{"engine": req.Database.Engine, "name": req.Database.Name}
		params["db_vars"] = req.DBVars
	}
	after := func(out json.RawMessage) (json.RawMessage, json.RawMessage, string) {
		var res map[string]any
		if json.Unmarshal(out, &res) != nil {
			return out, nil, "the copy was made, but the agent's answer could not be read; its environment was not recorded"
		}
		env := map[string]string{}
		if m, ok := res["env"].(map[string]any); ok {
			for k, v := range m {
				if sv, ok := v.(string); ok {
					env[k] = sv
				}
			}
		}
		delete(res, "env")
		res["env_count"] = len(env)
		var secret json.RawMessage
		if pw, ok := res["password"].(string); ok && pw != "" {
			secret, _ = json.Marshal(map[string]string{"user": "staging", "password": pw})
		}
		delete(res, "password")
		clean, _ := json.Marshal(res)
		bg := context.Background()
		var perr error
		// The agent made the site new (it refuses a name that exists), so any variables the
		// panel still holds under this name belong to a site that was removed: they go.
		for i := 0; i < 3; i++ {
			if perr = s.envReplace(bg, stgKey, env); perr == nil {
				break
			}
		}
		if perr != nil {
			return clean, secret, "the copy " + req.Target + " was made, but its environment could not be recorded in the panel; set its variables again on its Environment page"
		}
		return clean, secret, ""
	}
	s.startAgentJobWith(w, r, "site.stage", d, params, req.Target, true, 41*time.Minute, after)
}

func nonNilStrings(l []string) []string {
	if l == nil {
		return []string{}
	}
	return l
}

// ---- the push --------------------------------------------------------------------

func (s *Server) handlePush(w http.ResponseWriter, r *http.Request) {
	d, ok := s.deploySite(w, r)
	if !ok {
		return
	}
	var req pushRequest
	if !decodeLimit(w, r, &req, 64*1024) {
		return
	}
	if req.Database != "" && req.Database != "replace" && req.Database != "schema" {
		writeError(w, http.StatusBadRequest, "the database mode must be replace or schema")
		return
	}
	if (req.Database == "schema") != (req.SchemaToken != "") || (req.SchemaToken != "" && !schemaTokenRe.MatchString(req.SchemaToken)) {
		writeError(w, http.StatusBadRequest, "a schema-only push needs the token of the plan it was shown")
		return
	}
	if !req.Files && len(req.Env) == 0 && req.Database == "" {
		writeError(w, http.StatusBadRequest, "choose what to push: files, environment or database")
		return
	}
	if len(req.Env) > maxEnvPerSite || len(req.Keep) > 10 {
		writeError(w, http.StatusBadRequest, "too many variables or kept paths")
		return
	}
	for _, n := range req.Env {
		if validate.EnvName(n) != nil {
			writeError(w, http.StatusBadRequest, "a variable name is not valid")
			return
		}
	}
	ag, ok := s.agentFor(w, r)
	if !ok {
		return
	}
	list, err := s.stageSites(r, ag)
	if err != nil {
		writeError(w, http.StatusBadGateway, "the agent could not list the sites")
		return
	}
	stg, found := findStageSite(list, d)
	if !found || stg.StagingOf == "" {
		writeError(w, http.StatusBadRequest, d+" is not recorded as the staging copy of another site")
		return
	}
	params := map[string]any{"domain": d, "files": req.Files, "keep": nonNilStrings(req.Keep), "database": req.Database}
	if req.Database == "schema" {
		params["schema_token"] = req.SchemaToken
	}
	var after jobAfter
	detail := ""
	for _, p := range []struct {
		on   bool
		name string
	}{{req.Files, "files"}, {len(req.Env) > 0, "environment"}, {req.Database == "replace", "database"}, {req.Database == "schema", "database structure"}} {
		if p.on {
			detail += p.name + " "
		}
	}
	detail = strings.TrimSpace(detail)
	if len(req.Env) > 0 {
		ctx := r.Context()
		liveKey := s.scoped(r, stg.StagingOf)
		mine, err1 := s.envMap(ctx, s.scoped(r, d))
		live, err2 := s.envMap(ctx, liveKey)
		if err1 != nil || err2 != nil {
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		lk := stg.locked()
		merged := make(map[string]string, len(live))
		for n, v := range live {
			merged[n] = v
		}
		taken := map[string]string{}
		for _, n := range req.Env {
			if why := lk[n]; why != "" {
				writeError(w, http.StatusBadRequest, n+" is "+why+" and is never pushed")
				return
			}
			v, ok := mine[n]
			if !ok {
				writeError(w, http.StatusBadRequest, n+" is not a variable of the staging site")
				return
			}
			merged[n], taken[n] = v, v
		}
		params["env"], params["env_names"] = merged, req.Env
		after = func(out json.RawMessage) (json.RawMessage, json.RawMessage, string) {
			bg := context.Background()
			// What the panel held for the live site goes aside, so an undo can put it back.
			if snap, err := json.Marshal(live); err == nil {
				if sealed, err := s.cfg.Box.Seal(snap, stageEnvUndoKey+liveKey); err == nil {
					_ = s.cfg.DB.SetSetting(bg, stageEnvUndoKey+liveKey, sealed)
				}
			}
			var perr error
			for i := 0; i < 3; i++ {
				if perr = s.envPut(bg, liveKey, taken); perr == nil {
					break
				}
			}
			if perr != nil {
				return out, nil, "the push worked, but the live site's variables could not be recorded in the panel; check its Environment page"
			}
			return out, nil, ""
		}
	}
	s.startAgentJobWith(w, r, "site.push", d, params, detail, true, 56*time.Minute, after)
}

// handlePushSchema shows what a schema-only push from this staging site would
// add to the live database, the statements, what it refuses, and the token a
// push must carry. It only reads.
func (s *Server) handlePushSchema(w http.ResponseWriter, r *http.Request) {
	d, ok := s.deploySite(w, r)
	if !ok {
		return
	}
	if res, ok := s.callAgent(w, r, "site.push.plan", map[string]string{"domain": d}); ok {
		w.Header().Set("Cache-Control", "no-store")
		writeRaw(w, res)
	}
}

// ---- the undo --------------------------------------------------------------------

func (s *Server) handlePushUndo(w http.ResponseWriter, r *http.Request) {
	d, ok := s.deploySite(w, r)
	if !ok {
		return
	}
	var req undoRequest
	if !decodeLimit(w, r, &req, 4096) {
		return
	}
	if req.Database && req.Confirm != d {
		writeError(w, http.StatusBadRequest, "type the site's name to confirm that the database goes back and later data is lost")
		return
	}
	if !req.Database && req.Confirm != "" {
		writeError(w, http.StatusBadRequest, "a confirmation is for restoring the database")
		return
	}
	liveKey := s.scoped(r, d)
	detail := "code and environment"
	if req.Database {
		detail = "with the database"
	}
	after := func(out json.RawMessage) (json.RawMessage, json.RawMessage, string) {
		var res struct {
			Env bool `json:"env"`
		}
		if json.Unmarshal(out, &res) != nil || !res.Env {
			return out, nil, ""
		}
		bg := context.Background()
		sealed, err := s.cfg.DB.GetSetting(bg, stageEnvUndoKey+liveKey)
		if err != nil {
			return out, nil, "the environment file is back, but the panel has no record of the old variables; check the site's Environment page"
		}
		plain, err := s.cfg.Box.Open(sealed, stageEnvUndoKey+liveKey)
		var old map[string]string
		if err != nil || json.Unmarshal(plain, &old) != nil {
			return out, nil, "the environment file is back, but the panel's record of the old variables could not be read; check the site's Environment page"
		}
		if err := s.envReplace(bg, liveKey, old); err != nil {
			return out, nil, "the environment file is back, but the panel's variables could not be restored; check the site's Environment page"
		}
		_ = s.cfg.DB.DeleteSetting(bg, stageEnvUndoKey+liveKey)
		return out, nil, ""
	}
	s.startAgentJobWith(w, r, "site.push.undo", d, map[string]any{"domain": d, "database": req.Database, "confirm": req.Confirm}, detail, true, 41*time.Minute, after)
}

// handleStageLink records that this site is the staging copy of another one (or,
// with an empty live, forgets it), with the database pair and the variables that
// hold its connection.
func (s *Server) handleStageLink(w http.ResponseWriter, r *http.Request) {
	d, ok := s.deploySite(w, r)
	if !ok {
		return
	}
	var req struct {
		Live     string `json:"live"`
		Database *struct {
			Engine  string `json:"engine"`
			Live    string `json:"live"`
			Staging string `json:"staging"`
		} `json:"database"`
		DBVars   map[string]string `json:"db_vars"`
		LiveOnly []string          `json:"live_only"`
	}
	if !decodeLimit(w, r, &req, 16*1024) {
		return
	}
	if req.Live != "" && validate.Domain(req.Live) != nil {
		writeError(w, http.StatusBadRequest, "the live domain is not valid")
		return
	}
	params := map[string]any{"domain": d, "live": req.Live, "live_only": nonNilStrings(req.LiveOnly)}
	if req.Database != nil {
		params["database"] = req.Database
	}
	if len(req.DBVars) > 0 {
		params["db_vars"] = req.DBVars
	}
	if res, ok := s.callAgent(w, r, "site.link", params); ok {
		writeRaw(w, res)
	}
}

func init() {
	extraRoutes = append(extraRoutes, func(s *Server, mux *http.ServeMux) {
		mux.Handle("GET /api/v1/stage/pairs", s.api(store.RoleOperator, "sites:read", http.HandlerFunc(s.handleStagePairs)))
		mux.Handle("GET /api/v1/sites/{domain}/stage/plan", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleStagePlan)))
		mux.Handle("POST /api/v1/sites/{domain}/stage", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleStage)))
		mux.Handle("POST /api/v1/sites/{domain}/push", s.authed(store.RoleAdmin, http.HandlerFunc(s.handlePush)))
		mux.Handle("GET /api/v1/sites/{domain}/push/schema", s.authed(store.RoleAdmin, http.HandlerFunc(s.handlePushSchema)))
		mux.Handle("POST /api/v1/sites/{domain}/push/undo", s.authed(store.RoleAdmin, http.HandlerFunc(s.handlePushUndo)))
		mux.Handle("POST /api/v1/sites/{domain}/stage/link", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleStageLink)))
		mux.HandleFunc("GET /sites/{domain}/staging", func(w http.ResponseWriter, r *http.Request) { s.serveHTML(w, r, "staging.html") })
	})
	for _, a := range []string{"site.stage", "site.push", "site.push.undo"} {
		siteJobActions[a] = true
	}
	activityWords["site.stage"] = "Made a staging copy of this site"
	activityWords["site.push"] = "Pushed a staging site to its live site"
	activityWords["site.push.undo"] = "Undid the last push to this site"
	activityWords["site.link"] = "Linked or unlinked a staging pair"
}
