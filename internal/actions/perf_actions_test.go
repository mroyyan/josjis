package actions

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// ---------------------------------------------------------------- site.preset

func TestSitePresetLaravelMovesTheWebRoot(t *testing.T) {
	e, fs, _ := perfEnv(t, "caddy")
	if _, err := perfCall(SitePreset, e, `{"domain":"blog.example.com","preset":"laravel"}`); err != nil {
		t.Fatal(err)
	}
	if s := siteOf(t, e, "blog.example.com"); s.Preset != "laravel" {
		t.Fatalf("%+v", s)
	}
	mustHave(t, "Caddyfile", string(fs.files[caddyfilePath]), "root * /var/www/blog.example.com/public/public", "try_files {path} index.php")
	dir := "/var/www/blog.example.com/public/public"
	if !fs.dirs[dir] || fs.owner[dir] != [2]int{990, 989} {
		t.Errorf("the Laravel web root was not prepared: %v %v", fs.dirs[dir], fs.owner[dir])
	}
	// "plain" goes back to today's behaviour and is stored as no preset.
	if _, err := perfCall(SitePreset, e, `{"domain":"blog.example.com","preset":"plain"}`); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(fs.files[sitesPath]), "preset") {
		t.Errorf("plain is stored: %s", fs.files[sitesPath])
	}
	mustHave(t, "Caddyfile", string(fs.files[caddyfilePath]), "root * /var/www/blog.example.com/public\n")
}

func TestSitePresetPerKindAndHostileInput(t *testing.T) {
	e, fs, r := perfEnv(t, "nginx")
	if err := add(t, e, `{"domain":"spa.example.com","kind":"static"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := perfCall(SitePreset, e, `{"domain":"spa.example.com","preset":"spa"}`); err != nil {
		t.Fatal(err)
	}
	mustHave(t, "nginx", string(fs.files[nginxDir+"/josjis-spa.example.com.conf"]), "try_files $uri $uri/ /index.html;")
	r.calls = nil
	before := snapshotFS(fs)
	for _, b := range []string{
		`{"domain":"spa.example.com","preset":"laravel"}`,
		`{"domain":"blog.example.com","preset":"spa"}`,
		`{"domain":"blog.example.com","preset":"Laravel"}`,
		`{"domain":"blog.example.com","preset":""}`,
		`{"domain":"blog.example.com","preset":"laravel\n\troot /etc;"}`,
		`{"domain":"blog.example.com","preset":"laravel;"}`,
		`{"domain":"blog.example.com","preset":"../../laravel"}`,
		`{"domain":"blog.example.com","preset":"` + strings.Repeat("a", 5000) + `"}`,
		`{"domain":"blog.example.com","preset":"laravel","root":"/etc"}`,
		`{"domain":"blog.example.com","preset":1}`,
		`{"domain":"blog.example.com\u0000","preset":"laravel"}`,
		`{"domain":"nope.example.com","preset":"laravel"}`,
	} {
		if _, err := perfCall(SitePreset, e, b); err == nil {
			t.Errorf("accepted %s", b)
		}
	}
	if snapshotFS(fs) != before || len(r.calls) != 0 {
		t.Errorf("a refused preset changed something: %v", r.calls)
	}
}

func TestSitePresetRollsBackWhenTheWebServerRefuses(t *testing.T) {
	e, fs, r := perfEnv(t, "nginx")
	conf := nginxDir + "/josjis-blog.example.com.conf"
	old, oldList := string(fs.files[conf]), string(fs.files[sitesPath])
	r.failOn = nginxBin + " -t"
	if _, err := perfCall(SitePreset, e, `{"domain":"blog.example.com","preset":"front-controller"}`); err == nil {
		t.Fatal("expected a failure")
	}
	if string(fs.files[conf]) != old || string(fs.files[sitesPath]) != oldList {
		t.Error("not rolled back")
	}
}

func TestSitePresetRefusesAPublicFolderThatIsALink(t *testing.T) {
	e, fs, _ := perfEnv(t, "caddy")
	fs.links["/var/www/blog.example.com/public"] = "/etc"
	if _, err := perfCall(SitePreset, e, `{"domain":"blog.example.com","preset":"laravel"}`); err == nil {
		t.Fatal("made a folder through a link")
	}
	if fs.dirs["/var/www/blog.example.com/public/public"] {
		t.Error("the folder was made")
	}
}

// ---------------------------------------------------------------- site.cache

func TestSiteCacheOnNginx(t *testing.T) {
	e, fs, r := perfEnv(t, "nginx")
	if _, err := perfCall(SiteCache, e, `{"domain":"blog.example.com","enabled":true,"ttl":1800}`); err != nil {
		t.Fatal(err)
	}
	zones := string(fs.files[nginxDir+"/"+cacheZonesFile])
	mustHave(t, "zones", zones, "fastcgi_cache_path /var/cache/nginx/josjis/blog.example.com ")
	mustHave(t, "site", string(fs.files[nginxDir+"/josjis-blog.example.com.conf"]), "fastcgi_cache "+cacheZone("blog.example.com")+";", "302 1800s;", "X-Josjis-Cache")
	dir := cacheDir("blog.example.com")
	if !fs.dirs[dir] || fs.owner[dir] != [2]int{990, 989} {
		t.Errorf("cache folder %v %v", fs.dirs[dir], fs.owner[dir])
	}
	calls := strings.Join(r.calls, "\n")
	mustHave(t, "calls", calls, nginxBin+" -t", "reload -- nginx.service")
	s := siteOf(t, e, "blog.example.com")
	if !s.PageCache || s.CacheTTL != 1800 {
		t.Fatalf("%+v", s)
	}
	// Changing only the state keeps the lifetime; off removes the zones file.
	if _, err := perfCall(SiteCache, e, `{"domain":"blog.example.com","enabled":false}`); err != nil {
		t.Fatal(err)
	}
	if _, ok := fs.files[nginxDir+"/"+cacheZonesFile]; ok {
		t.Error("the zones file stayed without a cached site")
	}
	mustNotHave(t, "site", string(fs.files[nginxDir+"/josjis-blog.example.com.conf"]), "fastcgi_cache")
	if s := siteOf(t, e, "blog.example.com"); s.PageCache || s.CacheTTL != 1800 {
		t.Fatalf("%+v", s)
	}
}

func TestSiteCacheIsNginxOnly(t *testing.T) {
	for _, ws := range []string{"caddy", "apache"} {
		e, fs, r := perfEnv(t, ws)
		before := snapshotFS(fs)
		_, err := perfCall(SiteCache, e, `{"domain":"blog.example.com","enabled":true}`)
		if err == nil || !strings.Contains(err.Error(), "not available on this web server") {
			t.Errorf("%s: %v", ws, err)
		}
		if snapshotFS(fs) != before || len(r.calls) != 0 {
			t.Errorf("%s: something changed", ws)
		}
		// Turning it off is always possible.
		if _, err := perfCall(SiteCache, e, `{"domain":"blog.example.com","enabled":false}`); err != nil {
			t.Errorf("%s: %v", ws, err)
		}
	}
}

func TestSiteCacheHostileInputAndRollback(t *testing.T) {
	e, fs, r := perfEnv(t, "nginx")
	if err := add(t, e, `{"domain":"static.example.com","kind":"static"}`); err != nil {
		t.Fatal(err)
	}
	r.calls = nil
	before := snapshotFS(fs)
	for _, b := range []string{
		`{"domain":"blog.example.com","enabled":true,"ttl":59}`,
		`{"domain":"blog.example.com","enabled":true,"ttl":-600}`,
		`{"domain":"blog.example.com","enabled":true,"ttl":"600"}`,
		`{"domain":"blog.example.com","enabled":"true"}`,
		`{"domain":"blog.example.com","enabled":true,"path":"/etc"}`,
		`{"domain":"blog.example.com","enabled":true,"zone":"x;}"}`,
		`{"domain":"static.example.com","enabled":true}`,
		`{"domain":"../../etc","enabled":true}`,
		`{"domain":"blog.example.com\n","enabled":true}`,
	} {
		if _, err := perfCall(SiteCache, e, b); err == nil {
			t.Errorf("accepted %s", b)
		}
	}
	if snapshotFS(fs) != before || len(r.calls) != 0 {
		t.Errorf("a refused request changed something: %v", r.calls)
	}
	// Nginx refuses the configuration: everything goes back.
	oldList := string(fs.files[sitesPath])
	r.failOn = nginxBin + " -t"
	if _, err := perfCall(SiteCache, e, `{"domain":"blog.example.com","enabled":true}`); err == nil {
		t.Fatal("expected a failure")
	}
	if _, ok := fs.files[nginxDir+"/"+cacheZonesFile]; ok {
		t.Error("the zones file stayed after a refused configuration")
	}
	if string(fs.files[sitesPath]) != oldList {
		t.Error("the site list changed")
	}
	// A cache folder that is a link is never used.
	r.failOn = ""
	fs.links[cacheDir("blog.example.com")] = "/etc"
	if _, err := perfCall(SiteCache, e, `{"domain":"blog.example.com","enabled":true}`); err == nil {
		t.Error("used a linked cache folder")
	}
}

// Other web server features keep the zones file in step: removing a cached
// site regenerates it.
func TestRemovingACachedSiteDropsItsZone(t *testing.T) {
	e, fs, _ := perfEnv(t, "nginx")
	if err := addPHP(t, e, "shop.example.com"); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"blog.example.com", "shop.example.com"} {
		if _, err := perfCall(SiteCache, e, `{"domain":"`+d+`","enabled":true}`); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := perfCall(SiteRemove, e, `{"domain":"shop.example.com"}`); err != nil {
		t.Fatal(err)
	}
	z := string(fs.files[nginxDir+"/"+cacheZonesFile])
	if strings.Contains(z, "shop.example.com") || !strings.Contains(z, "blog.example.com") {
		t.Errorf("zones:\n%s", z)
	}
}

// ---------------------------------------------------------------- purge

func TestPurgeCacheNeverLeavesTheFolder(t *testing.T) {
	tmp := t.TempDir()
	defer func(old string) { nginxCacheBase = old }(nginxCacheBase)
	nginxCacheBase = filepath.Join(tmp, "cache")
	e := env(&fakeRunner{})
	e.Files = OSFS{Roots: []string{tmp}}
	dir := cacheDir("blog.example.com")
	outside := filepath.Join(tmp, "outside")
	for _, d := range []string{filepath.Join(dir, "a", "bc"), outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write := func(p string) {
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(dir, "a", "bc", "0123abcd"))
	write(filepath.Join(dir, "top"))
	write(filepath.Join(outside, "secret"))
	// A hostile web server worker plants links to the outside.
	if err := os.Symlink(outside, filepath.Join(dir, "dirlink")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "secret"), filepath.Join(dir, "a", "filelink")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../../outside", filepath.Join(dir, "a", "bc", "rel")); err != nil {
		t.Fatal(err)
	}
	n, err := purgeCache(e, "blog.example.com")
	if err != nil {
		t.Fatal(err)
	}
	if n != 3 {
		t.Errorf("removed %d top entries", n)
	}
	left, _ := os.ReadDir(dir)
	if len(left) != 0 {
		t.Errorf("left %v", left)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Error("the cache folder itself must stay")
	}
	if _, err := os.Stat(filepath.Join(outside, "secret")); err != nil {
		t.Fatal("a file outside the cache was removed")
	}
	// The cache folder itself is a link: refused.
	evil := cacheDir("evil.example.com")
	if err := os.Symlink(outside, evil); err != nil {
		t.Fatal(err)
	}
	if _, err := purgeCache(e, "evil.example.com"); err == nil {
		t.Error("followed a linked cache folder")
	}
	if _, err := os.Stat(filepath.Join(outside, "secret")); err != nil {
		t.Fatal("a file outside the cache was removed")
	}
	// No folder yet: nothing to do.
	if n, err := purgeCache(e, "new.example.com"); err != nil || n != 0 {
		t.Errorf("%d %v", n, err)
	}
	for _, d := range []string{"../outside", "..", "", "blog.example.com/../../outside", "a\x00b.example.com", strings.Repeat("a", 300) + ".com"} {
		if _, err := purgeCache(e, d); err == nil {
			t.Errorf("accepted %q", d)
		}
	}
}

// cacheSites maps the cache folder into a temporary folder.
type cacheSites struct{ base string }

func (c cacheSites) OpenRoot(dir string) (SiteRoot, error) {
	return OSSiteFiles{}.OpenRoot(filepath.Join(c.base, dir))
}

func TestSiteCachePurgeAction(t *testing.T) {
	e, fs, _ := perfEnv(t, "nginx")
	tmp := t.TempDir()
	e.Sites = cacheSites{tmp}
	real := filepath.Join(tmp, cacheDir("blog.example.com"))
	if err := os.MkdirAll(filepath.Join(real, "1", "2a"), 0o755); err != nil {
		t.Fatal(err)
	}
	fs.dirs[cacheDir("blog.example.com")] = true
	res, err := perfCall(SiteCachePurge, e, `{"domain":"blog.example.com"}`)
	if err != nil {
		t.Fatal(err)
	}
	if res.(map[string]any)["removed"] != 1 {
		t.Errorf("%v", res)
	}
	if left, _ := os.ReadDir(real); len(left) != 0 {
		t.Errorf("left %v", left)
	}
	if err := add(t, e, `{"domain":"static.example.com","kind":"static"}`); err != nil {
		t.Fatal(err)
	}
	for _, b := range []string{`{"domain":"static.example.com"}`, `{"domain":"nope.example.com"}`, `{"domain":"blog.example.com","path":"/"}`, `{"domain":"../x"}`} {
		if _, err := perfCall(SiteCachePurge, e, b); err == nil {
			t.Errorf("accepted %s", b)
		}
	}
}
