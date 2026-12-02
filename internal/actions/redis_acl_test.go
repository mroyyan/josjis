package actions

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// fakeRedis stands in for redis-server and redis-cli. It reads the ACL file
// and the drop-in from the memFS the way Redis would (the file when it starts
// with --aclfile, again on ACL LOAD) and answers like redis-cli does.
type fakeRedis struct {
	inner    Runner
	fs       *memFS
	calls    *[]string
	active   string // the ACL file Redis runs with; "" = open, as installed
	restarts int
	keys     map[string]bool
	failOn   string // a substring of a call that fails
	noLoad   bool   // ACL LOAD answers an error
}

func (f *fakeRedis) Run(ctx context.Context, bin string, args ...string) ([]byte, error) {
	return f.RunInput(ctx, bin, nil, args...)
}

func (f *fakeRedis) RunInput(ctx context.Context, bin string, in []byte, args ...string) ([]byte, error) {
	c := bin + " " + strings.Join(args, " ")
	isCLI := bin == systemdRun && contains(args, redisCLIBin)
	isRestart := bin == systemctl && len(args) == 3 && args[0] == "restart" && args[2] == "redis-server.service"
	if !isCLI && !isRestart {
		if ir, ok := f.inner.(InputRunner); ok && in != nil {
			return ir.RunInput(ctx, bin, in, args...)
		}
		return f.inner.Run(ctx, bin, args...)
	}
	*f.calls = append(*f.calls, c)
	if f.failOn != "" && strings.Contains(c, f.failOn) {
		return []byte("Error"), errors.New("boom")
	}
	if isRestart {
		f.restarts++
		if strings.Contains(string(f.fs.files[redisDropIn]), redisACLFlag) {
			acl, ok := f.fs.files[redisACLFile]
			if !ok {
				return nil, errors.New("aclfile missing: redis does not start")
			}
			f.active = string(acl)
		} else {
			f.active = ""
		}
		return nil, nil
	}
	cmd := args[len(args)-1]
	admin := contains(args, "--property=EnvironmentFile="+redisAdminEnv)
	who := "default"
	if admin {
		pw := strings.TrimSuffix(strings.TrimPrefix(string(f.fs.files[redisAdminEnv]), "REDISCLI_AUTH="), "\n")
		if f.active == "" || !strings.Contains(f.active, "user "+redisAdminUser+" on #"+redisHash(pw)+" ") {
			who = "" // AUTH fails
		} else {
			who = redisAdminUser
		}
	}
	switch {
	case who == "":
		return []byte("AUTH failed: WRONGPASS invalid username-password pair or user is disabled."), errors.New("exit 1")
	case who == "default" && f.active != "":
		return []byte("NOAUTH Authentication required."), errors.New("exit 1")
	case len(args) >= 2 && args[len(args)-2] == "ACL" && cmd == "WHOAMI":
		return []byte(who + "\n"), nil
	case len(args) >= 2 && args[len(args)-2] == "ACL" && cmd == "LOAD":
		if f.active == "" || f.noLoad {
			return []byte("ERR This Redis instance is not configured to use an ACL file."), errors.New("exit 1")
		}
		f.active = string(f.fs.files[redisACLFile])
		return []byte("OK\n"), nil
	case cmd == "PING":
		return []byte("PONG\n"), nil
	case contains(args, "EVAL"):
		pat := strings.TrimSuffix(args[len(args)-2], "*")
		n := 0
		for k := range f.keys {
			if strings.HasPrefix(k, pat) {
				delete(f.keys, k)
				n++
			}
		}
		return []byte(strconv.Itoa(n) + "\n"), nil
	}
	return []byte("ERR unknown"), errors.New("exit 1")
}

// withFakeRedis wraps an env's runner; calls go to calls.
func withFakeRedis(e *Env, fs *memFS, calls *[]string) *fakeRedis {
	f := &fakeRedis{inner: e.Run, fs: fs, calls: calls, keys: map[string]bool{}}
	e.Run = f
	return f
}

var siteLineRe = regexp.MustCompile(`^user (jj[0-9a-f]{12}) on #[0-9a-f]{64} ~(jj[0-9a-f]{12}):\* (.*)$`)

// The rules are part of the security model: a test must fail when a site's
// user ever gains a category, a broader key pattern, or channels.
func TestRedisACLRulesAreExact(t *testing.T) {
	h1, h2 := redisHash("a"), redisHash("b")
	st := redisACLState{AdminHash: redisHash("admin"), Sites: map[string]string{"shop.example.com": h2, "blog.example.com": h1}}
	got, err := renderRedisACL(st)
	if err != nil {
		t.Fatal(err)
	}
	ub, us := redisUser("blog.example.com"), redisUser("shop.example.com")
	lines := []string{
		"user default off resetpass resetkeys resetchannels -@all",
		"user josjis-admin on #" + redisHash("admin") + " ~* &* +@all",
		"user " + ub + " on #" + h1 + " ~" + ub + ":* resetchannels -@all +@read +@write +@keyspace +@connection +@transaction +eval +evalsha -@admin -@dangerous",
		"user " + us + " on #" + h2 + " ~" + us + ":* resetchannels -@all +@read +@write +@keyspace +@connection +@transaction +eval +evalsha -@admin -@dangerous",
	}
	if want := strings.Join(lines, "\n") + "\n"; got != want {
		t.Fatalf("ACL file\n%s\nwant\n%s", got, want)
	}
	for _, l := range strings.Split(strings.TrimSpace(got), "\n")[2:] {
		m := siteLineRe.FindStringSubmatch(l)
		if m == nil || m[1] != m[2] {
			t.Fatalf("site line %q", l)
		}
		rules := strings.Fields(m[3])
		if rules[0] != "resetchannels" || rules[1] != "-@all" || rules[len(rules)-2] != "-@admin" || rules[len(rules)-1] != "-@dangerous" {
			t.Errorf("order: %v", rules)
		}
		for _, r := range rules {
			if r == "+@all" || r == "allcommands" || r == "allkeys" || r == "allchannels" || r == "nopass" ||
				strings.HasPrefix(r, "~") || strings.HasPrefix(r, "%") || strings.HasPrefix(r, "&") ||
				r == "+@admin" || r == "+@dangerous" || r == "+@scripting" || r == "+@pubsub" ||
				strings.Contains(r, "flush") || strings.Contains(r, "config") || r == "+keys" || r == "+info" || r == "+acl" ||
				r == "+@scripting" || r == "+function" || r == "+script" || strings.HasPrefix(r, "+debug") || strings.HasPrefix(r, "+module") || strings.HasPrefix(r, "+shutdown") {
				t.Errorf("a site's user may never have %q", r)
			}
		}
	}
	if redisDefaultRules != "off resetpass resetkeys resetchannels -@all" {
		t.Error("the default user must stay off")
	}
}

func TestRenderRedisACLRefusesHostileState(t *testing.T) {
	good := redisHash("x")
	for name, st := range map[string]redisACLState{
		"newline domain":   {AdminHash: good, Sites: map[string]string{"a.example.com\nuser evil on nopass ~* +@all": good}},
		"space domain":     {AdminHash: good, Sites: map[string]string{"a.example.com ~*": good}},
		"nul domain":       {AdminHash: good, Sites: map[string]string{"a.example.com\x00": good}},
		"huge domain":      {AdminHash: good, Sites: map[string]string{strings.Repeat("a", 300) + ".com": good}},
		"rule in hash":     {AdminHash: good, Sites: map[string]string{"a.example.com": good[:60] + " +@all"}},
		"nopass hash":      {AdminHash: good, Sites: map[string]string{"a.example.com": "nopass"}},
		"newline hash":     {AdminHash: good, Sites: map[string]string{"a.example.com": good + "\nuser x on nopass"}},
		"uppercase hash":   {AdminHash: good, Sites: map[string]string{"a.example.com": strings.ToUpper(good)}},
		"short hash":       {AdminHash: good, Sites: map[string]string{"a.example.com": good[:63]}},
		"empty admin":      {AdminHash: "", Sites: map[string]string{}},
		"admin with rules": {AdminHash: good + " ~*", Sites: map[string]string{}},
		"admin newline":    {AdminHash: good + "\nuser default on nopass", Sites: map[string]string{}},
	} {
		if out, err := renderRedisACL(st); err == nil {
			t.Errorf("%s: rendered\n%s", name, out)
		}
	}
}

func TestSetRedisAuthWritesOnlyCheckedValues(t *testing.T) {
	u := redisUser("blog.example.com")
	pass := "Abcdefghij0123456789Abcdefghij0123456789"
	cfg := "<?php\ndefine( 'WP_REDIS_PASSWORD', 'old' );\n  define(\"WP_REDIS_USERNAME\",\"old\");\ndefine('DB_NAME', 'x');\n"
	got, err := setRedisAuth(cfg, u, pass)
	if err != nil {
		t.Fatal(err)
	}
	want := "<?php\n" +
		"define( 'WP_REDIS_USERNAME', '" + u + "' ); // Managed by JosJis: this site's own Redis login\n" +
		"define( 'WP_REDIS_PASSWORD', '" + pass + "' ); // Managed by JosJis: this site's own Redis login\n" +
		"define( 'WP_REDIS_SELECTIVE_FLUSH', true ); // Managed by JosJis: this site's own Redis login\n" +
		"define('DB_NAME', 'x');\n"
	if got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
	// Setting again replaces, never duplicates; removing leaves the rest.
	again, _ := setRedisAuth(got, u, pass)
	if again != got {
		t.Error("not idempotent")
	}
	off, _ := setRedisAuth(got, "", "")
	if off != "<?php\ndefine('DB_NAME', 'x');\n" {
		t.Errorf("off: %q", off)
	}
	for _, bad := range []struct{ user, pass string }{
		{u, "x'); system('id'); //" + strings.Repeat("a", 20)},
		{u, pass[:39] + "\n"},
		{u, pass[:39] + "\x00"},
		{u, pass[:39] + " "},
		{u, pass[:39] + "'"},
		{u, pass + "A"},
		{u, pass[:39]},
		{u, ""},
		{u, strings.Repeat("A", 1<<16)},
		{u + "'", pass},
		{"jj0123456789ab ~*", pass},
		{"jj0123456789ab +@all", pass},
		{"default", pass},
		{"josjis-admin", pass},
		{"jj0123456789AB", pass},
		{"jj0123456789ab\n", pass},
		{"jj0123456789ab\x00", pass},
	} {
		if out, err := setRedisAuth(cfg, bad.user, bad.pass); err == nil || out != cfg {
			t.Errorf("accepted %q %q", bad.user, bad.pass)
		}
	}
	if _, err := setRedisAuth("no php here", u, pass); err == nil {
		t.Error("wrote into a file without <?php")
	}
	if got, _ := setRedisAuth("<?php", u, pass); !strings.HasPrefix(got, "<?php\ndefine( 'WP_REDIS_USERNAME'") {
		t.Errorf("one-line file: %q", got)
	}
}

func TestRedisSecretsAreLongAndPlain(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 50; i++ {
		s, err := redisSecret()
		if err != nil || !redisSecretRe.MatchString(s) || seen[s] {
			t.Fatalf("%q %v", s, err)
		}
		seen[s] = true
	}
}

func TestRedisCLIKeepsTheAdminPasswordOffTheCommandLine(t *testing.T) {
	a := strings.Join(redisCLIArgv(true, "ACL", "LOAD"), " ")
	mustHave(t, "admin", a, "--property=DynamicUser=yes", "--property=EnvironmentFile="+redisAdminEnv,
		"--property=IPAddressDeny=any", "--property=IPAddressAllow=localhost", "--property=RestrictAddressFamilies=AF_INET AF_UNIX",
		"--property=NoNewPrivileges=yes", "--property=CapabilityBoundingSet=", "--property=ProtectSystem=strict",
		redisCLIBin+" -h 127.0.0.1 -p 6379 --user josjis-admin ACL LOAD")
	for _, bad := range []string{"REDISCLI_AUTH", " -a ", "--pass", "--setenv", "--askpass"} {
		if strings.Contains(a, bad) {
			t.Errorf("admin argv has %q", bad)
		}
	}
	anon := strings.Join(redisCLIArgv(false, "PING"), " ")
	if strings.Contains(anon, "EnvironmentFile") || strings.Contains(anon, "--user") {
		t.Errorf("anonymous argv logs in: %s", anon)
	}
}

// redisSecureEnv is redisEnv with two sites that turned the cache on before
// logins existed, and Redis running open, as the package installs it.
func redisSecureEnv(t *testing.T) (*Env, *memFS, *fakeRedis, *wpmRunner, string) {
	e, fs, r, pub := redisEnv(t)
	fs.files[sitesPath] = []byte(`[{"domain":"blog.example.com","kind":"php","redis_cache":true},{"domain":"plain.example.com","kind":"php"}]`)
	f := e.Run.(*fakeRedis)
	return e, fs, f, r, pub
}

func secretsOf(t *testing.T, fs *memFS, pub string) []string {
	t.Helper()
	var out []string
	if m := redisEnvRe.FindSubmatch(fs.files[redisAdminEnv]); m != nil {
		out = append(out, string(m[1]))
	}
	b, _ := os.ReadFile(filepath.Join(pub, "wp-config.php"))
	if m := regexp.MustCompile(`'WP_REDIS_PASSWORD', '([A-Za-z0-9]{40})'`).FindSubmatch(b); m != nil {
		out = append(out, string(m[1]))
	}
	return out
}

func noSecretIn(t *testing.T, label string, secrets []string, texts ...string) {
	t.Helper()
	for _, s := range secrets {
		for _, x := range texts {
			if s != "" && strings.Contains(x, s) {
				t.Errorf("%s: a password leaked into %.200q", label, x)
			}
		}
	}
}

func TestRedisSecureMigratesAnOpenRedisAndItsSites(t *testing.T) {
	e, fs, f, r, pub := redisSecureEnv(t)
	f.keys["jjold:anything"] = true
	res, err := perfCall(RedisSecure, e, `{}`)
	if err != nil {
		t.Fatal(err)
	}
	// Redis now starts with the ACL file, and was restarted once to read it.
	drop := string(fs.files[redisDropIn])
	if !strings.HasPrefix(drop, tuneHeader) || !strings.Contains(drop, "ExecStart=\n"+redisExecStart+redisACLFlag+"\n") {
		t.Errorf("drop-in:\n%s", drop)
	}
	if f.restarts != 1 || f.active == "" {
		t.Errorf("restarts %d, active %q", f.restarts, f.active)
	}
	acl := string(fs.files[redisACLFile])
	if fs.modes[redisACLFile] != 0o640 || fs.owner[redisACLFile] != [2]int{0, 989} {
		t.Errorf("ACL file mode %o owner %v", fs.modes[redisACLFile], fs.owner[redisACLFile])
	}
	if fs.modes[redisAdminEnv] != 0o600 || fs.modes[redisStatePath] != 0o600 {
		t.Error("the agent's Redis secrets must be root-only")
	}
	u := redisUser("blog.example.com")
	mustHave(t, "acl", acl, "user default off ", "user "+u+" on #", "~"+u+":* ")
	if strings.Contains(acl, redisUser("plain.example.com")) {
		t.Error("a site without the cache got a user")
	}
	// The site got its login in wp-config.php, by the agent, not WP-CLI.
	cfg, _ := os.ReadFile(filepath.Join(pub, "wp-config.php"))
	mustHave(t, "wp-config", string(cfg), "define( 'WP_REDIS_USERNAME', '"+u+"' );", "define( 'WP_REDIS_PASSWORD', '", "define( 'WP_REDIS_SELECTIVE_FLUSH', true );")
	secrets := secretsOf(t, fs, pub)
	if len(secrets) != 2 || secrets[0] == secrets[1] {
		t.Fatalf("secrets %d", len(secrets))
	}
	if !strings.Contains(acl, "#"+redisHash(secrets[1])+" ") {
		t.Error("the ACL file does not hold the site's password hash")
	}
	out, _ := json.Marshal(res)
	noSecretIn(t, "secure", secrets, append(append([]string{}, r.calls...), string(out), acl, string(fs.files[redisStatePath]), drop)...)
	if !strings.Contains(string(out), `"domain":"blog.example.com","result":"secured"`) {
		t.Errorf("result %s", out)
	}
	// Running it again changes nothing and restarts nothing.
	before := string(cfg)
	if _, err := perfCall(RedisSecure, e, `{}`); err != nil {
		t.Fatal(err)
	}
	cfg2, _ := os.ReadFile(filepath.Join(pub, "wp-config.php"))
	if f.restarts != 1 || string(cfg2) != before {
		t.Errorf("second run: restarts %d, wp-config changed %v", f.restarts, string(cfg2) != before)
	}
}

func TestRedisSecureKeepsTuningAndRefusesAForeignDropIn(t *testing.T) {
	e, fs, f, _, _ := redisSecureEnv(t)
	tuned := tuneHeader + " Changes made here are overwritten.\n[Service]\nExecStart=\nExecStart=/usr/bin/redis-server /etc/redis/redis.conf --supervised systemd --daemonize no --maxmemory 32mb --maxmemory-policy noeviction\n"
	fs.files[redisDropIn] = []byte(tuned)
	if _, err := perfCall(RedisSecure, e, `{}`); err != nil {
		t.Fatal(err)
	}
	if got := string(fs.files[redisDropIn]); got != strings.TrimSuffix(tuned, "\n")+redisACLFlag+"\n" {
		t.Errorf("drop-in:\n%s", got)
	}
	// Tuning from now on keeps the ACL file on the command line.
	targets, _ := tuneTargets(context.Background(), e)
	for _, tt := range targets {
		if tt.Component == "redis" && !strings.Contains(tt.Desired, redisACLFlag) {
			t.Errorf("tuning would drop the ACL file:\n%s", tt.Desired)
		}
	}
	// A drop-in someone else wrote is never replaced.
	e, fs, f, _, _ = redisSecureEnv(t)
	fs.files[redisDropIn] = []byte("[Service]\nExecStart=\nExecStart=/custom\n")
	if _, err := perfCall(RedisSecure, e, `{}`); err == nil {
		t.Fatal("replaced a foreign drop-in")
	}
	if string(fs.files[redisDropIn]) != "[Service]\nExecStart=\nExecStart=/custom\n" || f.restarts != 0 {
		t.Error("touched it")
	}
	if _, ok := fs.files[redisACLFile]; ok {
		t.Error("wrote an ACL file anyway")
	}
}

func TestRedisSecureRollsBackWhenRedisDoesNotStart(t *testing.T) {
	e, fs, f, _, pub := redisSecureEnv(t)
	f.failOn = "restart -- redis-server.service"
	if _, err := perfCall(RedisSecure, e, `{}`); err == nil {
		t.Fatal("expected a failure")
	}
	if _, ok := fs.files[redisDropIn]; ok {
		t.Error("the drop-in stayed")
	}
	if _, ok := fs.files[redisACLFile]; ok {
		t.Error("the ACL file stayed")
	}
	if _, ok := fs.files[redisStatePath]; ok {
		t.Error("state saved")
	}
	cfg, _ := os.ReadFile(filepath.Join(pub, "wp-config.php"))
	if strings.Contains(string(cfg), "WP_REDIS_PASSWORD") {
		t.Error("a site got a login for a Redis that is not locked")
	}
	// Redis starts but anonymous connections still work (the file was not
	// taken): that is a failure too, never reported as locked.
	e, fs, f, _, _ = redisSecureEnv(t)
	f.inner = e.Run.(*fakeRedis).inner
	e.Run = runnerFunc(func(ctx context.Context, bin string, args ...string) ([]byte, error) {
		out, err := f.Run(ctx, bin, args...)
		if bin == systemdRun && contains(args, "PING") && !contains(args, "--user") {
			return []byte("PONG"), nil
		}
		return out, err
	})
	if _, err := perfCall(RedisSecure, e, `{}`); err == nil {
		t.Fatal("reported a Redis that answers anyone as locked")
	}
	if _, ok := fs.files[redisACLFile]; ok {
		t.Error("the ACL file stayed")
	}
}

func TestRedisSecureNeedsRedisAndTakesNoParams(t *testing.T) {
	e, _, r, _ := redisEnv(t)
	r.dpkg = strings.ReplaceAll(r.dpkg, "redis-server ii  5:7.0\n", "")
	if _, err := perfCall(RedisSecure, e, `{}`); err == nil {
		t.Error("secured a Redis that is not installed")
	}
	e, _, _, _ = redisEnv(t)
	for _, b := range []string{`{"user":"default"}`, `{"rules":"+@all"}`, `[]`, `"x"`} {
		if _, err := perfCall(RedisSecure, e, b); err == nil {
			t.Errorf("accepted %s", b)
		}
	}
	if !RedisSecure.Sensitive || RedisSecure.MinRole != RoleAdmin {
		t.Error("redis.secure must be admin and sensitive")
	}
}

func TestRedisStateIsCheckedBeforeUse(t *testing.T) {
	e, fs, f, _, _ := redisSecureEnv(t)
	fs.files[redisStatePath] = []byte(`{"admin_hash":"x","sites":{"evil.example.com\nuser x on nopass ~* +@all":"` + redisHash("a") + `"}}`)
	if _, err := perfCall(RedisSecure, e, `{}`); err == nil {
		t.Fatal("used a hostile state")
	}
	if _, ok := fs.files[redisACLFile]; ok || f.restarts > 1 {
		t.Error("wrote a hostile ACL file")
	}
}

// A lost admin password (or a Redis started without the file) is repaired by
// a restart, never by opening Redis.
func TestRedisSecureRepairsALostAdminPassword(t *testing.T) {
	e, fs, f, _, _ := redisSecureEnv(t)
	if _, err := perfCall(RedisSecure, e, `{}`); err != nil {
		t.Fatal(err)
	}
	delete(fs.files, redisAdminEnv)
	if _, err := perfCall(RedisSecure, e, `{}`); err != nil {
		t.Fatal(err)
	}
	if f.restarts != 2 || !redisEnvRe.Match(fs.files[redisAdminEnv]) {
		t.Errorf("restarts %d", f.restarts)
	}
}

func TestWPRedisDisableRemovesTheUserTheKeysAndTheLogin(t *testing.T) {
	e, fs, f, r, pub := redisSecureEnv(t)
	fs.files[sitesPath] = []byte(`[{"domain":"blog.example.com","kind":"php"}]`)
	if _, err := perfCall(WPRedis, e, `{"domain":"blog.example.com","enabled":true}`); err != nil {
		t.Fatal(err)
	}
	u := redisUser("blog.example.com")
	secrets := secretsOf(t, fs, pub)
	if len(secrets) != 2 {
		t.Fatal("no login")
	}
	noSecretIn(t, "enable", secrets, r.calls...)
	f.keys[u+":wp:options:alloptions"] = true
	f.keys["jjffffffffffff:other"] = true
	r.calls = nil
	if _, err := perfCall(WPRedis, e, `{"domain":"blog.example.com","enabled":false}`); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(fs.files[redisACLFile]), u) || strings.Contains(f.active, u) {
		t.Error("the user stayed")
	}
	cfg, _ := os.ReadFile(filepath.Join(pub, "wp-config.php"))
	if strings.Contains(string(cfg), "WP_REDIS_") {
		t.Errorf("login stayed:\n%s", cfg)
	}
	if f.keys[u+":wp:options:alloptions"] || !f.keys["jjffffffffffff:other"] {
		t.Errorf("keys %v", f.keys)
	}
	mustHave(t, "purge", strings.Join(r.calls, "\n"), "EVAL "+redisPurgeScript+" 0 "+u+":* 20000")
	if strings.Contains(redisPurgeScript, "KEYS") || strings.Contains(redisPurgeScript, "FLUSH") {
		t.Error("the purge must use SCAN, never KEYS or FLUSH")
	}
}

func TestRemovingASiteRemovesItsRedisUserAndKeys(t *testing.T) {
	e, fs, f, _, _ := redisSecureEnv(t)
	if _, err := perfCall(RedisSecure, e, `{}`); err != nil {
		t.Fatal(err)
	}
	u := redisUser("blog.example.com")
	f.keys[u+":x"] = true
	if _, err := perfCall(SiteRemove, e, `{"domain":"blog.example.com"}`); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(fs.files[redisACLFile]), u) || strings.Contains(f.active, u) || f.keys[u+":x"] {
		t.Error("the removed site's user or keys stayed")
	}
	st, _ := loadRedisState(e)
	if _, ok := st.Sites["blog.example.com"]; ok {
		t.Error("still in the state")
	}
}

func TestRedisPurgeIsBounded(t *testing.T) {
	e, fs, _ := wpmEnv()
	calls := []string{}
	f := withFakeRedis(e, fs, &calls)
	n := 0
	e.Run = runnerFunc(func(ctx context.Context, bin string, args ...string) ([]byte, error) {
		if contains(args, "EVAL") {
			n++
			calls = append(calls, strings.Join(args, " "))
			return []byte(strconv.Itoa(redisPurgeBatch)), nil
		}
		return f.Run(ctx, bin, args...)
	})
	got, err := redisPurgeKeys(context.Background(), e, "blog.example.com", 3)
	if err != nil || n != 3 || got != 3*redisPurgeBatch {
		t.Errorf("%d calls, %d keys, %v", n, got, err)
	}
	// An answer that is not a number is a failure.
	e.Run = runnerFunc(func(ctx context.Context, bin string, args ...string) ([]byte, error) {
		return []byte("ERR NOPERM"), nil
	})
	if _, err := redisPurgeKeys(context.Background(), e, "blog.example.com", 3); err == nil {
		t.Error("accepted an error answer")
	}
}

func TestInstallingRedisLocksItDownRightAway(t *testing.T) {
	e, fs, f, _, _ := redisSecureEnv(t)
	res, err := ComponentInstall.Run(context.Background(), e, json.RawMessage(`{"id":"redis","force":true}`))
	if err != nil {
		t.Fatal(err)
	}
	if res.(map[string]string)["secured"] != "yes" || f.active == "" || !strings.Contains(string(fs.files[redisDropIn]), redisACLFlag) {
		t.Errorf("not locked down: %v", res)
	}
	// When it cannot be locked down, the install says so.
	e, _, f, _, _ = redisSecureEnv(t)
	f.failOn = "restart -- redis-server.service"
	if _, err := ComponentInstall.Run(context.Background(), e, json.RawMessage(`{"id":"redis","force":true}`)); err == nil || !strings.Contains(err.Error(), "locked down") {
		t.Errorf("%v", err)
	}
}

func TestAClonedSiteDoesNotKeepTheOriginalsRedisLogin(t *testing.T) {
	cfg := "<?php\ndefine( 'WP_REDIS_USERNAME', 'jj0123456789ab' ); // x\ndefine( 'WP_REDIS_PASSWORD', 'secret' ); // x\ndefine('DB_NAME','a');\n"
	got, _ := setRedisAuth(cfg, "", "")
	if strings.Contains(got, "secret") || strings.Contains(got, "WP_REDIS_USERNAME") {
		t.Errorf("%s", got)
	}
}
