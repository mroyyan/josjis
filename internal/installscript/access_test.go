package installscript

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// accessBlock is the part of install.sh between the access markers.
func accessBlock(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("../../install.sh")
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	i := strings.Index(s, "# --- access begin")
	j := strings.Index(s, "# --- access end")
	if i < 0 || j < i {
		t.Fatal("the access markers are missing from install.sh")
	}
	return s[i:j]
}

// runAccess runs the access block with the arguments and a terminal that holds answers ("" = no
// terminal). It returns what the block decided and its exit code.
func runAccess(t *testing.T, answers *string, args ...string) (string, string, int) {
	t.Helper()
	script := "set -eu\ndie() { echo \"error: $*\" >&2; exit 1; }\n" + accessBlock(t) + "\necho \"ACCESS=$ACCESS TAG=$TAG ARGS=$*\"\n"
	tty := filepath.Join(t.TempDir(), "no-such-terminal")
	if answers != nil {
		tty = filepath.Join(t.TempDir(), "tty")
		if err := os.WriteFile(tty, []byte(*answers), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command("sh", append([]string{"-c", script, "sh"}, args...)...)
	cmd.Env = append(os.Environ(), "JOSJIS_TTY="+tty)
	var out, errb strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(out.String()), errb.String(), code
}

func TestAccessParsing(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("needs sh")
	}
	for _, c := range []struct {
		name string
		args []string
		want string
	}{
		{"no terminal, no arguments: ssh, setup gets nothing", nil, "ACCESS=ssh TAG= ARGS="},
		{"a version", []string{"v1.2.3"}, "ACCESS=ssh TAG=v1.2.3 ARGS="},
		{"ssh", []string{"--access", "ssh"}, "ACCESS=ssh TAG= ARGS="},
		{"public", []string{"--access", "public"}, "ACCESS=public TAG= ARGS=--public"},
		{"public with equals", []string{"--access=public", "--ip=15.232.145.55"}, "ACCESS=public TAG= ARGS=--public --ip=15.232.145.55"},
		{"public with options", []string{"v1.0.0", "--access", "public", "--ip", "15.232.145.55", "--email", "a@b.co", "--allow-ip-lookup", "--fallback-self-signed"}, "ACCESS=public TAG=v1.0.0 ARGS=--public --ip 15.232.145.55 --email a@b.co --allow-ip-lookup --fallback-self-signed"},
		{"--public is an alias", []string{"--public", "--self-signed"}, "ACCESS=public TAG= ARGS=--public --self-signed"},
		{"wireguard", []string{"--access", "wireguard"}, "ACCESS=wireguard TAG= ARGS=--access wireguard"},
		{"wireguard with a device name", []string{"v1.2.3", "--access=wireguard", "--client", "my-phone_2"}, "ACCESS=wireguard TAG=v1.2.3 ARGS=--access wireguard --client my-phone_2"},
		{"wireguard client with equals", []string{"--access", "wireguard", "--client=laptop"}, "ACCESS=wireguard TAG= ARGS=--access wireguard --client laptop"},
		{"a device name alone means wireguard", []string{"--client", "phone"}, "ACCESS=wireguard TAG= ARGS=--access wireguard --client phone"},
		{"tailscale", []string{"--access=tailscale"}, "ACCESS=tailscale TAG= ARGS=--access tailscale"},
		{"public options alone mean public", []string{"--ip", "15.232.145.55"}, "ACCESS=public TAG= ARGS=--public --ip 15.232.145.55"},
	} {
		out, errs, code := runAccess(t, nil, c.args...)
		if code != 0 || out != c.want {
			t.Errorf("%s: code %d out %q (want %q) err %q", c.name, code, out, c.want, errs)
		}
	}
}

func TestAccessRefusals(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("needs sh")
	}
	for _, c := range []struct {
		name string
		args []string
		want string
	}{
		{"client with ssh", []string{"--access", "ssh", "--client", "phone"}, "belongs to --access wireguard"},
		{"client with tailscale", []string{"--access", "tailscale", "--client", "phone"}, "belongs to --access wireguard"},
		{"bad device name", []string{"--access", "wireguard", "--client", "a b"}, "device name uses letters"},
		{"device name with a dash first", []string{"--access", "wireguard", "--client", "-x"}, "device name uses letters"},
		{"device name with shell characters", []string{"--access", "wireguard", "--client", "x;reboot"}, "device name uses letters"},
		{"device name too long", []string{"--access", "wireguard", "--client", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}, "at most 32"},
		{"client without a value", []string{"--client"}, "needs a value"},
		{"public options with wireguard", []string{"--access", "wireguard", "--ip", "1.2.3.4"}, "belong to --access public"},
		{"public options with tailscale", []string{"--access", "tailscale", "--email", "a@b.co"}, "belong to --access public"},
		{"unknown mode", []string{"--access", "carrier-pigeon"}, "unknown access mode"},
		{"a domain is not for the installer", []string{"--access", "public", "--domain", "p.example.com"}, "set after the install"},
		{"domain with equals", []string{"--domain=p.example.com"}, "set after the install"},
		{"public options with ssh", []string{"--access", "ssh", "--ip", "1.2.3.4"}, "belong to --access public"},
		{"missing value", []string{"--access"}, "needs a value"},
		{"missing ip value", []string{"--ip"}, "needs a value"},
		{"unknown argument", []string{"--bogus"}, "unknown argument"},
		{"two versions", []string{"v1.0.0", "v1.0.1"}, "more than one version"},
	} {
		out, errs, code := runAccess(t, nil, c.args...)
		if code == 0 || !strings.Contains(errs, c.want) || strings.Contains(out, "ACCESS=") {
			t.Errorf("%s: code %d out %q err %q (want %q)", c.name, code, out, errs, c.want)
		}
	}
}

func TestAccessMenuOnATerminal(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("needs sh")
	}
	for _, c := range []struct {
		answer string
		want   string
		code   int
	}{
		{"\n", "ACCESS=ssh TAG= ARGS=", 0},
		{"1\n", "ACCESS=ssh TAG= ARGS=", 0},
		{"2\n", "ACCESS=wireguard TAG= ARGS=--access wireguard", 0},
		{"3\n", "ACCESS=tailscale TAG= ARGS=--access tailscale", 0},
		{"4\n", "ACCESS=public TAG= ARGS=--public", 0},
		{"5\n", "", 1},
		{"9\n", "", 1},
	} {
		a := c.answer
		out, errs, code := runAccess(t, &a)
		if code != c.code || out != c.want {
			t.Errorf("answer %q: code %d out %q err %q", c.answer, code, out, errs)
		}
		if !strings.Contains(errs, "How do you want to reach the panel?") || !strings.Contains(errs, "SSH tunnel") || !strings.Contains(errs, "Public address") || !strings.Contains(errs, "WireGuard") || !strings.Contains(errs, "Tailscale") || strings.Contains(errs, "not available yet") {
			t.Errorf("answer %q: the menu does not explain the choices:\n%s", c.answer, errs)
		}
	}
	// A wrong answer is asked again twice, with a plain sentence, then the installer stops.
	// (The test terminal is a file that is read again from its start each time, so the same wrong
	// answer comes back every time.)
	bad := "x\n"
	if out, errs, code := runAccess(t, &bad); code != 1 || out != "" || strings.Count(errs, "Please type 1, 2, 3 or 4") != 2 || strings.Count(errs, "Choose 1-4") != 3 || !strings.Contains(errs, "no valid choice after 3 tries") {
		t.Errorf("wrong answers: %d %q\n%s", code, out, errs)
	}
	// With --access (or public options) there is no question.
	a := "4\n"
	if out, errs, code := runAccess(t, &a, "--access", "ssh"); code != 0 || out != "ACCESS=ssh TAG= ARGS=" || strings.Contains(errs, "How do you want") {
		t.Errorf("asked although --access was given: %q %q", out, errs)
	}
	if out, errs, _ := runAccess(t, &a, "--ip", "15.232.145.55"); !strings.Contains(out, "ACCESS=public") || strings.Contains(errs, "How do you want") {
		t.Errorf("asked although public options were given: %q %q", out, errs)
	}
	// The terminal gives no answer at all (end of file): the default is ssh.
	empty := ""
	if out, _, code := runAccess(t, &empty); code != 0 || out != "ACCESS=ssh TAG= ARGS=" {
		t.Errorf("empty terminal: %d %q", code, out)
	}
}
