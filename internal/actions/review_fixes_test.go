package actions

import (
	"strings"
	"testing"
)

func laravelProtected() Site {
	return Site{Domain: "app.example.com", Kind: "php", Preset: "laravel", PageCache: true,
		Access: &SiteAccess{Auth: &AccessAuth{Path: "/admin", Users: []AccessUser{{Name: "alice", Hash: "$2y$09$" + strings.Repeat("a", 53)}}}}}
}

func TestApachePresetDoesNotUndoPasswordProtection(t *testing.T) {
	c := RenderApacheSite(laravelProtected())
	loc := strings.Index(c, `<Location "/index.php">`)
	auth := strings.Index(c, "Require valid-user")
	if loc < 0 || auth < 0 {
		t.Fatalf("missing sections:\n%s", c)
	}
	if auth < loc {
		t.Error("the password rule comes before the preset's <Location /index.php>, which then replaces it with `Require all granted`")
	}
	if !strings.Contains(c, "AuthMerging And") {
		t.Error("the access sections must merge with, not replace, the others")
	}
}

func TestPathRulesAlsoCoverIndexPhpPathInfo(t *testing.T) {
	s := laravelProtected()
	for name, conf := range map[string]string{"nginx": RenderNginxSite(s), "apache": RenderApacheSite(s), "caddy": RenderCaddyfile([]Site{s})} {
		if !strings.Contains(conf, "index") || !strings.Contains(conf, "/admin") {
			t.Fatalf("%s lacks the rule:\n%s", name, conf)
		}
		if !(strings.Contains(conf, `(/index\.php)?/admin`) || strings.Contains(conf, "/index.php/admin")) {
			t.Errorf("%s: /index.php/admin is not covered:\n%s", name, conf)
		}
	}
	// A static site has no front controller: the plain form stays.
	st := Site{Domain: "s.example.com", Kind: "static", Access: &SiteAccess{Auth: &AccessAuth{Path: "/admin", Users: []AccessUser{{Name: "a", Hash: "$2y$09$" + strings.Repeat("a", 53)}}}}}
	if strings.Contains(RenderNginxSite(st), "index") && strings.Contains(RenderNginxSite(st), `(/index\.php)?`) {
		t.Error("a static site must not get the PHP form")
	}
}

func TestPageCacheOfNonWordPressAppsSkipsAnyCookieAndDecodedPaths(t *testing.T) {
	s := laravelProtected()
	zones := RenderNginxCacheZones([]Site{s})
	if !strings.Contains(zones, "$jjcache_skip_anycookie") || !strings.Contains(zones, "map $uri $jjcache_skip_uri_dec") {
		t.Fatalf("zones:\n%s", zones)
	}
	site := RenderNginxSite(s)
	if !strings.Contains(site, "fastcgi_cache_bypass $jjcache_skip_method $jjcache_skip_anycookie") {
		t.Errorf("a Laravel site must bypass the cache for any cookie:\n%s", site)
	}
	wp := RenderNginxSite(Site{Domain: "wp.example.com", Kind: "php", PageCache: true})
	if !strings.Contains(wp, "fastcgi_cache_bypass $jjcache_skip_method $jjcache_skip_cookie") {
		t.Errorf("a WordPress site keeps the WordPress cookie list (analytics cookies must not defeat its cache):\n%s", wp)
	}
}
