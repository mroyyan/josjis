package actions

import (
	"strings"
	"testing"
)

func TestSSHCommandPinsKnownHosts(t *testing.T) {
	for host, key := range pinnedHostKeys {
		c := sshCommand("git@" + host + ":o/r.git")
		if !strings.Contains(c, "StrictHostKeyChecking=yes") || !strings.Contains(c, key) {
			t.Errorf("%s not pinned: %s", host, c)
		}
	}
	c := sshCommand("git@example.org:o/r.git")
	if !strings.Contains(c, "accept-new") || strings.Contains(c, "StrictHostKeyChecking=yes") {
		t.Errorf("unknown host: %s", c)
	}
}
