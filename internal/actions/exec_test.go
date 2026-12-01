package actions

import (
	"context"
	"os"
	"sort"
	"strings"
	"testing"
)

// Every program an action runs must be on the runner's list, or the action
// fails on a real server while passing with a fake runner. This test keeps the
// two in step: it reads the binaries the code names and checks the list.
func TestEveryProgramTheActionsUseIsAllowed(t *testing.T) {
	used := []string{systemctl, systemdRun, dpkgQuery, mariadbBin, journalctl, tarBinary, mariadbDump}
	for _, b := range used {
		if !allowedBinaries[b] {
			t.Errorf("%s is used by an action but not allowed by the runner", b)
		}
	}
	// And nothing extra: the agent never runs apt-get or git itself.
	want := map[string]bool{}
	for _, b := range used {
		want[b] = true
	}
	var extra []string
	for b := range allowedBinaries {
		if !want[b] {
			extra = append(extra, b)
		}
	}
	sort.Strings(extra)
	if len(extra) > 0 {
		t.Errorf("allowed but unused: %s", strings.Join(extra, ", "))
	}
}

func TestRunnerRefusesProgramsOffTheList(t *testing.T) {
	for _, bin := range []string{"/usr/bin/apt-get", "/usr/bin/git", "/bin/sh", "/usr/bin/sudo", "/usr/bin/ssh"} {
		if _, err := (SystemRunner{}).Run(context.Background(), bin, "x"); err == nil || !strings.Contains(err.Error(), "not an allowed program") {
			t.Errorf("%s: %v", bin, err)
		}
	}
	_ = os.Getenv
}
