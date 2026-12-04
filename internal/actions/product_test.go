package actions

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// Site.Product says which application a site runs, for the panel's logos.

func TestProductIsOmittedWhenEmptyAndSurvivesAJSONRoundTrip(t *testing.T) {
	b, err := json.Marshal(Site{Domain: "a.example", Kind: "php"})
	if err != nil || strings.Contains(string(b), "product") {
		t.Fatalf("%s %v", b, err)
	}
	b, _ = json.Marshal(Site{Domain: "a.example", Kind: "php", Product: productWordPress})
	if !strings.Contains(string(b), `"product":"wordpress"`) {
		t.Fatalf("%s", b)
	}
	var back Site
	if err := json.Unmarshal(b, &back); err != nil || back.Product != "wordpress" {
		t.Fatalf("%+v %v", back, err)
	}
	// A value this build does not know, in an old or newer file, is tolerated
	// and kept (the record still validates and is written back as it was).
	e, fs, _ := phpRig(t, `{"domain":"shop.example.com","kind":"php","product":"drupal"}`)
	if _, err := changeSite(context.Background(), e, "shop.example.com", false, func(s *Site) error { s.PageCache = false; return nil }, nil); err != nil {
		t.Fatal(err)
	}
	if got := readSite(t, fs, "shop.example.com"); got.Product != "drupal" {
		t.Fatalf("%+v", got)
	}
}

func TestProductIsNeverTakenFromARequest(t *testing.T) {
	e, _, _ := phpRig(t, `{"domain":"shop.example.com","kind":"php"}`)
	for _, d := range []*Def{SiteAdd, SiteOptions, SitePreset, SiteReleases} {
		if _, err := run(d, e, `{"domain":"x.example.com","kind":"php","product":"wordpress"}`); err == nil || !strings.Contains(err.Error(), "invalid_params") {
			t.Errorf("%s accepted a product: %v", d.Name, err)
		}
	}
	if err := setSiteProduct(e, "shop.example.com", "drupal"); err == nil {
		t.Error("an unknown product was set")
	}
	if err := setSiteProduct(e, "nope.example.com", productN8n); err == nil {
		t.Error("a product was set on a missing site")
	}
}

func TestSiteListShowsTheProduct(t *testing.T) {
	e, _, _ := phpRig(t, `{"domain":"a.example","kind":"php","product":"wordpress"},{"domain":"b.example","kind":"php"}`)
	res, err := run(SiteList, e, `{}`)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(res)
	var out struct {
		Sites []map[string]any `json:"sites"`
	}
	if err := json.Unmarshal(b, &out); err != nil || len(out.Sites) != 2 {
		t.Fatalf("%s %v", b, err)
	}
	if out.Sites[0]["product"] != "wordpress" {
		t.Errorf("%v", out.Sites[0])
	}
	if _, has := out.Sites[1]["product"]; has {
		t.Errorf("an empty product is listed: %v", out.Sites[1])
	}
}

func TestWordPressInstallSetsTheProductAndAFailedOneDoesNot(t *testing.T) {
	e, fs, _ := wpEnv(true)
	if _, err := wp(e, "blog.example.com"); err != nil {
		t.Fatal(err)
	}
	if s := siteNamed(t, e, "blog.example.com"); s.Product != "wordpress" {
		t.Fatalf("%+v", s)
	}
	_ = fs
	e, _, r := wpEnv(true)
	r.failOn = "core install"
	if _, err := wp(e, "blog.example.com"); err == nil {
		t.Fatal("expected failure")
	}
	if s := siteNamed(t, e, "blog.example.com"); s.Product != "" {
		t.Fatalf("a failed install left %+v", s)
	}
	e, _, _ = wpEnv(false)
	if _, err := wp(e, "blog.example.com"); err == nil {
		t.Fatal("expected failure")
	}
	if s := siteNamed(t, e, "blog.example.com"); s.Product != "" {
		t.Fatalf("%+v", s)
	}
}

func TestWPCloneKeepsTheProductOnTheCopyAndAStagingCopy(t *testing.T) {
	for _, body := range []string{
		`{"domain":"blog.example.com","target":"copy.example.com"}`,
		`{"domain":"blog.example.com","target":"copy.example.com","staging":true}`,
	} {
		e, _, _ := cloneEnv()
		if _, err := wpCall(WPClone, e, body); err != nil {
			t.Fatal(err)
		}
		if s := siteNamed(t, e, "copy.example.com"); s.Product != "wordpress" {
			t.Errorf("%s: %+v", body, s)
		}
	}
	// A failed copy is not a site at all.
	e, fs, c := cloneEnv()
	c.failDB = true
	if _, err := wpCall(WPClone, e, `{"domain":"blog.example.com","target":"copy.example.com"}`); err == nil {
		t.Fatal("expected failure")
	}
	if strings.Contains(string(fs.files[sitesPath]), "copy.example.com") {
		t.Error("the failed copy is a site")
	}
}

func TestOneClickAppsSetTheirProductAndAFailedInstallDoesNot(t *testing.T) {
	e, _, _ := appEnvFor(t, true)
	if _, err := AppInstall.Run(context.Background(), e, []byte(joomlaBody)); err != nil {
		t.Fatal(err)
	}
	if s := siteNamed(t, e, "cms.example.com"); s.Product != "joomla" {
		t.Errorf("joomla: %+v", s)
	}
	e, _, r := appEnvFor(t, true)
	r.failOn = "joomla.php install"
	if _, err := AppInstall.Run(context.Background(), e, []byte(joomlaBody)); err == nil {
		t.Fatal("expected failure")
	}
	if s := siteNamed(t, e, "cms.example.com"); s.Product != "" {
		t.Errorf("failed joomla: %+v", s)
	}

	e, _, _ = ncEnv(t)
	if _, err := AppInstall.Run(context.Background(), e, []byte(ncBody)); err != nil {
		t.Fatal(err)
	}
	if s := siteNamed(t, e, "cms.example.com"); s.Product != "nextcloud" || s.Preset != "nextcloud" {
		t.Errorf("nextcloud: %+v", s)
	}
	e, _, r = ncEnv(t)
	r.failOn = "maintenance:install"
	if _, err := AppInstall.Run(context.Background(), e, []byte(ncBody)); err == nil {
		t.Fatal("expected failure")
	}
	if s := siteNamed(t, e, "cms.example.com"); s.Product != "" || s.Preset != "" {
		t.Errorf("failed nextcloud: %+v", s)
	}

	e, _, _ = n8nEnvFor(t)
	if _, err := AppInstall.Run(context.Background(), e, []byte(n8nBody)); err != nil {
		t.Fatal(err)
	}
	if s := siteNamed(t, e, "flows.example.com"); s.Product != "n8n" {
		t.Errorf("n8n: %+v", s)
	}
	e, _, r2 := n8nEnvFor(t)
	r2.http = "502"
	if _, err := AppInstall.Run(context.Background(), e, []byte(n8nBody)); err == nil {
		t.Fatal("expected failure")
	}
	if s := siteNamed(t, e, "flows.example.com"); s.Product != "" {
		t.Errorf("failed n8n: %+v", s)
	}
}

func TestReleaseModeSetsTheLaravelProductAndOnlyThat(t *testing.T) {
	e, fs, _ := phpRig(t, `{"domain":"shop.example.com","kind":"php"}`)
	fs.files[phpBase+"/public/index.php"] = []byte(phpPlaceholder)
	fs.dirs[phpBase+"/tmp"] = true
	if _, err := run(SiteReleases, e, `{"domain":"shop.example.com","enabled":true,"preset":"laravel","health_path":"/up"}`); err != nil {
		t.Fatal(err)
	}
	if s := readSite(t, fs, "shop.example.com"); s.Product != "laravel" {
		t.Fatalf("%+v", s)
	}
	// A second change with the preset kept keeps the product.
	if _, err := run(SiteReleases, e, `{"domain":"shop.example.com","enabled":true,"links":["public/uploads"]}`); err != nil {
		t.Fatal(err)
	}
	if s := readSite(t, fs, "shop.example.com"); s.Product != "laravel" {
		t.Fatalf("%+v", s)
	}
	// Off again: the product release mode set goes.
	if _, err := run(SiteReleases, e, `{"domain":"shop.example.com","enabled":false}`); err != nil {
		t.Fatal(err)
	}
	if s := readSite(t, fs, "shop.example.com"); s.Product != "" || s.Releases {
		t.Fatalf("%+v", s)
	}
	// The generic presets leave it empty.
	for _, preset := range []string{"front-controller", "plain"} {
		e, fs, _ := phpRig(t, `{"domain":"shop.example.com","kind":"php"}`)
		fs.files[phpBase+"/public/index.php"] = []byte(phpPlaceholder)
		fs.dirs[phpBase+"/tmp"] = true
		if _, err := run(SiteReleases, e, `{"domain":"shop.example.com","enabled":true,"preset":"`+preset+`"}`); err != nil {
			t.Fatalf("%s: %v", preset, err)
		}
		if s := readSite(t, fs, "shop.example.com"); s.Product != "" || !s.Releases {
			t.Errorf("%s: %+v", preset, s)
		}
	}
	// A product an app install set is never cleared by turning release mode off.
	e, fs, _ = phpRig(t, `{"domain":"shop.example.com","kind":"php","product":"joomla"}`)
	fs.files[phpBase+"/public/index.php"] = []byte(phpPlaceholder)
	fs.dirs[phpBase+"/tmp"] = true
	if _, err := run(SiteReleases, e, `{"domain":"shop.example.com","enabled":true,"preset":"front-controller"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := run(SiteReleases, e, `{"domain":"shop.example.com","enabled":false}`); err != nil {
		t.Fatal(err)
	}
	if s := readSite(t, fs, "shop.example.com"); s.Product != "joomla" {
		t.Fatalf("%+v", s)
	}
}
