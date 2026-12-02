package actions

import (
	"context"
	"crypto/sha512"
	"encoding/hex"
	"fmt"
	"strings"
	"testing"
	"time"
)

const fakeAdminer = "<?php // pretend this is adminer"

func init() {
	// Every other test that touches Adminer uses the stand-in file.
}

// adminerRunner records calls, answers dpkg and is-active, and takes SQL on stdin.
type adminerRunner struct {
	sqlRunner
	active bool
	dpkg   string
}

func (a *adminerRunner) Run(ctx context.Context, bin string, args ...string) ([]byte, error) {
	if bin == dpkgQuery {
		return []byte(a.dpkg), nil
	}
	a.argv = append(a.argv, bin+" "+strings.Join(args, " "))
	if bin == systemctl && len(args) > 0 && args[0] == "is-active" {
		if a.active {
			return []byte("active\n"), nil
		}
		return []byte("inactive\n"), fmt.Errorf("inactive")
	}
	return nil, nil
}

func adminerEnv(t *testing.T, engine string) (*Env, *memFS, *adminerRunner) {
	t.Helper()
	old := adminerSHA512
	s := sha512.Sum512([]byte(fakeAdminer))
	adminerSHA512 = hex.EncodeToString(s[:])
	t.Cleanup(func() { adminerSHA512 = old })
	fs := newMemFS()
	fs.files[adminerPath] = []byte(fakeAdminer)
	fs.dirs["/etc/php/8.4/fpm/pool.d"] = true
	fs.files[databasesJSON] = []byte(`[{"engine":"mariadb","name":"shop","user":"shop"},{"engine":"postgresql","name":"crm","user":"crm"}]`)
	r := &adminerRunner{active: true, dpkg: "php8.4-mysql ii  8.4\nphp8.4-pgsql ii  8.4\n"}
	e := env(&fakeRunner{})
	e.Run, e.Files = r, fs
	withOS(e, "trixie")
	adminerMu.Lock()
	fs.files[adminerState] = nil
	delete(fs.files, adminerState)
	adminerMu.Unlock()
	return e, fs, r
}

func TestASessionGivesOneDatabaseATemporaryUserBehindASecretKey(t *testing.T) {
	e, fs, r := adminerEnv(t, "mariadb")
	res, err := DBAdminerStart.Run(context.Background(), e, []byte(`{"engine":"mariadb","name":"shop"}`))
	if err != nil {
		t.Fatal(err)
	}
	m := res.(map[string]any)
	id := m["id"].(string)
	user := m["username"].(string)
	if user != "jjadm_"+id || m["db"] != "shop" || m["driver"] != "server" || m["server"] != "127.0.0.1" {
		t.Fatalf("%v", m)
	}
	port := m["port"].(int)
	if port < 20000 || port >= 60000 {
		t.Errorf("port %d", port)
	}
	sql := strings.Join(r.stdin, "\n")
	if !strings.Contains(sql, "CREATE USER '"+user+"'@'localhost' IDENTIFIED BY '") || !strings.Contains(sql, "GRANT ALL PRIVILEGES ON `shop`.* TO '"+user+"'@'localhost';") {
		t.Errorf("sql:\n%s", sql)
	}
	if strings.Contains(sql, "*.*") {
		t.Error("the temporary user must not get more than the one database")
	}
	unit := ""
	for _, c := range r.argv {
		if strings.Contains(c, "--unit=josjis-adminer-"+id) {
			unit = c
		}
	}
	for _, want := range []string{"--property=DynamicUser=yes", "--property=NoNewPrivileges=yes", "--property=CapabilityBoundingSet=", "--property=IPAddressDeny=any", "--property=IPAddressAllow=localhost",
		"--property=RuntimeMaxSec=1860", "--property=LoadCredential=key:/var/lib/josjis-agent/adminer-" + id + ".key", "--property=ProtectSystem=strict",
		"/usr/bin/php8.4 -d session.save_path=/tmp -d display_errors=0 -d expose_php=0 -S 127.0.0.1:" + fmt.Sprint(port) + " -t / " + adminerRouter, "InaccessiblePaths=-/var/lib/josjis"} {
		if !strings.Contains(unit, want) {
			t.Errorf("unit lacks %q\n%s", want, unit)
		}
	}
	if strings.Contains(unit, m["key"].(string)) || strings.Contains(unit, m["password"].(string)) {
		t.Fatal("a secret is on the command line")
	}
	if string(fs.files[adminerKeyFile(id)]) != m["key"] {
		t.Error("the key is not where the service reads it")
	}
	if string(fs.files[adminerRouter]) != adminerRouterPHP || !strings.Contains(adminerRouterPHP, "hash_equals") {
		t.Error("the router must check the key")
	}
	// Closing ends the service and removes the user and the key.
	if _, err := DBAdminerStop.Run(context.Background(), e, []byte(`{"id":"`+id+`"}`)); err != nil {
		t.Fatal(err)
	}
	all := strings.Join(r.argv, "\n")
	if !strings.Contains(all, "systemctl stop -- josjis-adminer-"+id+".service") || !strings.Contains(strings.Join(r.stdin, "\n"), "DROP USER IF EXISTS '"+user+"'@'localhost';") {
		t.Errorf("not ended:\n%s", all)
	}
	if _, ok := fs.files[adminerKeyFile(id)]; ok || len(loadAdminer(e)) != 0 {
		t.Error("left something behind")
	}
}

func TestPostgresTemporaryRoleActsAsTheDatabasesOwner(t *testing.T) {
	e, _, r := adminerEnv(t, "postgresql")
	res, err := DBAdminerStart.Run(context.Background(), e, []byte(`{"engine":"postgresql","name":"crm"}`))
	if err != nil {
		t.Fatal(err)
	}
	m := res.(map[string]any)
	sql := strings.Join(r.stdin, "\n")
	u := m["username"].(string)
	if m["driver"] != "pgsql" || !strings.Contains(sql, "CREATE ROLE "+u+" LOGIN PASSWORD '") || !strings.Contains(sql, "IN ROLE crm;") || !strings.Contains(sql, "ALTER ROLE "+u+" SET role = 'crm';") {
		t.Errorf("sql:\n%s", sql)
	}
	if strings.Contains(sql, "SUPERUSER") || strings.Contains(sql, "CREATEDB") || strings.Contains(sql, "CREATEROLE") {
		t.Error("the role must not be able to do more than the database's owner")
	}
}

func TestTheJanitorEndsExpiredAndVanishedSessions(t *testing.T) {
	e, fs, r := adminerEnv(t, "mariadb")
	e.Now = func() time.Time { return time.Unix(1_800_000_000, 0) }
	res, _ := DBAdminerStart.Run(context.Background(), e, []byte(`{"engine":"mariadb","name":"shop"}`))
	id := res.(map[string]any)["id"].(string)
	AdminerJanitor(context.Background(), e)
	if len(loadAdminer(e)) != 1 {
		t.Fatal("a live session was ended")
	}
	// Time passes.
	e.Now = func() time.Time { return time.Unix(1_800_000_000+31*60, 0) }
	AdminerJanitor(context.Background(), e)
	if len(loadAdminer(e)) != 0 || !strings.Contains(strings.Join(r.stdin, "\n"), "DROP USER") {
		t.Error("an expired session survived")
	}
	// The service died on its own: the temporary user goes too.
	e.Now = func() time.Time { return time.Unix(1_800_000_000, 0) }
	res, _ = DBAdminerStart.Run(context.Background(), e, []byte(`{"engine":"mariadb","name":"shop"}`))
	id = res.(map[string]any)["id"].(string)
	r.active = false
	AdminerJanitor(context.Background(), e)
	if len(loadAdminer(e)) != 0 {
		t.Error("a dead session was kept")
	}
	if _, ok := fs.files[adminerKeyFile(id)]; ok {
		t.Error("the key stayed")
	}
}

func TestAdminerRefusesWhatItShouldNot(t *testing.T) {
	e, _, r := adminerEnv(t, "mariadb")
	for _, bad := range []string{
		`{"engine":"mariadb","name":"nosuch"}`, `{"engine":"mysql","name":"shop"}`, `{"engine":"mariadb","name":"shop; DROP"}`,
		`{"engine":"mariadb","name":"../shop"}`, `{"engine":"mariadb","name":"shop","id":"deadbeef"}`, `{"engine":"mariadb","name":"shop","x":1}`, `{}`,
	} {
		if _, err := DBAdminerStart.Run(context.Background(), e, []byte(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	// The extension for the engine must be there.
	r.dpkg = "php8.4-mysql ii  8.4\n"
	if _, err := DBAdminerStart.Run(context.Background(), e, []byte(`{"engine":"postgresql","name":"crm"}`)); err == nil || !strings.Contains(err.Error(), "pgsql") {
		t.Errorf("without php-pgsql: %v", err)
	}
	r.dpkg = "php8.4-mysql ii  8.4\nphp8.4-pgsql ii  8.4\n"
	for i := 0; i < maxAdminer; i++ {
		if _, err := DBAdminerStart.Run(context.Background(), e, []byte(`{"engine":"mariadb","name":"shop"}`)); err != nil {
			t.Fatalf("session %d: %v", i, err)
		}
	}
	if _, err := DBAdminerStart.Run(context.Background(), e, []byte(`{"engine":"mariadb","name":"shop"}`)); err == nil {
		t.Error("more sessions than allowed")
	}
	for _, bad := range []string{`{"id":"../x"}`, `{"id":"deadbeef","engine":"mariadb"}`, `{}`} {
		if _, err := DBAdminerStop.Run(context.Background(), e, []byte(bad)); err == nil {
			t.Errorf("stop accepted %s", bad)
		}
	}
	if !DBAdminerStart.Sensitive || DBAdminerStart.MinRole != RoleAdmin {
		t.Error("role or second factor")
	}
}

func TestAdminerIsPinnedByItsChecksum(t *testing.T) {
	if len(adminerSHA512) != 128 {
		t.Fatal("pin")
	}
	e, fs, _ := adminerEnv(t, "mariadb")
	fs.files[adminerPath] = []byte("<?php evil();")
	// A changed file is not trusted: with no way to download a good one, the session does not start.
	if _, err := DBAdminerStart.Run(context.Background(), e, []byte(`{"engine":"mariadb","name":"shop"}`)); err == nil {
		t.Error("a file that does not match its checksum was used")
	}
}
