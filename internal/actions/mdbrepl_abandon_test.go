package actions

import (
	"strings"
	"testing"
)

// fakeProc says the host is "sg-vps-01".
const abandonBody = `{"confirm":"sg-vps-01"}`

func TestMariaDBAbandonTurnsAPoisonedReplicaIntoAStandalone(t *testing.T) {
	// The case found on a real server: the SQL thread stopped on a local write,
	// so neither promote nor disable works.
	e, fs, r := promoteEnv(mdbConf(1, "", false, true))
	r.slave["Slave_SQL_Running"] = "No"
	r.slave["Last_SQL_Error"] = "Error 'Duplicate entry' on query"
	fs.files[mdbCertPath], fs.files[mdbKeyPath], fs.files[mdbCAPath] = []byte("c"), []byte("k"), []byte("a")
	if _, err := mdbRun(MdbReplPromote, e, `{"mode":"unknown_lag","accept_unknown_lag":true}`); err == nil {
		t.Fatal("promote worked on a poisoned replica")
	}
	if _, err := mdbRun(MdbReplDisable, e, `{}`); err == nil {
		t.Fatal("disable worked on a replica")
	}
	res, err := mdbRun(MdbReplAbandon, e, abandonBody)
	if err != nil {
		t.Fatal(err)
	}
	if res.(map[string]string)["result"] != "abandoned" {
		t.Fatalf("%v", res)
	}
	sql := r.allSQL()
	for _, want := range []string{"STOP SLAVE;", "RESET SLAVE ALL;", "SET GLOBAL read_only = OFF;"} {
		if !strings.Contains(sql, want) {
			t.Fatalf("missing %q in:\n%s", want, sql)
		}
	}
	// It only acts on this server: nothing but SQL on the local socket and a restart.
	if strings.Contains(sql, "CHANGE MASTER") || strings.Contains(sql, "START SLAVE") {
		t.Fatalf("replication was started:\n%s", sql)
	}
	for _, f := range []string{mdbConfPath, mdbCertPath, mdbKeyPath, mdbCAPath} {
		if fs.files[f] != nil {
			t.Fatalf("%s was left", f)
		}
	}
	if !strings.Contains(r.all(), "restart") {
		t.Fatal("MariaDB was not restarted")
	}
	if r.slave != nil || r.readOnly != "0" {
		t.Fatalf("still a replica or read-only: %v %q", r.slave, r.readOnly)
	}
	// A second time it is not a replica any more.
	if _, err := mdbRun(MdbReplAbandon, e, abandonBody); err == nil {
		t.Fatal("abandoned a server that is not a replica")
	}
}

func TestMariaDBAbandonNeedsTheTypedNameAndNeverTouchesAPrimary(t *testing.T) {
	for _, body := range []string{`{}`, `{"confirm":""}`, `{"confirm":"db2"}`, `{"confirm":"sg-vps-01","x":1}`} {
		e, fs, r := promoteEnv(mdbConf(1, "", false, true))
		if _, err := mdbRun(MdbReplAbandon, e, body); err == nil {
			t.Fatalf("%s was accepted", body)
		}
		if strings.Contains(r.allSQL(), "STOP SLAVE") || fs.files[mdbConfPath] == nil || r.slave == nil {
			t.Fatalf("%s changed something", body)
		}
	}
	// A primary (no replica status) is refused, with the right name typed.
	e, fs, r := promoteEnv(mdbConf(1, "10.0.0.2", true, false))
	r.slave = nil
	r.readOnly = "0"
	if _, err := mdbRun(MdbReplAbandon, e, abandonBody); err == nil || !strings.Contains(err.Error(), "primary") {
		t.Fatalf("a primary was abandoned: %v", err)
	}
	if s := r.allSQL(); strings.Contains(s, "STOP SLAVE") || strings.Contains(s, "DROP USER") || fs.files[mdbConfPath] == nil || strings.Contains(r.all(), "restart") {
		t.Fatalf("a primary was touched:\n%s", s)
	}
	// Without replication set up here nothing happens either.
	e, _, r = promoteEnv("")
	if _, err := mdbRun(MdbReplAbandon, e, abandonBody); err == nil || strings.Contains(r.allSQL(), "STOP SLAVE") {
		t.Fatalf("%v", err)
	}
	// MariaDB not answering changes nothing.
	e, _, r = promoteEnv(mdbConf(1, "", false, true))
	r.down = true
	if _, err := mdbRun(MdbReplAbandon, e, abandonBody); err == nil {
		t.Fatal("no answer, no error")
	}
}

func TestMariaDBStatusShowsTheHostNameThatAbandonAsksFor(t *testing.T) {
	e, _, _ := promoteEnv(mdbConf(1, "", false, true))
	res, err := mdbRun(MdbReplStatus, e, `{}`)
	if err != nil || res.(map[string]any)["hostname"] != "sg-vps-01" {
		t.Fatalf("%v %v", res, err)
	}
}

func TestMariaDBAbandonIsAdminSensitiveDestructiveAndNamesOnlyTheHost(t *testing.T) {
	if MdbReplAbandon.MinRole != RoleAdmin || !MdbReplAbandon.Sensitive {
		t.Fatalf("role %v sensitive %v", MdbReplAbandon.MinRole, MdbReplAbandon.Sensitive)
	}
	if permissionDocs["mdbrepl.abandon"].Effect != EffectDestructive {
		t.Fatal("not marked destructive")
	}
	if _, ok := Default().Get("mdbrepl.abandon"); !ok {
		t.Fatal("not registered")
	}
	if got := MdbReplAbandon.Target([]byte(abandonBody)); got != "this replica" {
		t.Fatalf("%q", got)
	}
	if got := MdbReplAbandon.Target([]byte(`nope`)); got != "invalid" {
		t.Fatalf("%q", got)
	}
}
