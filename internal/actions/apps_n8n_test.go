package actions

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"
)

// n8nRunner plays dpkg-query and docker for the n8n install.
type n8nRunner struct {
	calls    []string
	stdin    []string
	ps       string
	volume   bool     // the data volume already exists
	failOn   string   // a docker command that fails
	running  []string // what inspect answers, one after the other (the last one repeats)
	http     string   // what curl answers
	noDocker bool
}

func (r *n8nRunner) Run(ctx context.Context, bin string, args ...string) ([]byte, error) {
	return r.RunInput(ctx, bin, nil, args...)
}

func (r *n8nRunner) RunInput(ctx context.Context, bin string, in []byte, args ...string) ([]byte, error) {
	if bin == dpkgQuery {
		if r.noDocker {
			return nil, errors.New("none")
		}
		return []byte("docker.io ii  26.1\n"), nil
	}
	c := bin + " " + strings.Join(args, " ")
	r.calls = append(r.calls, c)
	if in != nil {
		r.stdin = append(r.stdin, string(in))
	}
	if r.failOn != "" && strings.Contains(c, r.failOn) {
		return nil, errors.New("boom")
	}
	switch {
	case strings.Contains(c, " ps -a "):
		return []byte(r.ps), nil
	case strings.Contains(c, " volume inspect "):
		if r.volume {
			return []byte("[{}]"), nil
		}
		return nil, errors.New("no such volume")
	case strings.Contains(c, " inspect --format"):
		st := r.running[0]
		if len(r.running) > 1 {
			r.running = r.running[1:]
		}
		return []byte(st + "\n"), nil
	case strings.Contains(c, curlBin):
		return []byte(r.http), nil
	}
	return nil, nil
}

func n8nEnvFor(t *testing.T) (*Env, *memFS, *n8nRunner) {
	t.Helper()
	r := &n8nRunner{running: []string{"running false 0"}, http: "200"}
	e := env(&fakeRunner{})
	fs := newMemFS()
	e.Run, e.Files = r, fs
	e.Proc = fakeProc{files: map[string]string{"/proc/meminfo": "MemTotal: 4194304 kB\nMemAvailable: 3145728 kB\nSwapFree: 0 kB\n"}}
	fs.files[sitesPath] = []byte(`[{"domain":"flows.example.com","kind":"proxy","port":5701}]`)
	fs.files[curlBin] = []byte{}
	oldSleep := containerWatchSleep
	containerWatchSleep = func(time.Duration) {}
	t.Cleanup(func() { containerWatchSleep = oldSleep })
	return e, fs, r
}

const n8nBody = `{"domain":"flows.example.com","app":"n8n","title":"Flows","admin_user":"webmaster","admin_password":"correct-horse-battery","admin_email":"me@example.com"}`

func TestN8nRunsThePinnedImageBehindTheSiteWithAnOwnerSetFromThePanel(t *testing.T) {
	e, fs, r := n8nEnvFor(t)
	res, err := AppInstall.Run(context.Background(), e, []byte(n8nBody))
	if err != nil {
		t.Fatal(err)
	}
	out := res.(map[string]string)
	name, vol := n8nNames("flows.example.com")
	if out["login"] != "https://flows.example.com/signin" || out["container"] != name || out["volume"] != vol {
		t.Errorf("result %v", out)
	}
	img := oneClicks["n8n"].Image
	all := strings.Join(r.calls, "\n")
	if !strings.Contains(all, "docker pull --quiet -- "+img) {
		t.Errorf("not pulled by digest:\n%s", all)
	}
	var run string
	for _, c := range r.calls {
		if strings.Contains(c, " run -d ") {
			run = c
		}
	}
	for _, want := range []string{"--name " + name, "-p 127.0.0.1:5701:5678/tcp", "-v " + vol + ":/home/node/.n8n", "--cap-drop ALL", "--security-opt no-new-privileges",
		"--pull never", "--memory 1024m --memory-swap 1024m --memory-reservation 256m", "--oom-score-adj 1000",
		"--restart on-failure:3", "--env-file /dev/stdin -- " + img} {
		if !strings.Contains(run, want) {
			t.Errorf("run lacks %q\n%s", want, run)
		}
	}
	if !strings.Contains(all, curlBin+" --silent --output /dev/null --write-out %{http_code} --max-time 5 http://127.0.0.1:5701/healthz") {
		t.Errorf("the start was not watched over HTTP:\n%s", all)
	}
	if strings.Contains(run, "unless-stopped") || strings.Contains(run, "--cap-add") || strings.Contains(run, "--privileged") || strings.Contains(run, "0.0.0.0") || strings.Contains(run, ":/var") || strings.Contains(run, "--network host") {
		t.Errorf("run is not locked down:\n%s", run)
	}
	if strings.Contains(all, "correct-horse-battery") || strings.Contains(all, "N8N_ENCRYPTION_KEY") {
		t.Error("a secret reached a command line")
	}
	envFile := r.stdin[len(r.stdin)-1]
	for _, want := range []string{"N8N_HOST=flows.example.com\n", "WEBHOOK_URL=https://flows.example.com/\n", "N8N_PROTOCOL=https\n", "DB_TYPE=sqlite\n",
		"N8N_INSTANCE_OWNER_MANAGED_BY_ENV=true\n", "N8N_INSTANCE_OWNER_EMAIL=me@example.com\n", "N8N_DIAGNOSTICS_ENABLED=false\n"} {
		if !strings.Contains(envFile, want) {
			t.Errorf("environment lacks %q", want)
		}
	}
	if strings.Contains(envFile, "correct-horse-battery") {
		t.Error("the plain password is in the environment")
	}
	var hash, key string
	for _, l := range strings.Split(envFile, "\n") {
		if v, ok := strings.CutPrefix(l, "N8N_INSTANCE_OWNER_PASSWORD_HASH="); ok {
			hash = v
		}
		if v, ok := strings.CutPrefix(l, "N8N_ENCRYPTION_KEY="); ok {
			key = v
		}
	}
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte("correct-horse-battery")) != nil {
		t.Error("the owner hash does not match the password")
	}
	if len(key) < 40 {
		t.Errorf("weak key %q", key)
	}
	kf := n8nKeyFile(name)
	if string(fs.files[kf]) != "N8N_ENCRYPTION_KEY="+key+"\n" || fs.modes[kf] != 0o600 || fs.modes[n8nKeyDir] != 0o700 {
		t.Errorf("key file %q %o %o", fs.files[kf], fs.modes[kf], fs.modes[n8nKeyDir])
	}
	// A second install for the same site is refused.
	r.ps = `{"Names":"` + name + `","Image":"x","State":"running","Status":"Up","Ports":""}` + "\n"
	if _, err := AppInstall.Run(context.Background(), e, []byte(n8nBody)); err == nil {
		t.Error("installed twice")
	}
}

func TestAFailedN8nStartIsUndone(t *testing.T) {
	cases := []struct {
		name string
		prep func(*n8nRunner, *memFS)
		want string
	}{
		{"run fails", func(r *n8nRunner, _ *memFS) { r.failOn = " run -d " }, "could not be started"},
		{"exits", func(r *n8nRunner, _ *memFS) { r.running = []string{"exited false 0"} }, "stopped right after it started"},
		{"killed for memory", func(r *n8nRunner, _ *memFS) { r.http, r.running = "000", []string{"running false 0", "exited true 0"} }, "used up its 1024 MB memory limit"},
		{"crash loop", func(r *n8nRunner, _ *memFS) {
			r.http, r.running = "000", []string{"running false 0", "running false 1"}
		}, "crashed while starting"},
		{"never answers", func(r *n8nRunner, _ *memFS) { r.http = "000" }, "did not answer on port 5701 within 180 seconds"},
		{"server error", func(r *n8nRunner, _ *memFS) { r.http = "502" }, "did not answer"},
		{"no curl, restarting", func(r *n8nRunner, fs *memFS) {
			delete(fs.files, curlBin)
			r.running = []string{"running false 0", "running false 0", "restarting false 1"}
		}, "crashed while starting"},
	}
	for _, c := range cases {
		e, fs, r := n8nEnvFor(t)
		c.prep(r, fs)
		_, err := AppInstall.Run(context.Background(), e, []byte(n8nBody))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("%s: %v", c.name, err)
		}
		if c.name != "run fails" && !strings.Contains(err.Error(), "the container was stopped and everything was undone") {
			t.Errorf("%s: unclear message %v", c.name, err)
		}
		name, vol := n8nNames("flows.example.com")
		all := strings.Join(r.calls, "\n")
		if !strings.Contains(all, "docker rm -f -- "+name) || !strings.Contains(all, "docker volume rm -f -- "+vol) {
			t.Errorf("%s: not undone:\n%s", c.name, all)
		}
		if fs.Exists(n8nKeyFile(name)) {
			t.Errorf("%s: the key file was kept", c.name)
		}
	}
}

func TestN8nWithoutCurlWaitsForAStableContainer(t *testing.T) {
	e, fs, r := n8nEnvFor(t)
	delete(fs.files, curlBin)
	if _, err := AppInstall.Run(context.Background(), e, []byte(n8nBody)); err != nil {
		t.Fatal(err)
	}
	n := strings.Count(strings.Join(r.calls, "\n"), " inspect --format")
	if n != containerWatchStable {
		t.Errorf("%d checks, want %d", n, containerWatchStable)
	}
}

// The server of the real-server test: 939 MB, MariaDB running, no swap.
func TestN8nRefusedWhenFreeMemoryIsShort(t *testing.T) {
	for _, c := range []struct {
		meminfo string
		ok      bool
	}{
		{"MemTotal: 961536 kB\nMemAvailable: 563200 kB\nSwapFree: 0 kB\n", false},      // 550 MB free, no swap
		{"MemTotal: 4194304 kB\nMemAvailable: 819200 kB\nSwapFree: 0 kB\n", false},     // 800 MB < 640 + 256
		{"MemTotal: 4194304 kB\nMemAvailable: 614400 kB\nSwapFree: 524288 kB\n", true}, // 600 MB + 512 MB swap
		{"MemTotal: 4194304 kB\n", false},                                              // no MemAvailable: not guessed
	} {
		e, _, r := n8nEnvFor(t)
		e.Proc = fakeProc{files: map[string]string{"/proc/meminfo": c.meminfo}}
		_, err := AppInstall.Run(context.Background(), e, []byte(n8nBody))
		if c.ok != (err == nil) {
			t.Fatalf("%q: %v", c.meminfo, err)
		}
		if !c.ok {
			if !strings.Contains(err.Error(), "memory") {
				t.Errorf("unclear refusal: %v", err)
			}
			if all := strings.Join(r.calls, "\n"); strings.Contains(all, " pull ") || strings.Contains(all, " run -d ") {
				t.Errorf("%q: went on to pull or run", c.meminfo)
			}
		}
	}
	e, _, _ := n8nEnvFor(t)
	e.Proc = fakeProc{files: map[string]string{"/proc/meminfo": "MemTotal: 961536 kB\nMemAvailable: 563200 kB\nSwapFree: 0 kB\n"}}
	_, err := AppInstall.Run(context.Background(), e, []byte(n8nBody))
	if err == nil || !strings.Contains(err.Error(), "only about 550 MB is available (550 MB of memory and 0 MB of swap)") {
		t.Errorf("message: %v", err)
	}
}

func TestContainerLimitsFor(t *testing.T) {
	app := oneClicks["n8n"] // needs 640 MB, given at most 1024 MB
	for _, c := range []struct {
		m       memNow
		mem     int
		refused bool
	}{
		{memNow{AvailMB: 3000, Known: true}, 1024, false},                // plenty: the cap
		{memNow{AvailMB: 1100, Known: true}, 844, false},                 // the headroom less the reserve
		{memNow{AvailMB: 896, Known: true}, 640, false},                  // exactly need + reserve
		{memNow{AvailMB: 700, SwapFreeMB: 400, Known: true}, 640, false}, // swap lets it in; the floor
		{memNow{AvailMB: 895, Known: true}, 0, true},
		{memNow{AvailMB: 100, SwapFreeMB: 795, Known: true}, 0, true},
		{memNow{}, 0, true},
	} {
		l, msg := containerLimitsFor(app, c.m)
		if c.refused != (msg != "") || l.MemoryMB != c.mem {
			t.Errorf("%+v: %+v %q", c.m, l, msg)
		}
		if !c.refused && (l.ReservationMB != l.MemoryMB/4 || l.ReservationMB >= l.MemoryMB) {
			t.Errorf("%+v: reservation %d", c.m, l.ReservationMB)
		}
	}
}

func TestN8nRunArgs(t *testing.T) {
	img := oneClicks["n8n"].Image
	got := strings.Join(n8nRunArgs("n8n-abc", "josjis-n8n-abc", 5701, img, containerLimits{MemoryMB: 700, ReservationMB: 175}), " ")
	want := "run -d --name n8n-abc --label " + dockerLabel + " --restart on-failure:3 --memory 700m --memory-swap 700m --memory-reservation 175m --oom-score-adj 1000 " +
		"--cpus 1 --pids-limit 512 --security-opt no-new-privileges --cap-drop ALL --pull never -p 127.0.0.1:5701:5678/tcp -v josjis-n8n-abc:/home/node/.n8n --env-file /dev/stdin -- " + img
	if got != want {
		t.Errorf("argv\n got %s\nwant %s", got, want)
	}
}

func TestN8nRefusals(t *testing.T) {
	cases := []struct {
		name string
		prep func(*memFS, *n8nRunner, *Env)
		want string
	}{
		{"php site", func(fs *memFS, _ *n8nRunner, _ *Env) {
			fs.files[sitesPath] = []byte(`[{"domain":"flows.example.com","kind":"php"}]`)
		}, "reverse-proxy"},
		{"no docker", func(_ *memFS, r *n8nRunner, _ *Env) { r.noDocker = true }, "Docker"},
		{"small server", func(_ *memFS, _ *n8nRunner, e *Env) {
			e.Proc = fakeProc{files: map[string]string{"/proc/meminfo": "MemTotal: 524288 kB\nMemAvailable: 409600 kB\n"}}
		}, "not enough memory"},
		{"old volume", func(_ *memFS, r *n8nRunner, _ *Env) { r.volume = true }, "already exists"},
		{"old key", func(fs *memFS, _ *n8nRunner, _ *Env) {
			name, _ := n8nNames("flows.example.com")
			fs.files[n8nKeyFile(name)] = []byte("N8N_ENCRYPTION_KEY=old\n")
		}, "still kept"},
	}
	for _, c := range cases {
		e, fs, r := n8nEnvFor(t)
		c.prep(fs, r, e)
		_, err := AppInstall.Run(context.Background(), e, []byte(n8nBody))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", c.name, err)
		}
		all := strings.Join(r.calls, "\n")
		if strings.Contains(all, " pull ") || strings.Contains(all, " run -d ") {
			t.Errorf("%s: went on to pull or run", c.name)
		}
	}
	// An unpinned image is never pulled.
	e, _, r := n8nEnvFor(t)
	orig := *oneClicks["n8n"]
	n := orig
	n.Image = "docker.io/n8nio/n8n:" + pinPending
	oneClicks["n8n"] = &n
	defer func() { oneClicks["n8n"] = &orig }()
	if _, err := AppInstall.Run(context.Background(), e, []byte(n8nBody)); err == nil || !strings.Contains(err.Error(), "TODO-PIN") {
		t.Errorf("unpinned: %v", err)
	}
	for _, img := range []string{"n8nio/n8n:latest", "docker.io/n8nio/n8n:3.4.3", "docker.io/n8nio/n8n@sha256:abc", "docker.io/n8nio/n8n:3.4.3@sha256:" + strings.Repeat("a", 64)} {
		n.Image = img
		if n.pinned() {
			t.Errorf("%s counts as pinned", img)
		}
	}
	if strings.Contains(strings.Join(r.calls, "\n"), " pull ") {
		t.Error("an unpinned image was pulled")
	}
}

func TestN8nInstallRefusesHostileInput(t *testing.T) {
	e, _, r := n8nEnvFor(t)
	for _, b := range []string{
		strings.Replace(n8nBody, `"admin_email":"me@example.com"`, `"admin_email":"me@example.com\nN8N_SECURE_COOKIE=false"`, 1),
		strings.Replace(n8nBody, `"admin_user":"webmaster"`, `"admin_user":"web\nDB_TYPE=postgresdb"`, 1),
		strings.Replace(n8nBody, `"admin_password":"correct-horse-battery"`, `"admin_password":"correct-horse\nbattery"`, 1),
		strings.Replace(n8nBody, `"domain"`, `"image":"evil/n8n","domain"`, 1),
		strings.Replace(n8nBody, `"domain"`, `"port":22,"domain"`, 1),
		strings.Replace(n8nBody, `"domain":"flows.example.com"`, `"domain":"flows.example.com\nN8N_HOST=x"`, 1),
	} {
		if _, err := AppInstall.Run(context.Background(), e, []byte(b)); err == nil {
			t.Errorf("accepted %s", b)
		}
	}
	if strings.Contains(strings.Join(r.calls, "\n"), " pull ") {
		t.Error("hostile input reached Docker")
	}
}
