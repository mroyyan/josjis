package actions

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

type fwRunner struct {
	dpkg   string
	calls  []string
	failOn string
}

func (r *fwRunner) Run(ctx context.Context, bin string, args ...string) ([]byte, error) {
	if bin == dpkgQuery {
		return []byte(r.dpkg), nil
	}
	c := bin + " " + strings.Join(args, " ")
	r.calls = append(r.calls, c)
	if r.failOn != "" && strings.Contains(c, r.failOn) {
		return nil, errors.New("boom")
	}
	return nil, nil
}

func fwEnv() (*Env, *memFS, *fwRunner) {
	fs, r := newMemFS(), &fwRunner{dpkg: "nftables ii  1.1\n"}
	e := env(&fakeRunner{})
	e.Run, e.Files = r, fs
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	e.Now = func() time.Time { return t0 }
	return e, fs, r
}

func fw(d *Def, e *Env, body string) (any, error) {
	return d.Run(context.Background(), e, json.RawMessage(body))
}

func TestRulesetAlwaysKeepsSSHOpenAndTouchesOnlyItsOwnTable(t *testing.T) {
	off := renderRuleset(fwConfig{}, []int{22})
	if strings.Contains(off, "policy drop") || !strings.Contains(off, "delete table inet josjis") {
		t.Fatalf("disabled ruleset:\n%s", off)
	}
	on := renderRuleset(fwConfig{Enabled: true, Rules: []FwRule{
		{ID: "a1", Proto: "tcp", Port: 443, Label: "HTTPS"},
		{ID: "b2", Proto: "udp", Port: 51820, Source: "203.0.113.0/24", Label: "WireGuard"},
		{ID: "c3", Proto: "tcp", Port: 8443, Source: "2001:db8::/32", Label: "v6"},
	}}, []int{22, 2222})
	for _, want := range []string{
		"table inet josjis\ndelete table inet josjis\ntable inet josjis {", "policy drop", "ct state established,related accept",
		`iif "lo" accept`, "tcp dport { 22, 2222 } accept", "tcp dport 443 accept", "ip saddr 203.0.113.0/24 udp dport 51820 accept", "ip6 saddr 2001:db8::/32 tcp dport 8443 accept",
	} {
		if !strings.Contains(on, want) {
			t.Errorf("ruleset lacks %q\n%s", want, on)
		}
	}
	if strings.Contains(on, "flush ruleset") {
		t.Error("the ruleset must not flush other tables")
	}
	if strings.Contains(on, "HTTPS") {
		t.Error("labels must not reach the nft file")
	}
}

func TestHostileRuleFieldsAreRefused(t *testing.T) {
	bad := []string{
		`{"proto":"icmp","port":80,"label":"x"}`, `{"proto":"tcp","port":0,"label":"x"}`, `{"proto":"tcp","port":65536,"label":"x"}`,
		`{"proto":"tcp","port":-1,"label":"x"}`, `{"proto":"tcp","port":80,"label":"x\"; flush ruleset; \""}`, `{"proto":"tcp","port":80,"label":""}`,
		`{"proto":"tcp","port":80,"label":"x","source":"0.0.0.0/0; accept"}`, `{"proto":"tcp","port":80,"label":"x","source":"203.0.113.5/24"}`,
		`{"proto":"tcp","port":80,"label":"x","source":"not an ip"}`, `{"proto":"tcp","port":80,"label":"x","source":"fe80::1%eth0"}`,
		`{"proto":"tcp","port":80,"label":"x","id":"abc"}`, `{"proto":"tcp","port":80,"label":"x","extra":1}`, `[]`,
	}
	for _, b := range bad {
		e, fs, r := fwEnv()
		if _, err := fw(FirewallAdd, e, b); err == nil {
			t.Errorf("accepted %s", b)
		}
		if len(r.calls) != 0 || len(fs.files) != 0 {
			t.Errorf("%s had side effects: %v", b, r.calls)
		}
	}
}

func TestAChangeIsCheckedThenAppliedThenArmedWithASafetyTimer(t *testing.T) {
	e, fs, r := fwEnv()
	if _, err := fw(FirewallEnable, e, `{}`); err != nil {
		t.Fatal(err)
	}
	res, err := fw(FirewallAdd, e, `{"proto":"tcp","port":443,"label":"HTTPS"}`)
	if err != nil {
		t.Fatal(err)
	}
	if m := res.(map[string]any); m["pending"] != true || m["confirm_within"] != 90 {
		t.Fatalf("%v", res)
	}
	var order []string
	for _, c := range r.calls {
		switch {
		case strings.Contains(c, "nft -c -f"):
			order = append(order, "check")
		case strings.Contains(c, "nft -f /var/lib/josjis-agent/firewall.new.nft"):
			order = append(order, "apply")
		case strings.Contains(c, "--on-active=90s") && strings.Contains(c, "nft -f /var/lib/josjis-agent/firewall.nft"):
			order = append(order, "timer")
		}
	}
	if strings.Join(order[len(order)-3:], ",") != "check,apply,timer" {
		t.Fatalf("order %v\n%v", order, r.calls)
	}
	if !strings.Contains(string(fs.files[fwPending]), `"port":443`) {
		t.Fatal("the pending change was not recorded")
	}
	if _, ok := fs.files[fwConfirmed]; ok {
		t.Fatal("an unconfirmed change was made permanent")
	}
}

func TestRejectedRulesAreNeverApplied(t *testing.T) {
	e, _, r := fwEnv()
	r.failOn = "nft -c -f"
	if _, err := fw(FirewallAdd, e, `{"proto":"tcp","port":443,"label":"HTTPS"}`); err == nil {
		t.Fatal("expected failure")
	}
	for _, c := range r.calls {
		if strings.Contains(c, "nft -f /var/lib/josjis-agent/firewall.new.nft") {
			t.Fatal("rules that failed the check were applied")
		}
	}
}

func TestIfTheSafetyTimerCannotBeSetTheChangeIsUndone(t *testing.T) {
	e, _, r := fwEnv()
	r.failOn = "--on-active"
	if _, err := fw(FirewallEnable, e, `{}`); err == nil {
		t.Fatal("expected failure")
	}
	last := r.calls[len(r.calls)-1]
	if !strings.HasSuffix(last, "nft -f /var/lib/josjis-agent/firewall.nft") {
		t.Fatalf("the previous rules were not put back: %s", last)
	}
}

func TestConfirmMakesTheChangePermanentAndEnablesBootLoading(t *testing.T) {
	e, fs, r := fwEnv()
	_, _ = fw(FirewallEnable, e, `{}`)
	_, _ = fw(FirewallAdd, e, `{"proto":"tcp","port":443,"label":"HTTPS"}`)
	if _, err := fw(FirewallConfirm, e, `{}`); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(fs.files[fwConfirmed]), `"enabled":true`) || !strings.Contains(string(fs.files[fwRuleset]), "tcp dport 443 accept") {
		t.Fatalf("confirmed state: %s / %s", fs.files[fwConfirmed], fs.files[fwRuleset])
	}
	if _, ok := fs.files[fwPending]; ok {
		t.Fatal("pending state not cleared")
	}
	joined := strings.Join(r.calls, "\n")
	if !strings.Contains(joined, "systemctl stop -- josjis-fw-revert.timer") || !strings.Contains(joined, "systemctl enable -- josjis-firewall.service") {
		t.Fatalf("calls:\n%s", joined)
	}
	if _, err := fw(FirewallConfirm, e, `{}`); err == nil {
		t.Fatal("confirmed twice")
	}
}

func TestAnExpiredChangeCannotBeConfirmed(t *testing.T) {
	e, _, _ := fwEnv()
	_, _ = fw(FirewallEnable, e, `{}`)
	later := e.Now().Add(2 * time.Minute)
	e.Now = func() time.Time { return later }
	if _, err := fw(FirewallConfirm, e, `{}`); err == nil {
		t.Fatal("confirmed a change after the timer undid it")
	}
	// A new change after expiry starts from the confirmed rules, not the lapsed ones.
	res, _ := fw(FirewallStatus, e, `{}`)
	b, _ := json.Marshal(res)
	if strings.Contains(string(b), `"pending"`) {
		t.Fatalf("status shows a lapsed change: %s", b)
	}
}

func TestCancelRestoresTheConfirmedRulesAtOnce(t *testing.T) {
	e, fs, r := fwEnv()
	_, _ = fw(FirewallEnable, e, `{}`)
	r.calls = nil
	if _, err := fw(FirewallCancel, e, `{}`); err != nil {
		t.Fatal(err)
	}
	if _, ok := fs.files[fwPending]; ok {
		t.Fatal("pending state remains")
	}
	if !strings.HasSuffix(r.calls[len(r.calls)-1], "nft -f /var/lib/josjis-agent/firewall.nft") {
		t.Fatalf("calls %v", r.calls)
	}
}

func TestRemoveByIDAndNoDuplicates(t *testing.T) {
	e, fs, _ := fwEnv()
	_, _ = fw(FirewallAdd, e, `{"proto":"tcp","port":80,"label":"HTTP"}`)
	if _, err := fw(FirewallAdd, e, `{"proto":"tcp","port":80,"label":"HTTP again"}`); err == nil {
		t.Fatal("duplicate rule accepted")
	}
	var p fwPendingState
	_ = json.Unmarshal(fs.files[fwPending], &p)
	id := p.Rules[0].ID
	if _, err := fw(FirewallRemove, e, `{"id":"nosuchid"}`); err == nil {
		t.Fatal("removed a rule that does not exist")
	}
	if _, err := fw(FirewallRemove, e, `{"id":"`+id+`"}`); err != nil {
		t.Fatal(err)
	}
	_ = json.Unmarshal(fs.files[fwPending], &p)
	if len(p.Rules) != 0 {
		t.Fatal("the rule is still there")
	}
}

func TestSSHPortsComeFromTheSSHDConfigAndDefaultTo22(t *testing.T) {
	e, fs, _ := fwEnv()
	if p := sshPorts(e); len(p) != 1 || p[0] != 22 {
		t.Fatalf("default %v", p)
	}
	fs.files[sshConfigPath] = []byte("# comment\nPort 2222\nPermitRootLogin no\n#Port 9999\n")
	fs.dirs["/etc/ssh/sshd_config.d/10-extra.conf"] = true
	fs.files["/etc/ssh/sshd_config.d/10-extra.conf"] = []byte("Port 2200\nPort 99999\nPort x\n")
	if p := sshPorts(e); len(p) != 2 || p[0] != 2200 || p[1] != 2222 {
		t.Fatalf("ports %v", p)
	}
}

func TestFirewallNeedsNftablesAndAdminRights(t *testing.T) {
	e, _, r := fwEnv()
	r.dpkg = ""
	if _, err := fw(FirewallEnable, e, `{}`); err == nil || len(r.calls) != 0 {
		t.Fatalf("applied without nftables: %v %v", err, r.calls)
	}
	for _, d := range []*Def{FirewallAdd, FirewallRemove, FirewallEnable, FirewallDisable} {
		if d.MinRole != RoleAdmin || !d.Sensitive {
			t.Errorf("%s", d.Name)
		}
	}
	if FirewallConfirm.MinRole != RoleAdmin || FirewallCancel.MinRole != RoleAdmin || FirewallStatus.MinRole != RoleViewer {
		t.Error("roles")
	}
}
