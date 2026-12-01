package actions

import (
	"strings"
	"testing"
)

func balSite(lb string, ups ...string) Site {
	return Site{Domain: "app.example.com", Kind: "balance", Upstreams: ups, LB: lb}
}

func TestBalancedSiteValidation(t *testing.T) {
	good := []Site{
		balSite("round_robin", "10.0.0.2:3000", "10.0.0.3:3000"),
		balSite("failover", "a.internal.example.com:80", "10.0.0.3:8080"),
		balSite("least_conn", "10.0.0.2:3000", "10.0.0.3:3000", "10.0.0.4:3000"),
	}
	for _, s := range good {
		if err := s.validate(); err != nil {
			t.Errorf("%v: %v", s.Upstreams, err)
		}
	}
	bad := []Site{
		balSite("round_robin", "10.0.0.2:3000"),
		balSite("round_robin"),
		balSite("round_robin", "10.0.0.2:3000", "10.0.0.2:3000"),
		balSite("round_robin", "10.0.0.2:3000", "10.0.0.3"),
		balSite("round_robin", "10.0.0.2:0", "10.0.0.3:80"),
		balSite("round_robin", "10.0.0.2:70000", "10.0.0.3:80"),
		balSite("round_robin", "10.0.0.2:080", "10.0.0.3:80"),
		balSite("round_robin", "10.0.0.2:3000", "[::1]:80"),
		balSite("round_robin", "10.0.0.2:3000", "evil.com:80; } server { listen 1;"),
		balSite("round_robin", "10.0.0.2:3000", "a b:80"),
		balSite("round_robin", "10.0.0.2:3000", "a..b:80"),
		balSite("round_robin", "10.0.0.2:3000", "-a.com:80"),
		balSite("round_robin", "10.0.0.2:3000", "x.com:80\nreverse_proxy evil:80"),
		balSite("random", "10.0.0.2:3000", "10.0.0.3:3000"),
		balSite("", "10.0.0.2:3000", "10.0.0.3:3000"),
		balSite("round_robin", "1.1.1.1:1", "1.1.1.2:1", "1.1.1.3:1", "1.1.1.4:1", "1.1.1.5:1", "1.1.1.6:1", "1.1.1.7:1", "1.1.1.8:1", "1.1.1.9:1"),
		{Domain: "app.example.com", Kind: "balance", Port: 3000, LB: "round_robin", Upstreams: []string{"10.0.0.2:1", "10.0.0.3:1"}},
		{Domain: "app.example.com", Kind: "balance", LB: "round_robin", HealthPath: "/x y", Upstreams: []string{"10.0.0.2:1", "10.0.0.3:1"}},
		{Domain: "app.example.com", Kind: "balance", LB: "round_robin", HealthPath: "/h\n}", Upstreams: []string{"10.0.0.2:1", "10.0.0.3:1"}},
		{Domain: "app.example.com", Kind: "proxy", Port: 3000, Upstreams: []string{"10.0.0.2:1"}},
		{Domain: "app.example.com", Kind: "static", LB: "round_robin"},
	}
	for _, s := range bad {
		if err := s.validate(); err == nil {
			t.Errorf("accepted %+v", s)
		}
	}
}

func TestBalancedSiteIsWrittenForCaddyNginxAndApache(t *testing.T) {
	s := balSite("round_robin", "10.0.0.2:3000", "10.0.0.3:3000")
	c := RenderCaddyfile([]Site{s})
	for _, want := range []string{"reverse_proxy 10.0.0.2:3000 10.0.0.3:3000 {", "lb_policy round_robin", "health_uri /", "health_interval 10s", "fail_duration 30s"} {
		if !strings.Contains(c, want) {
			t.Errorf("caddy lacks %q\n%s", want, c)
		}
	}
	f := balSite("failover", "10.0.0.2:3000", "10.0.0.3:3000")
	if !strings.Contains(RenderCaddyfile([]Site{f}), "lb_policy first") {
		t.Error("failover is Caddy's first policy")
	}
	n := RenderNginxSite(s)
	name := upstreamName(s.Domain)
	for _, want := range []string{"upstream " + name + " {", "server 10.0.0.2:3000 max_fails=2 fail_timeout=30s;", "proxy_pass http://" + name + ";", "proxy_next_upstream error timeout http_502"} {
		if !strings.Contains(n, want) {
			t.Errorf("nginx lacks %q\n%s", want, n)
		}
	}
	if strings.Contains(n, "backup") {
		t.Error("round robin must not mark a server as backup")
	}
	nf := RenderNginxSite(f)
	if !strings.Contains(nf, "server 10.0.0.3:3000 max_fails=2 fail_timeout=30s backup;") || strings.Contains(nf, "10.0.0.2:3000 max_fails=2 fail_timeout=30s backup") {
		t.Errorf("failover: only the later servers are backups\n%s", nf)
	}
	if !strings.Contains(RenderNginxSite(balSite("least_conn", "10.0.0.2:1", "10.0.0.3:1")), "least_conn;") {
		t.Error("least_conn")
	}
	a := RenderApacheSite(s)
	for _, want := range []string{`<Proxy "balancer://` + name + `">`, `BalancerMember "http://10.0.0.2:3000" retry=30`, "ProxySet lbmethod=byrequests", "ProxyPass / balancer://" + name + "/"} {
		if !strings.Contains(a, want) {
			t.Errorf("apache lacks %q\n%s", want, a)
		}
	}
	if !strings.Contains(RenderApacheSite(f), `"http://10.0.0.3:3000" retry=30 status=+H`) {
		t.Error("apache failover uses hot standby")
	}
	// Names are stable and different per site.
	if upstreamName("a.example.com") == upstreamName("b.example.com") || upstreamName("a.example.com") != upstreamName("a.example.com") {
		t.Error("upstream names")
	}
	// An isolated balanced site serves the maintenance answer, not the servers.
	s.Isolated = true
	if strings.Contains(RenderCaddyfile([]Site{s}), "reverse_proxy") {
		t.Error("an isolated site still proxies")
	}
}

func TestBalancedSiteCanBeAddedThroughTheAction(t *testing.T) {
	e, fs, _ := dbEnv()
	e.WebServer = "caddy"
	fs.files[sitesPath] = []byte(`[]`)
	r := &fakeRunner{}
	e.Run = r
	if _, err := run(SiteAdd, e, `{"domain":"app.example.com","kind":"balance","upstreams":["10.0.0.2:3000","10.0.0.3:3000"],"lb":"round_robin"}`); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(fs.files[sitesPath]), `"upstreams":["10.0.0.2:3000","10.0.0.3:3000"]`) {
		t.Fatalf("%s", fs.files[sitesPath])
	}
	if _, err := run(SiteAdd, e, `{"domain":"bad.example.com","kind":"balance","upstreams":["10.0.0.2:3000"],"lb":"round_robin"}`); err == nil {
		t.Fatal("a single server accepted")
	}
}

// Debian 13 ships Caddy 2.6, which does not know health_passes or health_fails
// (found by running this on a real server); only options that version
// understands may be written.
func TestCaddyBalanceUsesOnlyOptionsCaddy26Knows(t *testing.T) {
	c := RenderCaddyfile([]Site{balSite("round_robin", "10.0.0.2:3000", "10.0.0.3:3000")})
	for _, bad := range []string{"health_passes", "health_fails", "lb_retries", "health_request_body"} {
		if strings.Contains(c, bad) {
			t.Errorf("%s is not available in Caddy 2.6", bad)
		}
	}
}

// `failonstatus` makes Apache 2.4.66 on Debian 13 crash in `apache2ctl configtest`
// (found on a real server), so it must never be written.
func TestApacheBalanceAvoidsDirectivesThatCrashApache(t *testing.T) {
	a := RenderApacheSite(balSite("round_robin", "10.0.0.2:3000", "10.0.0.3:3000"))
	if strings.Contains(a, "failonstatus") {
		t.Fatal("failonstatus crashes Apache's config test")
	}
}

func TestWeightsReachNginxAndApacheAndAreValidated(t *testing.T) {
	site := Site{Domain: "app.example.com", Kind: "balance", Upstreams: []string{"10.0.0.2:3000", "10.0.0.3:3000"}, LB: "round_robin", Weights: []int{3, 1}}
	if err := site.validate(); err != nil {
		t.Fatal(err)
	}
	if n := RenderNginxSite(site); !strings.Contains(n, "server 10.0.0.2:3000 max_fails=2 fail_timeout=30s weight=3;") || strings.Contains(n, "10.0.0.3:3000 max_fails=2 fail_timeout=30s weight") {
		t.Fatalf("nginx:\n%s", n)
	}
	if a := RenderApacheSite(site); !strings.Contains(a, `BalancerMember "http://10.0.0.2:3000" retry=30 loadfactor=3`) {
		t.Fatalf("apache:\n%s", a)
	}
	bad := []Site{
		{Domain: "a.example.com", Kind: "balance", Upstreams: site.Upstreams, LB: "round_robin", Weights: []int{1}},
		{Domain: "a.example.com", Kind: "balance", Upstreams: site.Upstreams, LB: "round_robin", Weights: []int{0, 1}},
		{Domain: "a.example.com", Kind: "balance", Upstreams: site.Upstreams, LB: "round_robin", Weights: []int{101, 1}},
		{Domain: "a.example.com", Kind: "balance", Upstreams: site.Upstreams, LB: "failover", Weights: []int{2, 1}},
		{Domain: "a.example.com", Kind: "proxy", Port: 3000, Weights: []int{1}},
	}
	for i, b := range bad {
		if b.validate() == nil {
			t.Errorf("bad weights %d accepted", i)
		}
	}
}

func TestCaddyRefusesWeightsInsteadOfIgnoringThem(t *testing.T) {
	body := `{"domain":"app.example.com","kind":"balance","upstreams":["10.0.0.2:3000","10.0.0.3:3000"],"lb":"round_robin","weights":[3,1]}`
	e, _, _ := wsEnv("caddy", "")
	if err := addSite(t, e, body); err == nil || !strings.Contains(err.Error(), "Nginx or Apache") {
		t.Fatalf("Caddy took weights: %v", err)
	}
	e, fs, _ := wsEnv("nginx", "")
	if err := addSite(t, e, body); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(fs.files["/etc/nginx/conf.d/josjis-app.example.com.conf"]), "weight=3") {
		t.Fatal("weight missing from the nginx file")
	}
}
