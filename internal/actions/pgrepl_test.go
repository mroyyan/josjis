package actions

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"strings"
	"sync"
	"syscall"
	"testing"
)

type replRunner struct {
	mu       sync.Mutex
	calls    []string // every program run, with its arguments
	inputs   []string // everything sent on standard input
	recovery string   // what pg_is_in_recovery answers
	dbCount  string
	rows     map[string]string
	failOn   string
}

func (r *replRunner) Run(ctx context.Context, bin string, args ...string) ([]byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	c := bin + " " + strings.Join(args, " ")
	r.calls = append(r.calls, c)
	if r.failOn != "" && strings.Contains(c, r.failOn) {
		return nil, errors.New("boom")
	}
	if strings.Contains(c, "pg_basebackup") {
		r.recovery = "t"
	}
	return nil, nil
}

func (r *replRunner) RunInput(ctx context.Context, bin string, in []byte, args ...string) ([]byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	c := bin + " " + strings.Join(args, " ")
	r.calls = append(r.calls, c)
	r.inputs = append(r.inputs, string(in))
	sql := string(in)
	if r.failOn != "" && strings.Contains(sql, r.failOn) {
		return nil, errors.New("boom")
	}
	switch {
	case strings.Contains(sql, "pg_is_in_recovery"):
		return []byte(r.recovery + "\n"), nil
	case strings.Contains(sql, "FROM pg_database"):
		return []byte(r.dbCount + "\n"), nil
	case strings.Contains(sql, "pg_stat_wal_receiver"):
		return []byte(r.rows["receiver"]), nil
	case strings.Contains(sql, "pg_stat_replication"):
		return []byte(r.rows["repl"]), nil
	case strings.Contains(sql, "SHOW primary_conninfo"):
		return []byte(r.rows["conninfo"] + "\n"), nil
	case strings.Contains(sql, "pg_promote"):
		r.recovery = "f"
	}
	return nil, nil
}

func (r *replRunner) all() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return strings.Join(r.calls, "\n")
}

const hbaBase = "local all postgres peer\nhost all all 127.0.0.1/32 scram-sha-256\n"

func replEnv(recovery, dbs string) (*Env, *memFS, *replRunner) {
	fs, r := newMemFS(), &replRunner{recovery: recovery, dbCount: dbs, rows: map[string]string{}}
	fs.dirs["/etc/postgresql/17"] = true
	fs.files["/etc/postgresql/17/main/pg_hba.conf"] = []byte(hbaBase)
	e := env(&fakeRunner{})
	e.Run, e.Files = r, fs
	e.LookupUser = func(string) (int, int, error) { return 111, 112, nil }
	e.Now = nil // the real agent has no clock set
	return e, fs, r
}

func primaryCall(e *Env, body string) (any, error) {
	return PgReplPrimary.Run(context.Background(), e, json.RawMessage(body))
}

const primaryBody = `{"listen":"10.0.0.2","replica":"10.0.0.3"}`

func TestPrimarySetupWritesSettingsAccessAndTheUserWithoutPutTheSecretInAnArgument(t *testing.T) {
	e, fs, r := replEnv("f", "0")
	res, err := primaryCall(e, primaryBody)
	if err != nil {
		t.Fatal(err)
	}
	out := res.(map[string]any)
	pass, _ := out["password"].(string)
	if !replPassRe.MatchString(pass) {
		t.Fatalf("password %q", pass)
	}
	conf := string(fs.files["/etc/postgresql/17/main/conf.d/98-josjis-replication.conf"])
	for _, want := range []string{"listen_addresses = 'localhost,10.0.0.2'", "wal_level = replica", "max_wal_senders = 5"} {
		if !strings.Contains(conf, want) {
			t.Errorf("settings lack %q:\n%s", want, conf)
		}
	}
	hba := string(fs.files["/etc/postgresql/17/main/pg_hba.conf"])
	if !strings.Contains(hba, "hostssl replication josjis_repl 10.0.0.3/32 scram-sha-256") || !strings.HasPrefix(hba, hbaBase) {
		t.Fatalf("pg_hba.conf:\n%s", hba)
	}
	if fs.owner["/etc/postgresql/17/main/pg_hba.conf"] != [2]int{111, 112} {
		t.Fatalf("pg_hba.conf must belong to the postgres user or the server cannot start: %v", fs.owner["/etc/postgresql/17/main/pg_hba.conf"])
	}
	if strings.Contains(r.all(), pass) {
		t.Fatalf("the password is in a command line:\n%s", r.all())
	}
	var sawRole bool
	for _, in := range r.inputs {
		if strings.Contains(in, "CREATE ROLE josjis_repl REPLICATION LOGIN PASSWORD '"+pass+"'") && strings.Contains(in, "pg_create_physical_replication_slot('josjis_replica')") {
			sawRole = true
		}
	}
	if !sawRole || !strings.Contains(r.all(), "restart -- postgresql.service") {
		t.Fatalf("role or restart missing:\n%s", r.all())
	}
	// Running it again replaces the block instead of adding another.
	if _, err := primaryCall(e, `{"listen":"10.0.0.2","replica":"10.0.0.4"}`); err != nil {
		t.Fatal(err)
	}
	hba = string(fs.files["/etc/postgresql/17/main/pg_hba.conf"])
	if strings.Count(hba, "BEGIN JosJis replication") != 1 || strings.Contains(hba, "10.0.0.3/32") || !strings.Contains(hba, "10.0.0.4/32") {
		t.Fatalf("pg_hba.conf after a second run:\n%s", hba)
	}
}

func TestPrimaryRefusesBadAddressesAndReplicas(t *testing.T) {
	for _, body := range []string{
		`{"listen":"8.8.8.8","replica":"10.0.0.3"}`,
		`{"listen":"10.0.0.2","replica":"1.2.3.4"}`,
		`{"listen":"10.0.0.2","replica":"10.0.0.2"}`,
		`{"listen":"::1","replica":"10.0.0.3"}`,
		`{"listen":"10.0.0.2","replica":"10.0.0.3/32"}`,
		`{"listen":"010.0.0.2","replica":"10.0.0.3"}`,
		`{"listen":"10.0.0.2","replica":"10.0.0.3\n"}`,
		`{"listen":"10.0.0.2"}`,
		`{"listen":"10.0.0.2","replica":"10.0.0.3","extra":1}`,
	} {
		e, fs, r := replEnv("f", "0")
		before := snapshotFS(fs)
		if _, err := primaryCall(e, body); err == nil {
			t.Errorf("accepted %s", body)
		}
		if len(r.calls) != 0 || snapshotFS(fs) != before {
			t.Errorf("%s had side effects: %v", body, r.calls)
		}
	}
	e, _, _ := replEnv("t", "0")
	if _, err := primaryCall(e, primaryBody); err == nil || !strings.Contains(err.Error(), "already a replica") {
		t.Fatalf("a replica must not become a primary here: %v", err)
	}
}

func TestPrimaryPutsTheOldFilesBackWhenItFails(t *testing.T) {
	for _, failOn := range []string{"restart", "CREATE ROLE"} {
		e, fs, r := replEnv("f", "0")
		r.failOn = failOn
		if _, err := primaryCall(e, primaryBody); err == nil {
			t.Fatalf("%s: no error", failOn)
		}
		if string(fs.files["/etc/postgresql/17/main/pg_hba.conf"]) != hbaBase {
			t.Errorf("%s: pg_hba.conf was not restored", failOn)
		}
		if fs.owner["/etc/postgresql/17/main/pg_hba.conf"] != [2]int{111, 112} {
			t.Errorf("%s: the restored pg_hba.conf does not belong to the postgres user", failOn)
		}
		if _, ok := fs.files["/etc/postgresql/17/main/conf.d/98-josjis-replication.conf"]; ok {
			t.Errorf("%s: settings were left behind", failOn)
		}
	}
}

func replicaCall(e *Env, body string) (any, error) {
	return PgReplReplica.Run(context.Background(), e, json.RawMessage(body))
}

const replicaBody = `{"primary":"10.0.0.2","password":"abcdefghijklmnopqrstuvwx"}`

func TestReplicaCopiesThePrimaryKeepsTheOldDataAndHidesThePassword(t *testing.T) {
	e, fs, r := replEnv("f", "0")
	res, err := replicaCall(e, replicaBody)
	if err != nil {
		t.Fatal(err)
	}
	all := r.all()
	if strings.Contains(all, "abcdefghijklmnopqrstuvwx") {
		t.Fatalf("the password is in a command line:\n%s", all)
	}
	for _, want := range []string{"stop -- postgresql.service", "/usr/bin/mv -- /var/lib/postgresql/17/main /var/lib/postgresql/17/main.josjis-old-",
		"/usr/lib/postgresql/17/bin/pg_basebackup -d host=10.0.0.2 port=5432 user=josjis_repl sslmode=require passfile=/etc/postgresql/17/main/josjis-repl.pgpass", "-S josjis_replica -R -w",
		"--property=IPAddressDeny=any", "--property=IPAddressAllow=10.0.0.2", "--property=RestrictAddressFamilies=AF_INET", "start -- postgresql.service"} {
		if !strings.Contains(all, want) {
			t.Errorf("missing %q in:\n%s", want, all)
		}
	}
	if strings.Index(all, "stop --") > strings.Index(all, "pg_basebackup") || strings.Index(all, "pg_basebackup") > strings.LastIndex(all, "start --") {
		t.Fatalf("wrong order:\n%s", all)
	}
	pf := "/etc/postgresql/17/main/josjis-repl.pgpass"
	if string(fs.files[pf]) != "10.0.0.2:5432:replication:josjis_repl:abcdefghijklmnopqrstuvwx\n" || fs.modes[pf] != 0o600 || fs.owner[pf] != [2]int{111, 112} {
		t.Fatalf("password file: %q mode %v owner %v", fs.files[pf], fs.modes[pf], fs.owner[pf])
	}
	if !strings.Contains(res.(map[string]any)["old_data"].(string), "main.josjis-old-") {
		t.Fatalf("result: %v", res)
	}
}

func TestReplicaRefusesAServerWithDataOrBadInput(t *testing.T) {
	e, fs, r := replEnv("f", "2")
	before := snapshotFS(fs)
	if _, err := replicaCall(e, replicaBody); err == nil || !strings.Contains(err.Error(), "already has databases") {
		t.Fatalf("a server with databases must be refused: %v", err)
	}
	if strings.Contains(r.all(), "stop --") || snapshotFS(fs) != before {
		t.Fatal("it touched the server before refusing")
	}
	e, _, _ = replEnv("t", "0")
	if _, err := replicaCall(e, replicaBody); err == nil {
		t.Fatal("a replica must not be rebuilt over itself")
	}
	for _, body := range []string{
		`{"primary":"8.8.8.8","password":"abcdefghijklmnopqrstuvwx"}`,
		`{"primary":"10.0.0.2","password":"short"}`,
		`{"primary":"10.0.0.2","password":"abcdefghijklmnopqrstuvw'; DROP"}`,
		`{"primary":"10.0.0.2","password":"abcdefghijklmnopqrstuvwx","force":true}`,
	} {
		e, fs, r := replEnv("f", "0")
		before := snapshotFS(fs)
		if _, err := replicaCall(e, body); err == nil || len(r.calls) != 0 || snapshotFS(fs) != before {
			t.Errorf("%s: err=%v calls=%v", body, err, r.calls)
		}
	}
}

func TestReplicaPutsTheOldDataBackWhenTheCopyFails(t *testing.T) {
	e, fs, r := replEnv("f", "0")
	r.failOn = "pg_basebackup"
	if _, err := replicaCall(e, replicaBody); err == nil {
		t.Fatal("no error")
	}
	all := r.all()
	if !strings.Contains(all, "/usr/bin/rm -rf -- /var/lib/postgresql/17/main") || !strings.Contains(all, "/usr/bin/mv -- /var/lib/postgresql/17/main.josjis-old-") || !strings.HasSuffix(strings.TrimSpace(all), "start -- postgresql.service") {
		t.Fatalf("the old data was not put back:\n%s", all)
	}
	if _, ok := fs.files["/etc/postgresql/17/main/josjis-repl.pgpass"]; ok {
		t.Fatal("the password file was left behind")
	}
}

func TestPromoteOnlyOnAReplicaAndStatusReadsBothRoles(t *testing.T) {
	e, _, r := replEnv("f", "0")
	if _, err := PgReplPromote.Run(context.Background(), e, json.RawMessage(`{}`)); err == nil {
		t.Fatal("a primary must not be promoted")
	}
	e, _, r = replEnv("t", "0")
	if _, err := PgReplPromote.Run(context.Background(), e, json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	if r.recovery != "f" {
		t.Fatal("still in recovery")
	}

	e, fs, r := replEnv("t", "0")
	r.rows["receiver"] = "streaming|10.0.0.2|3|2048\n"
	res, _ := PgReplStatus.Run(context.Background(), e, json.RawMessage(`{}`))
	m := res.(map[string]any)
	if m["role"] != "replica" || m["receiver"] != "streaming" || m["last_change_seconds"] != 3 || m["backlog_bytes"] != int64(2048) || m["primary"] != "10.0.0.2" {
		t.Fatalf("replica status: %v", m)
	}
	e, fs, r = replEnv("f", "0")
	res, _ = PgReplStatus.Run(context.Background(), e, json.RawMessage(`{}`))
	if res.(map[string]any)["role"] != "standalone" {
		t.Fatalf("status: %v", res)
	}
	fs.files["/etc/postgresql/17/main/conf.d/98-josjis-replication.conf"] = []byte("x")
	r.rows["repl"] = "10.0.0.3|streaming|1024\n"
	res, _ = PgReplStatus.Run(context.Background(), e, json.RawMessage(`{}`))
	m = res.(map[string]any)
	reps, _ := m["replicas"].([]map[string]any)
	if m["role"] != "primary" || len(reps) != 1 || reps[0]["lag_bytes"] != int64(1024) {
		t.Fatalf("primary status: %v", m)
	}
}

func TestDisableRemovesTheAccessAndOnlyWhereItWasSetUp(t *testing.T) {
	e, fs, _ := replEnv("f", "0")
	if _, err := PgReplDisable.Run(context.Background(), e, json.RawMessage(`{}`)); err == nil {
		t.Fatal("nothing to disable")
	}
	if _, err := primaryCall(e, primaryBody); err != nil {
		t.Fatal(err)
	}
	if _, err := PgReplDisable.Run(context.Background(), e, json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	if string(fs.files["/etc/postgresql/17/main/pg_hba.conf"]) != hbaBase {
		t.Fatalf("pg_hba.conf:\n%s", fs.files["/etc/postgresql/17/main/pg_hba.conf"])
	}
	if _, ok := fs.files["/etc/postgresql/17/main/conf.d/98-josjis-replication.conf"]; ok {
		t.Fatal("settings were left behind")
	}
}

func TestProbeOnlyDialsPostgresPortOnAPrivateAddress(t *testing.T) {
	var dialed []string
	old := replDial
	defer func() { replDial = old }()
	replDial = func(ctx context.Context, env *Env, addr string) error {
		dialed = append(dialed, addr)
		if strings.HasPrefix(addr, "10.0.0.9") {
			return &net.OpError{Op: "dial", Err: syscall.ECONNREFUSED}
		}
		return nil
	}
	e, _, _ := replEnv("t", "0")
	for _, b := range []string{`{}`, `{"addr":"8.8.8.8"}`, `{"addr":"example.com"}`, `{"addr":"10.0.0.2:22"}`, `{"addr":"010.0.0.2"}`, `{"addr":"::1"}`, `{"addr":"10.0.0.2","port":22}`, `{"addr":"169.254.169.254"}`} {
		if _, err := PgReplProbe.Run(context.Background(), e, json.RawMessage(b)); err == nil {
			t.Errorf("accepted %s", b)
		}
	}
	if len(dialed) != 0 {
		t.Fatalf("dialed %v", dialed)
	}
	res, err := PgReplProbe.Run(context.Background(), e, json.RawMessage(`{"addr":"10.0.0.2"}`))
	if err != nil || res.(map[string]any)["reachable"] != true || dialed[0] != "10.0.0.2:5432" {
		t.Fatalf("%v %v %v", res, err, dialed)
	}
	res, _ = PgReplProbe.Run(context.Background(), e, json.RawMessage(`{"addr":"10.0.0.9"}`))
	if m := res.(map[string]any); m["reachable"] != false || m["reason"] != "refused" {
		t.Fatalf("%v", m)
	}
	if PgReplProbe.Sensitive || PgReplProbe.MinRole != RoleOperator {
		t.Fatal("the probe is a read")
	}
}

func TestFencedPromoteRefusesWhileTheOldPrimaryAnswers(t *testing.T) {
	old := replDial
	defer func() { replDial = old }()
	answers := true
	replDial = func(ctx context.Context, env *Env, addr string) error {
		if answers {
			return nil
		}
		return &net.OpError{Op: "dial", Err: syscall.ECONNREFUSED}
	}
	e, _, r := replEnv("t", "0")
	r.rows["conninfo"] = "user=josjis_repl passfile=/x host=10.0.0.2 port=5432 sslmode=require"
	if _, err := PgReplPromote.Run(context.Background(), e, json.RawMessage(`{"fence":true}`)); err == nil || !strings.Contains(err.Error(), "still answers") {
		t.Fatalf("%v", err)
	}
	if r.recovery != "t" || strings.Contains(r.all(), "pg_promote") {
		t.Fatal("promoted while the old primary answered")
	}
	// Without a readable primary there is nothing to check against: refuse, do not guess.
	r.rows["conninfo"] = ""
	answers = false
	if _, err := PgReplPromote.Run(context.Background(), e, json.RawMessage(`{"fence":true}`)); err == nil {
		t.Fatal("promoted without knowing the primary")
	}
	// A public address in the settings is not dialed.
	r.rows["conninfo"] = "host=8.8.8.8 port=5432"
	if _, err := PgReplPromote.Run(context.Background(), e, json.RawMessage(`{"fence":true}`)); err == nil {
		t.Fatal("a public primary was probed")
	}
	r.rows["conninfo"] = "user=x host=10.0.0.2 port=5432"
	if _, err := PgReplPromote.Run(context.Background(), e, json.RawMessage(`{"fence":true}`)); err != nil || r.recovery != "f" {
		t.Fatalf("%v", err)
	}
	if _, err := PgReplPromote.Run(context.Background(), e, json.RawMessage(`{"fence":"yes"}`)); err == nil {
		t.Fatal("a bad flag was accepted")
	}
}
