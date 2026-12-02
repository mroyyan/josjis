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
	"fmt"
	"strings"
	"testing"
)

// sftpFS is memFS with a Remove that also removes folders and links, like
// rmdir and unlink do.
type sftpFS struct{ *memFS }

func (f sftpFS) Remove(p string) error {
	delete(f.files, p)
	delete(f.dirs, p)
	delete(f.links, p)
	return nil
}

// sshdFake plays the root programs the SFTP feature runs: useradd/userdel,
// install/mv/rm on the drop-in, sshd -t and sshd -T, and systemctl.
type sshdFake struct {
	inner      Runner
	fs         *memFS
	calls      []string
	users      map[string]bool
	failPre    bool // sshd -t on the staged candidate
	failPost   bool // sshd -t on the real configuration
	failReload bool
	failOn     string
	override   map[string]string // what sshd -T reports instead, for every user
	extraT     string
}

func (f *sshdFake) Run(ctx context.Context, bin string, args ...string) ([]byte, error) {
	if bin == dpkgQuery {
		return f.inner.Run(ctx, bin, args...)
	}
	c := bin + " " + strings.Join(args, " ")
	f.calls = append(f.calls, c)
	if f.failOn != "" && strings.Contains(c, f.failOn) {
		return nil, errors.New("boom")
	}
	if bin == systemctl {
		if args[0] == "try-reload-or-restart" && f.failReload {
			return nil, errors.New("reload failed")
		}
		return f.inner.Run(ctx, bin, args...)
	}
	if bin != systemdRun {
		return f.inner.Run(ctx, bin, args...)
	}
	i := 0
	for i < len(args) && strings.HasPrefix(args[i], "--") {
		i++
	}
	prog, rest := args[i], args[i+1:]
	last := rest[len(rest)-1]
	switch prog {
	case useraddBin:
		f.users[last] = true
	case userdelBin:
		delete(f.users, last)
	case installBin:
		f.fs.files[last] = append([]byte(nil), f.fs.files[rest[len(rest)-2]]...)
	case mvBin:
		f.fs.files[last] = f.fs.files[rest[len(rest)-2]]
		delete(f.fs.files, rest[len(rest)-2])
	case rmBin:
		delete(f.fs.files, last)
	case sshdBin:
		switch rest[0] {
		case "-t":
			if rest[2] == sshdConfigPath && f.failPost || rest[2] != sshdConfigPath && f.failPre {
				return nil, errors.New("sshd: bad configuration")
			}
		case "-T":
			user := strings.TrimSuffix(strings.TrimPrefix(last, "user="), ",host=localhost,addr=127.0.0.1")
			return []byte(f.effective(user)), nil
		}
	default:
		return f.inner.Run(ctx, bin, args...)
	}
	return nil, nil
}

// effective is what sshd -T would print for a user, read from the drop-in.
func (f *sshdFake) effective(user string) string {
	conf := string(f.fs.files[sftpConfPath])
	m := map[string]string{"passwordauthentication": "yes", "authorizedkeysfile": ".ssh/authorized_keys", "permittty": "yes", "allowtcpforwarding": "yes", "authenticationmethods": "any"}
	if _, blk, ok := strings.Cut(conf, "Match User "+user+"\n"); ok {
		blk, _, _ = strings.Cut(blk, "\nMatch ")
		for _, l := range strings.Split(blk, "\n") {
			k, v, _ := strings.Cut(strings.TrimSpace(l), " ")
			if k != "" {
				m[strings.ToLower(k)] = v
			}
		}
	}
	for k, v := range f.override {
		m[k] = v
	}
	var b strings.Builder
	for k, v := range m {
		b.WriteString(k + " " + v + "\n")
	}
	return b.String() + f.extraT
}

func (f *sshdFake) has(s string) bool { return strings.Contains(strings.Join(f.calls, "\n"), s) }

const debianSSHD = "# This is the sshd server system-wide configuration file.\nInclude /etc/ssh/sshd_config.d/*.conf\n\nKbdInteractiveAuthentication no\nUsePAM yes\nX11Forwarding yes\nSubsystem sftp /usr/lib/openssh/sftp-server\n"

func sftpEnv(t *testing.T) (*Env, *memFS, *sshdFake) {
	t.Helper()
	e, fs, r := cronJobEnv(t)
	fs.dirs[webRoot+"/blog.example.com"] = true
	fs.files[sshdConfigPath] = []byte(debianSSHD)
	f := &sshdFake{inner: e.Run, fs: fs, users: map[string]bool{}}
	e.Run = f
	e.Files = sftpFS{fs}
	site := e.LookupUser
	e.LookupUser = func(name string) (int, int, error) {
		if strings.HasPrefix(name, "sf") {
			if f.users[name] {
				return 990, 989, nil
			}
			return 0, 0, errors.New("no such user")
		}
		return site(name)
	}
	_ = r
	return e, fs, f
}

func newKey(t *testing.T, comment string) (string, string) {
	t.Helper()
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	return pubLine(t, pub, comment)
}

func sftpCall(d *Def, e *Env, v any) (map[string]any, error) {
	b, _ := json.Marshal(v)
	res, err := d.Run(context.Background(), e, b)
	if err != nil {
		return nil, err
	}
	m, _ := res.(map[string]any)
	return m, nil
}

func create(t *testing.T, e *Env, name, key string) map[string]any {
	t.Helper()
	res, err := sftpCall(SFTPSave, e, map[string]string{"domain": "blog.example.com", "name": name, "add": key})
	if err != nil {
		t.Fatalf("create %s: %v", name, err)
	}
	return res
}

func TestSFTPDefinitionsAreGuarded(t *testing.T) {
	for _, c := range []struct {
		d         *Def
		role      Role
		sensitive bool
		effect    string
	}{
		{SFTPList, RoleOperator, false, EffectRead},
		{SFTPSave, RoleAdmin, true, EffectChange},
		{SFTPDelete, RoleAdmin, true, EffectDestructive},
	} {
		if c.d.MinRole != c.role || c.d.Sensitive != c.sensitive || c.d.Timeout <= 0 || c.d.Timeout > 3600e9 || c.d.Target == nil {
			t.Errorf("%s: role %v sensitive %v", c.d.Name, c.d.MinRole, c.d.Sensitive)
		}
		if permissionDocs[c.d.Name].Effect != c.effect {
			t.Errorf("%s: effect %q", c.d.Name, permissionDocs[c.d.Name].Effect)
		}
		if _, ok := Default().Get(c.d.Name); !ok {
			t.Errorf("%s is not registered", c.d.Name)
		}
	}
	// The audit log names the site and the account, never a key.
	key, _ := newKey(t, "me")
	if got := SFTPSave.Target(json.RawMessage(`{"domain":"blog.example.com","name":"ann","add":"` + key + `"}`)); got != "blog.example.com/ann" {
		t.Errorf("target %q", got)
	}
	if got := SFTPSave.Target(json.RawMessage(`{"domain":"blog.example.com","name":"a;b"}`)); got != "blog.example.com/invalid" {
		t.Errorf("target %q", got)
	}
}

func TestSFTPUserNamesAreDerivedAndFixed(t *testing.T) {
	a, b := sftpUser("blog.example.com", "ann"), sftpUser("blog.example.com", "bob")
	if !sftpUserRe.MatchString(a) || !sftpUserRe.MatchString(b) || a == b || a != sftpUser("blog.example.com", "ann") {
		t.Fatalf("%s %s", a, b)
	}
	if sftpUser("a.example.com", "bc") == sftpUser("a.example.co", "mbc") {
		t.Error("domain and name are not separated in the hash")
	}
	if got := sftpMountUnit("sf0123456789"); got != `var-lib-josjis\x2dsftp-chroot-sf0123456789-site.mount` {
		t.Errorf("unit %q", got)
	}
	for in, want := range map[string]string{
		"/var/lib/josjis-sftp/chroot/sfab/site": `var-lib-josjis\x2dsftp-chroot-sfab-site`,
		"/x_y":                                  `x_y`,
	} {
		if got := systemdEscapePath(in); got != want {
			t.Errorf("escape %q = %q, want %q", in, got, want)
		}
	}
}

func TestSFTPConfigIsExactlyTheseBlocks(t *testing.T) {
	k1, _ := newKey(t, "ann@laptop")
	line, key, err := checkNewKey(k1)
	if err != nil {
		t.Fatal(err)
	}
	acc := func(domain, name string, susp bool) sftpAccount {
		return sftpAccount{Domain: domain, Name: name, User: sftpUser(domain, name), Suspended: susp,
			Keys: []sftpKey{{Line: line, Type: key.Type, Fingerprint: key.Fingerprint}}}
	}
	if got, err := renderSFTPConf(sftpState{}); err != nil || got != "" {
		t.Fatalf("empty: %q %v", got, err)
	}
	st := sftpState{Accounts: []sftpAccount{acc("blog.example.com", "bob", true), acc("blog.example.com", "ann", false), acc("a.example.org", "zed", false)}}
	got, err := renderSFTPConf(st)
	if err != nil {
		t.Fatal(err)
	}
	site := "\nMatch User {S}\n\tAuthenticationMethods publickey\n\tAuthorizedKeysFile none\n\tAuthorizedKeysCommand none\n\tPasswordAuthentication no\n\tKbdInteractiveAuthentication no\n\tDisableForwarding yes\n\tPermitTTY no\n"
	block := "\nMatch User {U}\n\tChrootDirectory /var/lib/josjis-sftp/chroot/{U}\n\tForceCommand internal-sftp -u 0027 -d /site/public -P symlink,hardlink\n\tAuthenticationMethods publickey\n\tPubkeyAuthentication yes\n\tAuthorizedKeysFile {K}\n\tAuthorizedKeysCommand none\n\tPasswordAuthentication no\n\tKbdInteractiveAuthentication no\n\tDisableForwarding yes\n\tAllowTcpForwarding no\n\tAllowStreamLocalForwarding no\n\tAllowAgentForwarding no\n\tX11Forwarding no\n\tPermitTunnel no\n\tPermitTTY no\n\tPermitUserRC no\n\tGatewayPorts no\n"
	s := func(d string) string { return strings.ReplaceAll(site, "{S}", siteUser(d)) }
	b := func(d, n string, susp bool) string {
		u := sftpUser(d, n)
		k := "/var/lib/josjis-sftp/keys/" + u
		if susp {
			k = "none"
		}
		return strings.NewReplacer("{U}", u, "{K}", k).Replace(block)
	}
	want := sftpMarker + s("a.example.org") + b("a.example.org", "zed", false) + s("blog.example.com") + b("blog.example.com", "ann", false) + b("blog.example.com", "bob", true)
	if got != want {
		t.Fatalf("config:\n%s\nwant:\n%s", got, want)
	}
	// Nothing but Match blocks: every line is a comment, blank, a Match line or indented under one.
	for _, l := range strings.Split(got, "\n") {
		if l != "" && !strings.HasPrefix(l, "#") && !strings.HasPrefix(l, "Match User ") && !strings.HasPrefix(l, "\t") {
			t.Errorf("a global line: %q", l)
		}
	}
}

func TestSFTPRefusesATamperedStateRatherThanWriteIt(t *testing.T) {
	k, _ := newKey(t, "x")
	line, key, _ := checkNewKey(k)
	good := sftpAccount{Domain: "blog.example.com", Name: "ann", User: sftpUser("blog.example.com", "ann"), Keys: []sftpKey{{Line: line, Type: key.Type, Fingerprint: key.Fingerprint}}}
	for label, mod := range map[string]func(a *sftpAccount){
		"root user":        func(a *sftpAccount) { a.User = "root" },
		"user list":        func(a *sftpAccount) { a.User = "sf0123456789,root" },
		"other hash":       func(a *sftpAccount) { a.User = "sf0123456789" },
		"name with comma":  func(a *sftpAccount) { a.Name = "ann,root" },
		"domain newline":   func(a *sftpAccount) { a.Domain = "blog.example.com\nMatch all" },
		"domain traversal": func(a *sftpAccount) { a.Domain = "../../etc" },
		"key options":      func(a *sftpAccount) { a.Keys[0].Line = `command="/bin/sh" ` + line },
		"key newline":      func(a *sftpAccount) { a.Keys[0].Line = line + "\nssh-ed25519 AAAA" },
		"other fp":         func(a *sftpAccount) { a.Keys[0].Fingerprint = "SHA256:" + strings.Repeat("A", 43) },
		"no keys":          func(a *sftpAccount) { a.Keys = nil },
	} {
		a := good
		a.Keys = append([]sftpKey(nil), good.Keys...)
		mod(&a)
		if _, err := renderSFTPConf(sftpState{Accounts: []sftpAccount{a}}); err == nil {
			t.Errorf("%s: rendered", label)
		}
		if _, err := renderSFTPKeys(a); err == nil {
			t.Errorf("%s: key file rendered", label)
		}
	}
}

func TestSFTPMountUnitIsExact(t *testing.T) {
	u := sftpUser("blog.example.com", "ann")
	got, err := sftpMountText(sftpAccount{Domain: "blog.example.com", User: u})
	if err != nil {
		t.Fatal(err)
	}
	want := unitMarker + "[Unit]\nDescription=JosJis SFTP folder of " + u + "\nRequiresMountsFor=/var/www /var/lib/josjis-sftp\n\n" +
		"[Mount]\nWhat=/var/www/blog.example.com\nWhere=/var/lib/josjis-sftp/chroot/" + u + "/site\nType=none\nOptions=bind,nosuid,nodev,noexec\nLazyUnmount=yes\n\n" +
		"[Install]\nWantedBy=multi-user.target\n"
	if got != want {
		t.Fatalf("unit:\n%s\nwant:\n%s", got, want)
	}
	for _, bad := range []sftpAccount{
		{Domain: "x.com\nExecStart=/bin/sh", User: u}, {Domain: "blog.example.com", User: "root"},
		{Domain: "a b.com", User: u}, {Domain: "blog.example.com", User: u + "%n"},
	} {
		if _, err := sftpMountText(bad); err == nil {
			t.Errorf("rendered %+v", bad)
		}
	}
}

func TestSFTPRefusesHostileInputWithoutSideEffects(t *testing.T) {
	good, _ := newKey(t, "ann")
	rsaSmall, _ := rsa.GenerateKey(rand.Reader, 2048)
	small, _ := pubLine(t, &rsaSmall.PublicKey, "")
	ec, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	ecLine, _ := pubLine(t, &ec.PublicKey, "")
	cases := []map[string]any{
		{"domain": "blog.example.com", "name": "", "add": good},
		{"domain": "blog.example.com", "name": "a", "add": good},
		{"domain": "blog.example.com", "name": "Ann", "add": good},
		{"domain": "blog.example.com", "name": "1ann", "add": good},
		{"domain": "blog.example.com", "name": "-ann", "add": good},
		{"domain": "blog.example.com", "name": "ann;reboot", "add": good},
		{"domain": "blog.example.com", "name": "ann\nMatch all", "add": good},
		{"domain": "blog.example.com", "name": "ann,root", "add": good},
		{"domain": "blog.example.com", "name": "ann*", "add": good},
		{"domain": "blog.example.com", "name": "ann bob", "add": good},
		{"domain": "blog.example.com", "name": "../../x", "add": good},
		{"domain": "blog.example.com", "name": "ann\x00", "add": good},
		{"domain": "blog.example.com", "name": "änn", "add": good},
		{"domain": "blog.example.com", "name": "ann%u", "add": good},
		{"domain": "blog.example.com", "name": strings.Repeat("a", 25), "add": good},
		{"domain": "../../etc", "name": "ann", "add": good},
		{"domain": "blog.example.com\nMatch all", "name": "ann", "add": good},
		{"domain": "BLOG.example.com", "name": "ann", "add": good},
		{"domain": "blog.example.com", "name": "ann"},
		{"domain": "blog.example.com", "name": "ann", "add": good, "remove": "SHA256:" + strings.Repeat("A", 43)},
		{"domain": "blog.example.com", "name": "ann", "add": `command="/bin/sh" ` + good},
		{"domain": "blog.example.com", "name": "ann", "add": `from="0.0.0.0/0" ` + good},
		{"domain": "blog.example.com", "name": "ann", "add": `restrict,pty ` + good},
		{"domain": "blog.example.com", "name": "ann", "add": good + "\nMatch User root"},
		{"domain": "blog.example.com", "name": "ann", "add": good + "\r\n" + ecLine},
		{"domain": "blog.example.com", "name": "ann", "add": good + "\x00"},
		{"domain": "blog.example.com", "name": "ann", "add": small},
		{"domain": "blog.example.com", "name": "ann", "add": "ssh-dss AAAAB3NzaC1kc3MAAACBAP"},
		{"domain": "blog.example.com", "name": "ann", "add": strings.Repeat("A", 9000)},
		{"domain": "blog.example.com", "name": "ann", "add": "ssh-ed25519 " + strings.Repeat("A", 8200)},
		{"domain": "blog.example.com", "name": "ann", "add": "not a key"},
		{"domain": "blog.example.com", "name": "ann", "remove": "SHA256:x;reboot"},
		{"domain": "blog.example.com", "name": "ann", "remove": "../x"},
		{"domain": "blog.example.com", "name": "ann", "add": good, "extra": 1},
		{"domain": "nope.example.com", "name": "ann", "add": good},
	}
	for _, c := range cases {
		e, fs, f := sftpEnv(t)
		before := snapshotFS(fs)
		if _, err := sftpCall(SFTPSave, e, c); err == nil {
			t.Errorf("accepted %q", c)
		}
		if len(f.calls) != 0 || snapshotFS(fs) != before {
			t.Errorf("%q had side effects: %v", c, f.calls)
		}
	}
	for _, c := range []map[string]any{
		{"domain": "blog.example.com", "name": "ann;x"}, {"domain": "blog.example.com", "name": "ann"}, {"domain": "x", "name": "ann"},
		{"domain": "blog.example.com", "name": "ann", "x": 1},
	} {
		e, fs, f := sftpEnv(t)
		before := snapshotFS(fs)
		if _, err := sftpCall(SFTPDelete, e, c); err == nil {
			t.Errorf("delete accepted %q", c)
		}
		if len(f.calls) != 0 || snapshotFS(fs) != before {
			t.Errorf("delete %q had side effects: %v", c, f.calls)
		}
	}
}

func TestSFTPCreateMakesEveryPieceInOrder(t *testing.T) {
	e, fs, f := sftpEnv(t)
	key, fp := newKey(t, "ann@laptop; rm -rf /$(id)`x`")
	res := create(t, e, "ann", key)
	u := sftpUser("blog.example.com", "ann")
	if res["user"] != u || res["result"] != "created" {
		t.Fatalf("result %v", res)
	}
	// The user: the site's ID, the web server's group, the site's group, no shell, no password.
	if !f.has(systemdRun + " --quiet --pipe --wait --collect /usr/sbin/useradd --system --non-unique --uid 990 --gid 989 --groups 989 --no-create-home --home-dir / --shell /usr/sbin/nologin --password * -- " + u) {
		t.Errorf("useradd:\n%s", strings.Join(f.calls, "\n"))
	}
	// The key file: one clean line, readable by sshd as the user.
	kf := string(fs.files[sftpKeyFile(u)])
	if f := strings.Fields(kf); strings.Count(kf, "\n") != 1 || f[0] != "ssh-ed25519" || strings.ContainsAny(strings.Join(f[2:], " "), ";$`()/") || fs.modes[sftpKeyFile(u)] != 0o644 {
		t.Errorf("key file %q mode %v", kf, fs.modes[sftpKeyFile(u)])
	}
	// The chroot and its mount.
	if !fs.dirs[sftpMountDir(u)] {
		t.Error("no chroot folder")
	}
	if o, ok := fs.owner[sftpChroot(u)]; !ok || o != [2]int{0, 0} {
		t.Errorf("chroot owner %v", o)
	}
	unit := unitsDir + "/" + sftpMountUnit(u)
	if want, _ := sftpMountText(sftpAccount{Domain: "blog.example.com", User: u}); string(fs.files[unit]) != want {
		t.Errorf("mount unit %q", fs.files[unit])
	}
	if !f.has("systemctl enable --now -- " + sftpMountUnit(u)) {
		t.Error("mount not started")
	}
	// The site's user manager cannot be started by a login.
	if fs.links[unitsDir+"/user@990.service"] != "/dev/null" {
		t.Error("user manager not masked")
	}
	// sshd: candidate checked first, then put in place, checked again, verified per user, reloaded.
	var seq []string
	for _, c := range f.calls {
		switch {
		case strings.Contains(c, "sshd -t -f "+opsStage):
			seq = append(seq, "pre")
		case strings.Contains(c, "/usr/bin/mv -f -T -- "+sftpConfPath+".josjis-new "+sftpConfPath):
			seq = append(seq, "place")
		case strings.Contains(c, "sshd -t -f "+sshdConfigPath):
			seq = append(seq, "test")
		case strings.Contains(c, "sshd -T -f "+sshdConfigPath+" -C user="+u+",host=localhost,addr=127.0.0.1"):
			seq = append(seq, "effective")
		case strings.Contains(c, "sshd -T -f "+sshdConfigPath+" -C user="+siteUser("blog.example.com")+","):
			seq = append(seq, "site")
		case c == systemctl+" try-reload-or-restart -- ssh.service":
			seq = append(seq, "reload")
		}
	}
	if fmt.Sprint(seq) != "[pre place test effective site reload]" {
		t.Errorf("sshd sequence %v\n%s", seq, strings.Join(f.calls, "\n"))
	}
	conf, _ := renderSFTPConf(sftpState{Accounts: loadState(t, e).Accounts})
	if string(fs.files[sftpConfPath]) != conf || !strings.Contains(conf, "Match User "+u+"\n") {
		t.Errorf("drop-in:\n%s", fs.files[sftpConfPath])
	}
	if strings.Contains(string(fs.files[sshdConfigPath]), "josjis") {
		t.Error("the main sshd_config was touched")
	}
	// The list shows names and fingerprints, never key lines.
	l, err := sftpCall(SFTPList, e, map[string]string{"domain": "blog.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(l)
	if !strings.Contains(string(b), fp) || strings.Contains(string(b), "AAAA") || !strings.Contains(string(b), `"port":22`) || !strings.Contains(string(b), `"path":"/site/public"`) {
		t.Errorf("list %s", b)
	}
	// Taken names, the same key twice, and keys over the limit.
	if _, err := sftpCall(SFTPSave, e, map[string]string{"domain": "blog.example.com", "name": "ann", "add": key}); err == nil {
		t.Error("the same key was added twice")
	}
	for i := 0; i < maxSFTPKeys-1; i++ {
		k, _ := newKey(t, "")
		if _, err := sftpCall(SFTPSave, e, map[string]string{"domain": "blog.example.com", "name": "ann", "add": k}); err != nil {
			t.Fatal(err)
		}
	}
	k, _ := newKey(t, "")
	if _, err := sftpCall(SFTPSave, e, map[string]string{"domain": "blog.example.com", "name": "ann", "add": k}); err == nil {
		t.Error("a sixth key was accepted")
	}
	if n := strings.Count(string(fs.files[sftpKeyFile(u)]), "\n"); n != maxSFTPKeys {
		t.Errorf("%d keys in the file", n)
	}
	// Removing a key rewrites the file; the last one cannot be removed.
	if _, err := sftpCall(SFTPSave, e, map[string]string{"domain": "blog.example.com", "name": "ann", "remove": fp}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(fs.files[sftpKeyFile(u)]), strings.Fields(key)[1]) {
		t.Error("the removed key is still in the file")
	}
	if _, err := sftpCall(SFTPSave, e, map[string]string{"domain": "blog.example.com", "name": "ann", "remove": fp}); err == nil {
		t.Error("an unknown key was removed")
	}
	for _, kk := range loadState(t, e).Accounts[0].Keys[1:] {
		if _, err := sftpCall(SFTPSave, e, map[string]string{"domain": "blog.example.com", "name": "ann", "remove": kk.Fingerprint}); err != nil {
			t.Fatal(err)
		}
	}
	last := loadState(t, e).Accounts[0].Keys[0].Fingerprint
	if _, err := sftpCall(SFTPSave, e, map[string]string{"domain": "blog.example.com", "name": "ann", "remove": last}); err == nil {
		t.Error("the last key was removed")
	}
}

func loadState(t *testing.T, e *Env) sftpState {
	t.Helper()
	st, err := loadSFTP(e)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// leftovers lists what a failed create must not leave behind.
func leftovers(fs *memFS, f *sshdFake, u string) []string {
	var l []string
	if f.users[u] {
		l = append(l, "user")
	}
	if _, ok := fs.files[sftpKeyFile(u)]; ok {
		l = append(l, "keys")
	}
	if _, ok := fs.files[unitsDir+"/"+sftpMountUnit(u)]; ok {
		l = append(l, "unit")
	}
	if fs.dirs[sftpMountDir(u)] || fs.dirs[sftpChroot(u)] {
		l = append(l, "folder")
	}
	return l
}

func TestSFTPRefusedConfigLeavesNothingAndRestoresTheOldFileByteForByte(t *testing.T) {
	for _, mode := range []string{"pre", "post", "effective", "reload"} {
		t.Run(mode, func(t *testing.T) {
			e, fs, f := sftpEnv(t)
			k1, _ := newKey(t, "")
			create(t, e, "ann", k1)
			// The admin's own byte-level detail in the old file must come back exactly.
			old := append(fs.files[sftpConfPath], []byte("\n# keep me \t\x01\n")...)
			fs.files[sftpConfPath] = old
			stateBefore := string(fs.files[sftpStatePath])
			switch mode {
			case "pre":
				f.failPre = true
			case "post":
				f.failPost = true
			case "effective":
				f.override = map[string]string{"forcecommand": "none"}
			case "reload":
				f.failReload = true
			}
			f.calls = nil
			k2, _ := newKey(t, "")
			if _, err := sftpCall(SFTPSave, e, map[string]string{"domain": "blog.example.com", "name": "bob", "add": k2}); err == nil {
				t.Fatal("a refused configuration was accepted")
			}
			if string(fs.files[sftpConfPath]) != string(old) {
				t.Errorf("the old file was not restored:\n%q", fs.files[sftpConfPath])
			}
			if string(fs.files[sftpStatePath]) != stateBefore {
				t.Error("the state changed")
			}
			if l := leftovers(fs, f, sftpUser("blog.example.com", "bob")); len(l) != 0 {
				t.Errorf("left behind: %v", l)
			}
			reloads := strings.Count(strings.Join(f.calls, "\n"), "try-reload-or-restart")
			switch mode {
			case "pre":
				if f.has(sftpConfPath+".josjis-new") || reloads != 0 {
					t.Errorf("the file was touched before the check passed:\n%s", strings.Join(f.calls, "\n"))
				}
			case "post", "effective":
				if reloads != 0 {
					t.Error("sshd was reloaded with a refused file")
				}
			case "reload":
				if reloads != 2 {
					t.Errorf("%d reloads; the restored file must be loaded again", reloads)
				}
			}
			// The first account is untouched.
			if !f.users[sftpUser("blog.example.com", "ann")] || len(loadState(t, e).Accounts) != 1 {
				t.Error("the existing account was harmed")
			}
		})
	}
	// With no previous file, a refused one is removed again.
	e, fs, f := sftpEnv(t)
	f.failPost = true
	k, _ := newKey(t, "")
	if _, err := sftpCall(SFTPSave, e, map[string]string{"domain": "blog.example.com", "name": "ann", "add": k}); err == nil {
		t.Fatal("accepted")
	}
	if _, ok := fs.files[sftpConfPath]; ok {
		t.Error("a refused file stayed")
	}
	if _, ok := fs.links[unitsDir+"/user@990.service"]; ok {
		t.Error("the user manager stayed masked")
	}
}

func TestSFTPRefusesAMainConfigThatDoesNotIncludeTheDropIns(t *testing.T) {
	for text, ok := range map[string]bool{
		debianSSHD:                       true,
		"Include sshd_config.d/*.conf\n": true,
		"  include   /etc/ssh/sshd_config.d/*.conf other.conf\n": true,
		"Include=/etc/ssh/sshd_config.d/*.conf\n":                true,
		"Port 22\n": false,
		"# Include /etc/ssh/sshd_config.d/*.conf\n":                                 false,
		"Match User x\n\tX11Forwarding no\nInclude /etc/ssh/sshd_config.d/*.conf\n": false,
		"Include /etc/ssh/sshd_config.d/*.cfg\n":                                    false,
		"Include /tmp/*.conf\n":                                                     false,
		"":                                                                          false,
	} {
		if sshdIncludesDropins(text) != ok {
			t.Errorf("%q: want %v", text, ok)
		}
	}
	e, fs, f := sftpEnv(t)
	fs.files[sshdConfigPath] = []byte("Port 22\nUsePAM yes\n")
	k, _ := newKey(t, "")
	_, err := sftpCall(SFTPSave, e, map[string]string{"domain": "blog.example.com", "name": "ann", "add": k})
	if err == nil || !strings.Contains(err.Error(), "Include /etc/ssh/sshd_config.d/*.conf") {
		t.Fatalf("err %v", err)
	}
	if l := leftovers(fs, f, sftpUser("blog.example.com", "ann")); len(l) != 0 || f.has("sshd") {
		t.Errorf("left behind %v\n%s", l, strings.Join(f.calls, "\n"))
	}
	delete(fs.files, sshdConfigPath)
	if _, err := sftpCall(SFTPSave, e, map[string]string{"domain": "blog.example.com", "name": "ann", "add": k}); err == nil || !strings.Contains(err.Error(), "OpenSSH") {
		t.Errorf("no sshd: %v", err)
	}
}

func TestSFTPWarnsAboutAllowUsers(t *testing.T) {
	e, _, f := sftpEnv(t)
	f.extraT = "allowusers admin\n"
	k, _ := newKey(t, "")
	res := create(t, e, "ann", k)
	if w, _ := res["warnings"].([]string); len(w) != 1 || !strings.Contains(w[0], "AllowUsers") {
		t.Errorf("warnings %v", res["warnings"])
	}
}

func TestSFTPLimitsAndKinds(t *testing.T) {
	k, _ := newKey(t, "")
	line, key, _ := checkNewKey(k)
	fill := func(fs *memFS, domain string, n int) {
		var st sftpState
		_ = json.Unmarshal(fs.files[sftpStatePath], &st)
		for i := 0; i < n; i++ {
			name := fmt.Sprintf("u%02d", i)
			st.Accounts = append(st.Accounts, sftpAccount{Domain: domain, Name: name, User: sftpUser(domain, name), Keys: []sftpKey{{Line: line, Type: key.Type, Fingerprint: key.Fingerprint}}})
		}
		b, _ := json.Marshal(st)
		fs.files[sftpStatePath] = b
	}
	e, fs, _ := sftpEnv(t)
	fill(fs, "blog.example.com", maxSFTPSite)
	if _, err := sftpCall(SFTPSave, e, map[string]string{"domain": "blog.example.com", "name": "ann", "add": k}); err == nil || !strings.Contains(err.Error(), "at most 10") {
		t.Errorf("per site: %v", err)
	}
	e, fs, _ = sftpEnv(t)
	for i := 0; i < 5; i++ {
		fill(fs, fmt.Sprintf("s%d.example.com", i), 10)
	}
	if _, err := sftpCall(SFTPSave, e, map[string]string{"domain": "blog.example.com", "name": "ann", "add": k}); err == nil || !strings.Contains(err.Error(), "most SFTP accounts") {
		t.Errorf("in all: %v", err)
	}
	// A static site has no user of its own: refused, with the reason.
	e, fs, _ = sftpEnv(t)
	var sites []Site
	_ = json.Unmarshal(fs.files[sitesPath], &sites)
	sites = append(sites, Site{Domain: "static.example.com", Kind: "static"}, Site{Domain: "proxy.example.com", Kind: "proxy", Port: 3000})
	b, _ := json.Marshal(sites)
	fs.files[sitesPath] = b
	for _, d := range []string{"static.example.com", "proxy.example.com"} {
		if _, err := sftpCall(SFTPSave, e, map[string]string{"domain": d, "name": "ann", "add": k}); err == nil {
			t.Errorf("%s accepted", d)
		}
		if _, err := sftpCall(SFTPList, e, map[string]string{"domain": d}); err == nil {
			t.Errorf("%s listed", d)
		}
	}
	// A site folder that is a link is refused.
	e, fs, f := sftpEnv(t)
	fs.links[webRoot+"/blog.example.com"] = "/etc"
	if _, err := sftpCall(SFTPSave, e, map[string]string{"domain": "blog.example.com", "name": "ann", "add": k}); err == nil || f.has("useradd") {
		t.Errorf("a linked site folder: %v", err)
	}
	// A system user of that name that is not the site's is never taken over.
	e, _, f = sftpEnv(t)
	f.users[sftpUser("blog.example.com", "ann")] = true
	site := e.LookupUser
	e.LookupUser = func(name string) (int, int, error) {
		if strings.HasPrefix(name, "sf") {
			return 1000, 1000, nil
		}
		return site(name)
	}
	if _, err := sftpCall(SFTPSave, e, map[string]string{"domain": "blog.example.com", "name": "ann", "add": k}); err == nil {
		t.Error("an existing user was taken over")
	}
}

func TestSFTPDeleteRemovesEverythingButTheSiteFiles(t *testing.T) {
	e, fs, f := sftpEnv(t)
	k1, _ := newKey(t, "")
	k2, _ := newKey(t, "")
	create(t, e, "ann", k1)
	create(t, e, "bob", k2)
	ua, ub := sftpUser("blog.example.com", "ann"), sftpUser("blog.example.com", "bob")
	fs.files[webRoot+"/blog.example.com/public/index.php"] = []byte("<?php")
	f.calls = nil
	if _, err := sftpCall(SFTPDelete, e, map[string]string{"domain": "blog.example.com", "name": "ann"}); err != nil {
		t.Fatal(err)
	}
	if l := leftovers(fs, f, ua); len(l) != 0 {
		t.Errorf("left %v", l)
	}
	if !f.has(pkillBin+" --signal KILL --euid 990 --full ^sshd(-session)?: "+ua+"([@ ]|$)") || !f.has("systemctl disable --now -- "+sftpMountUnit(ua)) || !f.has(userdelBin+" --force -- "+ua) {
		t.Errorf("calls:\n%s", strings.Join(f.calls, "\n"))
	}
	if strings.Contains(string(fs.files[sftpConfPath]), ua) || !strings.Contains(string(fs.files[sftpConfPath]), ub) {
		t.Error("the drop-in was not rewritten")
	}
	if fs.links[unitsDir+"/user@990.service"] != "/dev/null" {
		t.Error("unmasked while another account exists")
	}
	if _, ok := fs.files[webRoot+"/blog.example.com/public/index.php"]; !ok {
		t.Error("site files were removed")
	}
	for _, c := range f.calls {
		if strings.Contains(c, "rm -r") || strings.Contains(c, "--remove") {
			t.Errorf("a recursive delete: %s", c)
		}
	}
	// The last account takes the drop-in and the mask with it.
	if _, err := sftpCall(SFTPDelete, e, map[string]string{"domain": "blog.example.com", "name": "bob"}); err != nil {
		t.Fatal(err)
	}
	if _, ok := fs.files[sftpConfPath]; ok {
		t.Error("the empty drop-in stayed")
	}
	if _, ok := fs.links[unitsDir+"/user@990.service"]; ok {
		t.Error("still masked")
	}
	if len(loadState(t, e).Accounts) != 0 {
		t.Error("state not empty")
	}
	if _, err := sftpCall(SFTPDelete, e, map[string]string{"domain": "blog.example.com", "name": "bob"}); err == nil {
		t.Error("deleted twice")
	}
}

func TestSFTPFollowsIsolationAndRemovalOfTheSite(t *testing.T) {
	e, fs, f := sftpEnv(t)
	k, _ := newKey(t, "")
	create(t, e, "ann", k)
	u := sftpUser("blog.example.com", "ann")
	f.calls = nil
	if _, err := SiteIsolate.Run(context.Background(), e, []byte(`{"domain":"blog.example.com"}`)); err != nil {
		t.Fatal(err)
	}
	if _, ok := fs.files[sftpKeyFile(u)]; ok {
		t.Error("the keys of an isolated site stay")
	}
	if !f.has("--euid 990 --full ^sshd(-session)?: "+u) || !f.has("systemctl disable --now -- "+sftpMountUnit(u)) {
		t.Errorf("sessions or mount left:\n%s", strings.Join(f.calls, "\n"))
	}
	if !strings.Contains(string(fs.files[sftpConfPath]), "AuthorizedKeysFile none\n\tAuthorizedKeysCommand none\n\tPasswordAuthentication no\n\tKbdInteractiveAuthentication no\n\tDisableForwarding yes\n\tAllowTcpForwarding") ||
		!loadState(t, e).Accounts[0].Suspended {
		t.Errorf("not blocked:\n%s", fs.files[sftpConfPath])
	}
	k2, _ := newKey(t, "")
	if _, err := sftpCall(SFTPSave, e, map[string]string{"domain": "blog.example.com", "name": "ann", "add": k2}); err == nil {
		t.Error("a key was added to an isolated site")
	}
	if _, err := sftpCall(SFTPSave, e, map[string]string{"domain": "blog.example.com", "name": "bob", "add": k2}); err == nil {
		t.Error("an account was added to an isolated site")
	}
	f.calls = nil
	if _, err := SiteUnisolate.Run(context.Background(), e, []byte(`{"domain":"blog.example.com"}`)); err != nil {
		t.Fatal(err)
	}
	if _, ok := fs.files[sftpKeyFile(u)]; !ok || loadState(t, e).Accounts[0].Suspended || !f.has("systemctl enable --now -- "+sftpMountUnit(u)) ||
		!strings.Contains(string(fs.files[sftpConfPath]), "AuthorizedKeysFile "+sftpKeyFile(u)) {
		t.Errorf("not back:\n%s", strings.Join(f.calls, "\n"))
	}
	// Removing the site removes its accounts.
	if _, err := SiteRemove.Run(context.Background(), e, []byte(`{"domain":"blog.example.com"}`)); err != nil {
		t.Fatal(err)
	}
	if l := leftovers(fs, f, u); len(l) != 0 || len(loadState(t, e).Accounts) != 0 {
		t.Errorf("left after site removal: %v", l)
	}
	if _, ok := fs.files[sftpConfPath]; ok {
		t.Error("drop-in left after site removal")
	}
}
