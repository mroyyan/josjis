package web

import (
	"strings"
	"testing"
)

// The site list passes the agent's records through: the product of a site
// (the panel's logo) is in it, for everyone who may see the site.
func TestSiteListCarriesTheProduct(t *testing.T) {
	f := scopeSetup(t)
	f.agent.replies["site.list"] = `{"sites":[{"domain":"a.example","kind":"php","product":"wordpress"},{"domain":"b.example","kind":"php","product":"laravel"},{"domain":"c.example","kind":"proxy"}],"webserver":"nginx"}`
	owner := f.browser()
	owner.signIn("owner")
	w := owner.do("GET", "/api/v1/sites", nil)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"domain":"a.example","kind":"php","product":"wordpress"`) || !strings.Contains(w.Body.String(), `"product":"laravel"`) {
		t.Fatalf("%d %s", w.Code, body(w))
	}
	// A limited user gets the product of their own sites only.
	op := f.browser()
	op.signIn("siteop")
	w = op.do("GET", "/api/v1/sites", nil)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"product":"wordpress"`) || strings.Contains(w.Body.String(), "laravel") {
		t.Fatalf("%d %s", w.Code, body(w))
	}
}

// A task is asked about with the site of the address as well, so the agent can refuse an id that belongs to another site.
func TestTaskCallsCarryTheSiteOfTheAddress(t *testing.T) {
	f := scopeSetup(t)
	f.agent.replies["cron.log"] = `{"log":""}`
	f.agent.replies["cron.run"] = `{}`
	f.agent.replies["cron.delete"] = `{}`
	owner := f.browser()
	owner.signIn("owner")
	owner.do("GET", "/api/v1/sites/a.example/tasks/0123abcd/log", nil)
	var got string
	for _, c := range f.agent.calls {
		if strings.HasPrefix(c, "cron.log ") {
			got = c
		}
	}
	if !strings.Contains(got, `"id":"0123abcd"`) || !strings.Contains(got, `"domain":"a.example"`) {
		t.Fatalf("cron.log params: %q", got)
	}
}
