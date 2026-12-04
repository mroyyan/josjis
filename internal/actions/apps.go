package actions

import (
	"compress/bzip2"
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"hash"
	"io"
	"regexp"
	"sort"
	"strconv"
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
	// Exactly one checksum is pinned: the one the project itself publishes
	// (SHA-512, or SHA-256 when that is all it publishes), copied by hand.
	// pinPending makes the install refuse until someone pins the release.
	SHA512, SHA256 string
	MaxBytes       int64
	// Format is "tar.gz" (the default) or "tar.bz2"; Strip drops that many
	// leading folders of every name (a release that unpacks into nextcloud/).
	Format string
	Strip  int
	// CopyLinks replaces links in the release that name a small file in the
	// same folder with a copy of it (FS.CopySiblingLinks); every other link is
	// removed as always. The release matched its pinned checksum first.
	CopyLinks bool
	// MinPHP is the oldest PHP version the release runs on.
	MinPHP string
	// MemMB is what the app needs on top of the installed components; the
	// install is refused when the server's memory budget has less.
	MemMB int
	// DBPrefix starts the name of the app's database and user.
	DBPrefix string
	// Marker is a file that only an installed copy has (relative path).
	Marker string
	// DataDir is a folder beside the public one (never served) that the app
	// keeps its users' files in; it is made empty and removed on failure.
	DataDir string
	// Preset is the web server preset the app needs (perf.go, apppresets.go).
	// It is set before the files go live and put back if anything fails.
	Preset string
	// Image is a container image named by digest (apps_n8n.go); such an app
	// goes behind a reverse-proxy site instead of into a PHP site. ContainerMB
	// is the most memory its container is given; on a server with less
	// headroom the limit is lower, never below MemMB (containerLimitsFor).
	Image       string
	ContainerMB int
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
	"nextcloud": {
		ID: "nextcloud", Name: "Nextcloud", Version: "35.0.3",
		// The SHA-512 Nextcloud publishes beside the file, copied from
		// https://download.nextcloud.com/server/releases/nextcloud-35.0.3.tar.bz2.sha512;
		// a real download matched it on 2026-12-03 (a test server and a second machine).
		// The release has 121 links "x.js.map.license -> x.js.license" in the same
		// folder; Nextcloud's integrity check reports them missing if they are removed.
		URL:      "https://download.nextcloud.com/server/releases/nextcloud-35.0.3.tar.bz2",
		SHA512:   "d2dd90baed39495bf9c3df711238f05669a4c5e56fd6c096974802c55fb214dbafb07d3a4ba11421762f0c8e8d568fbfa9e5f8d9a6fb9347434fe4cd9f82ae9f",
		MaxBytes: 400_000_000, Format: "tar.bz2", Strip: 1, CopyLinks: true, MinPHP: "8.3", MemMB: 512,
		DBPrefix: "nc", Marker: "config/config.php", DataDir: nextcloudDataDir, Preset: "nextcloud",
		Install: nextcloudInstall, Finish: func(*Env, string, string) error { return nil }, Login: "/index.php/login",
	},
	"n8n": {
		ID: "n8n", Name: "n8n", Version: "3.4.3",
		// The digest Docker Hub lists for n8nio/n8n:3.4.3 (also "stable" and "latest"
		// on 2026-12-03), a multi-architecture index for amd64 and arm64:
		// https://hub.docker.com/v2/repositories/n8nio/n8n/tags/3.4.3 ("digest").
		// It was read from the registry, not pulled here.
		Image:       "docker.io/n8nio/n8n@sha256:ea94f42e49abeab5071e578052090c82d408d7aa993552b037a768f28d3f61b3",
		ContainerMB: 1024, MemMB: 640, Login: "/signin",
	},
}

// pinPending is the placeholder of a checksum nobody has copied from the
// project's published list yet (TODO-PIN): such an app is never installed.
const pinPending = "TODO-PIN"

// nextcloudDataDir is Nextcloud's data folder, beside the public one.
const nextcloudDataDir = "nextcloud-data"

// pinned tells whether exactly one well-formed checksum is set.
func (a *oneClick) pinned() bool {
	hexOK := func(s string, n int) bool { return len(s) == n && strings.Trim(s, "0123456789abcdef") == "" }
	if a.Image != "" {
		return a.URL == "" && a.SHA512 == "" && a.SHA256 == "" && pinnedImageRe.MatchString(a.Image)
	}
	switch {
	case a.SHA512 != "" && a.SHA256 == "":
		return hexOK(a.SHA512, 128)
	case a.SHA256 != "" && a.SHA512 == "":
		return hexOK(a.SHA256, 64)
	}
	return false
}

func (a *oneClick) newHash() (hash.Hash, string) {
	if a.SHA512 != "" {
		return sha512.New(), a.SHA512
	}
	return sha256.New(), a.SHA256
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
// that can write only work, and checks the pinned checksum while reading it
// back in pieces (a release can be larger than the server's free memory).
func fetchPinned(ctx context.Context, env *Env, work, file string, app *oneClick) error {
	url, max := app.URL, app.MaxBytes
	if !app.pinned() {
		return &Error{Code: CodeFailed, Message: app.Name + " " + app.Version + " has no pinned checksum in this build (TODO-PIN), so it is not installed"}
	}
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
	h, want := app.newHash()
	if _, err := io.Copy(h, io.LimitReader(in, max+1)); err != nil {
		return &Error{Code: CodeFailed, Message: "the downloaded file could not be read"}
	}
	if hex.EncodeToString(h.Sum(nil)) != want {
		_ = env.Files.Remove(file)
		return &Error{Code: CodeFailed, Message: "the download did not match its pinned checksum, so it was discarded"}
	}
	return nil
}

// decompressBzip2 writes the bzip2-decompressed form of a release that has
// already matched its pinned checksum, stopping at max bytes.
func decompressBzip2(env *Env, from, to string, max int64) error {
	in, err := env.Files.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := env.Files.Create(to, 0o644)
	if err != nil {
		return err
	}
	n, err := io.Copy(out, io.LimitReader(bzip2.NewReader(in), max+1))
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil && n > max {
		err = ErrTooBig
	}
	if err != nil {
		_ = env.Files.Remove(to)
	}
	return err
}

// appMemoryShortfall says why the app would not fit in the server's memory
// next to the installed components (the same estimates and reserve as the
// component installer), or "" when it fits or needs nothing of its own.
func appMemoryShortfall(ctx context.Context, env *Env, app *oneClick) string {
	if app.MemMB <= 0 {
		return ""
	}
	srv := serverFacts(env)
	used := componentsUsedMB(ctx, env, srv, "")
	budget := srv.RAMMB - systemReserveMB
	if used+app.MemMB <= budget {
		return ""
	}
	return "not enough memory: " + app.Name + " needs about " + strconv.Itoa(app.MemMB) + " MB on top of the components already installed (about " +
		strconv.Itoa(used) + " MB), but this server has about " + strconv.Itoa(budget) + " MB to give (" + strconv.Itoa(srv.RAMMB) + " MB in total). Add memory first"
}

// appLiveReserveMB is the memory a container app leaves free when it is
// installed: for the system, the panel, the agent and the growth of the
// databases and caches that MemAvailable does not show yet.
const appLiveReserveMB = 256

// memNow is what /proc/meminfo says is available now.
type memNow struct {
	AvailMB, SwapFreeMB int
	Known               bool // MemAvailable was read
}

func memoryNow(env *Env) memNow {
	b, err := env.Proc.ReadFile("/proc/meminfo")
	if err != nil {
		return memNow{}
	}
	m := parseMeminfo(b)
	avail, ok := m["MemAvailable"]
	if !ok || avail <= 0 {
		return memNow{}
	}
	return memNow{AvailMB: int(avail / 1024), SwapFreeMB: int(m["SwapFree"] / 1024), Known: true}
}

// containerLimits are the memory settings of a container app.
type containerLimits struct {
	// MemoryMB is --memory and --memory-swap (the container never swaps): the
	// headroom the server has now, less the reserve, between the app's own
	// need (the floor) and its ContainerMB (the most it is given).
	MemoryMB int
	// ReservationMB is --memory-reservation. Docker makes it memory.low on
	// cgroup v2, which shields that much of the container's memory from
	// reclaim, so it is kept at a quarter of the limit: the container gets a
	// little protection, never at the cost of the database or the panel.
	ReservationMB int
}

// containerOOMScoreAdj makes the container's processes the kernel's first
// choice when the whole server runs out of memory (the panel, the agent and
// the databases keep their default scores).
const containerOOMScoreAdj = 1000

// containerLimitsFor checks what is available now (free memory and swap
// from /proc/meminfo, not only the estimates) against the app's need plus the
// reserve, and works out the container's limits. A non-empty string is the
// reason to refuse.
func containerLimitsFor(app *oneClick, m memNow) (containerLimits, string) {
	if !m.Known {
		return containerLimits{}, "the server's available memory could not be read from /proc/meminfo, so " + app.Name + " was not installed"
	}
	need := app.MemMB + appLiveReserveMB
	if have := m.AvailMB + m.SwapFreeMB; have < need {
		return containerLimits{}, "not enough free memory right now: " + app.Name + " needs about " + strconv.Itoa(app.MemMB) + " MB and " +
			strconv.Itoa(appLiveReserveMB) + " MB is kept free for the system, the panel and the databases, but only about " + strconv.Itoa(have) +
			" MB is available (" + strconv.Itoa(m.AvailMB) + " MB of memory and " + strconv.Itoa(m.SwapFreeMB) + " MB of swap). Stop something, add memory or swap, and try again"
	}
	// The container may not swap, so its limit comes from memory alone.
	limit := min(app.ContainerMB, max(app.MemMB, m.AvailMB-appLiveReserveMB))
	return containerLimits{MemoryMB: limit, ReservationMB: limit / 4}, ""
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

// runSiteCLIAt is runSiteCLI with the staging folder mounted over the public
// one inside the sandbox, so every path the installer writes down (in its
// configuration, its caches, its database) is already the final one and
// nothing has to be rewritten when the folders are swapped.
func runSiteCLIAt(ctx context.Context, env *Env, domain, php, stage, stdin string, args ...string) ([]byte, error) {
	ir, ok := env.Run.(InputRunner)
	if !ok {
		return nil, &Error{Code: CodeFailed, Message: "this runner cannot pass input"}
	}
	root := webRoot + "/" + domain
	a := siteCLIArgv(domain, php, args...)
	out := make([]string, 0, len(a)+1)
	for _, x := range a {
		out = append(out, x)
		if x == "--property=BindPaths="+root {
			out = append(out, "--property=BindPaths="+stage+":"+root+"/public")
		}
	}
	return ir.RunInput(ctx, systemdRun, []byte(stdin), out...)
}

// nextcloudInstall runs Nextcloud's own installer (occ maintenance:install)
// with the staging folder seen at the public folder's path. The database
// password and then the admin password are the answers to its two hidden
// questions; every other value is an option. Then the site's own domain
// becomes the trusted one and the address used for links from the command line.
func nextcloudInstall(ctx context.Context, env *Env, s Site, stage string, p appInstallParams, db, dbPass string) ([]byte, error) {
	base := webRoot + "/" + s.Domain
	occ := base + "/public/occ"
	php := phpCLIFor(env, s)
	out, err := runSiteCLIAt(ctx, env, s.Domain, php, stage, dbPass+"\n"+p.AdminPassword+"\n",
		occ, "maintenance:install", "--no-ansi",
		"--database=mysql", "--database-name="+db, "--database-host=localhost", "--database-user="+db,
		"--admin-user="+p.AdminUser, "--admin-email="+p.AdminEmail, "--data-dir="+base+"/"+nextcloudDataDir)
	if err != nil {
		return out, err
	}
	for _, set := range [][]string{
		{"trusted_domains", "0", "--value=" + s.Domain},
		{"overwrite.cli.url", "--value=https://" + s.Domain},
	} {
		args := append([]string{occ, "config:system:set", "--no-ansi"}, set...)
		if o, err := runSiteCLIAt(ctx, env, s.Domain, php, stage, "", args...); err != nil {
			return o, err
		}
	}
	return out, nil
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
		if app.Image != "" {
			return n8nInstall(ctx, env, p, app)
		}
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
		if err := releaseModeRefusal(s, "A one-click install"); err != nil {
			return nil, err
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
		if !app.pinned() {
			return nil, invalid("%s %s has no pinned checksum in this build (TODO-PIN), so it cannot be installed", app.Name, app.Version)
		}
		if msg := appMemoryShortfall(ctx, env, app); msg != "" {
			return nil, invalid("%s", msg)
		}
		data := ""
		if app.DataDir != "" {
			data = base + "/" + app.DataDir
			if env.Files.Exists(data) {
				return nil, invalid("%s already exists; move it away first, it is never overwritten", data)
			}
			if _, err := env.Files.Readlink(data); err == nil {
				return nil, invalid("%s already exists; move it away first, it is never overwritten", data)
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
		if app.Format == "tar.bz2" {
			archive = work + "/release.tar.bz2"
		}
		if err := fetchPinned(ctx, env, work, archive, app); err != nil {
			return nil, err
		}
		untar := []string{tarBin, "-xzf", archive}
		if app.Format == "tar.bz2" {
			// The file matched its pinned checksum, so it is the project's own
			// release; only bzip2 is undone here (Go's reader, no bzip2 program
			// needed), and tar still runs in the sandbox with no network.
			plain := work + "/release.tar"
			if err := decompressBzip2(env, archive, plain, 4*app.MaxBytes); err != nil {
				return nil, &Error{Code: CodeFailed, Message: app.Name + " could not be unpacked"}
			}
			_ = env.Files.Remove(archive)
			archive = plain
			untar = []string{tarBin, "-xf", archive}
		}
		if app.Strip > 0 {
			untar = append(untar, "--strip-components="+strconv.Itoa(app.Strip))
		}
		untar = append(untar, "--no-same-owner", "--no-same-permissions", "-C", extract)
		if _, err := env.Run.Run(ctx, systemdRun, sandboxArgv(work, false, untar...)...); err != nil {
			return nil, &Error{Code: CodeFailed, Message: app.Name + " could not be unpacked"}
		}
		_ = env.Files.Remove(archive)
		if app.CopyLinks {
			if _, err := env.Files.CopySiblingLinks(extract); err != nil {
				return nil, &Error{Code: CodeFailed, Message: "the unpacked files could not be checked"}
			}
		}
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
			if data != "" {
				_ = env.Files.RemoveAll(data)
			}
			removeDatabase(ctx, env, "mariadb", db)
		}
		if err := env.Files.ChownTreeMode(stage, uid, webGID, 0o750, 0o640); err != nil {
			undo()
			return nil, &Error{Code: CodeFailed, Message: "the files could not be handed to the site user"}
		}
		if data != "" {
			// The site's own, never the web server's: 0750 with the site's group.
			if env.Files.MkdirAll(data, 0o750) != nil || env.Files.Chown(data, uid, ugid) != nil || env.Files.Chmod(data, 0o750) != nil {
				undo()
				return nil, &Error{Code: CodeFailed, Message: "the data folder could not be made"}
			}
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
		// The app's web server rules go in before its files go live (the
		// placeholder is served the same under any preset).
		undoPreset := func() {}
		if app.Preset != "" && s.Preset != app.Preset {
			prev := s.Preset
			if _, err := changeSite(ctx, env, p.Domain, false, func(x *Site) error {
				x.Preset, x.PageCache = app.Preset, false
				return nil
			}, nil); err != nil {
				undo()
				return nil, &Error{Code: CodeFailed, Message: "the web server rules for " + app.Name + " could not be applied, so everything was undone"}
			}
			undoPreset = func() {
				_, _ = changeSite(ctx, env, p.Domain, false, func(x *Site) error { x.Preset = prev; return nil }, nil)
			}
		}
		// The product is recorded beside the preset and goes back with it.
		if err := setSiteProduct(env, p.Domain, app.ID); err != nil {
			undoPreset()
			undo()
			return nil, &Error{Code: CodeFailed, Message: "the site record could not be saved, so everything was undone"}
		}
		undoPresetOnly := undoPreset
		undoPreset = func() {
			_ = setSiteProduct(env, p.Domain, "")
			undoPresetOnly()
		}
		// Swap the placeholder for the installed app.
		old := base + "/.josjis-placeholder"
		_ = env.Files.RemoveAll(old)
		if err := env.Files.Rename(pub, old); err != nil {
			undoPreset()
			undo()
			return nil, &Error{Code: CodeFailed, Message: "the site folder could not be swapped"}
		}
		if err := env.Files.Rename(stage, pub); err != nil {
			_ = env.Files.Rename(old, pub)
			undoPreset()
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
			out = append(out, map[string]string{"id": a.ID, "name": a.Name, "version": a.Version, "min_php": a.MinPHP,
				"pinned": strconv.FormatBool(a.pinned()), "preset": a.Preset})
		}
		sort.Slice(out, func(i, k int) bool { return out[i]["name"] < out[k]["name"] })
		return map[string]any{"apps": out}, nil
	},
}

func init() {
	RegisterDefs(AppInstall, AppCatalog)
	permissionDocs["oneclick.install"] = permissionInfo{EffectChange, "Installs a one-click app. Joomla or Nextcloud into an empty PHP site: a pinned release checked against the checksum built into the program, a new database, the app's own installer run as the site's user with the admin account chosen in the panel, and for Nextcloud a data folder outside the web root and the site's Nextcloud web server preset. n8n behind a reverse-proxy site: the Docker image pinned by digest, published on 127.0.0.1 at the site's port only, a data volume of its own, an encryption key kept by the agent, and the owner account set from the panel; refused when the memory free now is short, the container gets a hard memory limit that fits it and at most three restarts, and the install is undone if n8n does not answer within three minutes."}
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
