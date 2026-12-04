package actions

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"errors"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"josjis/internal/validate"
)

const (
	systemdRun    = "/usr/bin/systemd-run"
	gitBin        = "/usr/bin/git"
	keysDir       = "/var/lib/josjis-agent/keys"
	keepReleases  = 5
	deployTimeout = 5 * time.Minute
	unprivileged  = 65534 // nobody: owns a release while it is being downloaded
)

// releaseIDMu makes choosing a release id and creating its folder one step, so
// two prepares at the same moment get two ids.
var releaseIDMu sync.Mutex

// freeReleaseID is the id of a new release: the time to the second, or, when a
// release (a folder or its record) or what taken says is in use has that id,
// the next second that is free. The ids stay in the same format, sorted by
// time, and never repeat, so two prepares in one second both work. At most a
// few releases exist at once, so the id is at most a few seconds ahead.
func freeReleaseID(env *Env, base string, taken func(id string) bool) string {
	t := time.Now().UTC()
	if env.Now != nil {
		t = env.Now().UTC()
	}
	for i := 0; i < 600; i++ {
		id := t.Format("20060102-150405")
		d := base + "/releases/" + id
		if !env.Files.Exists(d) && !env.Files.Exists(d+".json") && (taken == nil || !taken(id)) {
			return id
		}
		t = t.Add(time.Second)
	}
	return t.Format("20060102-150405") // every second is taken: the caller's own check refuses it
}

var releaseIDRe = regexp.MustCompile(`^(initial|[0-9]{8}-[0-9]{6})$`)

// ReleaseMeta describes one release. It lives next to the release, outside
// the tree the web server shows.
type ReleaseMeta struct {
	ID      string `json:"id"`
	Repo    string `json:"repo,omitempty"`
	Ref     string `json:"ref,omitempty"`
	Dir     string `json:"dir,omitempty"`
	Created int64  `json:"created"`
	// Artifact is the SHA-256 of the build a release was unpacked from, and
	// Branch the branch name it was tagged with (docs/artifact-deploy-design.md).
	Artifact string `json:"artifact,omitempty"`
	Branch   string `json:"branch,omitempty"`
	// Commit is the full id of the commit a Git deploy checked out (HEAD after
	// the clone, read in the same sandboxed unit); empty when git did not say.
	Commit string `json:"commit,omitempty"`
	// A release of a PHP site in release mode (phprelease.go): the links it was
	// made with, its writable folders and the web folder, so a rollback and a
	// restore find it as it was.
	PHP      bool          `json:"php,omitempty"`
	Links    []ReleaseLink `json:"links,omitempty"`
	Writable []string      `json:"writable,omitempty"`
	WebDir   string        `json:"web_dir,omitempty"`
	// Phase 2 (prepared releases and release commands): a release that was
	// prepared and not switched to yet, until when it may still be switched
	// to, when it went live, and the commands run on it.
	Prepared      bool             `json:"prepared,omitempty"`
	PreparedUntil int64            `json:"prepared_until,omitempty"`
	Switched      int64            `json:"switched,omitempty"`
	Commands      []ReleaseCommand `json:"commands,omitempty"`
}

type deployParams struct {
	Domain  string `json:"domain"`
	Repo    string `json:"repo"`
	Ref     string `json:"ref"`
	Dir     string `json:"dir"`
	Release string `json:"release"`
	// Prepare asks a deploy of a PHP site in release mode to stop before the
	// switch: the release is checked, made root's and linked, and waits for
	// release.switch. A webhook deploy never sets it.
	Prepare bool `json:"prepare"`
}

func (p deployParams) site() (string, error) {
	if err := validate.Domain(p.Domain); err != nil {
		return "", invalid("the domain is not valid")
	}
	return webRoot + "/" + p.Domain, nil
}

func deployTarget(raw json.RawMessage) string {
	var p deployParams
	if json.Unmarshal(raw, &p) != nil || validate.Domain(p.Domain) != nil {
		return "invalid"
	}
	return p.Domain
}

// deployableSite finds a static site, an app or a PHP site in release mode the
// panel manages.
func deployableSite(env *Env, domain string) (Site, error) {
	sitesMu.Lock()
	defer sitesMu.Unlock()
	list, err := loadSites(env)
	if err != nil {
		return Site{}, &Error{Code: CodeFailed, Message: "the site list could not be read"}
	}
	for _, s := range list {
		if s.Domain != domain {
			continue
		}
		switch {
		case s.Kind == "static" || s.Kind == "app":
			return s, nil
		case s.Kind == "php" && s.Releases:
			return s, nil
		case s.Kind == "php":
			return Site{}, invalid("a PHP site takes deployments in release mode only: turn it on in the Deployments tab (for a new or empty site)")
		}
	}
	return Site{}, invalid("deployments are for static sites, apps and PHP sites in release mode the panel manages")
}

// requireStaticSite is kept for callers that only need the check.
func requireStaticSite(env *Env, domain string) error {
	_, err := deployableSite(env, domain)
	return err
}

// DeployKey returns the site's deploy key, creating it the first time. The
// private half never leaves the server.
var DeployKey = &Def{
	Name: "deploy.key", MinRole: RoleAdmin, Sensitive: true, Timeout: 15 * time.Second, Target: deployTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p deployParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if _, err := p.site(); err != nil {
			return nil, err
		}
		if err := requireStaticSite(env, p.Domain); err != nil {
			return nil, err
		}
		priv, pub := keysDir+"/"+p.Domain, keysDir+"/"+p.Domain+".pub"
		if b, err := env.Files.ReadFile(pub); err == nil {
			return map[string]string{"public_key": strings.TrimSpace(string(b))}, nil
		}
		pk, sk, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the key could not be created"}
		}
		block, err := ssh.MarshalPrivateKey(sk, "josjis deploy key for "+p.Domain)
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the key could not be created"}
		}
		sshPub, err := ssh.NewPublicKey(pk)
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the key could not be created"}
		}
		text := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPub))) + " josjis-" + p.Domain
		if err := env.Files.MkdirAll(keysDir, 0o700); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the key folder could not be created"}
		}
		if err := env.Files.WriteAtomic(priv, pem.EncodeToMemory(block), 0o600); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the key could not be saved"}
		}
		if err := env.Files.WriteAtomic(pub, []byte(text+"\n"), 0o644); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the key could not be saved"}
		}
		return map[string]string{"public_key": text}, nil
	},
}

// cloneArgv builds the command that downloads a repository. It runs in a
// throwaway, sandboxed systemd service as an unprivileged user, never as root
// and never inside the agent. Everything variable has been validated.
func cloneArgv(repo, ref, dest, keyPath string) []string {
	ssh := strings.HasPrefix(repo, "git@")
	a := []string{
		"--quiet", "--pipe", "--wait", "--collect",
		"--property=User=65534", "--property=Group=65534",
		"--property=NoNewPrivileges=yes", "--property=CapabilityBoundingSet=",
		"--property=ProtectSystem=strict", "--property=ProtectHome=yes",
		"--property=PrivateTmp=yes", "--property=PrivateDevices=yes",
		"--property=ProtectKernelTunables=yes", "--property=ProtectControlGroups=yes",
		"--property=RestrictNamespaces=yes", "--property=LockPersonality=yes",
		"--property=RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX",
		linkLocalDeny,
		"--property=MemoryMax=256M", "--property=TasksMax=64", "--property=RuntimeMaxSec=240",
		"--property=ReadWritePaths=" + dest,
		"--setenv=HOME=/tmp", "--setenv=GIT_TERMINAL_PROMPT=0",
		"--setenv=GIT_CONFIG_NOSYSTEM=1", "--setenv=GIT_CONFIG_GLOBAL=/dev/null",
	}
	cfg := []string{
		"-c", "core.hooksPath=/dev/null",
		"-c", "protocol.allow=never", "-c", "protocol.https.allow=always", "-c", "protocol.ssh.allow=always",
		"-c", "transfer.fsckObjects=true", "-c", "submodule.recurse=false",
	}
	if ssh {
		a = append(a, "--property=LoadCredential=key:"+keyPath)
		cfg = append(cfg, "-c", "core.sshCommand="+sshCommand(repo))
	}
	// The clone and the read of the commit it checked out run in the same
	// unit, through a fixed script: every variable is a positional argument.
	a = append(a, shBin, "-c", cloneScript, "sh", dest, gitBin)
	a = append(a, cfg...)
	return append(a, "clone", "--depth", "1", "--no-tags", "--single-branch", "--no-recurse-submodules", "--branch", ref, "--", repo, dest)
}

// cloneScript runs the clone given as its arguments after the folder, then
// prints the commit the folder's HEAD points at on a line of its own. A
// failed clone exits with git's status; a failed read only leaves the line out.
const cloneScript = `d=$1; shift; "$@" || exit; h=$(` + gitBin + ` -c core.hooksPath=/dev/null -C "$d" rev-parse --verify --quiet "HEAD^{commit}") || exit 0; printf '` + headMarker + `%s\n' "$h"`

const (
	shBin      = "/bin/sh"
	headMarker = "josjis-head "
)

var commitRe = regexp.MustCompile(`^[0-9a-f]{40}$`)

// cloneCommit is the commit printed by cloneScript: the last marker line of
// the output, kept only when it is a full 40-hex commit id.
func cloneCommit(out []byte) string {
	commit := ""
	for _, line := range strings.Split(string(out), "\n") {
		if rest, ok := strings.CutPrefix(strings.TrimRight(line, "\r"), headMarker); ok {
			commit = rest
		}
	}
	if !commitRe.MatchString(commit) {
		return ""
	}
	return commit
}

// pinnedHostKeys are the published ed25519 host keys of the big git hosts. A
// clone from one of them checks the key strictly, so a hijacked network path
// cannot swap in another server on the first connection.
var pinnedHostKeys = map[string]string{
	"github.com":    "AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl",
	"gitlab.com":    "AAAAC3NzaC1lZDI1NTE5AAAAIAfuCHKVTjquxvt6CM6tdG4SLp1Btn/nOeHHE5UOzRdf",
	"bitbucket.org": "AAAAC3NzaC1lZDI1NTE5AAAAIIazEu89wgQZ4bqs3d63QSMzYVa0MuJ2e2gKTKqu+UUO",
}

// sshCommand is the ssh invocation for a clone. Known hosts are pinned and
// checked strictly; any other host is trusted on first use inside the
// throwaway unit (the file does not outlive it).
func sshCommand(repo string) string {
	base := `-i "$CREDENTIALS_DIRECTORY/key" -o IdentitiesOnly=yes -o BatchMode=yes -o UserKnownHostsFile=/tmp/known_hosts`
	host := strings.TrimPrefix(repo, "git@")
	if i := strings.IndexByte(host, ':'); i >= 0 {
		host = host[:i]
	}
	if key, ok := pinnedHostKeys[host]; ok {
		return `sh -c 'printf "%s\n" "` + host + ` ssh-ed25519 ` + key + `" > /tmp/known_hosts; exec ssh "$@"' ssh ` + base + ` -o StrictHostKeyChecking=yes -o HostKeyAlgorithms=ssh-ed25519`
	}
	return "ssh " + base + " -o StrictHostKeyChecking=accept-new"
}

// DeployRun downloads a branch or tag into a new release and switches the
// site to it. Nothing from the repository is executed: the files are only
// served.
var DeployRun = &Def{
	Name: "deploy.run", MinRole: RoleAdmin, Sensitive: true, Timeout: deployTimeout, Target: deployTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p deployParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		return runDeploy(ctx, env, p)
	},
}

// runDeploy is the work behind deploy.run and deploy.auto.
func runDeploy(ctx context.Context, env *Env, p deployParams) (any, error) {
	return runDeployKey(ctx, env, p, p.Domain)
}

// runDeployKey is runDeploy with the deploy key of another site: a preview is
// downloaded with the key of the live site it belongs to. keyDomain is never a
// parameter of an action, only chosen by code.
func runDeployKey(ctx context.Context, env *Env, p deployParams, keyDomain string) (any, error) {
	{
		base, err := p.site()
		if err != nil {
			return nil, err
		}
		if p.Release != "" {
			return nil, invalid("unexpected field")
		}
		if validate.RepoURL(p.Repo) != nil {
			return nil, invalid("only git@host:owner/name and https repositories are allowed")
		}
		if validate.GitRef(p.Ref) != nil {
			return nil, invalid("the branch or tag is not valid")
		}
		if p.Dir != "" && validate.RelPath(p.Dir) != nil {
			return nil, invalid("the folder is not valid")
		}
		site, err := deployableSite(env, p.Domain)
		if err != nil {
			return nil, err
		}
		if site.Kind == "php" && p.Dir != "" {
			return nil, invalid("a PHP site is deployed from the top of the repository: leave the folder empty (commit the built tree to a deploy branch instead)")
		}
		if p.Prepare {
			if err := preparedRoom(env, site); err != nil {
				return nil, err
			}
		}
		pkgs := installedPackages(ctx, env)
		if _, ok := pkgs["git"]; !ok {
			return nil, invalid("install Git from Components first")
		}
		if site.Kind == "app" {
			if err := appRuntimeMissing(pkgs, site); err != nil {
				return nil, err
			}
		}
		keyPath := keysDir + "/" + keyDomain
		if strings.HasPrefix(p.Repo, "git@") && !env.Files.Exists(keyPath) {
			return nil, invalid("create the deploy key first")
		}
		releaseIDMu.Lock()
		id := freeReleaseID(env, base, func(id string) bool {
			return env.Files.Exists(webRoot + "/.deploy-" + site.Domain + "-" + id)
		})
		dest := base + "/releases/" + id
		// download is where the downloader writes. A PHP site's folder is the
		// site's, 0750 for the web server's group, so the downloader cannot even
		// reach releases/ in it (found on a real server: "could not create
		// leading directories ... Permission denied"). It downloads into a
		// root-owned folder beside the sites instead, and the tree is moved into
		// releases/ once it is root's and checked.
		download := dest
		if site.Kind == "php" {
			download = webRoot + "/.deploy-" + site.Domain + "-" + id
		}
		if env.Files.Exists(dest) || env.Files.Exists(download) {
			releaseIDMu.Unlock()
			return nil, invalid("a release with this time already exists; try again")
		}
		err = env.Files.MkdirAll(download, 0o755)
		releaseIDMu.Unlock() // the folder is made: no other call can choose this id now
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the release folder could not be created"}
		}
		cleanup := func() {
			_ = env.Files.RemoveAll(download)
			_ = env.Files.RemoveAll(dest)
			_ = env.Files.Remove(dest + ".json")
		}
		// The downloader runs as an unprivileged user and must own its target.
		if err := env.Files.Chown(download, unprivileged, unprivileged); err != nil {
			cleanup()
			return nil, &Error{Code: CodeFailed, Message: "the release folder could not be prepared"}
		}
		out, err := env.Run.Run(ctx, systemdRun, cloneArgv(p.Repo, p.Ref, download, keyPath)...)
		if err != nil {
			cleanup()
			msg := "the repository could not be downloaded; check the address, the branch and the deploy key"
			if why := gitFailure(out); why != "" {
				msg += " (git: " + why + ")"
			}
			return nil, &Error{Code: CodeFailed, Message: msg}
		}
		// The release was written by the unprivileged downloader. It becomes
		// root's, writable by root only, before anything else looks at it, so no
		// process of that user can change it any more (a walk on descriptors).
		if err := releaseOwnedByRoot(env, download); err != nil {
			cleanup()
			return nil, &Error{Code: CodeFailed, Message: "the downloaded files could not be prepared"}
		}
		_ = env.Files.RemoveAll(download + "/.git")
		if _, err := env.Files.StripSymlinks(download); err != nil {
			cleanup()
			return nil, &Error{Code: CodeFailed, Message: "the downloaded files could not be checked"}
		}
		if download != dest {
			// releases/ is made root's first, so the site cannot have put a
			// folder or a link of its own there; the rename never follows a link.
			if err := lockReleasesDir(env, base); err != nil {
				cleanup()
				return nil, err
			}
			if err := env.Files.Rename(download, dest); err != nil {
				cleanup()
				return nil, &Error{Code: CodeFailed, Message: "the release folder could not be created"}
			}
		}
		link := "releases/" + id
		if p.Dir != "" {
			if !env.Files.Exists(dest + "/" + p.Dir) {
				cleanup()
				return nil, invalid("that folder does not exist in the repository")
			}
			link += "/" + p.Dir
		}
		if site.Kind == "php" {
			// Checked, prepared, recorded, switched and checked over HTTP; on any
			// failure the new release is removed and the old one stays live.
			return phpRelease(ctx, env, site.Domain, id, ReleaseMeta{Repo: p.Repo, Ref: p.Ref, Created: nowOf(env).Unix(), Commit: cloneCommit(out)}, p.Prepare)
		}
		if site.Kind == "app" {
			root := dest
			if p.Dir != "" {
				root += "/" + p.Dir
			}
			if err := checkAppRelease(env, site, root); err != nil {
				cleanup()
				return nil, err
			}
		}
		commit := cloneCommit(out)
		meta, _ := json.Marshal(ReleaseMeta{ID: id, Repo: p.Repo, Ref: p.Ref, Dir: p.Dir, Created: nowOf(env).Unix(), Commit: commit})
		if err := env.Files.WriteAtomic(base+"/releases/"+id+".json", meta, releaseRecordMode); err != nil {
			cleanup()
			return nil, &Error{Code: CodeFailed, Message: "the release could not be recorded"}
		}
		prev, _ := env.Files.Readlink(base + "/current")
		if err := env.Files.Symlink(link, base+"/current"); err != nil {
			cleanup()
			return nil, &Error{Code: CodeFailed, Message: "the site could not be switched to the new release"}
		}
		if site.Kind == "app" {
			if err := startOrPutBack(ctx, env, site, base, prev); err != nil {
				cleanup()
				return nil, err
			}
		}
		pruneReleases(env, base, link)
		res := map[string]string{"release": id, "result": "live"}
		if commit != "" {
			res["commit"] = commit
		}
		return res, nil
	}
}

// startOrPutBack starts an app on the release current now points at and checks
// that it runs and answers on its port. When it does not, current goes back to
// prev and the app is started there again.
func startOrPutBack(ctx context.Context, env *Env, site Site, base, prev string) error {
	err := restartAppSite(ctx, env, site)
	if err == nil {
		err = deployAppHealthy(ctx, env, site)
	}
	if err == nil {
		return nil
	}
	if prev != "" && releaseLinkOK(prev) {
		_ = env.Files.Symlink(prev, base+"/current")
		_ = startApp(ctx, env, site.Domain)
		return &Error{Code: CodeFailed, Message: "the app did not start or did not answer on its port on the new release; the previous release was put back (see the app's logs)"}
	}
	return &Error{Code: CodeFailed, Message: "the app did not start or did not answer on its port (see the app's logs)"}
}

// gitFailure is git's own reason from the output of a failed clone: the last
// "fatal:" line, printable ASCII only and short, for the deploy's error.
func gitFailure(out []byte) string {
	why := ""
	for _, line := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(line, "fatal: ") {
			why = strings.TrimPrefix(line, "fatal: ")
		}
	}
	clean := strings.Map(func(r rune) rune {
		if r < 0x20 || r > 0x7e {
			return -1
		}
		return r
	}, why)
	if len(clean) > 160 {
		clean = clean[:160] + "..."
	}
	return strings.TrimSpace(clean)
}

// checkAppRelease checks that a release folder holds what the app's runtime
// starts: the Go binary "app", the Node entry file or a Python module.
func checkAppRelease(env *Env, site Site, root string) error {
	want := "app"
	if site.Runtime == "node" {
		want = site.Entry
	}
	if site.Runtime == "python" {
		want = pythonModuleFiles(site.Entry)[0]
	}
	found := env.Files.Exists(root + "/" + want)
	if site.Runtime == "python" {
		found = false
		for _, f := range pythonModuleFiles(site.Entry) {
			found = found || env.Files.Exists(root+"/"+f)
		}
	}
	if !found {
		return invalid("the release has no %s", want)
	}
	return nil
}

// pruneReleases keeps the newest few releases and whichever one is live.
func pruneReleases(env *Env, base, live string) {
	names, err := env.Files.ReadDir(base + "/releases")
	if err != nil {
		return
	}
	var ids []string
	for _, n := range names {
		if releaseIDRe.MatchString(n) && n != "initial" {
			ids = append(ids, n)
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(ids)))
	i := 0
	now := nowOf(env).Unix()
	for _, id := range ids {
		isLive := strings.HasPrefix(live, "releases/"+id)
		// A prepared release of a PHP site waits for its switch and is not one
		// of the kept ones; once its time is over it goes.
		if b, err := env.Files.ReadFile(base + "/releases/" + id + ".json"); err == nil && !isLive {
			var m ReleaseMeta
			if json.Unmarshal(b, &m) == nil && m.Prepared {
				if m.PreparedUntil > now {
					continue
				}
				_ = env.Files.RemoveAll(base + "/releases/" + id)
				_ = env.Files.Remove(base + "/releases/" + id + ".json")
				continue
			}
		}
		pos := i
		i++
		if pos < keepReleases || isLive {
			continue
		}
		_ = env.Files.RemoveAll(base + "/releases/" + id)
		_ = env.Files.Remove(base + "/releases/" + id + ".json")
	}
}

// DeployList shows a site's releases, newest first, and which one is live.
var DeployList = &Def{
	Name: "deploy.list", MinRole: RoleOperator, Timeout: 10 * time.Second, Target: deployTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p deployParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		base, err := p.site()
		if err != nil {
			return nil, err
		}
		names, err := env.Files.ReadDir(base + "/releases")
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				names = nil
			} else {
				return nil, &Error{Code: CodeFailed, Message: "the releases could not be read"}
			}
		}
		live, _ := env.Files.Readlink(base + "/current")
		// A PHP site in release mode is served from the release its record names;
		// current is written after the switch, for processes and tasks.
		phpLive, isPHP := "", false
		if s, err := siteByDomain(env, p.Domain); err == nil && s.Kind == "php" && s.Releases {
			phpLive, isPHP = s.Release, true
		}
		type row struct {
			ReleaseMeta
			Live bool `json:"live"`
			// Expired is a prepared release whose time to be switched to is over.
			Expired bool `json:"expired,omitempty"`
		}
		now := nowOf(env).Unix()
		out := []row{}
		for _, n := range names {
			if !releaseIDRe.MatchString(n) {
				continue
			}
			m := ReleaseMeta{ID: n}
			if b, err := env.Files.ReadFile(base + "/releases/" + n + ".json"); err == nil {
				_ = json.Unmarshal(b, &m)
				m.ID = n
				if !commitRe.MatchString(m.Commit) {
					m.Commit = ""
				}
			}
			isLive := live == "releases/"+n || strings.HasPrefix(live, "releases/"+n+"/")
			if isPHP {
				isLive = n == phpLive
			}
			out = append(out, row{m, isLive, m.Prepared && m.PreparedUntil <= now})
		}
		sort.Slice(out, func(i, j int) bool { return out[i].ID > out[j].ID })
		res := map[string]any{"releases": out}
		if isPHP {
			res["php"] = true
			// The record is the truth; a current link that disagrees (the agent
			// stopped between the two) is put right by the next deploy or rollback.
			res["current_differs"] = phpLive != "" && live != "releases/"+phpLive
		}
		return res, nil
	},
}

// DeployRollback points the site at an earlier release.
var DeployRollback = &Def{
	Name: "deploy.rollback", MinRole: RoleAdmin, Sensitive: true, Timeout: 2 * time.Minute, Target: deployTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p deployParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		base, err := p.site()
		if err != nil {
			return nil, err
		}
		if p.Repo != "" || p.Ref != "" || p.Dir != "" || p.Prepare {
			return nil, invalid("unexpected field")
		}
		if !releaseIDRe.MatchString(p.Release) {
			return nil, invalid("the release is not valid")
		}
		site, err := deployableSite(env, p.Domain)
		if err != nil {
			return nil, err
		}
		if site.Kind == "php" {
			return rollbackPHPRelease(ctx, env, site.Domain, p.Release)
		}
		dir := base + "/releases/" + p.Release
		if !env.Files.Exists(dir) {
			return nil, invalid("no such release")
		}
		link := "releases/" + p.Release
		if b, err := env.Files.ReadFile(dir + ".json"); err == nil {
			var m ReleaseMeta
			if json.Unmarshal(b, &m) == nil && m.Dir != "" && validate.RelPath(m.Dir) == nil {
				link += "/" + m.Dir
			}
		}
		if err := env.Files.Symlink(link, base+"/current"); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the site could not be switched"}
		}
		if site.Kind == "app" {
			if err := restartAppSite(ctx, env, site); err != nil {
				return nil, err
			}
		}
		return map[string]string{"release": p.Release, "result": "live"}, nil
	},
}
