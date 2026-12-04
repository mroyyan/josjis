package actions

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

// keyHome fakes the login account's authorized_keys: cat returns it, tee
// writes the staged copy and mv puts it in place.
type keyHome struct {
	file   *string
	staged string
	calls  []string
	inputs []string
}

func (h *keyHome) Run(ctx context.Context, bin string, args ...string) ([]byte, error) {
	return h.RunInput(ctx, bin, nil, args...)
}

func (h *keyHome) RunInput(ctx context.Context, bin string, in []byte, args ...string) ([]byte, error) {
	line := bin + " " + strings.Join(args, " ")
	h.calls = append(h.calls, line)
	switch {
	case strings.Contains(line, "/usr/bin/cat -- "):
		if h.file == nil {
			return nil, errors.New("exit status 1")
		}
		return []byte(*h.file), nil
	case strings.Contains(line, "/usr/bin/test -e "):
		if h.file == nil {
			return nil, errors.New("exit status 1")
		}
		return nil, nil
	case strings.Contains(line, "/usr/bin/tee -- "):
		h.inputs = append(h.inputs, string(in))
		h.staged = string(in)
		return in, nil
	case strings.Contains(line, "/usr/bin/mv -f -T -- "):
		s := h.staged
		h.file = &s
	}
	return nil, nil
}

func pubLine(t *testing.T, k any, comment string) (string, string) {
	t.Helper()
	pk, err := ssh.NewPublicKey(k)
	if err != nil {
		t.Fatal(err)
	}
	l := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pk)))
	if comment != "" {
		l += " " + comment
	}
	return l, ssh.FingerprintSHA256(pk)
}

func loginAs(t *testing.T, name, home, gid string, err error) {
	t.Helper()
	old := lookupLoginUser
	lookupLoginUser = func() (string, string, string, error) { return name, home, gid, err }
	t.Cleanup(func() { lookupLoginUser = old })
}

func TestNewKeyChecks(t *testing.T) {
	edPub, _, _ := ed25519.GenerateKey(rand.Reader)
	ec, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	rsaSmall, _ := rsa.GenerateKey(rand.Reader, 2048)
	ed, edFP := pubLine(t, edPub, "laptop@home")
	ecl, _ := pubLine(t, &ec.PublicKey, "")
	small, _ := pubLine(t, &rsaSmall.PublicKey, "old")

	line, k, err := checkNewKey("  " + ed + "  ")
	if err != nil || line != ed || k.Fingerprint != edFP || k.Bits != 256 {
		t.Fatalf("%q %+v %v", line, k, err)
	}
	if _, _, err := checkNewKey(ecl); err != nil {
		t.Fatal(err)
	}
	// The comment is reduced to safe characters; nothing of the pasted text is written as is.
	line, _, err = checkNewKey(strings.Fields(ed)[0] + " " + strings.Fields(ed)[1] + " me$(reboot);`id`<b>")
	if err != nil || line != strings.Fields(ed)[0]+" "+strings.Fields(ed)[1]+" merebootidb" {
		t.Fatalf("%q %v", line, err)
	}
	hostile := []string{
		"", "   ", small,
		`command="/bin/sh" ` + ed,
		`from="*",no-pty ` + ed,
		`no-port-forwarding ` + ed,
		ed + "\n" + ecl,
		ed + "\rx",
		ed + "\x00",
		ed + "\nssh-ed25519 AAAA",
		"ssh-ed25519 AAAAnotbase64!!",
		"ssh-dss AAAAB3NzaC1kc3MAAACBAP",
		"-----BEGIN OPENSSH PRIVATE KEY-----",
		strings.Repeat("A", maxKeyText+1),
		"../../etc/shadow",
		"ecdsa-sha2-nistp256",
	}
	for _, h := range hostile {
		if _, _, err := checkNewKey(h); err == nil {
			t.Errorf("accepted %q", short(h))
		}
	}
}

func TestSSHKeysAddListRemoveRunAsTheUser(t *testing.T) {
	loginAs(t, "deb", "/home/deb", "1000", nil)
	edPub, _, _ := ed25519.GenerateKey(rand.Reader)
	ed2, _, _ := ed25519.GenerateKey(rand.Reader)
	k1, fp1 := pubLine(t, edPub, "one")
	k2, fp2 := pubLine(t, ed2, "two")
	keep := "# my notes\n" + `from="10.0.0.0/8" ` + k1 + "\n"
	h := &keyHome{file: &keep}
	e := &Env{Run: h, Proc: fakeProc{}}

	res, err := SSHKeysList.Run(context.Background(), e, nil)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(res)
	if !strings.Contains(string(b), `"account":"deb"`) || !strings.Contains(string(b), `"options":true`) || !strings.Contains(string(b), fp1) {
		t.Fatalf("%s", b)
	}
	for _, c := range h.calls {
		if !strings.Contains(c, "--uid=deb --gid=1000") || !strings.HasPrefix(c, systemdRun+" ") {
			t.Fatalf("not run as the user: %s", c)
		}
	}
	// A key that is there already (with options) counts as there.
	if _, err := SSHKeysAdd.Run(context.Background(), e, sshMustJSON(map[string]string{"key": k1})); err == nil {
		t.Fatal("duplicate accepted")
	}
	h.calls = nil
	allowSSH(t)
	if _, err := SSHKeysAdd.Run(context.Background(), e, sshMustJSON(map[string]string{"key": k2})); err != nil {
		t.Fatal(err)
	}
	if *h.file != keep+k2+"\n" {
		t.Fatalf("file %q", *h.file)
	}
	want := []string{"/usr/bin/cat -- /home/deb/.ssh/authorized_keys", "/usr/bin/install -d -m 0700 -- /home/deb/.ssh", "/usr/bin/tee -- /home/deb/.ssh/authorized_keys.josjis-new", "/usr/bin/chmod 0600 -- /home/deb/.ssh/authorized_keys.josjis-new", "/usr/bin/mv -f -T -- /home/deb/.ssh/authorized_keys.josjis-new /home/deb/.ssh/authorized_keys"}
	if len(h.calls) != len(want) {
		t.Fatalf("%v", h.calls)
	}
	for i, w := range want {
		if !strings.HasSuffix(h.calls[i], w) || !strings.Contains(h.calls[i], "--property=UMask=0077") {
			t.Errorf("call %d %s, want %s", i, h.calls[i], w)
		}
	}
	// Remove one: the other lines, comments and options stay byte for byte.
	allowSSH(t)
	if _, err := SSHKeysRemove.Run(context.Background(), e, sshMustJSON(map[string]any{"fingerprint": fp2})); err != nil {
		t.Fatal(err)
	}
	if *h.file != keep {
		t.Fatalf("file %q", *h.file)
	}
	// The last key needs a confirmation.
	if _, err := SSHKeysRemove.Run(context.Background(), e, sshMustJSON(map[string]any{"fingerprint": fp1})); err == nil || !strings.Contains(err.Error(), "last key") {
		t.Fatalf("last key removed without confirmation: %v", err)
	}
	if *h.file != keep {
		t.Fatal("file changed")
	}
	allowSSH(t)
	if _, err := SSHKeysRemove.Run(context.Background(), e, sshMustJSON(map[string]any{"fingerprint": fp1, "confirm_last": true})); err != nil {
		t.Fatal(err)
	}
	if *h.file != "# my notes\n" {
		t.Fatalf("file %q", *h.file)
	}
	for _, bad := range []string{`{"fingerprint":"SHA256:../../etc"}`, `{"fingerprint":"MD5:aa"}`, `{"fingerprint":"` + fp2 + `"}`, `{"fingerprint":"` + fp1 + `\n"}`, `{}`} {
		if _, err := SSHKeysRemove.Run(context.Background(), e, json.RawMessage(bad)); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
	for _, d := range []*Def{SSHKeysAdd, SSHKeysRemove} {
		if d.MinRole != RoleAdmin || !d.Sensitive {
			t.Fatalf("%s must be admin with a fresh code", d.Name)
		}
	}
}

func TestSSHKeysLimitsAndAccounts(t *testing.T) {
	loginAs(t, "deb", "/home/deb", "1000", nil)
	var lines []string
	for i := 0; i < maxSSHKeys; i++ {
		p, _, _ := ed25519.GenerateKey(rand.Reader)
		l, _ := pubLine(t, p, "")
		lines = append(lines, l)
	}
	full := strings.Join(lines, "\n")
	h := &keyHome{file: &full}
	e := &Env{Run: h, Proc: fakeProc{}}
	p, _, _ := ed25519.GenerateKey(rand.Reader)
	one, _ := pubLine(t, p, "")
	if _, err := SSHKeysAdd.Run(context.Background(), e, sshMustJSON(map[string]string{"key": one})); err == nil || !strings.Contains(err.Error(), "remove one first") {
		t.Fatalf("%v", err)
	}
	// A file too big to be read whole is never rewritten.
	big := strings.Repeat("# x\n", authKeysLimit/4+10)
	h = &keyHome{file: &big}
	e.Run = h
	if _, err := SSHKeysAdd.Run(context.Background(), e, sshMustJSON(map[string]string{"key": one})); err == nil {
		t.Fatal("large file rewritten")
	}
	// No file yet: it is made.
	h = &keyHome{}
	e.Run = h
	allowSSH(t)
	if _, err := SSHKeysAdd.Run(context.Background(), e, sshMustJSON(map[string]string{"key": one})); err != nil || *h.file != one+"\n" {
		t.Fatalf("%v", err)
	}
	// Unusual accounts are refused before anything runs.
	for _, a := range [][3]string{{"root", "/root", "0"}, {"deb", "/home/../etc", "1000"}, {"deb;x", "/home/deb", "1000"}, {"deb", "/var/www", "1000"}, {"deb", "/home/deb", "27"}, {"Deb", "/home/deb", "1000"}} {
		loginAs(t, a[0], a[1], a[2], nil)
		h = &keyHome{file: &full}
		e.Run = h
		if _, err := SSHKeysList.Run(context.Background(), e, nil); err == nil || len(h.calls) != 0 {
			t.Errorf("%v accepted: %v", a, h.calls)
		}
	}
	loginAs(t, "", "", "", errors.New("unknown user"))
	if _, err := SSHKeysList.Run(context.Background(), e, nil); err == nil {
		t.Fatal("no account accepted")
	}
}

func sshMustJSON(v any) json.RawMessage { b, _ := json.Marshal(v); return b }
