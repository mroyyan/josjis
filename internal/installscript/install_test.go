package installscript

import (
	"os/exec"
	"testing"
)

// The provenance step of install.sh must never refuse a download only because the GitHub CLI on the
// machine is old or signed out, and must refuse one whose check runs and fails.
func TestInstallProvenanceDecisions(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("needs sh")
	}
	out, err := exec.Command(sh, "../../tools/test-install-provenance.sh").CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	t.Logf("\n%s", out)
}
