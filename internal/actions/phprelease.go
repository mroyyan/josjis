package actions

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"josjis/internal/validate"
)

// Release mode for PHP sites, phase 1 of docs/php-deploy-design.md.
//
// A PHP site in release mode gets its code from deploys (a build from CI or a
// Git branch with vendor/ committed) into root-owned folders
// /var/www/<domain>/releases/<id>/. Nothing from the build runs on the server
// as part of a deploy. The web server configuration names the live release
// itself (Site.Release), and the switch is a re-render, check and graceful
// reload of the web server, put back when it fails. The site's own data lives
// in /var/www/<domain>/data/ (the site's user's), and each release links a
// closed list of paths into it.
//
// The links are made by root, inside a folder only root can write, with a
// target text the agent computes ("../../data/<path>", never taken from a
// build, a repository or a client), and no root code ever follows them: every
// later step that touches a release works on file descriptors (safetree.go)
// and changes a link's owner or removes it, never what it points at.

// releaseRootUID owns a release: root. A variable only so the tests of the
// real file system, which do not run as root, can use their own user.
var releaseRootUID, releaseRootGID = 0, 0

// phpPlaceholder is the page preparePHPSite writes into a new PHP site.
const phpPlaceholder = "<?php echo 'This site is ready.';\n"

// maxExtraLinks is how many persistent paths an administrator may add to a
// preset's own.
const maxExtraLinks = 5

// ReleaseLink is one link in a release: Path in the release points at Data
// in the site's data/ folder.
type ReleaseLink struct {
	Path string `json:"path"`
	Data string `json:"data"`
}

// phpReleaseRules is what release mode knows about one preset.
type phpReleaseRules struct {
	// Links are the persistent paths every release of the preset links into
	// data/; Folders are those of them that are folders (the agent creates
	// them in data/; the others are files the administrator writes).
	Links, Folders []string
	// WebLinks are links made in addition, to a path inside a persistent one
	// (Laravel's public/storage, what artisan storage:link would make).
	WebLinks []ReleaseLink
	// Writable are the folders of a release the site's user may write in
	// (what the framework writes at run time and includes as code).
	Writable []string
	// Need are the files a release must have, relative to the release.
	Need []string
}

var phpReleasePresets = map[string]phpReleaseRules{
	"": {},
	"laravel": {
		Links: []string{"storage", ".env"}, Folders: []string{"storage"},
		WebLinks: []ReleaseLink{{Path: "public/storage", Data: "storage/app/public"}},
		Writable: []string{"bootstrap/cache"},
		Need:     []string{"public/index.php", "artisan", "vendor/autoload.php"},
	},
	"front-controller": {
		Links: []string{"var/log", "var/sessions", ".env.local"}, Folders: []string{"var/log", "var/sessions"},
		Writable: []string{"var/cache"},
	},
}

// laravelStorage is the skeleton of Laravel's storage folder, made once in data/.
var laravelStorage = []string{"app/public", "framework/cache/data", "framework/sessions", "framework/views", "logs"}

// releaseScripts are the scripts a process or task of a release-mode site may
// run besides .php files: Laravel's and Symfony's command-line entry points.
var releaseScripts = map[string]bool{"artisan": true, "bin/console": true}

// releaseDocRoot is the web root of a site in release mode with a live release.
func (s Site) releaseDocRoot() (string, bool) {
	if s.Kind != "php" || !s.Releases || s.Release == "initial" || !releaseIDRe.MatchString(s.Release) || validate.Domain(s.Domain) != nil {
		return "", false
	}
	dir := webRoot + "/" + s.Domain + "/releases/" + s.Release
	switch s.WebDir {
	case "":
		return dir, true
	case "public":
		return dir + "/public", true
	}
	return "", false
}

// codeDir is where a PHP site's processes and tasks find their scripts: the
// site's public/ folder, or current/ in release mode (resolved when each one
// starts, so a new release is picked up by the next start).
func (s Site) codeDir() string {
	if s.Kind == "php" && s.Releases {
		return webRoot + "/" + s.Domain + "/current"
	}
	return webRoot + "/" + s.Domain + "/public"
}

// releasePathOK checks one persistent path: a relative path of plain
// characters, at most eight parts, no "." or "..", and no name that starts
// with a dot except the two dotenv files the presets name.
func releasePathOK(p string) bool {
	if p == "" || len(p) > 200 || validate.RelPath(p) != nil || !keepPathRe.MatchString(p) || strings.HasSuffix(p, "/") || strings.Contains(p, "//") {
		return false
	}
	parts := strings.Split(p, "/")
	if len(parts) > 8 {
		return false
	}
	for _, x := range parts {
		if x == "" || x == "." || x == ".." {
			return false
		}
		if strings.HasPrefix(x, ".") && p != ".env" && p != ".env.local" {
			return false
		}
	}
	return true
}

// overlaps says whether one path is the other or inside it.
func overlaps(a, b string) bool {
	return a == b || strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/")
}

// notPersistent are paths that hold code a release must bring itself.
var notPersistent = []string{"vendor", "artisan", "bin/console", "composer.json", "composer.lock", "index.php"}

// checkReleaseLinks checks a site's list of persistent paths against its
// preset: the preset's own are all there, at most five more, every path
// valid, none inside another, none over a writable folder, the web root or
// the code a release must bring.
func checkReleaseLinks(preset, webDir string, links []string) error {
	rules := phpReleasePresets[preset]
	if len(links) > len(rules.Links)+maxExtraLinks {
		return invalid("at most %d persistent paths besides the preset's own", maxExtraLinks)
	}
	for _, d := range rules.Links {
		if !contains(links, d) {
			return invalid("the preset's persistent path %s cannot be left out", d)
		}
	}
	all := append([]string(nil), links...)
	for _, w := range rules.WebLinks {
		all = append(all, w.Path)
	}
	for _, l := range links {
		if !releasePathOK(l) {
			return invalid("a persistent path is not valid: use a relative path with letters, digits and . _ - / only (no .. and no dotfile but .env and .env.local)")
		}
		for _, bad := range notPersistent {
			if overlaps(l, bad) {
				return invalid("%s is code a release brings; it cannot be a persistent path", l)
			}
		}
		if webDir != "" && (overlaps(webDir, l) && !strings.HasPrefix(l, webDir+"/") || l == webDir+"/index.php") {
			return invalid("%s is the web root or its entry point; it cannot be a persistent path", l)
		}
		for _, w := range rules.Writable {
			if overlaps(l, w) {
				return invalid("%s overlaps %s, which each release keeps writable for itself", l, w)
			}
		}
	}
	for i := range all {
		for j := i + 1; j < len(all); j++ {
			if overlaps(all[i], all[j]) {
				return invalid("the persistent paths %s and %s overlap", all[i], all[j])
			}
		}
	}
	return nil
}

// validateReleases checks the release-mode fields of a site.
func (s Site) validateReleases() error {
	if !s.Releases {
		if s.Release != "" || s.WebDir != "" || len(s.Links) != 0 {
			return invalid("only a site in release mode has releases")
		}
		return nil
	}
	if s.Kind != "php" {
		return invalid("release mode is for PHP sites")
	}
	if _, ok := phpReleasePresets[s.Preset]; !ok {
		return invalid("release mode works with the plain PHP, Laravel and front-controller presets")
	}
	if s.WebDir != "" && s.WebDir != "public" {
		return invalid("the web folder of a release is the release itself or its public/ folder")
	}
	if s.Preset == "laravel" && s.WebDir != "public" {
		return invalid("Laravel is served from the public/ folder of a release")
	}
	if s.Release != "" && (s.Release == "initial" || !releaseIDRe.MatchString(s.Release)) {
		return invalid("the live release is not valid")
	}
	if s.HealthPath != "" && !healthPathRe.MatchString(s.HealthPath) {
		return invalid("the health check path is not valid")
	}
	if s.ReadOnlyCode || s.WPCron || s.RedisCache {
		return invalid("a site in release mode has no WordPress settings")
	}
	return checkReleaseLinks(s.Preset, s.WebDir, s.Links)
}

// releaseLinksFor is every link a new release of the site gets.
func releaseLinksFor(s Site) []ReleaseLink {
	var out []ReleaseLink
	for _, l := range s.Links {
		out = append(out, ReleaseLink{Path: l, Data: l})
	}
	if s.WebDir == "public" {
		out = append(out, phpReleasePresets[s.Preset].WebLinks...)
	}
	return out
}

// linkTarget is the text of a link: relative, from the folder that holds the
// link, up to the site's folder and down into data/. It never depends on
// anything but a checked path.
func linkTarget(l ReleaseLink) string {
	return strings.Repeat("../", strings.Count(l.Path, "/")+2) + "data/" + l.Data
}

// metaLinksOK checks the links a release's record names before they are made
// again (a restore): the same rules as a site's list, and only the presets'
// own extra links.
func metaLinksOK(links []ReleaseLink, writable []string) bool {
	if len(links) > 3+maxExtraLinks+1 || len(writable) > 1 {
		return false
	}
	known := map[ReleaseLink]bool{}
	writ := map[string]bool{}
	for _, r := range phpReleasePresets {
		for _, w := range r.WebLinks {
			known[w] = true
		}
		for _, w := range r.Writable {
			writ[w] = true
		}
	}
	for i, l := range links {
		if !releasePathOK(l.Path) || !releasePathOK(l.Data) || (l.Path != l.Data && !known[l]) {
			return false
		}
		for j := i + 1; j < len(links); j++ {
			if overlaps(l.Path, links[j].Path) {
				return false
			}
		}
		for _, w := range writable {
			if overlaps(l.Path, w) {
				return false
			}
		}
	}
	for _, w := range writable {
		if !writ[w] {
			return false
		}
	}
	return true
}

// ---------------------------------------------------------------- what a build may hold

// checkPHPBuild checks a filled release before anything else is done with
// it: no .git anywhere, nothing at or under a persistent path (the site's
// data), nothing but folders and regular files, the web root and the files
// the preset needs present.
func checkPHPBuild(env *Env, s Site, root string) error {
	entries, trunc, err := env.Files.ListTree(root, artifactMaxEntries)
	if err != nil {
		return &Error{Code: CodeFailed, Message: "the release could not be checked"}
	}
	if trunc {
		return errArtifactBig
	}
	links := releaseLinksFor(s)
	rules := phpReleasePresets[s.Preset]
	kinds := map[string]byte{}
	for _, e := range entries {
		for _, part := range strings.Split(e.Path, "/") {
			if part == ".git" {
				return invalid("the build holds %s: leave .git out of the build", safeShow(e.Path))
			}
		}
		if e.Kind != 'd' && e.Kind != 'f' {
			return invalid("the build holds a link, device file or pipe (%s); a release may hold only files and folders", safeShow(e.Path))
		}
		for _, l := range links {
			if e.Path == l.Path || strings.HasPrefix(e.Path, l.Path+"/") {
				return invalid("the build holds %s, which is the site's own data (it is linked from data/ into every release): leave it out of the build, for example with tar --exclude=./%s", safeShow(e.Path), l.Path)
			}
		}
		kinds[e.Path] = e.Kind
		// A test file system may list files without their folders.
		for d := path.Dir(e.Path); d != "."; d = path.Dir(d) {
			if _, ok := kinds[d]; !ok {
				kinds[d] = 'd'
			}
		}
	}
	for _, l := range links {
		for d := path.Dir(l.Path); d != "."; d = path.Dir(d) {
			if k, ok := kinds[d]; ok && k != 'd' {
				return invalid("the build holds a file %s where a folder is needed for the link %s", d, l.Path)
			}
		}
	}
	for _, w := range rules.Writable {
		for d := w; d != "."; d = path.Dir(d) {
			if k, ok := kinds[d]; ok && k != 'd' {
				return invalid("the build holds a file %s where the folder %s is needed", d, w)
			}
		}
	}
	if s.WebDir != "" && kinds[s.WebDir] != 'd' {
		return invalid("the release has no %s/ folder (the web root)", s.WebDir)
	}
	need := append([]string(nil), rules.Need...)
	if s.Preset == "front-controller" {
		need = append(need, path.Join(s.WebDir, "index.php"))
	}
	for _, n := range need {
		if kinds[n] != 'f' {
			if n == "vendor/autoload.php" {
				return invalid("the release has no vendor/autoload.php: run composer install in CI (composer install --no-dev --optimize-autoloader) and include vendor/")
			}
			return invalid("the release has no %s", n)
		}
	}
	return nil
}

// ---------------------------------------------------------------- preparing a release

// phpSiteOwners are the site's user and the web server's group.
func phpSiteOwners(ctx context.Context, env *Env, s Site) (uid, webGID int, err error) {
	ws, err := activeServer(ctx, env)
	if err != nil {
		return 0, 0, err
	}
	uid, _, err = lookupUser(env, siteUser(s.Domain))
	if err != nil {
		return 0, 0, invalid("the site has no user yet")
	}
	_, webGID, err = lookupUser(env, ws.User())
	if err != nil {
		return 0, 0, &Error{Code: CodeFailed, Message: "the web server's account could not be found"}
	}
	return uid, webGID, nil
}

// ensureReleaseData makes the site's data/ folder and the preset's folders in
// it, owned by the site's user. Every step works on descriptors without
// following a link, so a data/storage the site swapped for a link to another
// place makes this fail instead of creating anything there.
func ensureReleaseData(env *Env, s Site, uid, webGID int) error {
	return ensureReleaseDataAt(env, webRoot+"/"+s.Domain, s, uid, webGID)
}

// ensureReleaseDataAt is ensureReleaseData for the site folder base.
func ensureReleaseDataAt(env *Env, base string, s Site, uid, webGID int) error {
	data := base + "/data"
	fail := &Error{Code: CodeFailed, Message: "the site's data/ folder could not be prepared (a folder in it may have been replaced by a link, which is never followed)"}
	mk := func(p string) error {
		if err := env.Files.MkdirAll(p, 0o750); err != nil {
			return fail
		}
		if err := env.Files.Chown(p, uid, webGID); err != nil {
			return fail
		}
		return nil
	}
	if err := mk(data); err != nil {
		return err
	}
	rules := phpReleasePresets[s.Preset]
	for _, f := range rules.Folders {
		if !contains(s.Links, f) {
			continue
		}
		parts := strings.Split(f, "/")
		for i := range parts {
			if err := mk(data + "/" + strings.Join(parts[:i+1], "/")); err != nil {
				return err
			}
		}
	}
	if s.Preset == "laravel" {
		for _, d := range laravelStorage {
			parts := strings.Split(d, "/")
			for i := range parts {
				if err := mk(data + "/storage/" + strings.Join(parts[:i+1], "/")); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// preparePHPRelease makes a checked release root's, readable by all and
// writable by root only, with no execute bit anywhere (PHP-FPM needs none);
// gives the writable folders to the site's user; and makes the links, owned
// by the site's user so Apache's SymLinksIfOwnerMatch and Nginx's
// disable_symlinks if_not_owner accept them (what they point at in data/ is
// the site's user's too) and refuse a link the site's code planted to a file
// it does not own. The links come last: no later step of the agent walks a
// release in a way that would follow one.
func preparePHPRelease(env *Env, dest string, links []ReleaseLink, writable []string, uid, webGID int) error {
	fail := &Error{Code: CodeFailed, Message: "the release could not be prepared"}
	if err := env.Files.SetTree(dest, TreeSpec{UID: releaseRootUID, GID: releaseRootGID, DirMode: 0o755, FileMode: 0o644}); err != nil {
		return fail
	}
	for _, w := range writable {
		if err := env.Files.MkdirAll(dest+"/"+w, 0o755); err != nil {
			return fail
		}
		if err := env.Files.SetTree(dest+"/"+w, TreeSpec{UID: uid, GID: webGID, DirMode: 0o750, FileMode: 0o640}); err != nil {
			return fail
		}
	}
	for _, l := range links {
		if d := path.Dir(l.Path); d != "." {
			if err := env.Files.MkdirAll(dest+"/"+d, 0o755); err != nil {
				return fail
			}
		}
		at := dest + "/" + l.Path
		if env.Files.Exists(at) {
			return invalid("the release already holds %s", l.Path)
		}
		if err := env.Files.Symlink(linkTarget(l), at); err != nil {
			return fail
		}
		if err := env.Files.Chown(at, uid, webGID); err != nil {
			return fail
		}
	}
	return nil
}

// lockReleasesDir makes the site's releases/ folder root's, 0755, so the site
// cannot write into it (a folder the site made there before release mode
// becomes root's too). The site still owns the folder above it and could
// rename releases/ aside; that weakness is documented, not fixed here.
func lockReleasesDir(env *Env, base string) error {
	dir := base + "/releases"
	fail := &Error{Code: CodeFailed, Message: "the releases folder could not be made root's (it may have been replaced by a link, which is never followed)"}
	if err := env.Files.MkdirAll(dir, 0o755); err != nil {
		return fail
	}
	if err := env.Files.Chown(dir, releaseRootUID, releaseRootGID); err != nil {
		return fail
	}
	if err := env.Files.Chmod(dir, 0o755); err != nil {
		return fail
	}
	return nil
}

// ---------------------------------------------------------------- switching

// releaseApply changes one site's record and has the web server render,
// check and reload it; when that fails the old configuration and record stay.
// It is stageApply without PHP-FPM: a switch never reloads PHP, so it never
// touches the other sites of the shared pool. A variable for the tests.
var releaseApply = func(ctx context.Context, env *Env, domain string, mutate func(*Site)) error {
	sitesMu.Lock()
	defer sitesMu.Unlock()
	list, err := loadSites(env)
	if err != nil {
		return &Error{Code: CodeFailed, Message: "the site list could not be read"}
	}
	idx := -1
	for i, s := range list {
		if s.Domain == domain {
			idx = i
		}
	}
	if idx < 0 {
		return invalid("no such site")
	}
	next := list[idx]
	mutate(&next)
	if err := next.validate(); err != nil {
		return err
	}
	ws, err := activeServer(ctx, env)
	if err != nil {
		return err
	}
	list[idx] = next
	if err := ws.Apply(ctx, env, list); err != nil {
		return err
	}
	if err := saveSites(env, list); err != nil {
		return &Error{Code: CodeFailed, Message: "the site list could not be saved"}
	}
	return nil
}

// phpHealth is what the check after a switch found.
type phpHealth struct {
	Checked bool `json:"checked"`
	Status  int  `json:"status,omitempty"`
	// ReachedPHP is "yes", or "unknown" when the answer came before PHP
	// (a password, an address rule or a redirect of the web server).
	ReachedPHP string `json:"reached_php,omitempty"`
	Note       string `json:"note,omitempty"`
	passed     bool
}

// phpHealthTries are the attempts of the check after a deploy, two seconds
// apart; a rollback, which the panel waits for in one request, tries fewer.
const (
	phpHealthTries         = 5
	phpRollbackHealthTries = 3
)

// deployPHPHealthy is the check after a switch; a variable so tests can
// replace it.
var deployPHPHealthy = phpHealthCheck

// phpHealthCheck asks the site itself, through the web server on this
// machine, for its health path: curl in a throwaway unprivileged unit, the
// domain resolved to 127.0.0.1, no redirect followed. An answer below 500 on
// any try passes; 500 or more, or no answer, on every try fails.
func phpHealthCheck(ctx context.Context, env *Env, s Site, tries int) phpHealth {
	if _, ok := installedPackages(ctx, env)["curl"]; !ok {
		return phpHealth{Checked: false, Note: "not checked: curl is not installed", passed: true}
	}
	server := ""
	if ws, err := activeServer(ctx, env); err == nil {
		server = ws.ID()
	}
	p := s.HealthPath
	if p == "" || !healthPathRe.MatchString(p) {
		p = "/"
	}
	type try struct{ port, url string }
	var urls []try
	if server == "caddy" || s.TLS {
		urls = append(urls, try{"443", "https://" + s.Domain + p})
	}
	urls = append(urls, try{"80", "http://" + s.Domain + p})
	last := 0
	for i := 0; i < tries; i++ {
		stageSleep(2 * time.Second)
		for _, u := range urls {
			args := []string{curlBin, "--silent", "--output", "/dev/null", "--write-out", "%{http_code}", "--max-time", "5",
				"--proto", "=http,https", "--resolve", s.Domain + ":" + u.port + ":127.0.0.1"}
			if u.port == "443" {
				args = append(args, "--insecure")
			}
			args = append(args, "--", u.url)
			out, _ := env.Run.Run(ctx, systemdRun, sandboxArgv("", true, args...)...)
			code, err := strconv.Atoi(strings.TrimSpace(string(out)))
			if err != nil || code < 100 || code > 599 {
				continue // no answer on this address; try the next
			}
			last = code
			if code >= 500 {
				break
			}
			h := phpHealth{Checked: true, Status: code, ReachedPHP: "yes", passed: true}
			if code == 401 || code == 403 || (code >= 300 && code < 400) {
				h.ReachedPHP = "unknown"
				h.Note = "the check did not reach your code: the web server answered " + strconv.Itoa(code) + " first (a password, an address rule or a redirect)"
			}
			return h
		}
	}
	h := phpHealth{Checked: true, Status: last}
	if last == 0 {
		h.Note = "the site did not answer"
	} else {
		h.Note = "the site answered " + strconv.Itoa(last)
	}
	return h
}

var phpReleaseMu sync.Mutex

// phpReleaseSite reads a site again and checks it can take a release now.
func phpReleaseSite(env *Env, domain string) (Site, error) {
	s, err := siteByDomain(env, domain)
	if err != nil {
		return Site{}, invalid("no such site")
	}
	if s.Kind != "php" || !s.Releases {
		return Site{}, invalid("deployments of a PHP site need release mode")
	}
	if s.Isolated {
		return Site{}, invalid("the site is isolated; bring it back first")
	}
	if s.Maintenance {
		return Site{}, invalid("the site is in maintenance mode for a push; try again when it has finished")
	}
	if _, err := phpVersionFor(env, s); err != nil {
		return Site{}, err
	}
	return s, nil
}

// switchPHPRelease points the web server and current at release id, empties
// the page cache and restarts the site's processes. It returns what it did so
// it can be put back.
func switchPHPRelease(ctx context.Context, env *Env, s Site, id string) (notRestarted []string, err error) {
	base := webRoot + "/" + s.Domain
	if err := releaseApply(ctx, env, s.Domain, func(x *Site) { x.Release = id }); err != nil {
		return nil, err
	}
	if id == "" {
		_ = env.Files.Remove(base + "/current")
	} else if err := env.Files.Symlink("releases/"+id, base+"/current"); err != nil {
		return nil, &Error{Code: CodeFailed, Message: "the current link could not be written"}
	}
	_, _ = purgeCache(env, s.Domain) // pages cached from the old release name its assets
	return restartProcs(ctx, env, s.Domain), nil
}

// activatePHPRelease is the shared end of a Git deploy and an artifact
// activation of a PHP site in release mode (docs/php-deploy-design.md, "The
// steps of a PHP release"): the release folder dest is filled; it is checked,
// prepared, recorded, switched to and checked over HTTP. On any failure the
// site is put back on the release it had and the new one is removed.
func activatePHPRelease(ctx context.Context, env *Env, domain, id string, meta ReleaseMeta) (map[string]any, error) {
	return phpRelease(ctx, env, domain, id, meta, false)
}

// phpRelease is activatePHPRelease, or with prepare the same steps up to the
// switch: the release is checked, made root's, linked and recorded as
// prepared, and waits for release.switch (docs/php-deploy-design.md, phase 2).
func phpRelease(ctx context.Context, env *Env, domain, id string, meta ReleaseMeta, prepare bool) (map[string]any, error) {
	phpReleaseMu.Lock()
	defer phpReleaseMu.Unlock()
	base := webRoot + "/" + domain
	dest := base + "/releases/" + id
	cleanup := func() { _ = env.Files.RemoveAll(dest); _ = env.Files.Remove(dest + ".json") }
	s, err := phpReleaseSite(env, domain)
	if err != nil {
		cleanup()
		return nil, err
	}
	if err := releaseNotBusy(domain); err != nil {
		cleanup()
		return nil, err
	}
	if prepare {
		dropExpiredPrepared(env, base, s.Release)
		if n := len(preparedIDs(env, base)); n >= maxPrepared {
			cleanup()
			return nil, invalid("there are already %d prepared releases for this site: switch to one or discard one first", n)
		}
	}
	if err := lockReleasesDir(env, base); err != nil {
		cleanup()
		return nil, err
	}
	if err := checkPHPBuild(env, s, dest); err != nil {
		cleanup()
		return nil, err
	}
	uid, webGID, err := phpSiteOwners(ctx, env, s)
	if err != nil {
		cleanup()
		return nil, err
	}
	if err := ensureReleaseData(env, s, uid, webGID); err != nil {
		cleanup()
		return nil, err
	}
	links := releaseLinksFor(s)
	writable := phpReleasePresets[s.Preset].Writable
	if err := preparePHPRelease(env, dest, links, writable, uid, webGID); err != nil {
		cleanup()
		return nil, err
	}
	meta.ID, meta.PHP, meta.Links, meta.Writable, meta.WebDir = id, true, links, writable, s.WebDir
	if prepare {
		meta.Prepared, meta.PreparedUntil = true, nowOf(env).Add(preparedTTL).Unix()
	}
	b, _ := json.Marshal(meta)
	// Readable by the site's user, so the site's backup (made as that user) holds it.
	if err := env.Files.WriteAtomic(dest+".json", b, 0o644); err != nil {
		cleanup()
		return nil, &Error{Code: CodeFailed, Message: "the release could not be recorded"}
	}
	if prepare {
		res := map[string]any{"release": id, "result": "prepared", "expires": meta.PreparedUntil, "live": s.Release,
			"note": "The release is ready and not live. Run its commands if it needs them, then switch to it; it is removed if it is not switched to within " + strconv.Itoa(int(preparedTTL.Hours())) + " hours."}
		if meta.Commit != "" {
			res["commit"] = meta.Commit
		}
		return res, nil
	}
	res, err := goLive(ctx, env, s, id, false)
	if err != nil {
		return nil, err
	}
	if meta.Commit != "" {
		res["commit"] = meta.Commit
	}
	return res, nil
}

// goLive is the switch of a PHP release and what follows it: the check
// straight to PHP-FPM before the switch (a 500 there switches nothing), the
// switch itself, the check over HTTP after it, and on failure the previous
// release put back. A new release that fails is removed; a prepared one is
// kept as prepared, so it can be discarded or mended and switched to again.
// The caller holds phpReleaseMu.
func goLive(ctx context.Context, env *Env, s Site, id string, wasPrepared bool) (map[string]any, error) {
	base := webRoot + "/" + s.Domain
	dest := base + "/releases/" + id
	cleanup := func() {
		if !wasPrepared {
			_ = env.Files.RemoveAll(dest)
			_ = env.Files.Remove(dest + ".json")
		}
	}
	kept := ""
	if wasPrepared {
		kept = "; the release is kept as prepared (discard it, or mend it and switch again)"
	}
	pre := preSwitchCheck(ctx, env, s, id)
	if !pre.passed {
		cleanup()
		return nil, &Error{Code: CodeFailed, Message: "the new release answered " + strconv.Itoa(pre.Status) + " through PHP-FPM before the switch; nothing was switched" + kept + " (see the site's error log)"}
	}
	prev := s.Release
	notRestarted, err := switchPHPRelease(ctx, env, s, id)
	if err != nil {
		if s2, rerr := siteByDomain(env, s.Domain); rerr == nil && s2.Release == id {
			_, _ = switchPHPRelease(ctx, env, s, prev)
		}
		cleanup()
		return nil, err
	}
	s.Release = id
	h := deployPHPHealthy(ctx, env, s, phpHealthTries)
	if !h.passed {
		why := "the site did not answer on the new release"
		if h.Status >= 500 {
			why = "the site answered " + strconv.Itoa(h.Status) + " on the new release"
		}
		if _, perr := switchPHPRelease(ctx, env, s, prev); perr != nil {
			return nil, &Error{Code: CodeFailed, Message: why + ", and the previous release could not be put back; the new release is live (see the site's logs)"}
		}
		cleanup()
		if prev == "" {
			msg := why + "; the site was put back on its placeholder page and the release removed"
			if wasPrepared {
				msg = why + "; the site was put back on its placeholder page" + kept
			}
			return nil, &Error{Code: CodeFailed, Message: msg + " (see the site's error log)"}
		}
		return nil, &Error{Code: CodeFailed, Message: why + "; the previous release was put back" + kept + " (see the site's error log)"}
	}
	res := map[string]any{"release": id, "result": "live", "health": h, "precheck": pre, "not_restarted": nonNil(notRestarted)}
	if wasPrepared {
		// The release is live now: no longer prepared, so pruning and rollback
		// treat it as any other.
		var m ReleaseMeta
		if b, err := env.Files.ReadFile(dest + ".json"); err == nil && json.Unmarshal(b, &m) == nil {
			m.Prepared, m.PreparedUntil, m.Switched = false, 0, nowOf(env).Unix()
			nb, _ := json.Marshal(m)
			if env.Files.WriteAtomic(dest+".json", nb, 0o644) != nil {
				res["warning"] = "the release is live but its record could not be updated; it is still listed as prepared"
			}
		}
	}
	if prev == "" {
		dropPlaceholder(env, base)
	}
	pruneReleases(env, base, "releases/"+id)
	if prev != "" {
		res["previous"] = prev
	}
	return res, nil
}

// dropPlaceholder removes the public/ folder of a site's old layout once its
// first release is live, if it still holds only the placeholder page.
func dropPlaceholder(env *Env, base string) {
	if placeholderOnly(env, base+"/public") {
		_ = env.Files.RemoveAll(base + "/public")
	}
}

// placeholderOnly says whether a folder is missing or holds nothing but the
// placeholder index.php (and the empty public/ the Laravel preset makes).
func placeholderOnly(env *Env, pub string) bool {
	entries, trunc, err := env.Files.ListTree(pub, 8)
	if errors.Is(err, os.ErrNotExist) {
		return true
	}
	if err != nil || trunc {
		return false
	}
	for _, e := range entries {
		switch {
		case e.Path == "index.php" && e.Kind == 'f':
			b, err := env.Files.ReadFile(pub + "/index.php")
			if err != nil || string(b) != phpPlaceholder {
				return false
			}
		case e.Path == "public" && e.Kind == 'd':
		default:
			return false
		}
	}
	return true
}

// rollbackPHPRelease points a release-mode site at an earlier release: the
// same switch as a deploy, then the check, whose result is reported but which
// puts nothing back (a rollback is already the way back). Code only: the
// database stays as it is.
func rollbackPHPRelease(ctx context.Context, env *Env, domain, id string) (map[string]any, error) {
	phpReleaseMu.Lock()
	defer phpReleaseMu.Unlock()
	s, err := phpReleaseSite(env, domain)
	if err != nil {
		return nil, err
	}
	if err := releaseNotBusy(domain); err != nil {
		return nil, err
	}
	if id == "initial" {
		return nil, invalid("no such release")
	}
	if id == s.Release {
		return nil, invalid("that release is already live")
	}
	dir := webRoot + "/" + domain + "/releases/" + id
	if !env.Files.Exists(dir) {
		return nil, invalid("no such release")
	}
	var m ReleaseMeta
	if b, err := env.Files.ReadFile(dir + ".json"); err != nil || json.Unmarshal(b, &m) != nil || !m.PHP || m.WebDir != s.WebDir {
		return nil, invalid("that release was not made for this site's current settings")
	}
	if m.Prepared {
		// Its commands may not have run: it goes live through release.switch only.
		return nil, invalid("that release was prepared and never live: switch to it (with its checks), or discard it")
	}
	if s.WebDir != "" && !env.Files.Exists(dir+"/"+s.WebDir) {
		return nil, invalid("that release has no %s/ folder", s.WebDir)
	}
	prev := s.Release
	notRestarted, err := switchPHPRelease(ctx, env, s, id)
	if err != nil {
		return nil, err
	}
	s.Release = id
	h := deployPHPHealthy(ctx, env, s, phpRollbackHealthTries)
	res := map[string]any{"release": id, "result": "live", "health": h, "not_restarted": nonNil(notRestarted),
		"note": "Code only: the database is not rolled back."}
	if prev != "" {
		res["previous"] = prev
	}
	if !h.passed {
		res["warning"] = "the check after the switch failed (" + h.Note + "); nothing was put back"
	}
	return res, nil
}

// ---------------------------------------------------------------- restore

// restoreReleaseLayout puts a restored release-mode site in order: a restore
// strips every link and leaves files root's, so each release is made root's
// and read-only again, its writable folders handed back, its links made again
// from its record, data/ and tmp/ given back to the site, and current and the
// web server pointed at the live release.
func restoreReleaseLayout(ctx context.Context, env *Env, s Site) error {
	base := webRoot + "/" + s.Domain
	uid, webGID, err := phpSiteOwners(ctx, env, s)
	if err != nil {
		return err
	}
	fail := &Error{Code: CodeFailed, Message: "the restored releases could not be prepared"}
	if env.Files.Exists(base + "/data") {
		if err := env.Files.SetTree(base+"/data", TreeSpec{UID: uid, GID: webGID, DirMode: 0o750, FileMode: 0o640}); err != nil {
			return fail
		}
	}
	if err := ensureReleaseData(env, s, uid, webGID); err != nil {
		return err
	}
	repairSiteTmp(env, s)
	// tar unpacked releases/ and the records as root with the agent's umask
	// (found on a real server: releases/ 0700 and the records 0600), so the web
	// server got "File not found" and the next backup, made as the site's user,
	// could not read them. releases/ is made root's and 0755 again, and each
	// record is written again 0644.
	if err := lockReleasesDir(env, base); err != nil {
		return err
	}
	ids := releaseIDs(env, base)
	live := ""
	for _, id := range ids {
		dest := base + "/releases/" + id
		var m ReleaseMeta
		b, rerr := env.Files.ReadFile(dest + ".json")
		if rerr != nil || json.Unmarshal(b, &m) != nil || !m.PHP || !metaLinksOK(m.Links, m.Writable) {
			// No usable record: the site's own settings are the best guess.
			m = ReleaseMeta{ID: id, Created: m.Created, PHP: true, Links: releaseLinksFor(s), Writable: phpReleasePresets[s.Preset].Writable, WebDir: s.WebDir}
		}
		m.ID = id
		if err := preparePHPRelease(env, dest, m.Links, m.Writable, uid, webGID); err != nil {
			return err
		}
		rec, _ := json.Marshal(m)
		if err := env.Files.WriteAtomic(dest+".json", rec, 0o644); err != nil {
			return fail
		}
	}
	if len(ids) > 0 {
		live = ids[0] // newest
		if contains(ids, s.Release) {
			live = s.Release
		}
	}
	if live == "" {
		return &Error{Code: CodeFailed, Message: "the backup holds no release of this site"}
	}
	if _, err := switchPHPRelease(ctx, env, s, live); err != nil {
		return err
	}
	return nil
}

// releaseIDs lists a site's release folders (never the records), newest first.
func releaseIDs(env *Env, base string) []string {
	names, _ := env.Files.ReadDir(base + "/releases")
	var ids []string
	for _, n := range names {
		if n != "initial" && releaseIDRe.MatchString(n) {
			ids = append(ids, n)
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(ids)))
	return ids
}

// releaseBackupExcludes are the tar exclusions of a site backup that keep
// only the live release of a release-mode site.
func releaseBackupExcludes(env *Env, s Site) []string {
	if s.Kind != "php" || !s.Releases {
		return nil
	}
	var out []string
	for _, id := range releaseIDs(env, webRoot+"/"+s.Domain) {
		if id != s.Release {
			out = append(out, "./releases/"+id, "./releases/"+id+".json")
		}
	}
	return out
}

// ---------------------------------------------------------------- turning release mode on

// releaseModeRefusal is the message of a feature that does not handle sites
// in release mode yet.
func releaseModeRefusal(s Site, feature string) error {
	if s.Kind == "php" && s.Releases {
		return invalid("%s is not available for a PHP site in release mode yet: its code comes from deploys", feature)
	}
	return nil
}

// releaseModeBlockers says why a PHP site cannot be put in release mode: only
// a new or empty site can (its public/ folder holds at most the placeholder
// page) with nothing attached that expects the old layout.
func releaseModeBlockers(env *Env, s Site) string {
	base := webRoot + "/" + s.Domain
	if s.Kind != "php" {
		return "release mode is for PHP sites"
	}
	if _, ok := phpReleasePresets[s.Preset]; !ok {
		return "release mode works with the plain PHP, Laravel and front-controller presets; choose one in Performance first"
	}
	if s.Isolated || s.Maintenance {
		return "the site is isolated or in maintenance"
	}
	if s.ReadOnlyCode || s.WPCron || s.RedisCache || isWordPressSite(env, s) {
		return "the site holds WordPress"
	}
	if s.StagingOf != "" || s.LastPush != nil {
		return "the site is part of a staging pair"
	}
	if list, err := loadSites(env); err == nil {
		for _, o := range list {
			if o.StagingOf == s.Domain {
				return "the site has a staging copy (" + o.Domain + ")"
			}
		}
	}
	if !placeholderOnly(env, base+"/public") {
		return "the site's public/ folder holds more than the placeholder page; release mode is for new or empty sites"
	}
	names, _ := env.Files.ReadDir(base)
	for _, n := range names {
		switch n {
		case "public", "tmp", "acme":
		case "data", "releases":
			if inner, _ := env.Files.ReadDir(base + "/" + n); len(inner) > 0 {
				return "the site's " + n + "/ folder is not empty"
			}
		default:
			return "the site's folder holds " + safeShow(n) + "; release mode is for new or empty sites"
		}
	}
	for _, j := range loadJobs(env) {
		if j.Domain == s.Domain {
			return "the site has scheduled tasks; remove them first"
		}
	}
	for _, p := range loadProcs(env) {
		if p.Domain == s.Domain {
			return "the site has processes; remove them first"
		}
	}
	if st, err := loadSFTP(env); err == nil {
		for _, a := range st.Accounts {
			if a.Domain == s.Domain {
				return "the site has SFTP accounts; remove them first (accounts made afterwards land in data/)"
			}
		}
	}
	return ""
}

type releaseModeParams struct {
	Domain  string `json:"domain"`
	Enabled bool   `json:"enabled"`
	// Preset is "plain", "laravel" or "front-controller"; empty keeps the site's.
	Preset string `json:"preset"`
	// WebDir is "" (the release itself) or "public"; absent takes the preset's default.
	WebDir *string `json:"web_dir"`
	// Links are the persistent paths besides the preset's own (at most five);
	// absent keeps the site's.
	Links      []string `json:"links"`
	HealthPath *string  `json:"health_path"`
}

// SiteReleases turns release mode on for a new or empty PHP site, changes its
// settings, or turns it off again before the first release.
var SiteReleases = &Def{
	Name: "site.releases", MinRole: RoleAdmin, Sensitive: true, Timeout: 90 * time.Second, Target: domainTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p releaseModeParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if validate.Domain(p.Domain) != nil {
			return nil, invalid("the domain is not valid")
		}
		preset := p.Preset
		switch preset {
		case "", "laravel", "front-controller":
		case "plain":
			preset = ""
		default:
			return nil, invalid("the preset must be plain, laravel or front-controller")
		}
		phpReleaseMu.Lock()
		defer phpReleaseMu.Unlock()
		if err := releaseNotBusy(p.Domain); err != nil {
			return nil, err
		}
		cur, _, err := perfFindSite(env, p.Domain)
		if err != nil {
			return nil, err
		}
		if cur.Kind != "php" {
			return nil, invalid("release mode is for PHP sites")
		}
		if !p.Enabled {
			if p.Preset != "" || p.WebDir != nil || p.Links != nil || p.HealthPath != nil {
				return nil, invalid("unexpected field")
			}
			if !cur.Releases {
				return map[string]any{"domain": p.Domain, "releases": false, "result": "unchanged"}, nil
			}
			if cur.Release != "" || len(releaseIDs(env, webRoot+"/"+p.Domain)) > 0 {
				return nil, invalid("the site has releases; release mode stays on (turning a site with releases back is not built)")
			}
			s, err := changeSite(ctx, env, p.Domain, false, func(s *Site) error {
				s.Releases, s.WebDir, s.Links, s.HealthPath = false, "", nil, ""
				if s.Product == productLaravel {
					s.Product = "" // release mode set it; an app install's product stays
				}
				return nil
			}, nil)
			if err != nil {
				return nil, err
			}
			return map[string]any{"domain": s.Domain, "releases": false, "result": "updated"}, nil
		}
		if !cur.Releases {
			chk := cur
			chk.Preset = presetOr(preset, p.Preset, cur.Preset)
			if why := releaseModeBlockers(env, chk); why != "" {
				return nil, invalid("%s", why)
			}
		}
		s, err := changeSite(ctx, env, p.Domain, false, func(s *Site) error {
			np := presetOr(preset, p.Preset, s.Preset)
			live := s.Release != ""
			if live && (np != s.Preset || (p.WebDir != nil && *p.WebDir != s.WebDir)) {
				return invalid("the preset and the web folder are fixed once a release is live")
			}
			if np != s.Preset || !s.Releases {
				s.Preset = np
				if p.WebDir == nil {
					s.WebDir = ""
					if np != "" {
						s.WebDir = "public"
					}
				}
			}
			if p.WebDir != nil {
				s.WebDir = *p.WebDir
			}
			extras := p.Links
			if extras == nil && s.Releases {
				for _, l := range s.Links {
					if !contains(phpReleasePresets[np].Links, l) {
						extras = append(extras, l)
					}
				}
			}
			if len(extras) > maxExtraLinks {
				return invalid("at most %d persistent paths besides the preset's own", maxExtraLinks)
			}
			links := append([]string(nil), phpReleasePresets[np].Links...)
			for _, l := range extras {
				if contains(links, l) {
					return invalid("%s is listed twice", l)
				}
				links = append(links, l)
			}
			s.Links = links
			if p.HealthPath != nil {
				s.HealthPath = *p.HealthPath
			}
			s.Releases = true
			// The laravel preset is Laravel; front-controller and plain are generic.
			// Only the product that release mode set is ever changed here.
			if np == "laravel" {
				s.Product = productLaravel
			} else if s.Product == productLaravel {
				s.Product = ""
			}
			return nil
		}, func(s Site, ws webServer) error {
			uid, webGID, err := phpSiteOwners(ctx, env, s)
			if err != nil {
				return err
			}
			if err := ensureReleaseData(env, s, uid, webGID); err != nil {
				return err
			}
			if err := lockReleasesDir(env, webRoot+"/"+s.Domain); err != nil {
				return err
			}
			if s.Release == "" && s.Preset == "laravel" {
				return ensureLaravelRoot(env, s, ws) // the placeholder answers until the first release
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		res := map[string]any{"domain": s.Domain, "releases": true, "preset": presetName(s.Preset), "web_dir": s.WebDir, "links": s.Links,
			"health_path": s.HealthPath, "writable": nonNil(phpReleasePresets[s.Preset].Writable), "result": "updated"}
		if s.WebDir == "" {
			res["warning"] = "the whole release is the web root: every file in it can be requested except dotfiles (keep vendor/ and composer.json out of a release served this way, or use the public/ folder)"
		}
		return res, nil
	},
}

func presetOr(norm, given, cur string) string {
	if given == "" {
		return cur
	}
	return norm
}

func presetName(p string) string {
	if p == "" {
		return "plain"
	}
	return p
}

// SiteReleasesInfo says whether a PHP site can be put in release mode and what
// each preset brings.
var SiteReleasesInfo = &Def{
	Name: "site.releases.info", MinRole: RoleOperator, Timeout: 20 * time.Second, Target: domainTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p struct {
			Domain string `json:"domain"`
		}
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		s, _, err := perfFindSite(env, p.Domain)
		if err != nil {
			return nil, err
		}
		if s.Kind != "php" {
			return nil, invalid("release mode is for PHP sites")
		}
		why := ""
		if !s.Releases {
			why = releaseModeBlockers(env, s)
		}
		presets := map[string]any{}
		for id, r := range phpReleasePresets {
			web := "public"
			if id == "" {
				web = ""
			}
			presets[presetName(id)] = map[string]any{"links": nonNil(r.Links), "writable": nonNil(r.Writable), "needs": nonNil(r.Need), "web_dir": web, "commands": releaseCmdList(id)}
		}
		return map[string]any{"domain": s.Domain, "releases": s.Releases, "release": s.Release, "preset": presetName(s.Preset), "web_dir": s.WebDir,
			"links": nonNil(s.Links), "health_path": s.HealthPath, "can_enable": !s.Releases && why == "", "why_not": why, "presets": presets,
			"max_extra_links": maxExtraLinks, "commands": releaseCmdList(s.Preset), "max_prepared": maxPrepared, "prepared_hours": int(preparedTTL.Hours()),
			"command_seconds": int(releaseRunLimit.Seconds())}, nil
	},
}

func init() {
	RegisterDefs(SiteReleases, SiteReleasesInfo)
	permissionDocs["site.releases"] = permissionInfo{EffectChange, "Puts a new or empty PHP site in release mode (its code then comes only from deploys into root-owned releases, its data lives in data/), sets the preset, the web folder, the persistent paths linked into each release and the health check path, or turns release mode off before the first release."}
	permissionDocs["site.releases.info"] = permissionInfo{EffectRead, "Reads a PHP site's release mode settings, whether it can be put in release mode, and what each preset links and keeps writable."}
}
