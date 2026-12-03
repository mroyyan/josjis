package actions

import (
	"context"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"io"
	"regexp"
	"sort"
	"strings"
	"time"

	"josjis/internal/validate"
)

// One-click apps from pinned official releases, installed into a PHP site that
// already exists and is empty. Each release is one URL and one SHA-512 that is
// part of this program (checked by hand against the project's own published
// checksums when it was pinned), so a changed file is never unpacked. The
// download runs in a sandbox without privileges; the archive is unpacked with
// no network; the app's own command-line installer runs as the site's user in
// the site's sandbox, with the passwords on standard input, before the files
// are put where the web server can see them. So there is never a moment when
// a web installer is reachable and the first visitor could claim the site.

// oneClick is one installable app.
type oneClick struct {
	ID, Name, Version string
	URL               string
	SHA512            string
	MaxBytes          int64
	// MinPHP is the oldest PHP version the release runs on.
	MinPHP string
	// DBPrefix starts the name of the app's database and user.
	DBPrefix string
	// Marker is a file that only an installed copy has.
	Marker string
	// Install runs the app's own installer in the staging folder and returns
	// its output (for an error message).
	Install func(ctx context.Context, env *Env, s Site, stage string, p appInstallParams, db, dbPass string) ([]byte, error)
	// Finish fixes what the installer wrote about the staging folder, once
	// the files are about to move to the public folder.
	Finish func(env *Env, stage, pub string) error
	Login  string // path of the administration page
}

var oneClicks = map[string]*oneClick{
	"joomla": {
		ID: "joomla", Name: "Joomla", Version: "6.2.2",
		// https://github.com/joomla/joomla-cms/releases/tag/6.2.2 publishes the SHA-256
		// b8987dfdef77427af23f5133670d847411f922fceefac24154a191905fb32283 for this file;
		// the download matched it, and this is its SHA-512.
		URL:      "https://github.com/joomla/joomla-cms/releases/download/6.2.2/Joomla_6.2.2-Stable-Full_Package.tar.gz",
		SHA512:   "716972df08d69a6e51bc2bc2d8d3425ebc2a613c0a02bfe87ca3caed41cf89d757bc2f71917dba750137cd97421dbb0faa26533d5c49c7da4c0fb641b69ad63b",
		MaxBytes: 60_000_000, MinPHP: "8.3", DBPrefix: "jm", Marker: "configuration.php",
		Install: joomlaInstall, Finish: joomlaFinish, Login: "/administrator/",
	},
}

type appInstallParams struct {
	Domain        string `json:"domain"`
	App           string `json:"app"`
	Title         string `json:"title"`
	AdminUser     string `json:"admin_user"`
	AdminPassword string `json:"admin_password"`
	AdminEmail    string `json:"admin_email"`
}

var appTitleRe = regexp.MustCompile(`^[\p{L}\p{N} .,!?&'()_:-]{1,100}$`)

func (p appInstallParams) validate() error {
	if validate.Domain(p.Domain) != nil {
		return invalid("the domain is not valid")
	}
	if _, ok := oneClicks[p.App]; !ok {
		return invalid("choose one of the listed apps")
	}
	t := strings.TrimSpace(p.Title)
	if t != p.Title || !appTitleRe.MatchString(t) {
		return invalid("the site name must be 1 to 100 letters, digits, spaces and simple punctuation")
	}
	if !wpUserRe.MatchString(p.AdminUser) {
		return invalid("the admin user name must be 3 to 32 lower case letters, digits or underscores, starting with a letter")
	}
	pw := p.AdminPassword
	if len(pw) < 12 || len(pw) > 128 || strings.TrimSpace(pw) != pw {
		return invalid("the admin password must be 12 to 128 characters, with no space at the start or end")
	}
	for _, r := range pw {
		if r < 0x20 || r == 0x7f {
			return invalid("the admin password must be on one line")
		}
	}
	if !wpEmailRe.MatchString(p.AdminEmail) {
		return invalid("the admin email address is not valid")
	}
	return nil
}

func appDBName(prefix, domain string) string {
	return prefix + strings.TrimPrefix(siteUser(domain), "p")[:8]
}

// versionAtLeast compares two "major.minor" versions.
func versionAtLeast(have, want string) bool {
	hm, hn, _ := strings.Cut(have, ".")
	wm, wn, _ := strings.Cut(want, ".")
	if len(hm) != len(wm) {
		return len(hm) > len(wm)
	}
	if hm != wm {
		return hm > wm
	}
	if len(hn) != len(wn) {
		return len(hn) > len(wn)
	}
	return hn >= wn
}

// fetchPinned downloads url into file as the unprivileged user, in a sandbox
// that can write only work, and checks the SHA-512 while reading it back in
// pieces (a release can be larger than the server's free memory).
func fetchPinned(ctx context.Context, env *Env, work, file, url, want string, max int64) error {
	if !strings.HasPrefix(url, "https://") {
		return &Error{Code: CodeFailed, Message: "the download address is not https"}
	}
	args := []string{curlBin, "--fail", "--silent", "--show-error", "--location", "--proto", "=https", "--proto-redir", "=https", "--tlsv1.2",
		"--max-filesize", itoa64(max), "-o", file, url}
	if _, err := env.Run.Run(ctx, systemdRun, sandboxArgv(work, true, args...)...); err != nil {
		return &Error{Code: CodeFailed, Message: "the release could not be downloaded"}
	}
	in, err := env.Files.Open(file)
	if err != nil {
		return &Error{Code: CodeFailed, Message: "the downloaded file could not be read"}
	}
	defer in.Close()
	h := sha512.New()
	if _, err := io.Copy(h, io.LimitReader(in, max+1)); err != nil {
		return &Error{Code: CodeFailed, Message: "the downloaded file could not be read"}
	}
	if hex.EncodeToString(h.Sum(nil)) != want {
		_ = env.Files.Remove(file)
		return &Error{Code: CodeFailed, Message: "the download did not match its pinned checksum, so it was discarded"}
	}
	return nil
}

func itoa64(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}

// siteCLIArgv runs one PHP command line as the site's user, seeing only the
// site's folder, with no network but the local database socket.
func siteCLIArgv(domain, php string, args ...string) []string {
	root := webRoot + "/" + domain
	a := []string{
		"--quiet", "--pipe", "--wait", "--collect",
		"--property=User=" + siteUser(domain), "--property=Group=" + siteUser(domain),
		"--property=NoNewPrivileges=yes", "--property=CapabilityBoundingSet=",
		"--property=ProtectSystem=strict", "--property=ProtectHome=yes",
		"--property=PrivateTmp=yes", "--property=PrivateDevices=yes", "--property=LockPersonality=yes",
		"--property=RestrictAddressFamilies=AF_UNIX", "--property=PrivateNetwork=yes",
		"--property=MemoryMax=768M", "--property=TasksMax=64", "--property=TimeoutStartSec=600",
		"--property=TemporaryFileSystem=/var/www:ro", "--property=BindPaths=" + root, "--property=ReadWritePaths=" + root,
		"--property=InaccessiblePaths=-/var/lib/josjis -/var/lib/josjis-agent -/var/backups -/etc/letsencrypt -/etc/ssh",
		// The installers ask for passwords only when they think a person is
		// typing; this lets them read the answers from standard input.
		"--setenv=HOME=/tmp", "--setenv=SHELL_INTERACTIVE=1",
	}
	a = append(a, php, "-d", "memory_limit=512M", "-d", "display_errors=stderr", "-d", "max_execution_time=0")
	return append(a, args...)
}

func runSiteCLI(ctx context.Context, env *Env, domain, php, stdin string, args ...string) ([]byte, error) {
	ir, ok := env.Run.(InputRunner)
	if !ok {
		return nil, &Error{Code: CodeFailed, Message: "this runner cannot pass input"}
	}
	return ir.RunInput(ctx, systemdRun, []byte(stdin), siteCLIArgv(domain, php, args...)...)
}

// joomlaInstall runs Joomla's own installer (installation/joomla.php). Every
// answer but the two passwords is an option; the passwords are the answers to
// its two hidden questions, in the order it asks them.
func joomlaInstall(ctx context.Context, env *Env, s Site, stage string, p appInstallParams, db, dbPass string) ([]byte, error) {
	prefix := "j" + strings.TrimPrefix(siteUser(s.Domain), "p")[:4] + "_"
	return runSiteCLI(ctx, env, s.Domain, phpCLIFor(env, s), p.AdminPassword+"\n"+dbPass+"\n",
		stage+"/installation/joomla.php", "install",
		"--site-name="+p.Title, "--admin-user=Administrator", "--admin-username="+p.AdminUser, "--admin-email="+p.AdminEmail,
		"--db-type=mysqli", "--db-host=localhost", "--db-user="+db, "--db-name="+db, "--db-prefix="+prefix, "--db-encryption=0",
		"--public-folder=")
}

// joomlaFinish points Joomla's log and temp folders at the public folder the
// files move to. Only those two settings name the folder.
func joomlaFinish(env *Env, stage, pub string) error {
	cfg := stage + "/configuration.php"
	b, err := env.Files.ReadFile(cfg)
	if err != nil {
		return err
	}
	text := strings.ReplaceAll(string(b), "'"+stage+"/", "'"+pub+"/")
	return env.Files.WriteAtomic(cfg, []byte(text), 0o640)
}

// AppInstall puts a one-click app into an empty PHP site.
var AppInstall = &Def{
	Name: "oneclick.install", MinRole: RoleAdmin, Sensitive: true, Timeout: 20 * time.Minute, Target: deployTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p appInstallParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if err := p.validate(); err != nil {
			return nil, err
		}
		app := oneClicks[p.App]
		sitesMu.Lock()
		list, lerr := loadSites(env)
		sitesMu.Unlock()
		if lerr != nil {
			return nil, &Error{Code: CodeFailed, Message: "the site list could not be read"}
		}
		var s Site
		found := false
		for _, x := range list {
			if x.Domain == p.Domain && x.Kind == "php" {
				s, found = x, true
			}
		}
		if !found {
			return nil, invalid("%s is installed into a PHP site the panel manages", app.Name)
		}
		if s.Isolated {
			return nil, invalid("the site is isolated")
		}
		base := webRoot + "/" + p.Domain
		pub := base + "/public"
		stage := base + "/.josjis-app"
		if env.Files.Exists(pub+"/"+app.Marker) || env.Files.Exists(pub+"/wp-config.php") {
			return nil, invalid("an app is already installed here")
		}
		if names, _ := env.Files.ReadDir(pub); len(names) > 1 {
			return nil, invalid("the site folder is not empty")
		}
		ver, err := phpVersionFor(env, s)
		if err != nil {
			return nil, err
		}
		if !versionAtLeast(ver, app.MinPHP) {
			return nil, invalid("%s %s needs PHP %s or newer; this site runs PHP %s. Choose another version on the Protection tab first", app.Name, app.Version, app.MinPHP, ver)
		}
		have := installedPackages(ctx, env)
		for pkg, msg := range map[string]string{"curl": "install PHP-FPM from Components first (it brings curl)", "php-cli": "install PHP-FPM from Components first (it brings the command line PHP)", "mariadb-server": "install MariaDB from Components first"} {
			if _, ok := have[pkg]; !ok {
				return nil, invalid("%s", msg)
			}
		}
		uid, ugid, err := lookupUser(env, siteUser(p.Domain))
		if err != nil {
			return nil, invalid("the site has no user yet")
		}
		ws, err := activeServer(ctx, env)
		if err != nil {
			return nil, err
		}
		_, webGID, err := lookupUser(env, ws.User())
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the web server's account could not be found"}
		}

		// Download and unpack beside the site, as the unprivileged user.
		work := webRoot + "/.josjis-work-" + p.Domain
		extract := work + "/x"
		_ = env.Files.RemoveAll(work)
		_ = env.Files.RemoveAll(stage)
		if err := env.Files.MkdirAll(extract, 0o755); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the work folder could not be created"}
		}
		defer env.Files.RemoveAll(work)
		if env.Files.Chown(work, unprivileged, unprivileged) != nil || env.Files.Chown(extract, unprivileged, unprivileged) != nil {
			return nil, &Error{Code: CodeFailed, Message: "the work folder could not be prepared"}
		}
		archive := work + "/release.tar.gz"
		if err := fetchPinned(ctx, env, work, archive, app.URL, app.SHA512, app.MaxBytes); err != nil {
			return nil, err
		}
		if _, err := env.Run.Run(ctx, systemdRun, sandboxArgv(work, false, tarBin, "-xzf", archive, "--no-same-owner", "--no-same-permissions", "-C", extract)...); err != nil {
			return nil, &Error{Code: CodeFailed, Message: app.Name + " could not be unpacked"}
		}
		_ = env.Files.Remove(archive)
		if _, err := env.Files.StripSymlinks(extract); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the unpacked files could not be checked"}
		}
		// The installer runs in a staging folder the web server does not serve.
		if err := env.Files.Rename(extract, stage); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the files could not be staged"}
		}
		db := appDBName(app.DBPrefix, p.Domain)
		undo := func() {
			_ = env.Files.RemoveAll(stage)
			removeDatabase(ctx, env, "mariadb", db)
		}
		if err := env.Files.ChownTreeMode(stage, uid, webGID, 0o750, 0o640); err != nil {
			undo()
			return nil, &Error{Code: CodeFailed, Message: "the files could not be handed to the site user"}
		}
		dbPass, err := createDatabase(ctx, env, "mariadb", db)
		if err != nil {
			undo()
			return nil, err
		}
		out, err := app.Install(ctx, env, s, stage, p, db, dbPass)
		if err != nil || !env.Files.Exists(stage+"/"+app.Marker) {
			undo()
			msg := app.Name + " was unpacked but its setup failed, so everything was undone"
			if l := oneLine(redact(out, p.AdminPassword, dbPass)); l != "" {
				msg += ": " + l
			}
			return nil, &Error{Code: CodeFailed, Message: msg}
		}
		// From here root works on the tree, and the site user's processes (a worker, a
		// PHP-FPM process, a cron task) may still be running and could swap a folder for a
		// link under root's feet. So the tree is first taken away from the site user with
		// tools that walk it by file descriptor, and only handed back at the end.
		if err := lockTree(ctx, env, stage); err != nil {
			undo()
			return nil, &Error{Code: CodeFailed, Message: "the files could not be secured during the setup"}
		}
		// The web installer must never be reachable, even if the app's own
		// clean-up did not remove it.
		_ = env.Files.RemoveAll(stage + "/installation")
		if err := app.Finish(env, stage, pub); err != nil {
			undo()
			return nil, &Error{Code: CodeFailed, Message: "the configuration could not be finished, so everything was undone"}
		}
		// Secrets readable by the site only; everything else by the web server too.
		if env.Files.Chmod(stage+"/"+app.Marker, 0o600) != nil {
			undo()
			return nil, &Error{Code: CodeFailed, Message: "the configuration could not be protected"}
		}
		if err := handTree(ctx, env, stage, uid, webGID); err != nil {
			undo()
			return nil, &Error{Code: CodeFailed, Message: "the files could not be handed to the site user"}
		}
		if err := env.Files.Chown(stage+"/"+app.Marker, uid, ugid); err != nil {
			undo()
			return nil, &Error{Code: CodeFailed, Message: "the configuration could not be protected"}
		}
		// Swap the placeholder for the installed app.
		old := base + "/.josjis-placeholder"
		_ = env.Files.RemoveAll(old)
		if err := env.Files.Rename(pub, old); err != nil {
			undo()
			return nil, &Error{Code: CodeFailed, Message: "the site folder could not be swapped"}
		}
		if err := env.Files.Rename(stage, pub); err != nil {
			_ = env.Files.Rename(old, pub)
			undo()
			return nil, &Error{Code: CodeFailed, Message: "the site folder could not be swapped"}
		}
		_ = env.Files.RemoveAll(old)
		return map[string]string{"domain": p.Domain, "app": app.ID, "version": app.Version, "url": "https://" + p.Domain + "/",
			"login": "https://" + p.Domain + app.Login, "database": db, "admin_user": p.AdminUser}, nil
	},
}

// AppCatalog lists the one-click apps and their pinned versions.
var AppCatalog = &Def{
	Name: "oneclick.list", MinRole: RoleViewer, Timeout: 5 * time.Second,
	Target: func(json.RawMessage) string { return "" },
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p struct{}
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		out := []map[string]string{}
		for _, a := range oneClicks {
			out = append(out, map[string]string{"id": a.ID, "name": a.Name, "version": a.Version, "min_php": a.MinPHP})
		}
		sort.Slice(out, func(i, k int) bool { return out[i]["name"] < out[k]["name"] })
		return map[string]any{"apps": out}, nil
	},
}

func init() {
	RegisterDefs(AppInstall, AppCatalog)
	permissionDocs["oneclick.install"] = permissionInfo{EffectChange, "Installs a one-click app (Joomla) into an empty PHP site: a pinned release checked against its SHA-512, a new database, and the app's own installer run as the site's user with the admin account chosen in the panel."}
	permissionDocs["oneclick.list"] = permissionInfo{EffectRead, "Lists the one-click apps and the release of each that the panel installs."}
}

// These walk a tree by file descriptor from the allowed folder down (see
// safetree.go): no link is followed, neither one given as dir nor one swapped in
// while the walk runs. (They used to call GNU chmod -R, which follows a link
// named on its command line.)

// lockTree makes a tree root's own: owner root, no access for anyone else.
func lockTree(_ context.Context, env *Env, dir string) error {
	return env.Files.SetTree(dir, TreeSpec{UID: 0, GID: 0, DirMode: 0o700, FileMode: 0o600, KeepExec: true})
}

// handTree normalizes the modes of a tree (owner everything, the web server's
// group read-only, nobody else anything) and gives it to the site user and the
// web server's group. Each entry gets its mode before its new owner.
func handTree(_ context.Context, env *Env, dir string, uid, gid int) error {
	return env.Files.SetTree(dir, TreeSpec{UID: uid, GID: gid, DirMode: 0o750, FileMode: 0o640, KeepExec: true})
}

// releaseOwnedByRoot gives a release to root and removes group and other write
// (owner root:root, folders 0755, files 0644 or 0755).
func releaseOwnedByRoot(env *Env, dir string) error {
	return env.Files.SetTree(dir, TreeSpec{UID: 0, GID: 0, DirMode: 0o755, FileMode: 0o644, KeepExec: true})
}

// releaseModes makes a root-owned tree readable by everyone and writable by
// root only (chmod -R u=rwX,go=rX), without changing owners.
func releaseModes(env *Env, dir string) error {
	return env.Files.SetTree(dir, TreeSpec{UID: -1, GID: -1, DirMode: 0o755, FileMode: 0o644, KeepExec: true})
}
