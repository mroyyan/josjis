package actions

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"josjis/internal/backupcrypt"
)

type streamRunner struct {
	calls  []string
	data   string
	failOn string
	// tars, when set, is what a tar of /var/www/<domain> produces.
	tars map[string][]byte
}

func (s *streamRunner) Run(ctx context.Context, bin string, args ...string) ([]byte, error) {
	return nil, nil
}

func (s *streamRunner) RunInput(ctx context.Context, bin string, in []byte, args ...string) ([]byte, error) {
	return nil, nil
}

func (s *streamRunner) RunStream(ctx context.Context, bin string, w io.Writer, args ...string) error {
	c := bin + " " + strings.Join(args, " ")
	s.calls = append(s.calls, c)
	if s.failOn != "" && strings.Contains(c, s.failOn) {
		_, _ = w.Write([]byte("partial output"))
		return errors.New("boom")
	}
	if s.tars != nil {
		for d, b := range s.tars {
			if strings.Contains(c, " -C "+webRoot+"/"+d+" .") {
				_, err := w.Write(b)
				return err
			}
		}
	}
	_, err := w.Write([]byte(s.data))
	return err
}

func backupEnv() (*Env, *memFS, *streamRunner) {
	fs, r := newMemFS(), &streamRunner{data: strings.Repeat("site data ", 50000)}
	e := env(&fakeRunner{})
	e.Run, e.Files = r, fs
	e.Now = func() time.Time { return time.Date(2026, 12, 1, 3, 0, 0, 0, time.UTC) }
	return e, fs, r
}

func bcall(d *Def, e *Env, body string) (any, error) {
	return d.Run(context.Background(), e, json.RawMessage(body))
}

func decrypt(t *testing.T, e *Env, fs *memFS, name string) string {
	t.Helper()
	key, err := backupKey(e, false)
	if err != nil {
		t.Fatal(err)
	}
	dec, err := backupcrypt.NewReader(bytes.NewReader(fs.files[backupDir+"/"+name]), key)
	if err != nil {
		t.Fatal(err)
	}
	gz, err := gzip.NewReader(dec)
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(gz)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestSiteBackupIsCompressedEncryptedAndReadable(t *testing.T) {
	e, fs, r := backupEnv()
	fs.dirs["/var/www/blog.example.com"] = true
	fs.files[sitesPath] = []byte(`[{"domain":"blog.example.com","kind":"php"}]`)
	r.tars = map[string][]byte{"blog.example.com": mkTar(map[string]string{"public/index.php": strings.Repeat("site data ", 50000)})}
	res, err := bcall(BackupCreate, e, `{"scope":"sites"}`)
	if err != nil {
		t.Fatal(err)
	}
	name := res.(map[string]any)["file"].(string)
	if name != "sites-20261201-030000.tar.gz.jjbk" {
		t.Fatalf("name %q", name)
	}
	if !strings.Contains(r.calls[0], "--exclude=.josjis-tmp --exclude=./shared --warning=no-file-changed -C /var/www/blog.example.com .") {
		t.Fatalf("argv %s", r.calls[0])
	}
	raw := fs.files[backupDir+"/"+name]
	if bytes.Contains(raw, []byte("site data")) {
		t.Fatal("the backup holds readable data")
	}
	got := decrypt(t, e, fs, name)
	if m := readTar(t, got); len(m) != 2 || !strings.HasPrefix(m["./blog.example.com/public/index.php"], "site data") {
		t.Fatalf("members %d", len(m))
	}
	if len(raw) >= len(got) {
		t.Error("the backup is not compressed")
	}
}

func TestDatabaseBackupsUseTheRightDumpers(t *testing.T) {
	e, fs, r := backupEnv()
	fs.files[databasesJSON] = []byte(`[{"engine":"mariadb","name":"shopdb","user":"shopdb"},{"engine":"postgresql","name":"pgshop","user":"pgshop"}]`)
	if _, err := bcall(BackupCreate, e, `{"scope":"database","engine":"mariadb","name":"shopdb"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := bcall(BackupCreate, e, `{"scope":"database","engine":"postgresql","name":"pgshop"}`); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.calls[0], "/usr/bin/mariadb-dump --single-transaction --quick --routines --databases shopdb") {
		t.Fatalf("mariadb argv %s", r.calls[0])
	}
	if !strings.Contains(r.calls[1], "--property=User=postgres") || !strings.HasSuffix(r.calls[1], " /usr/bin/pg_dump --no-owner --clean --if-exists pgshop") {
		t.Fatalf("postgres argv %s", r.calls[1])
	}
	// Only databases the panel created can be backed up.
	if _, err := bcall(BackupCreate, e, `{"scope":"database","engine":"mariadb","name":"production"}`); err == nil {
		t.Fatal("backed up a database the panel did not create")
	}
}

func TestAFailedBackupLeavesNoFile(t *testing.T) {
	e, fs, r := backupEnv()
	fs.dirs["/var/www/blog.example.com"] = true
	fs.files[sitesPath] = []byte(`[{"domain":"blog.example.com","kind":"php"}]`)
	r.failOn = "tar"
	// The writer is only finalised on success, so a failure must not be stored as a backup.
	if _, err := bcall(BackupCreate, e, `{"scope":"sites"}`); err == nil {
		t.Fatal("expected failure")
	}
	for n := range fs.files {
		if strings.HasPrefix(n, backupDir+"/") {
			t.Fatalf("a failed backup left %s behind", n)
		}
	}
}

func TestHostileBackupParamsAreRefused(t *testing.T) {
	bad := []string{
		`{"scope":"everything"}`, `{"scope":"sites","name":"x"}`, `{"scope":"database","engine":"mariadb","name":"../../etc"}`,
		`{"scope":"database","engine":"mongodb","name":"x"}`, `{"scope":"sites","file":"x"}`, `{"scope":"sites","path":"/etc"}`, `[]`, `{}`,
	}
	for _, b := range bad {
		e, fs, r := backupEnv()
		if _, err := bcall(BackupCreate, e, b); err == nil {
			t.Errorf("accepted %s", b)
		}
		if len(r.calls) != 0 || len(fs.files) != 0 {
			t.Errorf("%s had side effects", b)
		}
	}
	for _, f := range []string{"../x", "sites-20261201-030000.tar.gz.jjbk/../../etc", "passwd", "sites-1.tar.gz.jjbk", "/etc/passwd", "", "sites-20261201-030000.tar.gz.jjbk\n"} {
		b, _ := json.Marshal(map[string]string{"file": f})
		e, _, _ := backupEnv()
		for _, d := range []*Def{BackupVerify, BackupDelete} {
			if _, err := bcall(d, e, string(b)); err == nil {
				t.Errorf("%s accepted %q", d.Name, f)
			}
		}
	}
}

func TestVerifyAcceptsGoodAndRejectsDamagedBackups(t *testing.T) {
	e, fs, _ := backupEnv()
	res, _ := bcall(BackupCreate, e, `{"scope":"sites"}`)
	name := res.(map[string]any)["file"].(string)
	b, _ := json.Marshal(map[string]string{"file": name})
	if _, err := bcall(BackupVerify, e, string(b)); err != nil {
		t.Fatal(err)
	}
	damaged := append([]byte(nil), fs.files[backupDir+"/"+name]...)
	damaged[len(damaged)/2] ^= 1
	fs.files[backupDir+"/"+name] = damaged
	if _, err := bcall(BackupVerify, e, string(b)); err == nil {
		t.Fatal("a damaged backup passed verification")
	}
	cut := fs.files[backupDir+"/"+name][:len(damaged)/3]
	fs.files[backupDir+"/"+name] = cut
	if _, err := bcall(BackupVerify, e, string(b)); err == nil {
		t.Fatal("a truncated backup passed verification")
	}
}

func TestListPrunesAndOrders(t *testing.T) {
	e, fs, _ := backupEnv()
	for i := 1; i <= 9; i++ {
		d := time.Date(2026, 11, i, 3, 0, 0, 0, time.UTC)
		e.Now = func() time.Time { return d }
		if _, err := bcall(BackupCreate, e, `{"scope":"sites"}`); err != nil {
			t.Fatal(err)
		}
	}
	res, err := bcall(BackupList, e, `{}`)
	if err != nil {
		t.Fatal(err)
	}
	m := res.(map[string]any)
	list := m["backups"].([]BackupInfo)
	if len(list) != keepBackups || list[0].Created != "20261109-030000" || m["has_key"] != true {
		t.Fatalf("%d backups, newest %q", len(list), list[0].Created)
	}
	_ = fs
}

func TestKeyIsStableAndShownOnlyToAdminsWithAReauth(t *testing.T) {
	e, fs, _ := backupEnv()
	a, err := bcall(BackupKey, e, `{}`)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := bcall(BackupKey, e, `{}`)
	ka := a.(map[string]string)["key"]
	raw, derr := base64.StdEncoding.DecodeString(ka)
	if derr != nil || len(raw) != backupcrypt.KeySize || ka != b.(map[string]string)["key"] {
		t.Fatalf("key %q", ka)
	}
	if string(fs.files[backupKeyPath]) != string(raw) {
		t.Fatal("the key on disk differs")
	}
	for _, d := range []*Def{BackupKey, BackupDelete} {
		if d.MinRole != RoleAdmin || !d.Sensitive {
			t.Errorf("%s must be admin only and need a second factor", d.Name)
		}
	}
	if BackupCreate.MinRole != RoleOperator || BackupCreate.Sensitive {
		t.Error("creating a backup should be allowed for operators without a second factor, so it can be scheduled")
	}
}
