package actions

import (
	"context"
	"errors"
	"strings"
	"testing"
)

type csRunner struct {
	dpkg     string
	states   map[string]string
	decision string
	calls    []string
}

func (c *csRunner) Run(ctx context.Context, bin string, args ...string) ([]byte, error) {
	j := strings.Join(args, " ")
	if bin == dpkgQuery {
		return []byte(c.dpkg), nil
	}
	c.calls = append(c.calls, bin+" "+j)
	if bin == systemctl && args[0] == "is-active" {
		return []byte(c.states[args[2]] + "\n"), nil
	}
	if strings.Contains(j, "cscli decisions list") || strings.Contains(j, cscliBin) {
		if c.decision == "ERR" {
			return nil, errors.New("boom")
		}
		return []byte(c.decision), nil
	}
	return nil, nil
}

func csEnv(r *csRunner) *Env {
	e := env(&fakeRunner{})
	e.Run, e.Files = r, newMemFS()
	return e
}

func TestCrowdSecStatusCountsBansAndStates(t *testing.T) {
	r := &csRunner{dpkg: "crowdsec ii  1.4\ncrowdsec-firewall-bouncer ii  0.0.25\n", states: map[string]string{"crowdsec.service": "active", "crowdsec-firewall-bouncer.service": "active"},
		decision: `[{"id":1},{"id":2},{"id":3}]`}
	res, err := CrowdSecStatus.Run(context.Background(), csEnv(r), nil)
	if err != nil {
		t.Fatal(err)
	}
	m := res.(map[string]any)
	if m["installed"] != true || m["agent"] != "active" || m["bouncer"] != "active" || m["bans"] != 3 {
		t.Fatalf("%v", m)
	}
	r.decision = "null"
	if res, _ := CrowdSecStatus.Run(context.Background(), csEnv(r), nil); res.(map[string]any)["bans"] != 0 {
		t.Fatalf("no decisions means no bans: %v", res)
	}
	r.decision = "ERR"
	if res, _ := CrowdSecStatus.Run(context.Background(), csEnv(r), nil); res.(map[string]any)["bans"] != -1 {
		t.Fatalf("an unreadable list must say so, not zero: %v", res)
	}
	none := &csRunner{dpkg: ""}
	if res, _ := CrowdSecStatus.Run(context.Background(), csEnv(none), nil); res.(map[string]any)["installed"] != false {
		t.Fatalf("%v", res)
	}
	if _, err := CrowdSecStatus.Run(context.Background(), csEnv(r), []byte(`{"x":1}`)); err == nil {
		t.Fatal("unknown field accepted")
	}
}

func TestHardeningTellsAHalfInstalledOrStoppedCrowdSecApart(t *testing.T) {
	byID := func(cs []Check) map[string]Check {
		m := map[string]Check{}
		for _, c := range cs {
			m[c.ID] = c
		}
		return m
	}
	ok := &csRunner{dpkg: "crowdsec ii \ncrowdsec-firewall-bouncer ii \n", states: map[string]string{"crowdsec.service": "active", "crowdsec-firewall-bouncer.service": "active"}}
	if byID(RunChecks(context.Background(), csEnv(ok)))["bruteforce"].Status != statusOK {
		t.Error("running CrowdSec should pass")
	}
	stopped := &csRunner{dpkg: "crowdsec ii \ncrowdsec-firewall-bouncer ii \n", states: map[string]string{"crowdsec.service": "active", "crowdsec-firewall-bouncer.service": "failed"}}
	if c := byID(RunChecks(context.Background(), csEnv(stopped)))["bruteforce"]; c.Status != statusWarn || !strings.Contains(c.Detail, "bouncer failed") {
		t.Errorf("%+v", c)
	}
	half := &csRunner{dpkg: "crowdsec ii \n", states: map[string]string{}}
	if c := byID(RunChecks(context.Background(), csEnv(half)))["bruteforce"]; c.Status != statusWarn || !strings.Contains(c.Detail, "blocks nothing") {
		t.Errorf("%+v", c)
	}
}

func TestCrowdSecComponentInstallsTheAgentAndTheBouncer(t *testing.T) {
	c, ok := FindComponent("crowdsec")
	if !ok || len(c.Packages) != 2 || c.Packages[0] != "crowdsec" || c.Packages[1] != "crowdsec-firewall-bouncer" {
		t.Fatalf("%+v", c)
	}
	if CrowdSecStatus.MinRole != RoleOperator {
		t.Error("role")
	}
}
