package actions

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"testing"
)

type memFS struct {
	files map[string][]byte
	dirs  map[string]bool
	links map[string]string
	owner map[string][2]int
	modes map[string]os.FileMode
	// symlinksInTree is what StripSymlinks pretends to find.
	symlinksInTree int
	// copiedLinks are the folders CopySiblingLinks was called on.
	copiedLinks []string
	// trees records SetTree calls as "dir uid:gid dirmode/filemode", and
	// specs the whole spec of each.
	trees []string
	specs map[string]TreeSpec
}

func newMemFS() *memFS {
	return &memFS{files: map[string][]byte{}, dirs: map[string]bool{}, links: map[string]string{}, owner: map[string][2]int{}, modes: map[string]os.FileMode{}}
}

func (m *memFS) ReadDir(p string) ([]string, error) {
	seen := map[string]bool{}
	add := func(full string) {
		if rest, ok := strings.CutPrefix(full, p+"/"); ok {
			seen[strings.SplitN(rest, "/", 2)[0]] = true
		}
	}
	for k := range m.files {
		add(k)
	}
	for k := range m.dirs {
		add(k)
	}
	out := []string{}
	for k := range seen {
		out = append(out, k)
	}
	return out, nil
}
func (m *memFS) Readlink(p string) (string, error) {
	t, ok := m.links[p]
	if !ok {
		return "", os.ErrNotExist
	}
	return t, nil
}
func (m *memFS) Symlink(t, l string) error { m.links[l] = t; return nil }
func (m *memFS) RemoveAll(p string) error {
	for k := range m.links {
		if k == p || strings.HasPrefix(k, p+"/") {
			delete(m.links, k)
		}
	}
	for k := range m.files {
		if k == p || strings.HasPrefix(k, p+"/") {
			delete(m.files, k)
		}
	}
	for k := range m.dirs {
		if k == p || strings.HasPrefix(k, p+"/") {
			delete(m.dirs, k)
		}
	}
	return nil
}
func (m *memFS) StripSymlinks(string) (int, error) { return m.symlinksInTree, nil }
func (m *memFS) CopySiblingLinks(dir string) (int, error) {
	m.copiedLinks = append(m.copiedLinks, dir)
	return 0, nil
}

type memWriter struct {
	m    *memFS
	path string
	buf  bytes.Buffer
}

func (w *memWriter) Write(p []byte) (int, error) { return w.buf.Write(p) }
func (w *memWriter) Close() error                { w.m.files[w.path] = w.buf.Bytes(); return nil }
func (m *memFS) Create(p string, _ os.FileMode) (io.WriteCloser, error) {
	return &memWriter{m: m, path: p}, nil
}
func (m *memFS) Open(p string) (io.ReadCloser, error) {
	b, ok := m.files[p]
	if !ok {
		return nil, os.ErrNotExist
	}
	return io.NopCloser(bytes.NewReader(b)), nil
}
func (m *memFS) Size(p string) (int64, error) {
	b, ok := m.files[p]
	if !ok {
		return 0, os.ErrNotExist
	}
	return int64(len(b)), nil
}
func (m *memFS) ReadChunk(p string, off int64, n int) ([]byte, error) {
	b, ok := m.files[p]
	if !ok {
		return nil, os.ErrNotExist
	}
	if off >= int64(len(b)) {
		return nil, nil
	}
	end := off + int64(n)
	if end > int64(len(b)) {
		end = int64(len(b))
	}
	return append([]byte(nil), b[off:end]...), nil
}
func (m *memFS) Append(p string, data []byte, size int64) error {
	if int64(len(m.files[p])) != size {
		return os.ErrInvalid
	}
	m.files[p] = append(m.files[p], data...)
	return nil
}
func (m *memFS) Chown(p string, u, g int) error     { m.owner[p] = [2]int{u, g}; return nil }
func (m *memFS) ChownTree(p string, u, g int) error { m.owner[p+"/**"] = [2]int{u, g}; return nil }
func (m *memFS) ChownTreeMode(p string, u, g int, d, f os.FileMode) error {
	m.owner[p+"/**"] = [2]int{u, g}
	m.modes[p+"/**"] = d
	return nil
}
func (m *memFS) SetTree(p string, s TreeSpec) error {
	if s.UID >= 0 {
		m.owner[p+"/**"] = [2]int{s.UID, s.GID}
	}
	if s.DirMode != 0 {
		m.modes[p+"/**"] = s.DirMode
	}
	m.trees = append(m.trees, fmt.Sprintf("%s %d:%d %o/%o", p, s.UID, s.GID, s.DirMode, s.FileMode))
	if m.specs == nil {
		m.specs = map[string]TreeSpec{}
	}
	m.specs[p] = s
	return nil
}
func (m *memFS) Chmod(p string, mode os.FileMode) error { m.modes[p] = mode; return nil }
func (m *memFS) Rename(from, to string) error {
	for k, v := range m.files {
		if k == from || strings.HasPrefix(k, from+"/") {
			m.files[to+strings.TrimPrefix(k, from)] = v
			delete(m.files, k)
		}
	}
	for k := range m.dirs {
		if k == from || strings.HasPrefix(k, from+"/") {
			m.dirs[to+strings.TrimPrefix(k, from)] = true
			delete(m.dirs, k)
		}
	}
	return nil
}
func (m *memFS) ListFiles(dir string, limit int) ([]string, bool, error) {
	var out []string
	for k := range m.files {
		if strings.HasPrefix(k, dir+"/") {
			out = append(out, strings.TrimPrefix(k, dir+"/"))
		}
	}
	sort.Strings(out)
	if len(out) > limit {
		return out[:limit], true, nil
	}
	return out, false, nil
}
func (m *memFS) ListTree(dir string, limit int) ([]TreeEntry, bool, error) {
	var out []TreeEntry
	add := func(k string, kind byte) {
		if strings.HasPrefix(k, dir+"/") {
			out = append(out, TreeEntry{Path: strings.TrimPrefix(k, dir+"/"), Kind: kind})
		}
	}
	for k := range m.files {
		add(k, 'f')
	}
	for k := range m.dirs {
		add(k, 'd')
	}
	for k := range m.links {
		add(k, 'l')
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	if len(out) > limit {
		return out[:limit], true, nil
	}
	return out, false, nil
}
func (m *memFS) ReadFile(p string) ([]byte, error) {
	b, ok := m.files[p]
	if !ok {
		return nil, os.ErrNotExist
	}
	return b, nil
}
func (m *memFS) WriteAtomic(p string, d []byte, mode os.FileMode) error {
	m.files[p] = append([]byte(nil), d...)
	if m.modes != nil {
		m.modes[p] = mode
	}
	return nil
}
func (m *memFS) MkdirAll(p string, _ os.FileMode) error { m.dirs[p] = true; return nil }
func (m *memFS) Remove(p string) error                  { delete(m.files, p); delete(m.links, p); return nil }
func (m *memFS) Exists(p string) bool {
	_, ok := m.files[p]
	return ok || m.dirs[p]
}

// scriptRunner fails the commands whose joined argv contains failOn.
type scriptRunner struct {
	calls  []string
	failOn string
}

func (s *scriptRunner) Run(ctx context.Context, bin string, args ...string) ([]byte, error) {
	if bin == dpkgQuery {
		return nil, nil // package queries are not what these tests are about
	}
	c := bin + " " + strings.Join(args, " ")
	s.calls = append(s.calls, c)
	if s.failOn != "" && strings.Contains(c, s.failOn) {
		return nil, errors.New("boom")
	}
	return nil, nil
}

func siteEnv() (*Env, *memFS, *scriptRunner) {
	fs, r := newMemFS(), &scriptRunner{}
	e := env(&fakeRunner{})
	e.Run, e.Files = r, fs
	e.WebServer = "caddy"
	return e, fs, r
}

func add(t *testing.T, e *Env, body string) error {
	t.Helper()
	_, err := SiteAdd.Run(context.Background(), e, json.RawMessage(body))
	return err
}

func TestCaddyfileIsRenderedFromValidatedFieldsOnly(t *testing.T) {
	got := RenderCaddyfile([]Site{
		{Domain: "b.example.com", Kind: "proxy", Port: 3000},
		{Domain: "a.example.com", Kind: "static"},
	})
	want := managedHeader + `
a.example.com {
	encode zstd gzip
	log {
		output file /var/log/caddy/a.example.com.access.log {
			roll_size 10MiB
			roll_keep 3
		}
	}
	@dotfile {
		path_regexp (^|/)\.
		not path /.well-known/*
	}
	respond @dotfile 403
	root * /var/www/a.example.com/current
	file_server
}

b.example.com {
	encode zstd gzip
	log {
		output file /var/log/caddy/b.example.com.access.log {
			roll_size 10MiB
			roll_keep 3
		}
	}
	reverse_proxy 127.0.0.1:3000
}
`
	if got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestAddSiteValidatesThenSwapsThenReloads(t *testing.T) {
	e, fs, r := siteEnv()
	if err := add(t, e, `{"domain":"example.com","kind":"static"}`); err != nil {
		t.Fatal(err)
	}
	if len(r.calls) != 2 || !strings.HasPrefix(r.calls[0], "/usr/bin/systemd-run ") ||
		!strings.HasSuffix(r.calls[0], " /usr/bin/caddy validate --adapter caddyfile --config /etc/caddy/Caddyfile.josjis-new") ||
		!strings.Contains(r.calls[0], "--property=ProtectSystem=strict") || r.calls[1] != "/usr/bin/systemctl reload -- caddy.service" {
		t.Fatalf("calls %v", r.calls)
	}
	if !strings.Contains(string(fs.files[caddyfilePath]), "example.com {") {
		t.Fatal("Caddyfile was not written")
	}
	if _, ok := fs.files[caddyCandidate]; ok {
		t.Fatal("candidate file was left behind")
	}
	if !fs.dirs["/var/www/example.com/releases/initial"] || len(fs.files["/var/www/example.com/releases/initial/index.html"]) == 0 || fs.links["/var/www/example.com/current"] != "releases/initial" {
		t.Fatal("site folder not prepared")
	}
	if !strings.Contains(string(fs.files[sitesPath]), "example.com") {
		t.Fatal("site list not saved")
	}
}

func TestHostileSiteParamsNeverTouchFilesOrCommands(t *testing.T) {
	bad := []string{
		`{"domain":"example.com}\nevil{","kind":"static"}`, `{"domain":"a b.com","kind":"static"}`,
		`{"domain":"../../etc","kind":"static"}`, `{"domain":"*.example.com","kind":"static"}`,
		`{"domain":"example.com","kind":"static","port":80}`, `{"domain":"example.com","kind":"proxy","port":80}`,
		`{"domain":"example.com","kind":"proxy","port":0}`, `{"domain":"example.com","kind":"proxy","port":70000}`,
		`{"domain":"example.com","kind":"proxy","port":2019}`, `{"domain":"example.com","kind":"exec"}`,
		`{"domain":"example.com","kind":"static","root":"/etc"}`, `{"domain":"127.0.0.1","kind":"static"}`,
		`{"domain":"example.com","kind":""}`, `{"domain":"","kind":"static"}`, `[]`, `{"domain":1}`,
		`{"domain":"example.com","kind":"static"} {}`, `{"domain":"EXAMPLE.com","kind":"static"}`,
	}
	for _, b := range bad {
		e, fs, r := siteEnv()
		if err := add(t, e, b); err == nil {
			t.Errorf("accepted %s", b)
		}
		if len(r.calls) != 0 || len(fs.files) != 0 || len(fs.dirs) != 0 {
			t.Errorf("%s had side effects: %v %v %v", b, r.calls, fs.files, fs.dirs)
		}
	}
}

func TestDuplicateAndLimit(t *testing.T) {
	e, _, _ := siteEnv()
	_ = add(t, e, `{"domain":"example.com","kind":"static"}`)
	if err := add(t, e, `{"domain":"example.com","kind":"proxy","port":3000}`); err == nil {
		t.Fatal("duplicate accepted")
	}
	for i := 0; i < maxSites; i++ {
		_ = add(t, e, fmt.Sprintf(`{"domain":"s%d.example.com","kind":"static"}`, i))
	}
	if err := add(t, e, `{"domain":"last.example.com","kind":"static"}`); err == nil {
		t.Fatal("limit not enforced")
	}
}

func TestCaddyRejectingTheConfigChangesNothing(t *testing.T) {
	e, fs, r := siteEnv()
	fs.files[caddyfilePath] = []byte("original")
	r.failOn = "validate"
	if err := add(t, e, `{"domain":"example.com","kind":"static"}`); err == nil {
		t.Fatal("expected failure")
	}
	if string(fs.files[caddyfilePath]) != "original" {
		t.Fatal("the live Caddyfile was changed")
	}
	if _, ok := fs.files[sitesPath]; ok {
		t.Fatal("site list saved despite failure")
	}
	for _, c := range r.calls {
		if strings.Contains(c, "reload") {
			t.Fatal("reloaded after a failed validation")
		}
	}
}

func TestFailedReloadRestoresThePreviousFile(t *testing.T) {
	e, fs, r := siteEnv()
	prev := managedHeader + "\nold.example.com {\n}\n"
	fs.files[caddyfilePath] = []byte(prev)
	r.failOn = "reload"
	if err := add(t, e, `{"domain":"example.com","kind":"static"}`); err == nil {
		t.Fatal("expected failure")
	}
	if string(fs.files[caddyfilePath]) != prev {
		t.Fatalf("not restored: %q", fs.files[caddyfilePath])
	}
	if _, ok := fs.files[sitesPath]; ok {
		t.Fatal("site list saved despite failed reload")
	}
}

func TestTheOriginalCaddyfileIsBackedUpOnce(t *testing.T) {
	e, fs, _ := siteEnv()
	fs.files[caddyfilePath] = []byte("user wrote this")
	_ = add(t, e, `{"domain":"a.example.com","kind":"static"}`)
	_ = add(t, e, `{"domain":"b.example.com","kind":"static"}`)
	if string(fs.files[caddyBackup]) != "user wrote this" {
		t.Fatalf("backup: %q", fs.files[caddyBackup])
	}
}

func TestRemoveKeepsFilesAndUpdatesConfig(t *testing.T) {
	e, fs, _ := siteEnv()
	_ = add(t, e, `{"domain":"a.example.com","kind":"static"}`)
	_ = add(t, e, `{"domain":"b.example.com","kind":"proxy","port":3000}`)
	if _, err := SiteRemove.Run(context.Background(), e, json.RawMessage(`{"domain":"a.example.com"}`)); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(fs.files[caddyfilePath]), "a.example.com") || !strings.Contains(string(fs.files[caddyfilePath]), "b.example.com") {
		t.Fatalf("Caddyfile: %s", fs.files[caddyfilePath])
	}
	if len(fs.files["/var/www/a.example.com/releases/initial/index.html"]) == 0 {
		t.Fatal("the site's files were deleted")
	}
	if _, err := SiteRemove.Run(context.Background(), e, json.RawMessage(`{"domain":"nope.example.com"}`)); err == nil {
		t.Fatal("removed a site that does not exist")
	}
	if _, err := SiteRemove.Run(context.Background(), e, json.RawMessage(`{"domain":"../x"}`)); err == nil {
		t.Fatal("accepted a hostile domain")
	}
}

func TestSiteChangesAreAdminOnlyAndSensitive(t *testing.T) {
	for _, d := range []*Def{SiteAdd, SiteRemove} {
		if d.MinRole != RoleAdmin || !d.Sensitive {
			t.Errorf("%s", d.Name)
		}
	}
	if SiteList.MinRole != RoleViewer {
		t.Error("list should be viewer")
	}
}

func TestOSFSStaysInsideItsRoots(t *testing.T) {
	root := t.TempDir()
	f := OSFS{Roots: []string{root}}
	for _, p := range []string{"/etc/passwd", root + "/../etc/passwd", "relative", root + "/a/../../x", root + "//x", ""} {
		if _, err := f.ReadFile(p); err == nil {
			t.Errorf("read %q allowed", p)
		}
		if err := f.WriteAtomic(p, []byte("x"), 0o644); err == nil {
			t.Errorf("write %q allowed", p)
		}
		if f.Exists(p) {
			t.Errorf("exists %q", p)
		}
	}
	good := filepath.Join(root, "ok")
	if err := f.WriteAtomic(good, []byte("hi"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A symlink at the destination is never followed or replaced.
	link := filepath.Join(root, "link")
	if err := os.Symlink("/etc/passwd", link); err != nil {
		t.Fatal(err)
	}
	if err := f.WriteAtomic(link, []byte("x"), 0o644); err == nil {
		t.Fatal("replaced a symlink")
	}
}

func TestMkdirAllIgnoresTheProcessUmask(t *testing.T) {
	old := syscall.Umask(0o077) // what the agent runs with
	defer syscall.Umask(old)
	root := t.TempDir()
	f := OSFS{Roots: []string{root}}
	dir := filepath.Join(root, "a", "b", "c")
	if err := f.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{filepath.Join(root, "a"), filepath.Join(root, "a", "b"), dir} {
		st, err := os.Stat(d)
		if err != nil || st.Mode().Perm() != 0o755 {
			t.Fatalf("%s: %v %v", d, st, err)
		}
	}
}
