package actions

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

const fstabBase = "# /etc/fstab: static file system information.\nUUID=1234-abcd / ext4 errors=remount-ro 0 1\n"

func fakeSystem(t *testing.T, avail, total uint64, fileSize int64) {
	t.Helper()
	oldSpace, oldSize, oldZones, oldTZ, oldLink := rootSpace, swapFileSize, listZones, zoneIsTZif, localtimeLink
	rootSpace = func() (uint64, uint64, error) { return avail, total, nil }
	swapFileSize = func() int64 { return fileSize }
	listZones = func() ([]string, error) {
		return []string{"America/Argentina/Buenos_Aires", "Asia/Jakarta", "Etc/GMT+5", "Europe/Berlin", "UTC"}, nil
	}
	zoneIsTZif = func(name string) bool { return name != "Europe/Berlin" }
	localtimeLink = func() (string, error) { return "/usr/share/zoneinfo/Asia/Jakarta", nil }
	t.Cleanup(func() {
		rootSpace, swapFileSize, listZones, zoneIsTZif, localtimeLink = oldSpace, oldSize, oldZones, oldTZ, oldLink
	})
}

func swapEnv(swaps, fstab string) (*opsRunner, *Env) {
	r := &opsRunner{}
	files := map[string]string{"/proc/swaps": "Filename\t\t\t\tType\t\tSize\t\tUsed\t\tPriority\n" + swaps}
	if fstab != "\x00missing" {
		files[fstabPath] = fstab
	}
	e, _ := opsEnv(r, files)
	return r, e
}

func TestSwapCreateRunsFixedCommandsAndMarksFstab(t *testing.T) {
	fakeSystem(t, 20<<30, 40<<30, -1)
	r, e := swapEnv("", fstabBase)
	fs := e.Files.(*memFS)
	res, err := SysSwapSet.Run(context.Background(), e, json.RawMessage(`{"size_mb":2048}`))
	if err != nil {
		t.Fatal(err)
	}
	if res.(map[string]any)["result"] != "set" {
		t.Fatalf("%v", res)
	}
	l := r.lines()
	want := []string{
		"/usr/bin/fallocate -l 2147483648 -- /swapfile-josjis",
		"/usr/bin/chmod 0600 -- /swapfile-josjis",
		"/usr/sbin/mkswap -- /swapfile-josjis",
		"/usr/sbin/swapon -- /swapfile-josjis",
		"/usr/bin/install -o root -g root -m 0644 -- /var/lib/josjis-agent/serverops/fstab /etc/fstab.josjis-new",
		"/usr/bin/mv -f -T -- /etc/fstab.josjis-new /etc/fstab",
	}
	if len(l) != len(want) {
		t.Fatalf("calls %v", l)
	}
	for i, w := range want {
		if !strings.HasPrefix(l[i], "/usr/bin/systemd-run --quiet --pipe --wait --collect --property=PrivateTmp=yes --property=UMask=0077 ") || !strings.HasSuffix(l[i], w) {
			t.Errorf("call %d: %s, want %s", i, l[i], w)
		}
	}
	if _, left := fs.files[opsStage+"/fstab"]; left {
		t.Error("the staged fstab must be removed")
	}
	// The fstab that was written is the old one plus our two lines.
	got := fstabWithSwap(fstabBase)
	if got != fstabBase+swapMarker+"\n"+swapLine+"\n" {
		t.Fatalf("%q", got)
	}
	if fstabWithoutSwap(got) != fstabBase {
		t.Fatal("removing our lines must give back the original byte for byte")
	}
	if fstabWithSwap(got) != got {
		t.Fatal("adding twice")
	}
}

func TestSwapRefusals(t *testing.T) {
	cases := []struct {
		name, swaps, fstab, params string
		avail, total               uint64
		file                       int64
		want                       string
	}{
		{"foreign partition", "/dev/vda3 partition 1048572 0 -2\n", fstabBase, `{"size_mb":1024}`, 20 << 30, 40 << 30, -1, "did not make"},
		{"foreign swap file in fstab only", "", fstabBase + "/swapfile none swap sw 0 0\n", `{"size_mb":1024}`, 20 << 30, 40 << 30, -1, "/swapfile"},
		{"zram", "/dev/zram0 partition 500000 0 100\n", fstabBase, `{"size_mb":512}`, 20 << 30, 40 << 30, -1, "zram0"},
		{"not enough disk", "", fstabBase, `{"size_mb":8192}`, 9 << 30, 20 << 30, -1, "not enough free disk"},
		{"margin of a tenth", "", fstabBase, `{"size_mb":4096}`, 13 << 30, 100 << 30, -1, "not enough free disk"},
		{"fstab unreadable", "", "\x00missing", `{"size_mb":1024}`, 20 << 30, 40 << 30, -1, "could not be read"},
		{"fstab with NUL", "", "UUID=x / ext4 defaults 0 1\n\x00", `{"size_mb":1024}`, 20 << 30, 40 << 30, -1, "unexpected"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fakeSystem(t, c.avail, c.total, c.file)
			r, e := swapEnv(c.swaps, c.fstab)
			_, err := SysSwapSet.Run(context.Background(), e, json.RawMessage(c.params))
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err %v, want %q", err, c.want)
			}
			if len(r.calls) != 0 {
				t.Fatalf("ran %v", r.lines())
			}
		})
	}
	// Hostile sizes never reach a command.
	fakeSystem(t, 1<<40, 1<<41, -1)
	for _, p := range []string{`{}`, `{"size_mb":1000}`, `{"size_mb":-1}`, `{"size_mb":16384}`, `{"size_mb":"1024"}`, `{"size_mb":1024.5}`, `{"size_mb":1e9}`, `{"size_mb":1024,"path":"/etc/passwd"}`, `{"size_mb":null}`} {
		r, e := swapEnv("", fstabBase)
		if _, err := SysSwapSet.Run(context.Background(), e, json.RawMessage(p)); err == nil || len(r.calls) != 0 {
			t.Errorf("%s: err %v, calls %v", p, err, r.lines())
		}
		if tg := SysSwapSet.Target(json.RawMessage(p)); tg != "invalid" && tg != "1024 MB" {
			t.Errorf("target of %s", p)
		}
	}
	if !SysSwapSet.Sensitive || SysSwapSet.MinRole != RoleAdmin {
		t.Fatal("role")
	}
}

func TestSwapResizeAndRemove(t *testing.T) {
	marked := fstabWithSwap(fstabBase)
	// Same size: nothing to do.
	fakeSystem(t, 5<<30, 40<<30, 1<<30)
	r, e := swapEnv(swapPath+" file 1048572 0 -2\n", marked)
	res, err := SysSwapSet.Run(context.Background(), e, json.RawMessage(`{"size_mb":1024}`))
	if err != nil || res.(map[string]any)["result"] != "unchanged" || len(r.calls) != 0 {
		t.Fatalf("%v %v %v", res, err, r.lines())
	}
	// Resize: the old file's space counts as free; it is turned off and removed first.
	fakeSystem(t, 6<<30, 40<<30, 1<<30)
	r, e = swapEnv(swapPath+" file 1048572 0 -2\n", marked)
	if _, err := SysSwapSet.Run(context.Background(), e, json.RawMessage(`{"size_mb":2048}`)); err != nil {
		t.Fatal(err)
	}
	l := strings.Join(r.lines(), "\n")
	order := []string{"swapoff -- /swapfile-josjis", "/etc/fstab.josjis-new /etc/fstab", "rm -f -- /swapfile-josjis", "fallocate -l 2147483648", "swapon -- /swapfile-josjis"}
	pos := -1
	for _, o := range order {
		i := strings.Index(l[pos+1:], o)
		if i < 0 {
			t.Fatalf("missing %q in order:\n%s", o, l)
		}
		pos += i + 1
	}
	// Remove.
	fakeSystem(t, 4<<30, 40<<30, 1<<30)
	r, e = swapEnv(swapPath+" file 1048572 0 -2\n/dev/vda3 partition 100 0 -3\n", marked)
	res, err = SysSwapSet.Run(context.Background(), e, json.RawMessage(`{"size_mb":0}`))
	if err != nil || res.(map[string]any)["result"] != "removed" {
		t.Fatalf("%v %v", res, err)
	}
	l = strings.Join(r.lines(), "\n")
	if !strings.Contains(l, "swapoff -- /swapfile-josjis") || !strings.Contains(l, "rm -f -- /swapfile-josjis") || strings.Contains(l, "/dev/vda3") {
		t.Fatalf("%s", l)
	}
	// A failing mkswap leaves no file behind and fstab untouched.
	fakeSystem(t, 20<<30, 40<<30, -1)
	r, e = swapEnv("", fstabBase)
	r.rules = []opsRule{{match: "mkswap", err: true}}
	if _, err := SysSwapSet.Run(context.Background(), e, json.RawMessage(`{"size_mb":512}`)); err == nil {
		t.Fatal("mkswap failure not reported")
	}
	l = strings.Join(r.lines(), "\n")
	if !strings.HasSuffix(l, "rm -f -- /swapfile-josjis") || strings.Contains(l, "fstab") {
		t.Fatalf("%s", l)
	}
	// swapoff failing on removal stops before anything is deleted.
	fakeSystem(t, 20<<30, 40<<30, 1<<30)
	r, e = swapEnv(swapPath+" file 1048572 0 -2\n", marked)
	r.rules = []opsRule{{match: "swapoff", err: true}}
	if _, err := SysSwapSet.Run(context.Background(), e, json.RawMessage(`{"size_mb":0}`)); err == nil || len(r.calls) != 1 {
		t.Fatalf("%v %v", err, r.lines())
	}
}

func TestFstabEditsKeepEverythingElse(t *testing.T) {
	odd := "UUID=x / ext4 defaults 0 1\n#/swapfile-josjis none swap sw 0 0\n/swapfile-josjis-other none swap sw 0 0\n" + swapMarker + "\n" + swapLine + "\n/dev/sdb1 /data xfs defaults 0 2"
	out := fstabWithoutSwap(odd)
	if out != "UUID=x / ext4 defaults 0 1\n#/swapfile-josjis none swap sw 0 0\n/swapfile-josjis-other none swap sw 0 0\n/dev/sdb1 /data xfs defaults 0 2" {
		t.Fatalf("%q", out)
	}
	ours, others := fstabSwaps(odd)
	if !ours || len(others) != 1 || others[0] != "/swapfile-josjis-other" {
		t.Fatalf("%v %v", ours, others)
	}
	if got := fstabWithSwap("UUID=x / ext4 defaults 0 1"); got != "UUID=x / ext4 defaults 0 1\n"+swapMarker+"\n"+swapLine+"\n" {
		t.Fatalf("%q", got)
	}
	if e := parseSwaps([]byte("Filename Type Size Used Priority\n/dev/x\\040y;rm partition 10 0 -2\n/swapfile-josjis file 1048572 4 -3\nbroken\n")); len(e) != 2 || e[0].Name != "(unusual name)" || e[1].SizeKB != 1048572 {
		t.Fatalf("%+v", e)
	}
}

func TestTimezone(t *testing.T) {
	fakeSystem(t, 0, 0, -1)
	for _, ok := range []string{"UTC", "Asia/Jakarta", "America/Argentina/Buenos_Aires", "Etc/GMT+5"} {
		if !ValidTimezone(ok) {
			t.Errorf("%s refused", ok)
		}
	}
	hostile := []string{"", "../../etc/passwd", "Asia/../../etc/shadow", "Asia/Jakarta\n", "Asia/Jakarta;reboot", "-Asia/Jakarta", "--help", "posix/Asia/Jakarta", "right/UTC", "Asia/Jakarta\x00", "Asia", "Factory", "localtime", "zone.tab", "Asia/Ja karta", "Asia/$(id)", "asia/jakarta", "Asia/" + strings.Repeat("a", 100), "Asia/A/B/C", "Europe/Berlin", "Asia/Tokyo"}
	for _, h := range hostile {
		r := &opsRunner{}
		e, _ := opsEnv(r, nil)
		b, _ := json.Marshal(map[string]string{"timezone": h})
		_, err := SysTimezoneSet.Run(context.Background(), e, b)
		var ae *Error
		if !errors.As(err, &ae) || ae.Code != CodeInvalidParams || len(r.calls) != 0 {
			t.Errorf("%q: %v %v", h, err, r.lines())
		}
	}
	r := &opsRunner{}
	e, _ := opsEnv(r, nil)
	if _, err := SysTimezoneSet.Run(context.Background(), e, json.RawMessage(`{"timezone":"Etc/GMT+5"}`)); err != nil {
		t.Fatal(err)
	}
	if l := r.lines(); len(l) != 1 || !strings.HasSuffix(l[0], "/usr/bin/timedatectl set-timezone -- Etc/GMT+5") || !strings.HasPrefix(l[0], systemdRun+" ") {
		t.Fatalf("%v", l)
	}
	if currentTimezone() != "Asia/Jakarta" {
		t.Fatal(currentTimezone())
	}
	localtimeLink = func() (string, error) { return "../usr/share/zoneinfo/../../../etc/x", nil }
	if currentTimezone() != "" {
		t.Fatal("odd link accepted")
	}
}

func TestHostname(t *testing.T) {
	for _, ok := range []string{"web1", "sg-vps-01", "a", "web1.example.com", "1a", strings.Repeat("a", 63)} {
		if !ValidHostname(ok) {
			t.Errorf("%q refused", ok)
		}
	}
	for _, bad := range []string{"", "-web", "web-", "Web1", "web_1", "web 1", "web1\n", "web1;reboot", "$(id)", "../x", "web..x", ".web", "web.", "1.2.3.4", "123", "localhost", strings.Repeat("a", 64), "a." + strings.Repeat("b", 62), "web1\x00", "wéb", "--help"} {
		if ValidHostname(bad) {
			t.Errorf("%q accepted", bad)
		}
		r := &opsRunner{}
		e, _ := opsEnv(r, nil)
		b, _ := json.Marshal(map[string]string{"hostname": bad})
		if _, err := SysHostnameSet.Run(context.Background(), e, b); err == nil || len(r.calls) != 0 {
			t.Errorf("%q: %v %v", bad, err, r.lines())
		}
	}
	r := &opsRunner{}
	e, _ := opsEnv(r, map[string]string{hostnamePath: "old\n", hostsPath: "127.0.0.1\tlocalhost\n127.0.1.1\told.example.com old\n::1 localhost ip6-localhost\n"})
	res, err := SysHostnameSet.Run(context.Background(), e, json.RawMessage(`{"hostname":"web1"}`))
	if err != nil {
		t.Fatal(err)
	}
	l := r.lines()
	if !strings.HasSuffix(l[0], "/usr/bin/hostnamectl set-hostname -- web1") || !strings.HasSuffix(l[len(l)-1], "/usr/bin/mv -f -T -- /etc/hosts.josjis-new /etc/hosts") || res.(map[string]any)["hosts_updated"] != true {
		t.Fatalf("%v %v", l, res)
	}
}

func TestFixHosts(t *testing.T) {
	cases := []struct {
		in, old, name, out string
		ok                 bool
	}{
		{"127.0.0.1 localhost\n127.0.1.1\told.example.com old\n", "old", "web1", "127.0.0.1 localhost\n127.0.1.1\tweb1.example.com web1\n", true},
		{"127.0.1.1 old\n", "old", "web1", "127.0.1.1\tweb1\n", true},
		{"127.0.1.1 old # set by installer\n", "old", "web1", "127.0.1.1\tweb1 # set by installer\n", true},
		{"127.0.1.1 old.example.com old\n", "old", "web1.corp.net", "127.0.1.1\tweb1.corp.net web1\n", true},
		{"127.0.0.1 localhost\n", "old", "web1", "127.0.0.1 localhost\n127.0.1.1\tweb1\n", true},
		{"127.0.0.1 localhost", "old", "web1", "127.0.0.1 localhost\n127.0.1.1\tweb1\n", true},
		// Unusual layouts are left alone.
		{"127.0.1.1 old other\n", "old", "web1", "", false},
		{"127.0.1.1 old\n127.0.1.1 old\n", "old", "web1", "", false},
		{"127.0.1.1\n", "old", "web1", "", false},
		{"127.0.1.1 old\n", "", "web1", "", false},
		{"127.0.1.1 old\n", "old", "bad;name", "", false},
	}
	for _, c := range cases {
		out, ok := fixHosts(c.in, c.old, c.name)
		if ok != c.ok || (ok && out != c.out) || (!ok && out != c.in) {
			t.Errorf("%q: got %q %v", c.in, out, ok)
		}
	}
}

func TestSysStatus(t *testing.T) {
	fakeSystem(t, 10<<30, 40<<30, -1)
	r, e := swapEnv("/dev/vda3 partition 1048572 0 -2\n", fstabBase)
	e.Proc.(fakeProc).files[hostnamePath] = "web1\n"
	res, err := SysStatus.Run(context.Background(), e, nil)
	if err != nil || len(r.calls) != 0 {
		t.Fatal(err, r.lines())
	}
	b, _ := json.Marshal(res)
	for _, w := range []string{`"hostname":"web1"`, `"timezone":"Asia/Jakarta"`, `"foreign":["/dev/vda3"]`, `"swap_sizes":[256,512,1024,2048,4096,8192]`, `"disk_free":10737418240`} {
		if !strings.Contains(string(b), w) {
			t.Errorf("missing %s in %s", w, b)
		}
	}
	if SysStatus.MinRole != RoleOperator || SysStatus.Sensitive {
		t.Fatal("role")
	}
}
