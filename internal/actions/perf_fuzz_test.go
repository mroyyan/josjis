package actions

import (
	"regexp"
	"strings"
	"testing"
)

var iniLineRe = regexp.MustCompile(`^php_admin_(value|flag)\[(display_errors|error_reporting|max_input_vars|max_input_time|session\.gc_maxlifetime|date\.timezone|opcache\.enable)\] = [A-Za-z0-9_/+-]+$`)

// Whatever reaches a PHPIni (a hand-edited site list included), what is written
// is one of the fixed directives with a plain value, one per line.
func FuzzPHPIniLines(f *testing.F) {
	f.Add("on", "all", 1000, 10, 300, "UTC", "off")
	f.Add("on\nx", "production;", -1, 1<<40, 0, "Europe/Berlin\n[x]", "on]")
	f.Fuzz(func(t *testing.T, de, er string, miv, mit, sl int, tz, oc string) {
		p := PHPIni{DisplayErrors: de, ErrorReporting: er, MaxInputVars: miv, MaxInputTime: mit, SessionLifetime: sl, Timezone: tz, OPcache: oc}
		out := p.lines()
		if out == "" {
			return
		}
		if p.validate() != nil {
			t.Fatalf("an invalid value was rendered: %+v", p)
		}
		for _, l := range strings.Split(strings.TrimSuffix(out, "\n"), "\n") {
			if !iniLineRe.MatchString(l) {
				t.Fatalf("unexpected line %q", l)
			}
		}
	})
}

// A preset that is not on the list renders exactly like no preset.
func FuzzPresetNeverReachesTheConfig(f *testing.F) {
	f.Add("laravel\n\troot /;")
	f.Add("spa")
	f.Fuzz(func(t *testing.T, preset string) {
		for _, kind := range []string{"php", "static"} {
			s := Site{Domain: "blog.example.com", Kind: kind, Preset: preset}
			if presetKnown(kind, preset) {
				continue
			}
			plain := Site{Domain: "blog.example.com", Kind: kind}
			if RenderNginxSite(s) != RenderNginxSite(plain) || RenderApacheSite(s) != RenderApacheSite(plain) || RenderCaddyfile([]Site{s}) != RenderCaddyfile([]Site{plain}) {
				t.Fatalf("preset %q changed the %s configuration", preset, kind)
			}
		}
	})
}
