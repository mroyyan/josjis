package actions

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"josjis/internal/validate"
)

// Per-branch previews (docs/artifact-deploy-design.md).
//
// A preview is a staging-style copy of a live static site or app, built from one
// branch: it is made with site.stage (own domain, own user and port, scheduled
// tasks off, outgoing mail blocked, hidden from search engines, protected by a
// password, an environment of its own that starts empty and no database), and
// then the branch's build is deployed into the copy, never into the live site.
// The build comes from an artifact the live site is waiting for (tagged with the
// branch) or from the live site's own Git repository (never a repository a
// caller names, so a fork cannot be previewed). Previews are named
// <branch-slug>.<preview domain>; the preview domain is set once by an
// administrator and needs a wildcard DNS record. Only Caddy: it gets a
// certificate for each name by itself.
//
// Creation is a human decision (administrator, fresh second factor). Removal by
// hand is too; removal by a deleted branch (webhook) or by age (the panel's
// scheduler) is operator level, and can only remove what is recorded here.

const previewPath = "/var/lib/josjis-agent/previews.json"

const (
	previewDefaultMax  = 3
	previewMaxMax      = 10
	previewDefaultDays = 7
	previewMaxDays     = 30
	// A running app preview is counted as this much memory, and the server keeps
	// this much for everything else.
	previewAppKiB     = 96 * 1024
	previewReserveKiB = 192 * 1024
)

// PreviewRec is one preview.
type PreviewRec struct {
	Live    string `json:"live"`
	Branch  string `json:"branch"`
	Source  string `json:"source"` // "artifact" or "git"
	SHA     string `json:"sha256,omitempty"`
	Created int64  `json:"created"`
	Updated int64  `json:"updated"`
	Expires int64  `json:"expires"`
}

type previewState struct {
	Domain string                `json:"domain"`
	Max    int                   `json:"max"`
	Days   int                   `json:"days"`
	Items  map[string]PreviewRec `json:"items"`
}

var (
	previewMu       sync.Mutex // the state file
	previewCreateMu sync.Mutex // one preview is made at a time
)

func loadPreviews(env *Env) (previewState, error) {
	st := previewState{Items: map[string]PreviewRec{}}
	b, err := env.Files.ReadFile(previewPath)
	if errors.Is(err, os.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return st, err
	}
	if err := json.Unmarshal(b, &st); err != nil {
		return st, err
	}
	if st.Items == nil {
		st.Items = map[string]PreviewRec{}
	}
	return st, nil
}

func savePreviews(env *Env, st previewState) error {
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	return env.Files.WriteAtomic(previewPath, b, 0o600)
}

// previewCaddy refuses with a clear message when the web server is not Caddy.
func previewCaddy(ctx context.Context, env *Env) error {
	ws, err := activeServer(ctx, env)
	if err != nil {
		return err
	}
	if ws.ID() != "caddy" {
		return invalid("Per-branch previews need Caddy as the web server, and this server uses %s. Caddy gets a certificate for each preview address by itself; Nginx and Apache would need a DNS-01 wildcard certificate, which needs a DNS provider's credentials that the panel does not hold. Switch the web server to Caddy (Settings, Web server) or do without previews.", ws.ID())
	}
	return nil
}

var slugBad = regexp.MustCompile(`[^a-z0-9]+`)

// previewSlug turns a branch name into a DNS label: lower-case letters, digits
// and single dashes, at most 40 characters. A name that had to be changed gets
// six characters of its hash, so "feature/x" and "feature-x" never collide.
func previewSlug(branch string) string {
	s := strings.Trim(slugBad.ReplaceAllString(strings.ToLower(branch), "-"), "-")
	if len(s) > 40 {
		s = strings.Trim(s[:40], "-")
	}
	if s == "" {
		s = "branch"
	}
	if s != branch {
		sum := sha256.Sum256([]byte(branch))
		s += "-" + hex.EncodeToString(sum[:])[:6]
	}
	return s
}

// previewName picks the address of the preview of a branch of a live site: the
// plain slug unless another site's preview already has it.
func previewName(st previewState, live, branch string) string {
	name := previewSlug(branch) + "." + st.Domain
	if rec, taken := st.Items[name]; taken && (rec.Live != live || rec.Branch != branch) {
		sum := sha256.Sum256([]byte(live + "\x00" + branch))
		base := strings.Split(name, ".")[0]
		if len(base) > 50 {
			base = strings.Trim(base[:50], "-")
		}
		name = base + "-" + hex.EncodeToString(sum[:])[:6] + "." + st.Domain
	}
	return name
}

// previewBudget decides whether one more preview of this kind may be made. The
// number is capped by the administrator's setting; an app also needs memory.
func previewBudget(env *Env, st previewState, kind string) error {
	max := st.Max
	if max <= 0 {
		max = previewDefaultMax
	}
	if len(st.Items) >= max {
		return invalid("%d previews already exist, the limit you set; remove one (or let it expire) first", len(st.Items))
	}
	if kind == "app" {
		if b, err := env.Proc.ReadFile("/proc/meminfo"); err == nil {
			if avail := parseMeminfo(b)["MemAvailable"]; avail > 0 {
				if avail < previewReserveKiB+previewAppKiB {
					return invalid("this server has about %d MB of free memory; an app preview needs about %d MB and the server keeps %d MB for everything else", avail/1024, previewAppKiB/1024, previewReserveKiB/1024)
				}
			}
		}
	}
	return nil
}

// previewAppRoom says how many more app previews the free memory allows.
func previewAppRoom(env *Env) (int64, bool) {
	b, err := env.Proc.ReadFile("/proc/meminfo")
	if err != nil {
		return 0, false
	}
	avail := parseMeminfo(b)["MemAvailable"]
	if avail <= 0 {
		return 0, false
	}
	if avail < previewReserveKiB {
		return 0, true
	}
	return (avail - previewReserveKiB) / previewAppKiB, true
}

// previewRepo finds the repository a live site is deployed from: the one set for
// auto-deploy, else the one its current release came from. There is no way to
// name another, so a fork's code cannot be previewed.
func previewRepo(env *Env, live string) (repo, dir string, err error) {
	autoDeployMu.Lock()
	m, lerr := loadAutoDeploy(env)
	autoDeployMu.Unlock()
	if lerr == nil {
		if a, ok := m[live]; ok && a.Repo != "" {
			return a.Repo, a.Dir, nil
		}
	}
	if cur, rerr := env.Files.Readlink(webRoot + "/" + live + "/current"); rerr == nil {
		if mm := releaseLinkRe.FindStringSubmatch(cur); mm != nil {
			if b, rerr := env.Files.ReadFile(webRoot + "/" + live + "/releases/" + mm[1] + ".json"); rerr == nil {
				var meta ReleaseMeta
				if json.Unmarshal(b, &meta) == nil && meta.Repo != "" && validate.RepoURL(meta.Repo) == nil {
					return meta.Repo, meta.Dir, nil
				}
			}
		}
	}
	return "", "", invalid("%s has not been deployed from Git and has no auto-deploy, so its repository is not known; deploy it from Git once, or offer the branch as an artifact", live)
}

// removePreviewSite takes a preview's site away: its config, its user and
// service, its scheduled tasks and its folder.
func removePreviewSite(ctx context.Context, env *Env, domain string) {
	rm, _ := json.Marshal(map[string]string{"domain": domain})
	_, _ = SiteRemove.Run(ctx, env, rm)
	removeCronJobs(ctx, env, domain)
	_ = env.Files.RemoveAll(webRoot + "/" + domain)
	_ = env.Files.RemoveAll(webRoot + "/.stage-" + domain)
}

// dropPreviews removes the recorded previews that match, and their sites.
func dropPreviews(ctx context.Context, env *Env, match func(domain string, r PreviewRec) bool) ([]string, error) {
	previewMu.Lock()
	defer previewMu.Unlock()
	st, err := loadPreviews(env)
	if err != nil {
		return nil, &Error{Code: CodeFailed, Message: "the preview list could not be read"}
	}
	var gone []string
	for d, r := range st.Items {
		if match(d, r) {
			gone = append(gone, d)
		}
	}
	sort.Strings(gone)
	for _, d := range gone {
		removePreviewSite(ctx, env, d)
		delete(st.Items, d)
	}
	if len(gone) > 0 {
		if err := savePreviews(env, st); err != nil {
			return gone, &Error{Code: CodeFailed, Message: "the preview list could not be saved"}
		}
	}
	return gone, nil
}

// ---- preview.config -------------------------------------------------------------

type previewParams struct {
	Domain  string `json:"domain"`
	Branch  string `json:"branch"`
	SHA256  string `json:"sha256"`
	Preview string `json:"preview"`
	Max     int    `json:"max"`
	Days    int    `json:"days"`
}

// PreviewConfig sets the preview domain (a name whose subdomains all point at
// this server), the most previews that may exist at once and how many days a
// preview lives. An empty domain turns previews off (only when none exist).
var PreviewConfig = &Def{
	Name: "preview.config", MinRole: RoleAdmin, Sensitive: true, Timeout: 30 * time.Second, Target: func(json.RawMessage) string { return "" },
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p previewParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if p.Branch != "" || p.SHA256 != "" || p.Preview != "" {
			return nil, invalid("unexpected field")
		}
		previewMu.Lock()
		defer previewMu.Unlock()
		st, err := loadPreviews(env)
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the preview settings could not be read"}
		}
		if p.Domain == "" {
			if p.Max != 0 || p.Days != 0 {
				return nil, invalid("unexpected field")
			}
			if len(st.Items) > 0 {
				return nil, invalid("%d previews still exist; remove them first", len(st.Items))
			}
			st.Domain, st.Max, st.Days = "", 0, 0
		} else {
			if err := previewCaddy(ctx, env); err != nil {
				return nil, err
			}
			if validate.Domain(p.Domain) != nil || !strings.Contains(p.Domain, ".") || len(p.Domain) > 150 {
				return nil, invalid("the preview domain is not valid")
			}
			if st.Domain != "" && st.Domain != p.Domain && len(st.Items) > 0 {
				return nil, invalid("%d previews exist under %s; remove them before changing the domain", len(st.Items), st.Domain)
			}
			sitesMu.Lock()
			list, _ := loadSites(env)
			sitesMu.Unlock()
			for _, s := range list {
				if s.Domain == p.Domain || strings.HasSuffix(s.Domain, "."+p.Domain) && st.Items[s.Domain].Live == "" {
					return nil, invalid("%s is a site (or holds sites) of this server; choose a name that is used for previews only, such as preview.%s", s.Domain, s.Domain)
				}
			}
			if p.Max == 0 {
				p.Max = previewDefaultMax
			}
			if p.Days == 0 {
				p.Days = previewDefaultDays
			}
			if p.Max < 1 || p.Max > previewMaxMax || p.Days < 1 || p.Days > previewMaxDays {
				return nil, invalid("previews at once: 1 to %d; days they live: 1 to %d", previewMaxMax, previewMaxDays)
			}
			st.Domain, st.Max, st.Days = p.Domain, p.Max, p.Days
		}
		if err := savePreviews(env, st); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the preview settings could not be saved"}
		}
		return map[string]any{"domain": st.Domain, "max": st.Max, "days": st.Days}, nil
	},
}

// ---- preview.status -------------------------------------------------------------

// PreviewStatus shows the settings, whether this server can make previews and
// the previews (of one live site, or all).
var PreviewStatus = &Def{
	Name: "preview.status", MinRole: RoleOperator, Timeout: 15 * time.Second, Target: func(raw json.RawMessage) string {
		var p struct {
			Domain string `json:"domain"`
		}
		if json.Unmarshal(raw, &p) != nil || validate.Domain(p.Domain) != nil {
			return ""
		}
		return p.Domain
	},
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p previewParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if p.Branch != "" || p.SHA256 != "" || p.Preview != "" || p.Max != 0 || p.Days != 0 || (p.Domain != "" && validate.Domain(p.Domain) != nil) {
			return nil, invalid("give nothing, or the live site's domain")
		}
		previewMu.Lock()
		st, err := loadPreviews(env)
		previewMu.Unlock()
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the preview settings could not be read"}
		}
		out := map[string]any{"configured": st.Domain != "", "domain": st.Domain, "max": st.Max, "days": st.Days}
		if st.Domain == "" {
			out["max"], out["days"] = previewDefaultMax, previewDefaultDays
		}
		if err := previewCaddy(ctx, env); err != nil {
			out["caddy"] = false
			if e, ok := err.(*Error); ok {
				out["caddy_note"] = e.Message
			}
		} else {
			out["caddy"] = true
		}
		if room, ok := previewAppRoom(env); ok {
			out["app_room"] = room
		}
		rows := []map[string]any{}
		for d, r := range st.Items {
			if p.Domain != "" && r.Live != p.Domain {
				continue
			}
			rows = append(rows, map[string]any{"domain": d, "live": r.Live, "branch": r.Branch, "source": r.Source, "sha256": r.SHA, "created": r.Created, "updated": r.Updated, "expires": r.Expires, "url": "https://" + d})
		}
		sort.Slice(rows, func(i, j int) bool { return rows[i]["domain"].(string) < rows[j]["domain"].(string) })
		out["previews"] = rows
		return out, nil
	},
}

// ---- preview.create -------------------------------------------------------------

// PreviewCreate makes (or refreshes) the preview of one branch of a live site.
var PreviewCreate = &Def{
	Name: "preview.create", MinRole: RoleAdmin, Sensitive: true, Timeout: 50 * time.Minute, Target: stageTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p previewParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if validate.Domain(p.Domain) != nil {
			return nil, invalid("the live site's domain is not valid")
		}
		if p.Preview != "" || p.Max != 0 || p.Days != 0 {
			return nil, invalid("unexpected field")
		}
		if len(p.Branch) > 100 || validate.GitRef(p.Branch) != nil {
			return nil, invalid("the branch name is not valid")
		}
		if p.SHA256 != "" && !ArtifactSHARe.MatchString(p.SHA256) {
			return nil, invalid("the hash must be 64 lowercase hexadecimal characters")
		}
		if err := previewCaddy(ctx, env); err != nil {
			return nil, err
		}
		if !previewCreateMu.TryLock() {
			return nil, invalid("another preview is being made; try again when it has finished")
		}
		defer previewCreateMu.Unlock()

		previewMu.Lock()
		st, err := loadPreviews(env)
		previewMu.Unlock()
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the preview settings could not be read"}
		}
		if st.Domain == "" {
			return nil, invalid("set the preview domain first (a name such as preview.example.com with a wildcard DNS record that points here)")
		}
		live, err := deployableSite(env, p.Domain)
		if err != nil {
			return nil, err
		}
		if err := stageEligible(env, live); err != nil {
			return nil, err
		}
		if live.StagingOf != "" {
			return nil, invalid("%s is itself a staging copy; previews are made from a live site", p.Domain)
		}
		source, repo, dir := "artifact", "", ""
		if p.SHA256 != "" {
			if fi, err := os.Lstat(artifactPath(p.Domain, p.SHA256)); err != nil || !fi.Mode().IsRegular() {
				return nil, invalid("no waiting artifact with that hash for this site")
			}
		} else {
			source = "git"
			if repo, dir, err = previewRepo(env, p.Domain); err != nil {
				return nil, err
			}
		}

		domain := previewName(st, live.Domain, p.Branch)
		now := nowOf(env)
		rec, have := st.Items[domain]
		update := have && rec.Live == live.Domain && rec.Branch == p.Branch
		if update {
			if _, err := deployableSite(env, domain); err != nil {
				update = false // the site is gone; make it again
			}
		}
		result := map[string]any{}
		if !update {
			if err := previewBudget(env, st, live.Kind); err != nil {
				return nil, err
			}
			sp, _ := json.Marshal(stageParams{Domain: live.Domain, Target: domain, Vars: map[string]string{}, LiveOnly: []string{}})
			res, err := SiteStage.Run(ctx, env, sp)
			if err != nil {
				return nil, err
			}
			if m, ok := res.(map[string]any); ok {
				result = m
			}
		}
		pre, err := deployableSite(env, domain)
		if err != nil {
			if !update {
				removePreviewSite(ctx, env, domain)
			}
			return nil, err
		}
		var derr error
		if source == "artifact" {
			_, derr = artifactRelease(ctx, env, live.Domain, p.SHA256, pre, p.Branch, false)
		} else {
			_, derr = runDeployKey(ctx, env, deployParams{Domain: domain, Repo: repo, Ref: p.Branch, Dir: dir}, live.Domain)
		}
		if derr != nil {
			if !update {
				removePreviewSite(ctx, env, domain)
			}
			if e, ok := derr.(*Error); ok {
				msg := e.Message
				if !update {
					msg += " (the preview was removed)"
				}
				return nil, &Error{Code: e.Code, Message: msg}
			}
			return nil, &Error{Code: CodeFailed, Message: "the branch could not be deployed to the preview"}
		}
		if pre.Kind == "static" {
			previewRobots(env, domain)
		}
		days := st.Days
		if days <= 0 {
			days = previewDefaultDays
		}
		next := PreviewRec{Live: live.Domain, Branch: p.Branch, Source: source, SHA: p.SHA256, Created: now.Unix(), Updated: now.Unix(), Expires: now.Add(time.Duration(days) * 24 * time.Hour).Unix()}
		if update {
			next.Created = rec.Created
		}
		previewMu.Lock()
		st2, lerr := loadPreviews(env)
		if lerr == nil {
			st2.Items[domain] = next
			lerr = savePreviews(env, st2)
		}
		previewMu.Unlock()
		if lerr != nil {
			return nil, &Error{Code: CodeFailed, Message: "the preview was made but could not be recorded; remove the site " + domain + " by hand"}
		}
		result["domain"], result["live"], result["branch"], result["preview"] = domain, live.Domain, p.Branch, true
		result["updated"], result["source"], result["expires"], result["url"] = update, source, next.Expires, "https://"+domain
		return result, nil
	},
}

// previewRobots makes sure a static preview asks crawlers to keep out, whatever
// the build holds (the copy's own robots.txt came with the release that the
// build replaced).
func previewRobots(env *Env, domain string) {
	dir, link, err := releaseDirOf(env, domain)
	if err != nil {
		return
	}
	if sub := releaseSub(link); sub != "" {
		dir += "/" + sub
	}
	_ = env.Files.WriteAtomic(dir+"/robots.txt", []byte("User-agent: *\nDisallow: /\n"), 0o644)
}

// ---- removal --------------------------------------------------------------------

// PreviewRemove removes one preview by hand.
var PreviewRemove = &Def{
	Name: "preview.remove", MinRole: RoleAdmin, Sensitive: true, Timeout: 3 * time.Minute, Target: stageTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p previewParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if validate.Domain(p.Domain) != nil || validate.Domain(p.Preview) != nil || p.Branch != "" || p.SHA256 != "" || p.Max != 0 || p.Days != 0 {
			return nil, invalid("give the live site and the preview to remove")
		}
		gone, err := dropPreviews(ctx, env, func(d string, r PreviewRec) bool { return d == p.Preview && r.Live == p.Domain })
		if err != nil {
			return nil, err
		}
		if len(gone) == 0 {
			return nil, invalid("%s is not a preview of %s", p.Preview, p.Domain)
		}
		return map[string]any{"removed": gone}, nil
	},
}

// PreviewExpire removes previews that are past their time, and previews whose
// live site or own site no longer exists. It takes no parameter and can remove
// only what preview.create recorded; the panel's scheduler runs it.
var PreviewExpire = &Def{
	Name: "preview.expire", MinRole: RoleOperator, Timeout: 10 * time.Minute, Target: func(json.RawMessage) string { return "" },
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var none struct{}
		if err := Decode(raw, &none); err != nil {
			return nil, err
		}
		sitesMu.Lock()
		list, err := loadSites(env)
		sitesMu.Unlock()
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the site list could not be read"}
		}
		have := map[string]bool{}
		for _, s := range list {
			have[s.Domain] = true
		}
		now := nowOf(env).Unix()
		gone, err := dropPreviews(ctx, env, func(d string, r PreviewRec) bool {
			return (r.Expires > 0 && r.Expires <= now) || !have[r.Live] || !have[d]
		})
		if err != nil {
			return nil, err
		}
		return map[string]any{"removed": nonNil(gone)}, nil
	},
}

// PreviewBranchGone removes the previews of one branch of one live site: its
// branch was deleted. The webhook calls it; it can name nothing but a site and
// a branch, and removes only recorded previews of exactly that pair.
var PreviewBranchGone = &Def{
	Name: "preview.branchgone", MinRole: RoleOperator, Timeout: 3 * time.Minute, Target: stageTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p previewParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if validate.Domain(p.Domain) != nil || len(p.Branch) > 100 || validate.GitRef(p.Branch) != nil || p.SHA256 != "" || p.Preview != "" || p.Max != 0 || p.Days != 0 {
			return nil, invalid("give the live site and the branch")
		}
		gone, err := dropPreviews(ctx, env, func(d string, r PreviewRec) bool { return r.Live == p.Domain && r.Branch == p.Branch })
		if err != nil {
			return nil, err
		}
		return map[string]any{"removed": nonNil(gone)}, nil
	},
}

func init() {
	RegisterDefs(PreviewConfig, PreviewStatus, PreviewCreate, PreviewRemove, PreviewExpire, PreviewBranchGone)
	permissionDocs["preview.config"] = permissionInfo{EffectChange, "Sets the preview domain (whose subdomains point at this server), how many previews may exist at once and how many days they live. Caddy only."}
	permissionDocs["preview.status"] = permissionInfo{EffectRead, "Shows the preview settings, whether this server can make previews, how many app previews the free memory allows and the existing previews."}
	permissionDocs["preview.create"] = permissionInfo{EffectChange, "Makes, or refreshes, the preview of one branch of a static site or app: a staging-style copy under its own address (own user and port, tasks off, outgoing mail blocked, hidden from search engines, password protected, an empty environment, no database) into which the branch's build is deployed, from a waiting artifact or from the site's own Git repository. The live site is only read."}
	permissionDocs["preview.remove"] = permissionInfo{EffectDestructive, "Removes one preview site and its files."}
	permissionDocs["preview.expire"] = permissionInfo{EffectChange, "Removes previews that are past their time or whose live site is gone. Takes no parameter and removes only sites that preview.create made. Run by the panel's scheduler."}
	permissionDocs["preview.branchgone"] = permissionInfo{EffectChange, "Removes the previews of one deleted branch of one site. Called by the Git webhook; removes only sites that preview.create made."}
}
