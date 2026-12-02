package actions

import (
	"strings"
	"testing"
)

func mustHave(t *testing.T, label, text string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(text, w) {
			t.Errorf("%s: missing %q in\n%s", label, w, text)
		}
	}
}

func mustNotHave(t *testing.T, label, text string, bad ...string) {
	t.Helper()
	for _, w := range bad {
		if strings.Contains(text, w) {
			t.Errorf("%s: unexpected %q in\n%s", label, w, text)
		}
	}
}

// The presets that existed before (none, plain, wordpress) render exactly what
// the panel always rendered.
func TestDefaultPresetsRenderTodaysConfig(t *testing.T) {
	base := Site{Domain: "blog.example.com", Kind: "php"}
	for _, p := range []string{"plain", "wordpress"} {
		s := base
		s.Preset = p
		if RenderNginxSite(s) != RenderNginxSite(base) || RenderApacheSite(s) != RenderApacheSite(base) || RenderCaddyfile([]Site{s}) != RenderCaddyfile([]Site{base}) {
			t.Errorf("preset %s changes the configuration", p)
		}
	}
	mustHave(t, "nginx", RenderNginxSite(base), "\troot /var/www/blog.example.com/public;\n", "try_files $uri $uri/ /index.php?$args;", "location ~ \\.php$ {", "location ^~ /.well-known/acme-challenge/")
	mustHave(t, "apache", RenderApacheSite(base), "DocumentRoot /var/www/blog.example.com/public\n", "FallbackResource /index.php", "<FilesMatch \"\\.php$\">")
	mustHave(t, "caddy", RenderCaddyfile([]Site{base}), "root * /var/www/blog.example.com/public\n\tphp_fastcgi unix/")
	st := Site{Domain: "static.example.com", Kind: "static"}
	plain := st
	plain.Preset = "plain"
	if RenderNginxSite(plain) != RenderNginxSite(st) || RenderApacheSite(plain) != RenderApacheSite(st) || RenderCaddyfile([]Site{plain}) != RenderCaddyfile([]Site{st}) {
		t.Error("the plain static preset changes the configuration")
	}
	mustHave(t, "nginx static", RenderNginxSite(st), "try_files $uri $uri/ =404;")
}

func TestLaravelPresetPerWebServer(t *testing.T) {
	for _, tls := range []bool{false, true} {
		s := Site{Domain: "app.example.com", Kind: "php", Preset: "laravel", TLS: tls, CertNames: []string{"app.example.com"}}
		ng := RenderNginxSite(s)
		mustHave(t, "nginx", ng,
			"\troot /var/www/app.example.com/public/public;\n",
			"try_files $uri /index.php$is_args$args;",
			"location ~ ^/index\\.php(/|$) {",
			"fastcgi_pass unix:/run/php/"+siteUser("app.example.com")+".sock;",
			"location ~ \\.(php|phtml|phar)$ {\n\t\treturn 404;\n\t}",
			"location ~ /\\.(?!well-known) {\n\t\tdeny all;", // .env is never served
			"location ^~ /.well-known/acme-challenge/ {\n\t\troot /var/www/app.example.com/acme;")
		// The PHP rule for index.php must come before the 404 for other PHP files.
		if strings.Index(ng, "^/index\\.php") > strings.Index(ng, "return 404") {
			t.Error("nginx: the 404 rule shadows index.php")
		}
		ap := RenderApacheSite(s)
		mustHave(t, "apache", ap,
			"DocumentRoot /var/www/app.example.com/public/public\n",
			"<Directory /var/www/app.example.com/public/public>",
			"FallbackResource /index.php",
			"<FilesMatch \"\\.(php|phtml|phar)$\">\n\t\tRequire all denied",
			"<Location \"/index.php\">\n\t\tRequire all granted\n\t\tSetHandler \"proxy:unix:",
			"Alias /.well-known/acme-challenge/ /var/www/app.example.com/acme/.well-known/acme-challenge/")
		mustNotHave(t, "apache", ap, "<FilesMatch \"\\.php$\">")
	}
	cf := RenderCaddyfile([]Site{{Domain: "app.example.com", Kind: "php", Preset: "laravel"}})
	mustHave(t, "caddy", cf, "root * /var/www/app.example.com/public/public\n", "try_files {path} index.php", "not path /index.php", "respond @phpother 404", "@dotfile")
}

func TestFrontControllerPresetKeepsTheSiteRoot(t *testing.T) {
	s := Site{Domain: "app.example.com", Kind: "php", Preset: "front-controller"}
	mustHave(t, "nginx", RenderNginxSite(s), "\troot /var/www/app.example.com/public;\n", "try_files $uri /index.php$is_args$args;", "return 404;")
	mustHave(t, "apache", RenderApacheSite(s), "DocumentRoot /var/www/app.example.com/public\n", "<Location \"/index.php\">")
	mustHave(t, "caddy", RenderCaddyfile([]Site{s}), "root * /var/www/app.example.com/public\n", "try_files {path} index.php")
	// The no-exec folders still refuse PHP.
	for _, d := range phpNoExecDirs {
		mustHave(t, "nginx", RenderNginxSite(s), "^/"+d+"/")
		mustHave(t, "apache", RenderApacheSite(s), "^/"+d+"/")
	}
}

func TestSPAPresetPerWebServer(t *testing.T) {
	s := Site{Domain: "spa.example.com", Kind: "static", Preset: "spa"}
	mustHave(t, "nginx", RenderNginxSite(s), "root /var/www/spa.example.com/current;", "try_files $uri $uri/ /index.html;", "/.well-known/acme-challenge/")
	mustHave(t, "apache", RenderApacheSite(s), "<Directory /var/www/spa.example.com/current>", "FallbackResource /index.html")
	mustHave(t, "caddy", RenderCaddyfile([]Site{s}), "root * /var/www/spa.example.com/current\n\ttry_files {path} /index.html\n\tfile_server")
}

// A preset can only be one of the list for that kind of site; anything else in
// a hand-edited site list renders like no preset at all.
func TestPresetValidationAndTamperedValues(t *testing.T) {
	good := []Site{
		{Domain: "a.example.com", Kind: "php", Preset: "laravel"},
		{Domain: "a.example.com", Kind: "php", Preset: "wordpress"},
		{Domain: "a.example.com", Kind: "php", Preset: "front-controller"},
		{Domain: "a.example.com", Kind: "static", Preset: "spa"},
		{Domain: "a.example.com", Kind: "static", Preset: "plain"},
	}
	for _, s := range good {
		if err := s.validate(); err != nil {
			t.Errorf("%+v: %v", s, err)
		}
	}
	bad := []Site{
		{Domain: "a.example.com", Kind: "static", Preset: "laravel"},
		{Domain: "a.example.com", Kind: "php", Preset: "spa"},
		{Domain: "a.example.com", Kind: "proxy", Port: 8080, Preset: "plain"},
		{Domain: "a.example.com", Kind: "php", Preset: "Laravel"},
		{Domain: "a.example.com", Kind: "php", Preset: "laravel;"},
		{Domain: "a.example.com", Kind: "php", Preset: "laravel\n\troot /;"},
		{Domain: "a.example.com", Kind: "php", Preset: "../laravel"},
		{Domain: "a.example.com", Kind: "php", Preset: strings.Repeat("l", 4000)},
	}
	for _, s := range bad {
		if err := s.validate(); err == nil {
			t.Errorf("accepted %+v", s)
		}
		plain := s
		plain.Preset = ""
		if s.Kind == "php" && RenderNginxSite(s) != RenderNginxSite(plain) {
			t.Errorf("a bad preset changed the output: %q", s.Preset)
		}
	}
}

// ---------------------------------------------------------------- page cache

func TestNginxCacheIsRenderedOnlyWhenOn(t *testing.T) {
	off := Site{Domain: "blog.example.com", Kind: "php"}
	if RenderNginxCacheZones([]Site{off}) != "" {
		t.Error("zones without any cached site")
	}
	mustNotHave(t, "off", RenderNginxSite(off), "fastcgi_cache", "X-Josjis-Cache")
	on := off
	on.PageCache, on.CacheTTL = true, 3600
	ng := RenderNginxSite(on)
	zone := cacheZone("blog.example.com")
	mustHave(t, "on", ng,
		"\tadd_header X-Josjis-Cache $jjcache_status always;\n",
		"\t\tfastcgi_cache "+zone+";\n",
		"fastcgi_cache_valid 200 301 302 3600s;",
		"fastcgi_cache_key $scheme$request_method$host$request_uri;",
		"fastcgi_cache_bypass $jjcache_skip_method $jjcache_skip_cookie $jjcache_skip_uri $jjcache_skip_auth;",
		"fastcgi_no_cache $jjcache_skip_method $jjcache_skip_cookie $jjcache_skip_uri $jjcache_skip_auth;")
	// The cache is inside the PHP location, not anywhere else.
	php := ng[strings.Index(ng, "location ~ \\.php$"):]
	if !strings.Contains(php[:strings.Index(php, "\t}\n")], "fastcgi_cache "+zone) {
		t.Error("the cache is not in the PHP location")
	}
	z := RenderNginxCacheZones([]Site{on, {Domain: "other.example.com", Kind: "php"}, {Domain: "s.example.com", Kind: "static"}})
	mustHave(t, "zones", z,
		"fastcgi_cache_path /var/cache/nginx/josjis/blog.example.com levels=1:2 keys_zone="+zone+":2m max_size=256m inactive=1h use_temp_path=off;",
		"GET 0;", "HEAD 0;", "wordpress_logged_in_", "comment_author_", "/wp-admin", "/wp-login\\.php", "[?&](preview|login|logout|admin",
		"map $http_authorization $jjcache_skip_auth", "BYPASS BYPASS;", "HIT HIT;", "default MISS;")
	if strings.Count(z, "fastcgi_cache_path") != 1 {
		t.Errorf("only the cached site has a zone:\n%s", z)
	}
	// Default lifetime, and a tampered one, fall back to the default.
	on.CacheTTL = 0
	mustHave(t, "default ttl", RenderNginxSite(on), "302 600s;")
	on.CacheTTL = 7
	mustHave(t, "bad ttl", RenderNginxSite(on), "302 600s;")
	// An isolated site serves nothing, so nothing is cached for it.
	on.Isolated = true
	mustNotHave(t, "isolated", RenderNginxSite(on), "fastcgi_cache ", "X-Josjis-Cache")
	// Laravel and front controllers cache in their index.php location.
	fc := Site{Domain: "app.example.com", Kind: "php", Preset: "laravel", PageCache: true}
	mustHave(t, "laravel", RenderNginxSite(fc), "fastcgi_param PATH_INFO $fastcgi_path_info;\n\t\tfastcgi_pass unix:/run/php/"+siteUser("app.example.com")+".sock;\n\t\tfastcgi_cache ")
	// Apache and Caddy have no page cache.
	mustNotHave(t, "apache", RenderApacheSite(fc), "CacheEnable", "fastcgi_cache", "Josjis-Cache")
	mustNotHave(t, "caddy", RenderCaddyfile([]Site{fc}), "cache_", "Josjis-Cache")
}

func TestCacheZonesSkipBadDomains(t *testing.T) {
	z := RenderNginxCacheZones([]Site{{Domain: "x.example.com;\n}", Kind: "php", PageCache: true}, {Domain: "../../etc", Kind: "php", PageCache: true}})
	if z != "" {
		t.Errorf("a bad domain reached the zones file:\n%s", z)
	}
}

func TestCacheTTLAndKindValidation(t *testing.T) {
	for _, s := range []Site{
		{Domain: "a.example.com", Kind: "static", PageCache: true},
		{Domain: "a.example.com", Kind: "proxy", Port: 8080, PageCache: true},
		{Domain: "a.example.com", Kind: "php", PageCache: true, CacheTTL: 59},
		{Domain: "a.example.com", Kind: "php", PageCache: true, CacheTTL: -1},
		{Domain: "a.example.com", Kind: "php", CacheTTL: 1 << 30},
		{Domain: "a.example.com", Kind: "static", RedisCache: true},
	} {
		if err := s.validate(); err == nil {
			t.Errorf("accepted %+v", s)
		}
	}
	for _, n := range cacheTTLs {
		if err := (Site{Domain: "a.example.com", Kind: "php", PageCache: true, CacheTTL: n}).validate(); err != nil {
			t.Errorf("%d: %v", n, err)
		}
	}
}
