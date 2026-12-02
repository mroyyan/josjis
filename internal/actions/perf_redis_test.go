package actions

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const fakeDropin = "<?php\n/*\nPlugin Name: Redis Object Cache Drop-In\n*/\n"

func redisEnv(t *testing.T) (*Env, *memFS, *wpmRunner, string) {
	t.Helper()
	e, fs, r := wpmEnv()
	r.dpkg += "redis-server ii  5:7.0\n"
	ts, pub, _ := loginSites(t)
	e.Sites = ts
	src := filepath.Join(pub, filepath.FromSlash(redisDropinSrc))
	if err := os.MkdirAll(filepath.Dir(src), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src, []byte(fakeDropin), 0o644); err != nil {
		t.Fatal(err)
	}
	// The agent writes the Redis login into wp-config.php through the site's handle.
	if err := os.WriteFile(filepath.Join(pub, "wp-config.php"), []byte("<?php\ndefine('DB_NAME', 'x');\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	withFakeRedis(e, fs, &r.calls)
	return e, fs, r, pub
}

func TestRedisPrefixAndDatabaseAreDerivedFromTheDomain(t *testing.T) {
	seen := map[string]bool{}
	for _, d := range []string{"blog.example.com", "shop.example.com", "a.b.example.org"} {
		p, db := redisPrefix(d), redisDB(d)
		if p != redisPrefix(d) || db != redisDB(d) {
			t.Error("not deterministic")
		}
		if len(p) != 15 || !strings.HasPrefix(p, "jj") || !strings.HasSuffix(p, ":") || strings.ContainsAny(p, " '\"\\$;\n") {
			t.Errorf("prefix %q", p)
		}
		if db < 1 || db > 15 {
			t.Errorf("db %d", db)
		}
		if seen[p] {
			t.Error("two sites share a prefix")
		}
		seen[p] = true
	}
	for _, c := range redisSetCommands("blog.example.com") {
		if c[0] != "config" || c[1] != "set" || c[len(c)-3] != "--type=constant" || c[len(c)-2] != "--anchor=<?php" || c[len(c)-1] != "--placement=after" {
			t.Errorf("%v", c)
		}
		if c[2] == "WP_REDIS_HOST" && c[3] != "127.0.0.1" {
			t.Error("Redis must be reached on localhost only")
		}
	}
}

func TestWPRedisEnableInstallsPluginConstantsAndDropin(t *testing.T) {
	e, _, r, pub := redisEnv(t)
	if _, err := perfCall(WPRedis, e, `{"domain":"blog.example.com","enabled":true}`); err != nil {
		t.Fatal(err)
	}
	all := strings.Join(r.calls, "\n")
	install := ""
	for _, c := range r.calls {
		if strings.Contains(c, " plugin install ") {
			install = c
		}
	}
	mustHave(t, "install", install, "plugin install redis-cache --activate", "--property=User="+siteUser("blog.example.com"), "AF_INET")
	mustHave(t, "calls", all,
		"config set WP_REDIS_HOST 127.0.0.1 --type=constant",
		"config set WP_REDIS_PORT 6379 --raw --type=constant",
		"config set WP_REDIS_PREFIX "+redisPrefix("blog.example.com")+" --type=constant",
		"config set WP_CACHE_KEY_SALT "+redisPrefix("blog.example.com")+" --type=constant",
		"--property=PrivateNetwork=yes")
	b, err := os.ReadFile(filepath.Join(pub, "wp-content", "object-cache.php"))
	if err != nil || string(b) != fakeDropin {
		t.Fatalf("drop-in %q %v", b, err)
	}
	if !siteOf(t, e, "blog.example.com").RedisCache {
		t.Error("not saved")
	}
	// Off removes the drop-in and the constants and deactivates the plugin.
	r.calls = nil
	if _, err := perfCall(WPRedis, e, `{"domain":"blog.example.com","enabled":false}`); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(pub, "wp-content", "object-cache.php")); !os.IsNotExist(err) {
		t.Error("the drop-in stayed")
	}
	all = strings.Join(r.calls, "\n")
	for _, c := range redisConstants {
		mustHave(t, "off", all, "config delete "+c+" --type=constant")
	}
	mustHave(t, "off", all, "plugin deactivate redis-cache")
	if siteOf(t, e, "blog.example.com").RedisCache {
		t.Error("still on")
	}
}

func TestWPRedisNeedsRedisWordPressAndWritableCode(t *testing.T) {
	// Redis not installed.
	e, fs, r, _ := redisEnv(t)
	r.dpkg = strings.ReplaceAll(r.dpkg, "redis-server ii  5:7.0\n", "")
	if _, err := perfCall(WPRedis, e, `{"domain":"blog.example.com","enabled":true}`); err == nil || !strings.Contains(err.Error(), "Redis") {
		t.Errorf("%v", err)
	}
	// Read-only code.
	e, fs, r, _ = redisEnv(t)
	fs.files["/var/www/blog.example.com/public/"+readOnlyMarker] = []byte("")
	if _, err := perfCall(WPRedis, e, `{"domain":"blog.example.com","enabled":true}`); err == nil {
		t.Error("changed read-only code")
	}
	// Not WordPress.
	e, fs, r, _ = redisEnv(t)
	delete(fs.files, "/var/www/blog.example.com/public/wp-config.php")
	if _, err := perfCall(WPRedis, e, `{"domain":"blog.example.com","enabled":true}`); err == nil {
		t.Error("enabled on a site without WordPress")
	}
	if len(r.calls) != 0 {
		t.Errorf("ran %v", r.calls)
	}
	// Hostile input.
	e, _, r, _ = redisEnv(t)
	for _, b := range []string{
		`{"domain":"blog.example.com","enabled":true,"host":"10.0.0.1"}`,
		`{"domain":"blog.example.com","enabled":true,"prefix":"x'); system('id"}`,
		`{"domain":"blog.example.com","enabled":"yes"}`,
		`{"domain":"blog.example.com;id","enabled":true}`,
		`{"domain":"../../etc","enabled":true}`,
		`{"domain":"nope.example.com","enabled":true}`,
	} {
		if _, err := perfCall(WPRedis, e, b); err == nil {
			t.Errorf("accepted %s", b)
		}
	}
	if len(r.calls) != 0 {
		t.Errorf("ran %v", r.calls)
	}
}

func TestWPRedisNeverReplacesAnotherObjectCache(t *testing.T) {
	e, _, r, pub := redisEnv(t)
	other := filepath.Join(pub, "wp-content", "object-cache.php")
	if err := os.WriteFile(other, []byte("<?php // Memcached by someone else"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := perfCall(WPRedis, e, `{"domain":"blog.example.com","enabled":true}`); err == nil {
		t.Fatal("replaced another drop-in")
	}
	if b, _ := os.ReadFile(other); !strings.Contains(string(b), "Memcached") {
		t.Error("the other drop-in was touched")
	}
	for _, c := range r.calls {
		if strings.Contains(c, "plugin install") {
			t.Error("installed the plugin anyway")
		}
	}
	// Turning it off leaves a foreign drop-in alone too.
	if _, err := perfCall(WPRedis, e, `{"domain":"blog.example.com","enabled":false}`); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(other); !strings.Contains(string(b), "Memcached") {
		t.Error("the other drop-in was removed")
	}
	// A drop-in that is a link is not followed.
	_ = os.Remove(other)
	if err := os.Symlink("/etc/passwd", other); err != nil {
		t.Fatal(err)
	}
	if _, err := perfCall(WPRedis, e, `{"domain":"blog.example.com","enabled":true}`); err == nil {
		t.Error("wrote through a link")
	}
}

func TestWPRedisRollsBackWhenAStepFails(t *testing.T) {
	e, _, r, pub := redisEnv(t)
	r.failOn = "config set WP_REDIS_PREFIX"
	if _, err := perfCall(WPRedis, e, `{"domain":"blog.example.com","enabled":true}`); err == nil {
		t.Fatal("expected a failure")
	}
	all := strings.Join(r.calls, "\n")
	mustHave(t, "rollback", all, "config delete WP_REDIS_HOST", "plugin deactivate redis-cache")
	if _, err := os.Stat(filepath.Join(pub, "wp-content", "object-cache.php")); !os.IsNotExist(err) {
		t.Error("a drop-in was left")
	}
	if siteOf(t, e, "blog.example.com").RedisCache {
		t.Error("saved as on")
	}
	// The plugin's drop-in is missing: nothing is left half done.
	e, _, r, pub = redisEnv(t)
	_ = os.Remove(filepath.Join(pub, filepath.FromSlash(redisDropinSrc)))
	if _, err := perfCall(WPRedis, e, `{"domain":"blog.example.com","enabled":true}`); err == nil {
		t.Fatal("expected a failure")
	}
	mustHave(t, "rollback", strings.Join(r.calls, "\n"), "config delete WP_CACHE_KEY_SALT")
}
