package actions

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"josjis/internal/tuning"
)

// Kind groups components in the setup wizard.
type Kind string

const (
	KindWebServer Kind = "webserver"
	KindRuntime   Kind = "runtime"
	KindDatabase  Kind = "database"
	KindTool      Kind = "tool"
)

// Component is something the user can choose to install. Packages come from
// the distribution's own repositories, which apt verifies against the
// distribution's signing keys. The list is fixed: a client sends only an id.
type Component struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Desc says in a few words what it is for; the pages show it as a tooltip.
	Desc     string   `json:"desc,omitempty"`
	Kind     Kind     `json:"kind"`
	RAMMB    int      `json:"ram_mb"`
	Packages []string `json:"-"`
	// Optional packages are installed afterwards when the distribution has
	// them, and ignored when it does not (Debian 13 splits the Docker command
	// line into docker-cli; Ubuntu 24.04 ships it inside docker.io).
	Optional []string `json:"-"`
	// Leftovers are packages apt installs with the component that keep
	// running after it is removed (Docker's containerd). They go with it only
	// when apt itself lists them as no longer needed: installed automatically
	// and needed by nothing else.
	Leftovers []string `json:"-"`
	Service   string   `json:"service,omitempty"` // key in serviceUnits
	// Repo names a third-party repository the packages may need ("sury", or
	// "mongodb", whose packages exist only there).
	Repo string `json:"repo,omitempty"`
}

var catalog = []Component{
	{ID: "certbot", Name: "Certbot", Desc: "Free HTTPS certificates from Let's Encrypt, for Nginx and Apache", Kind: KindTool, RAMMB: 0, Packages: []string{"certbot"}},
	{ID: "certbot-dns-cloudflare", Name: "Certbot DNS for Cloudflare", Desc: "Lets certbot prove a domain through Cloudflare DNS, for wildcard certificates (*.example.com); needs a Cloudflare API token", Kind: KindTool, RAMMB: 0, Packages: []string{"python3-certbot-dns-cloudflare"}},
	{ID: "clamav", Name: "ClamAV", Desc: "Malware scanner; needs about 1.2 GB of free memory", Kind: KindTool, RAMMB: 0, Packages: []string{"clamav", "clamav-freshclam"}},
	{ID: "nftables", Name: "nftables", Desc: "The firewall the panel manages, and the network limits for sites", Kind: KindTool, RAMMB: 0, Packages: []string{"nftables"}},
	{ID: "docker", Name: "Docker", Desc: "Runs containers with fixed limits", Kind: KindTool, RAMMB: 80, Packages: []string{"docker.io"}, Optional: []string{"docker-cli"}, Leftovers: []string{"containerd", "runc", "tini"}, Service: "docker"},
	{ID: "crowdsec", Name: "CrowdSec", Desc: "Bans addresses that attack the server", Kind: KindTool, RAMMB: 100, Packages: []string{"crowdsec", "crowdsec-firewall-bouncer"}, Service: "crowdsec"},
	{ID: "keepalived", Name: "Keepalived", Desc: "A floating address shared by two servers", Kind: KindTool, RAMMB: 5, Packages: []string{"keepalived"}, Service: "keepalived"},
	{ID: "git", Name: "Git", Desc: "Lets sites deploy from a Git repository", Kind: KindTool, RAMMB: 0, Packages: []string{"git"}},
	{ID: "nginx", Name: "Nginx", Desc: "Fast, light web server and reverse proxy", Kind: KindWebServer, RAMMB: 8, Packages: []string{"nginx"}, Service: "nginx"},
	{ID: "caddy", Name: "Caddy", Desc: "Web server that gets and renews HTTPS certificates by itself", Kind: KindWebServer, RAMMB: 35, Packages: []string{"caddy"}, Service: "caddy"},
	{ID: "apache", Name: "Apache", Desc: "The classic web server, with .htaccess support", Kind: KindWebServer, RAMMB: 30, Packages: []string{"apache2"}, Service: "apache"},
	{ID: "php", Name: "PHP-FPM", Desc: "Runs PHP sites such as WordPress, each as its own user", Kind: KindRuntime, RAMMB: 40, Packages: []string{"php-fpm", "php-cli", "php-mysql", "php-curl", "php-gd", "php-mbstring", "php-xml", "php-zip", "php-intl", "curl"}},
	{ID: "golang", Name: "Go", Desc: "Builds and runs Go applications", Kind: KindRuntime, RAMMB: 0, Packages: []string{"golang-go"}},
	{ID: "nodejs", Name: "Node.js", Desc: "Runs Node.js applications as services", Kind: KindRuntime, RAMMB: 0, Packages: []string{"nodejs"}},
	{ID: "postgresql", Name: "PostgreSQL", Desc: "Relational database for applications", Kind: KindDatabase, RAMMB: 60, Packages: []string{"postgresql"}, Service: "postgresql"},
	{ID: "mariadb", Name: "MariaDB", Desc: "MySQL-compatible database, the one WordPress uses", Kind: KindDatabase, RAMMB: 120, Packages: []string{"mariadb-server"}, Service: "mariadb"},
	{ID: "mongodb", Name: "MongoDB", Desc: "Document database from MongoDB's own repository (third party); needs about 450 MB of memory or more", Kind: KindDatabase, RAMMB: 450, Packages: []string{"mongodb-org-server", "mongodb-mongosh", "mongodb-database-tools"}, Service: "mongodb", Repo: "mongodb"},
	{ID: "redis", Name: "Redis", Desc: "In-memory cache and queue", Kind: KindDatabase, RAMMB: 10, Packages: []string{"redis-server"}, Service: "redis"},
}

func init() {
	// Several PHP versions side by side. Versions the distribution does not ship
	// come from the Sury repository, which an administrator adds first.
	for _, v := range phpVersions {
		pre := "php" + v + "-"
		catalog = append(catalog, Component{
			ID: "php" + v, Name: "PHP " + v, Desc: "PHP " + v + " next to the default one; choose it per site", Kind: KindRuntime, RAMMB: 0,
			Packages: []string{pre + "fpm", pre + "cli", pre + "mysql", pre + "curl", pre + "gd", pre + "mbstring", pre + "xml", pre + "zip", pre + "intl"},
			Service:  "php" + v + "-fpm", Repo: "sury",
		})
	}
}

// Catalog returns the installable components.
func Catalog() []Component {
	out := make([]Component, len(catalog))
	copy(out, catalog)
	return out
}

// FindComponent looks a component up by id.
func FindComponent(id string) (Component, bool) {
	for _, c := range catalog {
		if c.ID == id {
			return c, true
		}
	}
	return Component{}, false
}

const (
	aptGet     = "/usr/bin/apt-get"
	dpkgQuery  = "/usr/bin/dpkg-query"
	pkgTimeout = 15 * time.Minute
)

// aptRun runs apt-get in a throwaway systemd service. Installing packages
// needs the network and write access to /usr and /var, which the agent's own
// sandbox deliberately lacks, so it never happens inside the agent.
func aptRun(ctx context.Context, env *Env, args ...string) error {
	argv := []string{
		"--quiet", "--pipe", "--wait", "--collect",
		"--setenv=DEBIAN_FRONTEND=noninteractive", "--setenv=LANG=C",
		"--property=PrivateTmp=yes", "--property=NoNewPrivileges=no", "--property=TimeoutStartSec=840",
		aptGet,
	}
	_, err := env.Run.Run(ctx, systemdRun, append(argv, args...)...)
	return err
}

// installMu serializes package changes; apt itself allows only one at a time.
var installMu sync.Mutex

type componentParams struct {
	ID string `json:"id"`
	// Force installs even when the memory check says the server is too small.
	Force bool `json:"force,omitempty"`
}

func componentFor(raw json.RawMessage) (Component, error) {
	var p componentParams
	if err := Decode(raw, &p); err != nil {
		return Component{}, err
	}
	c, ok := FindComponent(p.ID)
	if !ok {
		return Component{}, invalid("unknown component")
	}
	return c, nil
}

func componentTarget(raw json.RawMessage) string {
	var p componentParams
	if json.Unmarshal(raw, &p) != nil {
		return ""
	}
	if _, ok := FindComponent(p.ID); ok {
		return p.ID
	}
	return "invalid"
}

type installedInfo struct {
	ID        string `json:"id"`
	Installed bool   `json:"installed"`
	Version   string `json:"version,omitempty"`
}

// parseDpkg reads "package status version" lines. Anything that does not look
// like that (dpkg-query complaints about unknown packages) is ignored.
func parseDpkg(out []byte) map[string]string {
	res := map[string]string{}
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) == 3 && f[1] == "ii" {
			res[f[0]] = f[2]
		}
	}
	return res
}

func installedPackages(ctx context.Context, env *Env) map[string]string {
	args := []string{"-W", "-f=${Package} ${db:Status-Abbrev} ${Version}\\n", "--"}
	for _, c := range catalog {
		args = append(args, c.Packages...)
	}
	// dpkg-query exits 1 when some packages are not known; the lines for the
	// known ones are still printed.
	out, _ := env.Run.Run(ctx, dpkgQuery, args...)
	return parseDpkg(out)
}

// ComponentList reports which catalog components are installed.
var ComponentList = &Def{
	Name:    "component.list",
	MinRole: RoleViewer,
	Timeout: 15 * time.Second,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var none struct{}
		if err := Decode(raw, &none); err != nil {
			return nil, err
		}
		have := installedPackages(ctx, env)
		list := make([]installedInfo, 0, len(catalog))
		for _, c := range catalog {
			info := installedInfo{ID: c.ID, Installed: true}
			for _, p := range c.Packages {
				v, ok := have[p]
				if !ok {
					info.Installed = false
					break
				}
				info.Version = v
			}
			if !info.Installed {
				info.Version = ""
			}
			list = append(list, info)
		}
		return map[string]any{"components": list, "repos": map[string]bool{"sury": suryEnabled(env), "mongodb": mongoRepoEnabled(env)}}, nil
	},
}

// ComponentInstall installs a component's packages from the distribution.
var ComponentInstall = &Def{
	Name:      "component.install",
	MinRole:   RoleAdmin,
	Sensitive: true,
	Timeout:   pkgTimeout,
	Target:    componentTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		c, err := componentFor(raw)
		if err != nil {
			return nil, err
		}
		var fp componentParams
		_ = json.Unmarshal(raw, &fp)
		installMu.Lock()
		defer installMu.Unlock()
		if c.Repo == "sury" && !packageAvailable(ctx, env, c.Packages[0]) && !suryEnabled(env) {
			return nil, invalid("%s is not in this system's own repositories. Add the Sury repository first", c.Name)
		}
		if c.Repo == "mongodb" {
			// Never a repository line for a release or machine the vendor does not build for.
			if _, _, why := mongoSupported(env); why != "" {
				return nil, invalid("%s", why)
			}
			if !mongoRepoEnabled(env) {
				return nil, invalid("MongoDB is not in this system's own repositories. Add the MongoDB repository first")
			}
		}
		if msg := memoryShortfall(ctx, env, c); msg != "" && !fp.Force {
			return nil, &Error{Code: CodeInvalidParams, Message: msg}
		}
		if err := aptRun(ctx, env, "update", "-qq"); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the package lists could not be updated"}
		}
		args := append([]string{"install", "-y", "--no-install-recommends", "-o", "Dpkg::Options::=--force-confold", "--"}, c.Packages...)
		if err := aptRun(ctx, env, args...); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the installation failed"}
		}
		for _, o := range c.Optional {
			_ = aptRun(ctx, env, "install", "-y", "--no-install-recommends", "--", o)
		}
		res := map[string]string{"id": c.ID, "result": "installed"}
		// A database installed with its own defaults can use more memory than a
		// small server has, so it gets the profile for this server right away.
		if c.ID == "mariadb" || c.ID == "postgresql" || c.ID == "redis" {
			targets, _ := tuneTargets(ctx, env)
			for _, t := range targets {
				if t.Component == c.ID && t.Installed && t.Path != "" && t.Changed && (t.Current == "" || strings.HasPrefix(t.Current, tuneHeader)) {
					if writeTuning(ctx, env, c.ID, t) == nil {
						res["tuned"] = "yes"
					}
				}
			}
		}
		// MongoDB gets Josjis's configuration, its sandbox and an admin user
		// right away: it never runs with the package's defaults.
		if c.ID == "mongodb" {
			if err := mongoSetup(ctx, env); err != nil {
				return nil, err
			}
			res["secured"] = "yes"
		}
		// Redis is locked down right away: no site can use it without a login.
		if c.ID == "redis" {
			if _, _, err := redisSecureAll(ctx, env); err != nil {
				return nil, &Error{Code: CodeFailed, Message: "Redis was installed but could not be locked down; run Secure Redis (redis.secure) before any site uses it"}
			}
			res["secured"] = "yes"
		}
		return res, nil
	},
}

// ComponentRemove removes a component's packages. Configuration and data are
// kept (apt remove, not purge), so nothing the user stored is destroyed here.
var ComponentRemove = &Def{
	Name:      "component.remove",
	MinRole:   RoleAdmin,
	Sensitive: true,
	Timeout:   pkgTimeout,
	Target:    componentTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		c, err := componentFor(raw)
		if err != nil {
			return nil, err
		}
		if c.Repo == "sury" {
			if users := sitesOnPHP(env, strings.TrimPrefix(c.ID, "php")); len(users) > 0 {
				return nil, invalid("%s is used by %s. Change those sites to another PHP version first", c.Name, strings.Join(users, ", "))
			}
		}
		if rt := map[string]string{"nodejs": "node", "python": "python"}[c.ID]; rt != "" {
			if users := appsOnRuntime(env, rt); len(users) > 0 {
				return nil, invalid("%s runs the apps %s. Remove those sites first", c.Name, strings.Join(users, ", "))
			}
		}
		installMu.Lock()
		defer installMu.Unlock()
		var pkgs []string
		for _, p := range c.Packages {
			if !keptPackages[p] {
				pkgs = append(pkgs, p)
			}
		}
		if len(pkgs) > 0 {
			if err := removalStaysInside(ctx, env, c.Name, pkgs); err != nil {
				return nil, err
			}
			if c.ID == "mongodb" {
				// MongoDB's package does not stop mongod when it is removed: on a
				// real server mongod kept running from the deleted program (about
				// 180 MB) and the memory budget no longer counted it (2026-12-03).
				if _, err := env.Run.Run(ctx, systemctl, "disable", "--now", "--", mongoUnit); err != nil {
					return nil, &Error{Code: CodeFailed, Message: "MongoDB could not be stopped, so nothing was removed"}
				}
			}
			args := append([]string{"remove", "-y", "--"}, pkgs...)
			if err := aptRun(ctx, env, args...); err != nil {
				return nil, &Error{Code: CodeFailed, Message: "the removal failed"}
			}
			if c.ID == "mongodb" {
				// The sandbox drop-in belongs to the unit that is gone; the
				// configuration, the data and the admin password stay.
				_ = env.Files.Remove(mongodDropIn)
				_, _ = env.Run.Run(ctx, systemctl, "daemon-reload")
			}
		}
		for _, o := range c.Optional {
			if removalStaysInside(ctx, env, c.Name, []string{o}) == nil {
				_ = aptRun(ctx, env, "remove", "-y", "--", o)
			}
		}
		removeLeftovers(ctx, env, c)
		return map[string]string{"id": c.ID, "result": "removed"}, nil
	},
}

// removeLeftovers removes the component's Leftovers that apt's own autoremove
// plan lists (a simulation; nothing else from that plan is touched). Removing
// Docker left containerd running (about 30 MB) on a real server, 2026-12-03.
func removeLeftovers(ctx context.Context, env *Env, c Component) {
	if len(c.Leftovers) == 0 {
		return
	}
	out, err := aptOut(ctx, env, 300, "-s", "-o", "Debug::NoLocking=1", "autoremove")
	if err != nil {
		return
	}
	unneeded := map[string]bool{}
	for _, line := range strings.Split(string(out), "\n") {
		if f := strings.Fields(line); len(f) >= 2 && f[0] == "Remv" {
			pkg, _, _ := strings.Cut(f[1], ":")
			unneeded[pkg] = true
		}
	}
	var rm []string
	for _, l := range c.Leftovers {
		if unneeded[l] {
			rm = append(rm, l)
		}
	}
	if len(rm) == 0 || removalStaysInside(ctx, env, c.Name, rm) != nil {
		return
	}
	_ = aptRun(ctx, env, append([]string{"remove", "-y", "--"}, rm...)...)
}

// appsOnRuntime lists the app sites that run on a runtime (node or python).
func appsOnRuntime(env *Env, rt string) []string {
	sitesMu.Lock()
	defer sitesMu.Unlock()
	list, err := loadSites(env)
	if err != nil {
		return nil
	}
	var out []string
	for _, s := range list {
		if s.Kind == "app" && s.Runtime == rt {
			out = append(out, s.Domain)
		}
	}
	return out
}

// keptPackages are never removed with a component, because the system and
// other software need them. On Debian 13, "apt-get remove python3" also
// removes certbot, cloud-init, netplan.io and unattended-upgrades (seen on a
// real server when the Python component was removed); curl comes with PHP but
// is usually there before it.
var keptPackages = map[string]bool{"python3": true, "curl": true}

// removalStaysInside asks apt what removing pkgs would remove (a simulation,
// no lock, nothing changed) and refuses when that is more than pkgs: apt
// removes every installed package that depends on one of them.
func removalStaysInside(ctx context.Context, env *Env, name string, pkgs []string) error {
	args := append([]string{"-s", "-o", "Debug::NoLocking=1", "remove", "--"}, pkgs...)
	out, err := aptOut(ctx, env, 300, args...)
	if err != nil {
		return &Error{Code: CodeFailed, Message: "apt could not work out what the removal would do; nothing was removed"}
	}
	own := map[string]bool{}
	for _, p := range pkgs {
		own[p] = true
	}
	var extra []string
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) < 2 || f[0] != "Remv" {
			continue
		}
		pkg, _, _ := strings.Cut(f[1], ":")
		if !own[pkg] && debPkgRe.MatchString(pkg) {
			extra = append(extra, pkg)
		}
	}
	if len(extra) == 0 {
		return nil
	}
	more := ""
	if len(extra) > 8 {
		more = fmt.Sprintf(" and %d more", len(extra)-8)
		extra = extra[:8]
	}
	return invalid("removing %s would also remove %s%s, which need it; nothing was removed", name, strings.Join(extra, ", "), more)
}

// systemReserveMB is what the system, the panel and the agent need before any
// component runs. It was measured on a small Debian server.
const systemReserveMB = 130

// memoryShortfall says why installing c would not fit in this server's memory,
// or "" when it fits. It counts the estimated memory of what is installed and
// of c against the total, less the reserve. The numbers are estimates, so a
// person who knows better can force the install.
func memoryShortfall(ctx context.Context, env *Env, c Component) string {
	srv := serverFacts(env)
	used := componentsUsedMB(ctx, env, srv, c.ID)
	need := tuning.Estimate(c.ID, srv)
	budget := srv.RAMMB - systemReserveMB
	if used+need <= budget {
		return ""
	}
	return fmt.Sprintf("not enough memory: %s needs about %d MB and the components already installed use about %d MB, but this server has about %d MB to give (%d MB in total). Add memory or swap, or install it anyway with force", c.Name, need, used, budget, srv.RAMMB)
}

// componentsUsedMB adds up the estimated memory of the installed components,
// leaving out the one with this id ("" leaves out none).
func componentsUsedMB(ctx context.Context, env *Env, srv tuning.Server, skip string) int {
	have := installedPackages(ctx, env)
	used := 0
	for _, x := range catalog {
		if x.ID == skip {
			continue
		}
		in := true
		for _, pkg := range x.Packages {
			if _, ok := have[pkg]; !ok {
				in = false
				break
			}
		}
		if in {
			used += tuning.Estimate(x.ID, srv)
		}
	}
	return used
}
