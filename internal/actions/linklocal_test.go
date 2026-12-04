package actions

import (
	"os"
	"strings"
	"testing"
)

const wantLinkLocalDeny = "--property=IPAddressDeny=169.254.0.0/16 fe80::/10"

func hasArg(argv []string, want string) bool {
	for _, a := range argv {
		if a == want {
			return true
		}
	}
	return false
}

// Units that may use the network can never reach the instance metadata
// service; units that cannot use it need no rule.
func TestNetworkSandboxesDenyLinkLocalAddresses(t *testing.T) {
	if linkLocalDeny != wantLinkLocalDeny {
		t.Fatalf("%s", linkLocalDeny)
	}
	if a := sandboxArgv("/w", true, curlBin, "x"); !hasArg(a, wantLinkLocalDeny) {
		t.Errorf("sandboxArgv with network: %v", a)
	}
	if a := sandboxArgv("/w", false, tarBin, "x"); hasArg(a, wantLinkLocalDeny) || !hasArg(a, "--property=PrivateNetwork=yes") {
		t.Errorf("sandboxArgv without network: %v", a)
	}
	for _, repo := range []string{"https://github.com/acme/site.git", "git@github.com:acme/site.git"} {
		if a := cloneArgv(repo, "main", "/var/www/x/tmp", "/k"); !hasArg(a, wantLinkLocalDeny) {
			t.Errorf("cloneArgv %s: %v", repo, a)
		}
	}
	if a := wpcliArgv("blog.example.com", "/usr/bin/php8.4", true, "core", "update"); !hasArg(a, wantLinkLocalDeny) {
		t.Errorf("wpcliArgv with network: %v", a)
	}
	if a := wpcliArgv("blog.example.com", "/usr/bin/php8.4", false, "option", "get", "home"); hasArg(a, wantLinkLocalDeny) {
		t.Errorf("wpcliArgv without network: %v", a)
	}
	a := releaseRunArgv(Site{Domain: "blog.example.com"}, "/usr/bin/php8.4", "/var/www/blog.example.com/releases/x", nil, []string{"artisan", "migrate"})
	if !hasArg(a, wantLinkLocalDeny) {
		t.Errorf("releaseRunArgv: %v", a)
	}
	// Loopback (the databases) and private ranges are left alone: nothing but
	// link-local is denied, and nothing says "any".
	for _, x := range [][]string{sandboxArgv("/w", true, curlBin), cloneArgv("https://github.com/a/b.git", "main", "/d", ""), a} {
		for _, s := range x {
			if strings.HasPrefix(s, "--property=IPAddressDeny=") && s != wantLinkLocalDeny {
				t.Errorf("unexpected rule %s", s)
			}
		}
	}
}

func TestTheUnitFilesDenyLinkLocalAndBoundDescriptors(t *testing.T) {
	panel, err := os.ReadFile("../../deploy/systemd/josjis-panel.service")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(panel), "\nIPAddressDeny=169.254.0.0/16 fe80::/10\n") || strings.Contains(string(panel), "IPAddressDeny=any") {
		t.Error("the panel unit must deny link-local addresses and nothing else")
	}
	agent, err := os.ReadFile("../../deploy/systemd/josjis-agent.service")
	if err != nil {
		t.Fatal(err)
	}
	for name, u := range map[string]string{"panel": string(panel), "agent": string(agent)} {
		if !strings.Contains(u, "\nLimitNOFILE=") {
			t.Errorf("the %s unit has no LimitNOFILE", name)
		}
	}
}
