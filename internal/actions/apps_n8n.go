package actions

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"
)

// n8n as a one-click app. Its npm package pulls hundreds of dependencies that
// no published checksum covers, so it is run from the project's own Docker
// image, pinned by digest: Docker refuses an image whose content does not
// hash to it, so the whole file system (n8n and every dependency) is fixed.
// It goes behind an existing reverse-proxy site of the panel, published on
// 127.0.0.1 at that site's port only, keeps its data (SQLite) in a Docker
// volume of its own, and its owner account is set from the panel (a bcrypt
// hash through n8n's N8N_INSTANCE_OWNER_* settings), so no visitor can claim
// the instance first.

// pinnedImageRe is an image named by digest only.
var pinnedImageRe = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]*(/[a-z0-9][a-z0-9._-]*){1,3}@sha256:[0-9a-f]{64}$`)

// n8nKeyDir holds each instance's encryption key, readable by root only.
const n8nKeyDir = "/var/lib/josjis-agent/n8n"

// n8nNames derives the container and volume names from the validated domain.
func n8nNames(domain string) (container, volume string) {
	h := sha256.Sum256([]byte(domain))
	id := hex.EncodeToString(h[:6])
	return "n8n-" + id, "josjis-n8n-" + id
}

func n8nKeyFile(container string) string { return n8nKeyDir + "/" + container + ".env" }

// n8nEnv is the whole environment of the container: constants and values the
// agent made or validated, one per line for docker's --env-file.
func n8nEnv(domain, key, user, email, hash string) string {
	base := "https://" + domain + "/"
	vars := [][2]string{
		{"N8N_HOST", domain}, {"N8N_PORT", "5678"}, {"N8N_PROTOCOL", "https"},
		{"N8N_EDITOR_BASE_URL", base}, {"WEBHOOK_URL", base},
		// The panel's web server is the one proxy in front.
		{"N8N_PROXY_HOPS", "1"},
		// The site's proxy passes no WebSocket upgrade; server-sent events go through.
		{"N8N_PUSH_BACKEND", "sse"},
		{"N8N_ENCRYPTION_KEY", key},
		{"DB_TYPE", "sqlite"},
		{"N8N_DIAGNOSTICS_ENABLED", "false"}, {"N8N_VERSION_NOTIFICATIONS_ENABLED", "false"},
		{"N8N_BLOCK_ENV_ACCESS_IN_NODE", "true"},
		{"N8N_INSTANCE_OWNER_MANAGED_BY_ENV", "true"},
		{"N8N_INSTANCE_OWNER_EMAIL", email}, {"N8N_INSTANCE_OWNER_FIRST_NAME", user}, {"N8N_INSTANCE_OWNER_LAST_NAME", "Owner"},
		{"N8N_INSTANCE_OWNER_PASSWORD_HASH", hash},
	}
	var b strings.Builder
	for _, v := range vars {
		b.WriteString(v[0] + "=" + v[1] + "\n")
	}
	return b.String()
}

// n8nInstall runs the pinned n8n image for a reverse-proxy site.
func n8nInstall(ctx context.Context, env *Env, p appInstallParams, app *oneClick) (any, error) {
	sitesMu.Lock()
	list, lerr := loadSites(env)
	sitesMu.Unlock()
	if lerr != nil {
		return nil, &Error{Code: CodeFailed, Message: "the site list could not be read"}
	}
	var s Site
	found := false
	for _, x := range list {
		if x.Domain == p.Domain && x.Kind == "proxy" {
			s, found = x, true
		}
	}
	if !found {
		return nil, invalid("%s goes behind a reverse-proxy site of the panel: add the domain as a reverse proxy to a free local port first", app.Name)
	}
	if s.Isolated {
		return nil, invalid("the site is isolated")
	}
	if !app.pinned() {
		return nil, invalid("%s %s has no pinned image digest in this build (TODO-PIN), so it cannot be installed", app.Name, app.Version)
	}
	if err := dockerInstalled(ctx, env); err != nil {
		return nil, err
	}
	if msg := appMemoryShortfall(ctx, env, app); msg != "" {
		return nil, invalid("%s", msg)
	}
	limits, msg := containerLimitsFor(app, memoryNow(env))
	if msg != "" {
		return nil, invalid("%s", msg)
	}
	name, vol := n8nNames(p.Domain)
	containers, err := listContainers(ctx, env)
	if err != nil {
		return nil, err
	}
	if hasContainer(containers, name) {
		return nil, invalid("%s is already installed for this site (container %s)", app.Name, name)
	}
	if len(containers) >= maxContainers {
		return nil, invalid("too many containers")
	}
	if _, err := env.Run.Run(ctx, systemdRun, dockerArgs("volume", "inspect", "--", vol)...); err == nil {
		return nil, invalid("the data volume %s already exists; remove it on purpose before installing again (it is never reused or overwritten)", vol)
	}
	if env.Files.Exists(n8nKeyFile(name)) {
		return nil, invalid("an encryption key for %s is still kept; remove %s first", name, n8nKeyFile(name))
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(p.AdminPassword), 12)
	if err != nil {
		return nil, &Error{Code: CodeFailed, Message: "the password could not be hashed"}
	}
	key, err := randomSecret(48)
	if err != nil {
		return nil, &Error{Code: CodeFailed, Message: "no random key could be made"}
	}
	// Docker checks the image's content against the digest while pulling.
	if _, err := env.Run.Run(ctx, systemdRun, dockerArgs("pull", "--quiet", "--", app.Image)...); err != nil {
		return nil, &Error{Code: CodeFailed, Message: "the pinned " + app.Name + " image could not be pulled"}
	}
	undo := func() {
		// Also when the action's own time is up (a start watch that ran out).
		uctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		_, _ = env.Run.Run(uctx, systemdRun, dockerArgs("rm", "-f", "--", name)...)
		_, _ = env.Run.Run(uctx, systemdRun, dockerArgs("volume", "rm", "-f", "--", vol)...)
		_ = env.Files.Remove(n8nKeyFile(name))
	}
	// The key is kept by the agent alone (root, 0600), so the container can be
	// made again with the same key; n8n also keeps it in its own volume.
	if env.Files.MkdirAll(n8nKeyDir, 0o700) != nil || env.Files.Chmod(n8nKeyDir, 0o700) != nil ||
		env.Files.WriteAtomic(n8nKeyFile(name), []byte("N8N_ENCRYPTION_KEY="+key+"\n"), 0o600) != nil {
		undo()
		return nil, &Error{Code: CodeFailed, Message: "the encryption key could not be kept"}
	}
	if _, err := env.Run.Run(ctx, systemdRun, dockerArgs("volume", "create", "--label", dockerLabel, "--", vol)...); err != nil {
		undo()
		return nil, &Error{Code: CodeFailed, Message: "the data volume could not be created"}
	}
	args := n8nRunArgs(name, vol, s.Port, app.Image, limits)
	ir, ok := env.Run.(InputRunner)
	if !ok {
		undo()
		return nil, &Error{Code: CodeFailed, Message: "this runner cannot pass input"}
	}
	if _, err := ir.RunInput(ctx, systemdRun, []byte(n8nEnv(p.Domain, key, p.AdminUser, p.AdminEmail, string(hash))), dockerArgs(args...)...); err != nil {
		undo()
		return nil, &Error{Code: CodeFailed, Message: app.Name + " could not be started (is port " + strconv.Itoa(s.Port) + " free?), so everything was undone"}
	}
	if why := containerStartWatch(ctx, env, name, s.Port, "/healthz", limits.MemoryMB); why != "" {
		undo()
		return nil, &Error{Code: CodeFailed, Message: app.Name + " " + why + ", so the container was stopped and everything was undone"}
	}
	if err := setSiteProduct(env, p.Domain, productN8n); err != nil {
		undo()
		return nil, &Error{Code: CodeFailed, Message: "the site record could not be saved, so everything was undone"}
	}
	return map[string]string{"domain": p.Domain, "app": app.ID, "version": app.Version, "url": "https://" + p.Domain + "/",
		"login": "https://" + p.Domain + app.Login, "container": name, "volume": vol, "admin_user": p.AdminEmail,
		"memory_mb": strconv.Itoa(limits.MemoryMB)}, nil
}

// n8nRunArgs is the docker run argument vector of the n8n container. The
// memory limit is hard (--memory-swap equal to --memory: no swap), so using
// too much kills the container early instead of pushing the whole server into
// swapping or the kernel's global OOM; --oom-score-adj makes it the kernel's
// first choice if the server runs out of memory anyway; and the restart
// policy gives up after three failures, so a crash loop ends as a stopped
// container the panel shows, not as an endless cycle of starts.
func n8nRunArgs(name, vol string, port int, image string, l containerLimits) []string {
	mem := strconv.Itoa(l.MemoryMB) + "m"
	return []string{"run", "-d", "--name", name, "--label", dockerLabel, "--restart", "on-failure:3",
		"--memory", mem, "--memory-swap", mem, "--memory-reservation", strconv.Itoa(l.ReservationMB) + "m",
		"--oom-score-adj", strconv.Itoa(containerOOMScoreAdj),
		"--cpus", "1", "--pids-limit", "512",
		"--security-opt", "no-new-privileges", "--cap-drop", "ALL", "--pull", "never",
		"-p", "127.0.0.1:" + strconv.Itoa(port) + ":5678/tcp",
		"-v", vol + ":/home/node/.n8n",
		"--env-file", "/dev/stdin", "--", image}
}

// The startup watch: how often and how long a new container app is given to
// answer. n8n's first start creates its database, which takes a while on a
// small server. Tests shorten the pause.
var (
	containerWatchSleep = time.Sleep
	containerWatchEvery = 2 * time.Second
	containerWatchTries = 90 // three minutes
)

// containerWatchStable is how many checks in a row a running container must
// pass when there is no curl to ask it over HTTP.
const containerWatchStable = 5

// containerStartWatch waits until a container that was just started answers
// on 127.0.0.1:port (any HTTP status below 500 on path, asked by curl in a
// sandbox as nobody, as for deployed apps). It fails at once when Docker
// reports that the container was killed for memory, restarted or stopped,
// and when the time is up. The error completes a sentence that starts with
// the app's name; "" means it answers.
func containerStartWatch(ctx context.Context, env *Env, name string, port int, path string, limitMB int) string {
	haveCurl := env.Files.Exists(curlBin)
	running := 0
	for i := 0; i < containerWatchTries; i++ {
		containerWatchSleep(containerWatchEvery)
		if ctx.Err() != nil {
			break
		}
		out, err := env.Run.Run(ctx, systemdRun, dockerArgs("inspect", "--format", "{{.State.Status}} {{.State.OOMKilled}} {{.RestartCount}}", "--", name)...)
		if err != nil {
			running = 0
			continue
		}
		f := strings.Fields(string(out))
		for len(f) < 3 {
			f = append(f, "")
		}
		switch {
		case f[1] == "true":
			return "used up its " + strconv.Itoa(limitMB) + " MB memory limit while starting and was killed"
		case f[2] != "" && f[2] != "0", f[0] == "restarting":
			return "crashed while starting (Docker had to restart it)"
		case f[0] == "exited" || f[0] == "dead":
			return "stopped right after it started"
		case f[0] != "running":
			running = 0
			continue
		}
		running++
		if !haveCurl {
			if running >= containerWatchStable {
				return ""
			}
			continue
		}
		code, err := env.Run.Run(ctx, systemdRun, sandboxArgv("", true, curlBin, "--silent", "--output", "/dev/null", "--write-out", "%{http_code}", "--max-time", "5",
			"http://127.0.0.1:"+strconv.Itoa(port)+path)...)
		if n, aerr := strconv.Atoi(strings.TrimSpace(string(code))); err == nil && aerr == nil && n >= 100 && n < 500 {
			return ""
		}
	}
	secs := int((time.Duration(containerWatchTries) * containerWatchEvery).Seconds())
	return "did not answer on port " + strconv.Itoa(port) + " within " + strconv.Itoa(secs) + " seconds"
}
