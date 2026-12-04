package installscript

import (
	"os"
	"strings"
	"testing"
)

// Every choice is read and checked before anything is downloaded: an unknown mode or a bad device
// name must be refused without a single request.
func TestAccessIsDecidedBeforeAnythingIsDownloaded(t *testing.T) {
	b, err := os.ReadFile("../../install.sh")
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	end := strings.Index(s, "# --- access end")
	for _, marker := range []string{`fetch "$BASE/download`, `latest)"`, `"$TMP/$NAME" setup`} {
		i := strings.Index(s, marker)
		if i < 0 {
			t.Fatalf("marker %q not found in install.sh", marker)
		}
		if i < end {
			t.Errorf("%q comes before the access choices are checked", marker)
		}
	}
	for _, mode := range []string{"ssh", "wireguard", "tailscale", "public"} {
		if !strings.Contains(s[:end], "access_"+mode) {
			t.Errorf("no function for %s", mode)
		}
	}
	if strings.Contains(s, "not available yet") {
		t.Error("a mode is still a stub")
	}
}

// A download that fails (a tag that does not exist is a 404) must end with a plain sentence from
// the installer, not only curl's own error and its exit code.
func TestEveryDownloadFailureHasAPlainMessage(t *testing.T) {
	b, err := os.ReadFile("../../install.sh")
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(line, `fetch "`) && !strings.Contains(line, "|| die ") {
			t.Errorf("a download without a message: %s", line)
		}
	}
	if !strings.Contains(string(b), `TAG="$(latest)" || TAG=""`) {
		t.Error("a failed lookup of the latest release must reach the 'could not find the latest release version' message")
	}
}
