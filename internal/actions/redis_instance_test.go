package actions

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// fakeInst stands in for the instances' services and their redis-cli. It sits
// in front of fakeRedis (the shared Redis), which gets everything else.
type fakeInst struct {
	inner   Runner
	fs      *memFS
	calls   []string
	running map[string]bool // site user -> its service runs
	// busy makes the instance of that site user answer BUSY until killsNeeded
	// SCRIPT KILLs were sent (0: never freed by a kill; only a restart helps).
	busy        map[string]bool
	killsNeeded int
	kills       int
	restarts    int
	failOn      string // a substring of a systemctl call that fails
	noStart     bool   // restart succeeds but the instance never answers
}

var instUserRe = regexp.MustCompile(`josjis-redis-(p[0-9a-f]{10})`)

func (f *fakeInst) Run(ctx context.Context, bin string, args ...string) ([]byte, error) {
	return f.RunInput(ctx, bin, nil, args...)
}

func (f *fakeInst) RunInput(ctx context.Context, bin string, in []byte, args ...string) ([]byte, error) {
	joined := bin + " " + strings.Join(args, " ")
	isCLI := bin == systemdRun && contains(args, redisCLIBin) && contains(args, "-s")
	isUnit := bin == systemctl && strings.Contains(joined, "josjis-redis-")
	if !isCLI && !isUnit {
		if ir, ok := f.inner.(InputRunner); ok {
			return ir.RunInput(ctx, bin, in, args...)
		}
		return f.inner.Run(ctx, bin, args...)
	}
	f.calls = append(f.calls, joined)
	m := instUserRe.FindStringSubmatch(joined)
	u := m[1]
	if isUnit {
		if f.failOn != "" && strings.Contains(joined, f.failOn) {
			return nil, errors.New("boom")
		}
		switch args[0] {
		case "restart":
			f.restarts++
			f.running[u] = !f.noStart
			delete(f.busy, u)
		case "disable":
			f.running[u] = false
		case "is-active":
			if f.running[u] {
				return []byte("active\n"), nil
			}
			return []byte("inactive\n"), errors.New("exit 3")
		}
		return nil, nil
	}
	if !f.running[u] {
		return []byte("Could not connect to Redis at " + redisInstSocket("x") + ": No such file or directory"), errors.New("exit 1")
	}
	i := 0
	for args[i] != "-s" {
		i++
	}
	rest := args[i+2:]
	admin := len(rest) >= 2 && rest[0] == "--user"
	if admin {
		rest = rest[2:]
	}
	cmd := strings.Join(rest, " ")
	if !admin {
		return []byte("NOAUTH Authentication required."), errors.New("exit 1")
	}
	switch cmd {
	case "PING":
		if f.busy[u] {
			return []byte("BUSY Redis is busy running a script. You can only call SCRIPT KILL or SHUTDOWN NOSAVE."), errors.New("exit 1")
		}
		return []byte("PONG\n"), nil
	case "SCRIPT KILL":
		if !f.busy[u] {
			return []byte("NOTBUSY No scripts in execution right now."), nil
		}
		f.kills++
		if f.killsNeeded > 0 && f.kills >= f.killsNeeded {
			delete(f.busy, u)
			return []byte("OK\n"), nil
		}
		return []byte("UNKILLABLE Sorry the script already executed write commands."), nil
	case "INFO memory":
		return []byte("# Memory\nused_memory:5242880\nused_memory_human:5.00M\n"), nil
	}
	return []byte("ERR unknown command"), errors.New("exit 1")
}

type instWorld struct {
	e     *Env
	fs    *memFS
	r     *wpmRunner
	shr   *fakeRedis
	inst  *fakeInst
	pub   string
	dom   string
	user  string
	calls func() string
}

// instEnv is a WordPress site with the object cache on, in the shared Redis,
// on a 512 MB server with MariaDB, PHP and Redis installed.
func instEnv(t *testing.T) *instWorld {
	t.Helper()
	oldWait, oldUn := redisInstStartWait, redisUnstickWait
	redisInstStartWait, redisUnstickWait = time.Millisecond, time.Millisecond
	t.Cleanup(func() { redisInstStartWait, redisUnstickWait = oldWait, oldUn })
	e, fs, f, r, pub := redisSecureEnv(t)
	fs.files[sitesPath] = []byte(`[{"domain":"blog.example.com","kind":"php"}]`)
	if _, err := perfCall(WPRedis, e, `{"domain":"blog.example.com","enabled":true}`); err != nil {
		t.Fatal(err)
	}
	inst := &fakeInst{inner: e.Run, fs: fs, running: map[string]bool{}, busy: map[string]bool{}}
	e.Run = inst
	r.calls = nil
	w := &instWorld{e: e, fs: fs, r: r, shr: f, inst: inst, pub: pub, dom: "blog.example.com", user: siteUser("blog.example.com")}
	w.calls = func() string { return strings.Join(append(append([]string{}, r.calls...), inst.calls...), "\n") }
	return w
}

func (w *instWorld) config(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(w.pub, "wp-config.php"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func (w *instWorld) create(t *testing.T, body string) (any, error) {
	t.Helper()
	return perfCall(RedisInstanceCreate, w.e, body)
}

var wpPassRe = regexp.MustCompile(`'WP_REDIS_PASSWORD', '([A-Za-z0-9]{40})'`)

func TestRedisInstanceCreateBuildsASandboxedServiceAndSwitchesTheSite(t *testing.T) {
	w := instEnv(t)
	oldPass := wpPassRe.FindStringSubmatch(w.config(t))[1]
	w.shr.keys[redisUser(w.dom)+":wp:x"] = true
	res, err := w.create(t, `{"domain":"blog.example.com"}`)
	if err != nil {
		t.Fatal(err)
	}
	m := res.(map[string]any)
	if m["result"] != "created" || m["memory_mb"] != 16 || m["socket"] != "/run/josjis-redis-"+w.user+"/redis.sock" {
		t.Fatalf("%v", m)
	}
	u := w.user
	unit := string(w.fs.files[unitsDir+"/josjis-redis-"+u+".service"])
	mustHave(t, "unit", unit,
		"User="+u+"\nGroup="+u+"\n", "UMask=0077\n", "RuntimeDirectory=josjis-redis-"+u+"\nRuntimeDirectoryMode=0700\n",
		"ExecStart=/usr/bin/redis-server /etc/josjis-redis/instances/"+u+".conf\n", "Restart=on-failure\n",
		"NoNewPrivileges=yes\n", "CapabilityBoundingSet=\n", "ProtectSystem=strict\n", "PrivateTmp=yes\n", "PrivateDevices=yes\n",
		"PrivateNetwork=yes\n", "RestrictAddressFamilies=AF_UNIX\n", "MemoryDenyWriteExecute=yes\n",
		"MemoryMax=48M\n", "MemorySwapMax=0\n", "TasksMax=32\n", "InaccessiblePaths=-/var/www ", "WantedBy=multi-user.target")
	if strings.Contains(unit, "AF_INET") {
		t.Error("an instance needs no network family")
	}
	conf := string(w.fs.files["/etc/josjis-redis/instances/"+u+".conf"])
	mustHave(t, "conf", conf, "port 0\n", "unixsocket /run/josjis-redis-"+u+"/redis.sock\nunixsocketperm 600\n",
		"dir /run/josjis-redis-"+u+"\n", "aclfile /etc/josjis-redis/instances/"+u+".acl\n", "save \"\"\nappendonly no\n",
		"maxmemory 16mb\nmaxmemory-policy allkeys-lru\n", "busy-reply-threshold 2000\n", "enable-debug-command no\n", "enable-module-command no\n")
	for _, bad := range []string{"requirepass", "bind ", "port 6379", "masterauth"} {
		if strings.Contains(conf, bad) {
			t.Errorf("conf has %q:\n%s", bad, conf)
		}
	}
	acl := string(w.fs.files["/etc/josjis-redis/instances/"+u+".acl"])
	su := redisUser(w.dom)
	lines := strings.Split(strings.TrimSpace(acl), "\n")
	if len(lines) != 3 || lines[0] != "user default off resetpass resetkeys resetchannels -@all" ||
		!strings.HasPrefix(lines[1], "user josjis-admin on #") || !strings.HasSuffix(lines[1], " ~* &* +@all") ||
		!strings.HasPrefix(lines[2], "user "+su+" on #") || !strings.HasSuffix(lines[2], " ~"+su+":* "+redisSiteRules) {
		t.Fatalf("ACL file:\n%s", acl)
	}
	if w.fs.modes["/etc/josjis-redis/instances/"+u+".acl"] != 0o640 || w.fs.owner["/etc/josjis-redis/instances/"+u+".acl"] != [2]int{0, 989} {
		t.Errorf("ACL file mode/owner: %o %v", w.fs.modes["/etc/josjis-redis/instances/"+u+".acl"], w.fs.owner["/etc/josjis-redis/instances/"+u+".acl"])
	}
	envFile := redisInstEnvDir + "/" + u + ".env"
	if w.fs.modes[envFile] != 0o600 || w.fs.modes[redisInstStatePath] != 0o600 {
		t.Error("the agent's instance secrets must be root-only")
	}
	// The site's wp-config.php: a new password, the socket, nothing of the shared Redis.
	cfg := w.config(t)
	newPass := wpPassRe.FindStringSubmatch(cfg)[1]
	mustHave(t, "wp-config", cfg, "define( 'WP_REDIS_USERNAME', '"+su+"' );", "define( 'WP_REDIS_SCHEME', 'unix' );",
		"define( 'WP_REDIS_PATH', '/run/josjis-redis-"+u+"/redis.sock' );", "define( 'WP_REDIS_SELECTIVE_FLUSH', true );")
	if newPass == oldPass {
		t.Error("the instance reuses the shared Redis password")
	}
	if !strings.Contains(acl, "#"+redisHash(newPass)+" ") {
		t.Error("the ACL file does not hold the site's password hash")
	}
	if strings.Count(cfg, "WP_REDIS_PASSWORD") != 1 {
		t.Errorf("duplicate login lines:\n%s", cfg)
	}
	// The site is flagged, and the shared Redis lost its user and keys.
	if s := siteOf(t, w.e, w.dom); !s.RedisInstance || !s.RedisCache {
		t.Errorf("site: %+v", s)
	}
	if strings.Contains(string(w.fs.files[redisACLFile]), su) || w.shr.keys[su+":wp:x"] {
		t.Error("the shared Redis still has the site's user or keys")
	}
	// The service was enabled and started, and the agent checked both ways to log in.
	calls := w.calls()
	mustHave(t, "calls", calls, "systemctl daemon-reload", "systemctl enable -- josjis-redis-"+u+".service", "systemctl restart -- josjis-redis-"+u+".service",
		"--property=User="+u, redisCLIBin+" -s /run/josjis-redis-"+u+"/redis.sock --user josjis-admin PING")
	// No password anywhere it should not be.
	adminPass := strings.TrimSuffix(strings.TrimPrefix(string(w.fs.files[envFile]), "REDISCLI_AUTH="), "\n")
	out, _ := json.Marshal(res)
	noSecretIn(t, "create", []string{newPass, adminPass}, calls, string(out), acl, conf, unit, string(w.fs.files[redisInstStatePath]))
	if strings.Contains(string(w.fs.files[redisInstStatePath]), newPass) {
		t.Error("state holds a password")
	}
}

func TestRedisInstanceNeedsTheCacheRedisAndAFreeSite(t *testing.T) {
	w := instEnv(t)
	// Cache off.
	w.fs.files[sitesPath] = []byte(`[{"domain":"blog.example.com","kind":"php"}]`)
	if _, err := w.create(t, `{"domain":"blog.example.com"}`); err == nil || !strings.Contains(err.Error(), "object cache") {
		t.Errorf("cache off: %v", err)
	}
	// Redis not installed.
	w = instEnv(t)
	w.r.dpkg = strings.ReplaceAll(w.r.dpkg, "redis-server ii  5:7.0\n", "")
	if _, err := w.create(t, `{"domain":"blog.example.com"}`); err == nil || !strings.Contains(err.Error(), "Redis") {
		t.Errorf("no redis: %v", err)
	}
	// Read-only code, not WordPress, unknown site.
	w = instEnv(t)
	w.fs.files["/var/www/blog.example.com/public/"+readOnlyMarker] = []byte("x")
	if _, err := w.create(t, `{"domain":"blog.example.com"}`); err == nil {
		t.Error("read-only code")
	}
	w = instEnv(t)
	if _, err := w.create(t, `{"domain":"other.example.com"}`); err == nil {
		t.Error("unknown site")
	}
	// Twice.
	w = instEnv(t)
	if _, err := w.create(t, `{"domain":"blog.example.com"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := w.create(t, `{"domain":"blog.example.com"}`); err == nil || !strings.Contains(err.Error(), "already") {
		t.Errorf("twice: %v", err)
	}
	// wp.redis on for a site with an instance would put it back on the shared Redis half way.
	if _, err := perfCall(WPRedis, w.e, `{"domain":"blog.example.com","enabled":true}`); err == nil || !strings.Contains(err.Error(), "instance") {
		t.Errorf("wp.redis on: %v", err)
	}
}

func TestRedisInstanceRefusesHostileInputBeforeTouchingAnything(t *testing.T) {
	w := instEnv(t)
	before := snapshotFS(w.fs)
	w.inst.calls, w.r.calls = nil, nil
	for _, body := range []string{
		`{"domain":"blog.example.com\nExecStart=/bin/sh"}`, `{"domain":"blog.example.com; reboot"}`, `{"domain":"../../etc"}`, `{"domain":""}`,
		`{"domain":"blog.example.com","memory_mb":"16"}`, `{"domain":"blog.example.com","socket":"/etc/passwd"}`, `{"domain":"blog.example.com","user":"root"}`,
		`{"domain":"blog.example.com","memory_mb":-5}`, `{"domain":"blog.example.com","memory_mb":8}`, `{"domain":"blog.example.com","memory_mb":4096}`,
		`{"domain":"blog.example.com","memory_mb":129}`, `{"domain":"blog.example.com","memory_mb":1e3}`, `[]`, `{}`,
	} {
		for _, d := range []*Def{RedisInstanceCreate, RedisInstanceRemove} {
			if _, err := perfCall(d, w.e, body); err == nil && !(d == RedisInstanceRemove && strings.Contains(body, `"memory_mb":`) && false) {
				// remove has no memory_mb: it is an unknown field there; create must refuse the rest.
				t.Errorf("%s accepted %s", d.Name, body)
			}
		}
	}
	for _, body := range []string{`{"domain":"x"}`, `{"x":1}`, `[]`, `{"domain":"blog.example.com\n"}`} {
		if _, err := perfCall(RedisInstanceStatus, w.e, body); err == nil {
			t.Errorf("status accepted %s", body)
		}
	}
	if _, err := perfCall(RedisInstanceUnstick, w.e, `{"domain":"blog.example.com"}`); err == nil {
		t.Error("unstick accepted a parameter")
	}
	if snapshotFS(w.fs) != before || len(w.inst.calls)+len(w.r.calls) != 0 {
		t.Errorf("something was touched: %v %v", w.inst.calls, w.r.calls)
	}
}

func TestRedisInstanceFilesRefuseHostileState(t *testing.T) {
	good := redisHash("x")
	ok := redisInst{MemoryMB: 32, SiteHash: good, AdminHash: good}
	for name, c := range map[string]struct {
		domain string
		in     redisInst
	}{
		"newline domain": {"a.example.com\nExecStartPre=/bin/sh", ok},
		"space domain":   {"a.example.com ~*", ok},
		"huge domain":    {strings.Repeat("a", 300) + ".com", ok},
		"rule in hash":   {"a.example.com", redisInst{32, good[:60] + " +@all", good}},
		"nopass hash":    {"a.example.com", redisInst{32, "nopass", good}},
		"newline admin":  {"a.example.com", redisInst{32, good, good + "\nuser x on nopass"}},
		"upper hash":     {"a.example.com", redisInst{32, strings.ToUpper(good), good}},
		"memory 0":       {"a.example.com", redisInst{0, good, good}},
		"memory huge":    {"a.example.com", redisInst{1 << 30, good, good}},
		"memory small":   {"a.example.com", redisInst{15, good, good}},
	} {
		if _, err := renderRedisInstACL(c.domain, c.in); err == nil {
			t.Errorf("%s: ACL rendered", name)
		}
		if _, err := renderRedisInstConf(c.domain, c.in); err == nil {
			t.Errorf("%s: conf rendered", name)
		}
		if _, err := renderRedisInstUnit(c.domain, c.in); err == nil {
			t.Errorf("%s: unit rendered", name)
		}
	}
	// A legitimate unusual name is only ever seen through a hash in paths.
	u, err := renderRedisInstUnit("a-b.example.org", ok)
	if err != nil || strings.Count(u, "a-b.example.org") != 1 {
		t.Errorf("the domain may appear once, in the description: %v\n%s", err, u)
	}
	for _, p := range []string{redisInstUnit("a-b.example.org"), redisInstSocket("a-b.example.org"), redisInstConf("a-b.example.org"), redisInstACL("a-b.example.org"), redisInstEnv("a-b.example.org")} {
		if strings.Contains(p, "a-b") || strings.Contains(p, "example") {
			t.Errorf("a path carries the site name: %s", p)
		}
	}
	if !redisSocketRe.MatchString(redisInstSocket("a-b.example.org")) {
		t.Error("the socket path does not match the pattern wp-config accepts")
	}
	// wp-config only ever gets a socket of that shape.
	cfg := "<?php\n"
	pass := "Abcdefghij0123456789Abcdefghij0123456789"
	for _, bad := range []string{"/etc/passwd", "/run/josjis-redis-p0123456789/redis.sock'); system('id'); //", "/run/josjis-redis-p0123456789/redis.sock\n", "/run/josjis-redis-p0123456789/../x/redis.sock", "/run/josjis-redis-pXYZ/redis.sock", ""[:0] + "x"} {
		if out, err := setRedisAuthAt(cfg, redisUser("a.example.com"), pass, bad); err == nil || out != cfg {
			t.Errorf("accepted socket %q", bad)
		}
	}
	got, err := setRedisAuthAt(cfg, redisUser("a.example.com"), pass, redisInstSocket("a.example.com"))
	if err != nil || !strings.Contains(got, "WP_REDIS_SCHEME', 'unix'") {
		t.Fatalf("%v\n%s", err, got)
	}
	// Going back to the shared Redis removes the socket lines.
	back, _ := setRedisAuthAt(got, redisUser("a.example.com"), pass, "")
	if strings.Contains(back, "SCHEME") || strings.Contains(back, "WP_REDIS_PATH") {
		t.Errorf("socket stayed:\n%s", back)
	}
	if off, _ := setRedisAuth(got, "", ""); off != "<?php\n" {
		t.Errorf("off: %q", off)
	}
}

func TestRedisInstanceCLIKeepsThePasswordOffTheCommandLine(t *testing.T) {
	d := "blog.example.com"
	a := strings.Join(redisInstCLIArgv(d, true, "PING"), " ")
	mustHave(t, "admin", a, "--property=User="+siteUser(d), "--property=EnvironmentFile="+redisInstEnv(d), "--property=PrivateNetwork=yes",
		"--property=RestrictAddressFamilies=AF_UNIX", "--property=NoNewPrivileges=yes", "--property=CapabilityBoundingSet=", "--property=ProtectSystem=strict",
		redisCLIBin+" -s "+redisInstSocket(d)+" --user josjis-admin PING")
	for _, bad := range []string{"REDISCLI_AUTH", " -a ", "--pass", "--setenv", "--askpass", "-h ", "-p "} {
		if strings.Contains(a, bad) {
			t.Errorf("admin argv has %q", bad)
		}
	}
	anon := strings.Join(redisInstCLIArgv(d, false, "PING"), " ")
	if strings.Contains(anon, "EnvironmentFile") || strings.Contains(anon, "--user") {
		t.Errorf("anonymous argv logs in: %s", anon)
	}
}

func TestRedisInstanceMemoryBudget(t *testing.T) {
	// 442 MB, as the smallest servers the panel runs on: MariaDB 90 + PHP 40 + Redis 10 + the
	// system's 130 leave 172 MB; a default instance (16 + 8) fits.
	w := instEnv(t)
	w.e.Proc = fakeProc{files: map[string]string{"/proc/meminfo": "MemTotal: 452608 kB\n"}}
	res, err := w.create(t, `{"domain":"blog.example.com"}`)
	if err != nil {
		t.Fatal(err)
	}
	m := res.(map[string]any)
	if m["memory_mb"] != 16 || m["warning"] == nil || !strings.Contains(m["warning"].(string), "small server") {
		t.Errorf("a small server must be warned: %v", m)
	}
	// A size above a quarter of the memory (110 MB) is refused outright, even forced.
	w = instEnv(t)
	w.e.Proc = fakeProc{files: map[string]string{"/proc/meminfo": "MemTotal: 452608 kB\n"}}
	for _, body := range []string{`{"domain":"blog.example.com","memory_mb":128}`, `{"domain":"blog.example.com","memory_mb":128,"force":true}`} {
		if _, err := w.create(t, body); err == nil || !strings.Contains(err.Error(), "quarter") {
			t.Errorf("%s: %v", body, err)
		}
	}
	// Not enough memory left: refused with the numbers, forced it goes through with a warning.
	w = instEnv(t)
	w.e.Proc = fakeProc{files: map[string]string{"/proc/meminfo": "MemTotal: 307200 kB\n"}} // 300 MB: 170 to give, 140 used
	if _, err := w.create(t, `{"domain":"blog.example.com","memory_mb":64}`); err == nil || !strings.Contains(err.Error(), "not enough memory") {
		t.Fatalf("refusal: %v", err)
	} else if !strings.Contains(err.Error(), "force") {
		t.Errorf("the refusal must say how to override: %v", err)
	}
	if len(w.inst.calls) != 0 || w.fs.files[redisInstStatePath] != nil {
		t.Error("a refused instance touched something")
	}
	res, err = w.create(t, `{"domain":"blog.example.com","memory_mb":64,"force":true}`)
	if err != nil || res.(map[string]any)["warning"] == nil {
		t.Fatalf("forced: %v %v", res, err)
	}
	if !strings.Contains(string(w.fs.files[unitsDir+"/josjis-redis-"+w.user+".service"]), "MemoryMax=120M\n") {
		t.Error("MemoryMax is not maxmemory * 1.5 + 24")
	}
}

func TestRedisInstanceBudgetCountsTheOtherInstances(t *testing.T) {
	st := redisInstState{Instances: map[string]redisInst{
		"a.example.com": {MemoryMB: 100}, "b.example.com": {MemoryMB: 100}, "blog.example.com": {MemoryMB: 16},
	}}
	w := instEnv(t)
	w.e.Proc = fakeProc{files: map[string]string{"/proc/meminfo": "MemTotal: 524288 kB\n"}}
	p := planRedisInstance(context.Background(), w.e, st, "blog.example.com", 64)
	if p.InstancesMB != 216 { // the two others, 108 each; the site's own record is replaced
		t.Errorf("instances: %d", p.InstancesMB)
	}
	if p.Fits {
		t.Errorf("512 MB cannot hold 216 + 72 more after the system and the components: %+v", p)
	}
}

func TestRedisInstanceCreateRollsBack(t *testing.T) {
	cases := map[string]func(w *instWorld){
		"the service does not start":    func(w *instWorld) { w.inst.failOn = "restart" },
		"the service cannot be enabled": func(w *instWorld) { w.inst.failOn = "enable" },
		"the instance never answers":    func(w *instWorld) { w.inst.noStart = true },
		"the site list cannot change": func(w *instWorld) {
			// changeSite applies the web server's configuration; make that fail.
			orig := w.e.Run
			w.e.Run = runnerFunc(func(ctx context.Context, bin string, args ...string) ([]byte, error) {
				if bin == systemctl && len(args) > 0 && args[0] == "reload" {
					return nil, errors.New("refused")
				}
				if ir, ok := orig.(InputRunner); ok {
					return ir.RunInput(ctx, bin, nil, args...)
				}
				return orig.Run(ctx, bin, args...)
			})
		},
	}
	for name, setup := range cases {
		w := instEnv(t)
		cfgBefore := w.config(t)
		aclBefore := string(w.fs.files[redisACLFile])
		sitesBefore := string(w.fs.files[sitesPath])
		setup(w)
		_, err := w.create(t, `{"domain":"blog.example.com"}`)
		if err == nil {
			t.Errorf("%s: no error", name)
			continue
		}
		t.Logf("%s: %v", name, err)
		if got := w.config(t); got != cfgBefore {
			t.Errorf("%s: wp-config.php changed:\n%s", name, got)
		}
		if string(w.fs.files[redisACLFile]) != aclBefore || string(w.fs.files[sitesPath]) != sitesBefore {
			t.Errorf("%s: shared ACL or site list changed", name)
		}
		for p := range w.fs.files {
			if strings.Contains(p, "josjis-redis-") || strings.HasPrefix(p, redisInstDir) || strings.HasPrefix(p, redisInstEnvDir) || p == redisInstStatePath {
				t.Errorf("%s: %s was left behind", name, p)
			}
		}
		if s := siteOf(t, w.e, w.dom); s.RedisInstance || !s.RedisCache {
			t.Errorf("%s: site %+v", name, s)
		}
		if w.inst.running[w.user] {
			t.Errorf("%s: the service still runs", name)
		}
		// It can be tried again.
		w.inst.failOn, w.inst.noStart = "", false
	}
}

func TestRedisInstanceRemoveSwitchesBackToTheSharedRedis(t *testing.T) {
	w := instEnv(t)
	if _, err := w.create(t, `{"domain":"blog.example.com"}`); err != nil {
		t.Fatal(err)
	}
	u, su := w.user, redisUser(w.dom)
	w.inst.calls, w.r.calls = nil, nil
	res, err := perfCall(RedisInstanceRemove, w.e, `{"domain":"blog.example.com"}`)
	if err != nil {
		t.Fatal(err)
	}
	if m := res.(map[string]any); m["result"] != "removed" || m["shared"] != true {
		t.Fatalf("%v", m)
	}
	cfg := w.config(t)
	if strings.Contains(cfg, "SCHEME") || strings.Contains(cfg, "WP_REDIS_PATH") || !strings.Contains(cfg, "'WP_REDIS_USERNAME', '"+su+"'") {
		t.Errorf("wp-config.php:\n%s", cfg)
	}
	pass := wpPassRe.FindStringSubmatch(cfg)[1]
	if !strings.Contains(string(w.fs.files[redisACLFile]), "user "+su+" on #"+redisHash(pass)+" ") {
		t.Error("the shared Redis has no user for the site's new login")
	}
	if s := siteOf(t, w.e, w.dom); s.RedisInstance || !s.RedisCache {
		t.Errorf("site %+v", s)
	}
	for p := range w.fs.files {
		if strings.Contains(p, "josjis-redis-") || strings.HasPrefix(p, redisInstDir) || strings.HasPrefix(p, redisInstEnvDir) || p == redisInstStatePath {
			t.Errorf("%s was left behind", p)
		}
	}
	mustHave(t, "calls", w.calls(), "systemctl disable --now -- josjis-redis-"+u+".service", "systemctl daemon-reload")
	if w.inst.running[u] {
		t.Error("the instance still runs")
	}
	// Nothing left to remove.
	if _, err := perfCall(RedisInstanceRemove, w.e, `{"domain":"blog.example.com"}`); err == nil {
		t.Error("removing an instance that is not there must say so")
	}
}

func TestRedisInstanceRemoveFailureKeepsTheInstance(t *testing.T) {
	w := instEnv(t)
	if _, err := w.create(t, `{"domain":"blog.example.com"}`); err != nil {
		t.Fatal(err)
	}
	cfgBefore := w.config(t)
	// Redis is gone (uninstalled): there is nothing to go back to.
	w.r.dpkg = strings.ReplaceAll(w.r.dpkg, "redis-server ii  5:7.0\n", "")
	if _, err := perfCall(RedisInstanceRemove, w.e, `{"domain":"blog.example.com"}`); err == nil || !strings.Contains(err.Error(), "object cache off") && !strings.Contains(err.Error(), "turn the object cache off") {
		t.Fatalf("%v", err)
	}
	if w.config(t) != cfgBefore || !w.inst.running[w.user] || !siteOf(t, w.e, w.dom).RedisInstance {
		t.Error("a refused removal changed something")
	}
	// The shared Redis does not take the user: everything is put back.
	w.r.dpkg += "redis-server ii  5:7.0\n"
	w.shr.failOn = "ACL LOAD"
	w.shr.noLoad = true
	w.shr.failOn = "restart"
	if _, err := perfCall(RedisInstanceRemove, w.e, `{"domain":"blog.example.com"}`); err == nil {
		t.Fatal("went ahead without a working shared Redis")
	}
	if w.config(t) != cfgBefore || !w.inst.running[w.user] || !siteOf(t, w.e, w.dom).RedisInstance {
		t.Error("a failed removal did not keep the instance and its configuration")
	}
}

func TestTurningTheCacheOffAndRemovingTheSiteRemoveTheInstance(t *testing.T) {
	left := func(w *instWorld) []string {
		var out []string
		for p := range w.fs.files {
			if strings.Contains(p, "josjis-redis-") || strings.HasPrefix(p, redisInstDir) || strings.HasPrefix(p, redisInstEnvDir) || p == redisInstStatePath {
				out = append(out, p)
			}
		}
		return out
	}
	w := instEnv(t)
	if _, err := w.create(t, `{"domain":"blog.example.com"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := perfCall(WPRedis, w.e, `{"domain":"blog.example.com","enabled":false}`); err != nil {
		t.Fatal(err)
	}
	if l := left(w); len(l) != 0 {
		t.Errorf("after turning the cache off: %v", l)
	}
	if s := siteOf(t, w.e, w.dom); s.RedisCache || s.RedisInstance {
		t.Errorf("site %+v", s)
	}
	if cfg := w.config(t); strings.Contains(cfg, "WP_REDIS_") {
		t.Errorf("wp-config.php:\n%s", cfg)
	}
	if w.inst.running[w.user] {
		t.Error("the instance still runs")
	}

	w = instEnv(t)
	if _, err := w.create(t, `{"domain":"blog.example.com"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := perfCall(SiteRemove, w.e, `{"domain":"blog.example.com"}`); err != nil {
		t.Fatal(err)
	}
	if l := left(w); len(l) != 0 {
		t.Errorf("after removing the site: %v", l)
	}
	if w.inst.running[w.user] {
		t.Error("the instance still runs")
	}
}

func TestRedisInstanceOnlyOneSiteIsTouched(t *testing.T) {
	// Two instances in the state; removing one leaves the other whole.
	w := instEnv(t)
	if _, err := w.create(t, `{"domain":"blog.example.com"}`); err != nil {
		t.Fatal(err)
	}
	st, _ := loadRedisInstState(w.e)
	other := "shop.example.com"
	st.Instances[other] = st.Instances["blog.example.com"]
	if err := saveRedisInstState(w.e, st); err != nil {
		t.Fatal(err)
	}
	w.fs.files[redisInstConf(other)] = []byte("keep")
	redisInstanceForget(context.Background(), w.e, "blog.example.com")
	st, _ = loadRedisInstState(w.e)
	if _, ok := st.Instances["blog.example.com"]; ok || len(st.Instances) != 1 {
		t.Errorf("state: %v", st.Instances)
	}
	if string(w.fs.files[redisInstConf(other)]) != "keep" {
		t.Error("another site's instance was touched")
	}
	// Forgetting a site that has none changes nothing and runs nothing.
	n := len(w.inst.calls)
	redisInstanceForget(context.Background(), w.e, "plain.example.com")
	redisInstanceForget(context.Background(), w.e, "bad name\n")
	if len(w.inst.calls) != n {
		t.Errorf("calls: %v", w.inst.calls[n:])
	}
}

func TestRedisSecureLeavesSitesWithAnInstanceAlone(t *testing.T) {
	w := instEnv(t)
	if _, err := w.create(t, `{"domain":"blog.example.com"}`); err != nil {
		t.Fatal(err)
	}
	cfgBefore := w.config(t)
	res, err := perfCall(RedisSecure, w.e, `{}`)
	if err != nil {
		t.Fatal(err)
	}
	m := res.(map[string]any)
	if m["users"] != 0 || len(m["sites"].([]map[string]string)) != 0 {
		t.Errorf("secure gave the instance's site a shared user: %v", m)
	}
	if strings.Contains(string(w.fs.files[redisACLFile]), redisUser(w.dom)) || w.config(t) != cfgBefore {
		t.Error("the shared Redis or wp-config.php was changed for an instance site")
	}
}

func TestRedisInstanceStatus(t *testing.T) {
	w := instEnv(t)
	// Nothing yet: the plan for a site.
	res, err := perfCall(RedisInstanceStatus, w.e, `{"domain":"blog.example.com"}`)
	if err != nil {
		t.Fatal(err)
	}
	m := res.(map[string]any)
	plan := m["plan"].(map[string]any)
	if len(m["instances"].([]map[string]any)) != 0 || plan["memory_mb"] != 16 || plan["fits"] != true || plan["min_mb"] != 16 {
		t.Errorf("%v", m)
	}
	if _, err := w.create(t, `{"domain":"blog.example.com","memory_mb":24}`); err != nil {
		t.Fatal(err)
	}
	res, err = perfCall(RedisInstanceStatus, w.e, `{}`)
	if err != nil {
		t.Fatal(err)
	}
	items := res.(map[string]any)["instances"].([]map[string]any)
	if len(items) != 1 {
		t.Fatalf("%v", items)
	}
	it := items[0]
	if it["domain"] != "blog.example.com" || it["active"] != "active" || it["responding"] != true || it["busy"] != false ||
		it["memory_mb"] != 24 || it["memory_max_mb"] != 24+12+24 || it["used_memory_mb"] != int64(5) || it["site_uses"] != true {
		t.Errorf("%v", it)
	}
	out, _ := json.Marshal(res)
	if strings.Contains(string(out), redisHash("x")) || strings.Contains(string(out), "hash") || strings.Contains(string(out), "pass") {
		t.Errorf("status leaks: %s", out)
	}
	// A stopped one.
	w.inst.running[w.user] = false
	res, _ = perfCall(RedisInstanceStatus, w.e, `{"domain":"blog.example.com"}`)
	it = res.(map[string]any)["instances"].([]map[string]any)[0]
	if it["active"] != "inactive" || it["responding"] != false {
		t.Errorf("%v", it)
	}
	// Another site has no entry.
	res, _ = perfCall(RedisInstanceStatus, w.e, `{"domain":"shop.example.com"}`)
	if len(res.(map[string]any)["instances"].([]map[string]any)) != 0 {
		t.Error("an instance of another site")
	}
}

func TestRedisInstanceUnstick(t *testing.T) {
	w := instEnv(t)
	run := func() map[string]string {
		t.Helper()
		res, err := perfCall(RedisInstanceUnstick, w.e, `{}`)
		if err != nil {
			t.Fatal(err)
		}
		list := res.(map[string]any)["instances"].([]map[string]string)
		if len(list) != 1 {
			t.Fatalf("%v", list)
		}
		return list[0]
	}
	// No instances: nothing runs.
	if res, err := perfCall(RedisInstanceUnstick, w.e, `{}`); err != nil || len(res.(map[string]any)["instances"].([]map[string]string)) != 0 || len(w.inst.calls) != 0 {
		t.Fatalf("%v %v %v", res, err, w.inst.calls)
	}
	if _, err := w.create(t, `{"domain":"blog.example.com"}`); err != nil {
		t.Fatal(err)
	}
	w.inst.calls = nil
	if r := run(); r["result"] != "ok" || r["domain"] != "blog.example.com" || len(w.inst.calls) != 1 {
		t.Errorf("healthy: %v %v", r, w.inst.calls)
	}
	// A script that a kill ends: no restart.
	w.inst.busy[w.user], w.inst.killsNeeded, w.inst.kills, w.inst.restarts = true, 2, 0, 0
	if r := run(); r["result"] != "unstuck" || w.inst.restarts != 0 {
		t.Errorf("killable: %v restarts %d", r, w.inst.restarts)
	}
	// A script that already wrote (UNKILLABLE): the instance is restarted.
	w.inst.busy[w.user], w.inst.killsNeeded, w.inst.kills, w.inst.restarts = true, 0, 0, 0
	w.inst.calls = nil
	if r := run(); r["result"] != "restarted" || w.inst.restarts != 1 || w.inst.kills != 2 {
		t.Errorf("unkillable: %v restarts %d kills %d", r, w.inst.restarts, w.inst.kills)
	}
	// It runs nothing but PING, SCRIPT KILL and the restart of the instance's own unit.
	for _, c := range w.inst.calls {
		if strings.Contains(c, redisCLIBin) {
			if !strings.HasSuffix(c, " PING") && !strings.HasSuffix(c, " SCRIPT KILL") {
				t.Errorf("unexpected Redis command: %s", c)
			}
			continue
		}
		if c != "/usr/bin/systemctl restart -- josjis-redis-"+w.user+".service" {
			t.Errorf("unexpected call: %s", c)
		}
	}
	// A restart that does not help.
	w.inst.busy[w.user], w.inst.killsNeeded, w.inst.noStart = true, 0, true
	if r := run(); r["result"] != "failed" {
		t.Errorf("restart failed: %v", r)
	}
	// Not running and not BUSY: left to systemd's Restart=.
	w.inst.running[w.user], w.inst.noStart = false, false
	w.inst.restarts = 0
	if r := run(); r["result"] != "down" || w.inst.restarts != 0 {
		t.Errorf("down: %v", r)
	}
	if RedisInstanceUnstick.MinRole != RoleOperator || RedisInstanceUnstick.Sensitive {
		t.Error("the watchdog's action is for the scheduler (operator) and needs no second factor")
	}
}

func TestRedisInstanceActionsAreAdminOnlyAndDocumented(t *testing.T) {
	for _, d := range []*Def{RedisInstanceCreate, RedisInstanceRemove} {
		if d.MinRole != RoleAdmin || !d.Sensitive {
			t.Errorf("%s: role %s sensitive %v", d.Name, d.MinRole, d.Sensitive)
		}
	}
	if RedisInstanceStatus.MinRole != RoleAdmin || RedisInstanceStatus.Sensitive {
		t.Error("status")
	}
	for _, n := range []string{"redis.instance.create", "redis.instance.remove", "redis.instance.status", "redis.instance.unstick"} {
		if _, ok := Default().Get(n); !ok {
			t.Errorf("%s is not registered", n)
		}
		if permissionDocs[n].Text == "" && permissionDocs[n].Effect == "" {
			t.Errorf("%s is not documented", n)
		}
	}
}

func TestSiteWithAnInstanceNeedsTheCacheOn(t *testing.T) {
	s := Site{Domain: "blog.example.com", Kind: "php", RedisInstance: true}
	if err := s.validate(); err == nil {
		t.Error("an instance without the object cache was accepted")
	}
	s.RedisCache = true
	if err := s.validate(); err != nil {
		t.Error(err)
	}
}
