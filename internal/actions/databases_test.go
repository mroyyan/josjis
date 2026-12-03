package actions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

type sqlRunner struct {
	argv   []string
	stdin  []string
	failOn string // substring of an SQL statement that makes the call fail
}

func (s *sqlRunner) Run(ctx context.Context, bin string, args ...string) ([]byte, error) {
	s.argv = append(s.argv, bin+" "+strings.Join(args, " "))
	return nil, nil
}

func (s *sqlRunner) RunInput(ctx context.Context, bin string, in []byte, args ...string) ([]byte, error) {
	s.argv = append(s.argv, bin+" "+strings.Join(args, " "))
	s.stdin = append(s.stdin, string(in))
	if s.failOn != "" && strings.Contains(string(in), s.failOn) {
		return nil, errors.New("boom")
	}
	return nil, nil
}

func dbEnv() (*Env, *memFS, *sqlRunner) {
	fs, r := newMemFS(), &sqlRunner{}
	e := env(&fakeRunner{})
	e.Run, e.Files = r, fs
	return e, fs, r
}

func dbCall(d *Def, e *Env, body string) (any, error) {
	return d.Run(context.Background(), e, json.RawMessage(body))
}

func TestPasswordsTravelOnStdinNeverInArguments(t *testing.T) {
	for _, engine := range []string{"postgresql", "mariadb"} {
		e, _, r := dbEnv()
		res, err := dbCall(DBCreate, e, fmt.Sprintf(`{"engine":%q,"name":"shop"}`, engine))
		if err != nil {
			t.Fatal(err)
		}
		pass := res.(map[string]string)["password"]
		if len(pass) != 24 {
			t.Fatalf("password %q", pass)
		}
		for _, a := range r.argv {
			if strings.Contains(a, pass) {
				t.Fatalf("%s: password in argv: %s", engine, a)
			}
		}
		if !strings.Contains(strings.Join(r.stdin, "\n"), pass) {
			t.Fatalf("%s: password was never sent", engine)
		}
	}
}

func TestPostgresRunsAsThePostgresUser(t *testing.T) {
	e, _, r := dbEnv()
	if _, err := dbCall(DBCreate, e, `{"engine":"postgresql","name":"api_main"}`); err != nil {
		t.Fatal(err)
	}
	for _, a := range r.argv {
		if !strings.HasPrefix(a, "/usr/bin/systemd-run ") || !strings.Contains(a, "--property=User=postgres") ||
			!strings.Contains(a, "--property=NoNewPrivileges=yes") || !strings.HasSuffix(a, " /usr/bin/psql -X -q -v ON_ERROR_STOP=1") {
			t.Fatalf("argv %q", a)
		}
	}
	if len(r.stdin) != 2 || !strings.HasPrefix(r.stdin[1], "CREATE DATABASE api_main OWNER api_main;") {
		t.Fatalf("stdin %v", r.stdin)
	}
}

func TestHostileDatabaseParamsNeverReachTheDatabase(t *testing.T) {
	bad := []string{
		`{"engine":"postgresql","name":"x; DROP DATABASE y"}`, `{"engine":"postgresql","name":"a'b"}`,
		"{\"engine\":\"mariadb\",\"name\":\"a`b\"}", `{"engine":"mariadb","name":"Shop"}`, `{"engine":"mariadb","name":""}`,
		`{"engine":"mariadb","name":"a"}`, `{"engine":"mariadb","name":"` + strings.Repeat("a", 33) + `"}`,
		`{"engine":"mongo","name":"shop"}`, `{"engine":"MongoDB","name":"shop"}`, `{"engine":"mongodb","name":"local"}`, `{"engine":"mongodb","name":"config"}`,
		`{"engine":"mongodb","name":"admin"}`, `{"engine":"mongodb","name":"a\"b"}`, `{"engine":"mongodb","name":"a.b"}`, `{"engine":"mongodb","name":"a$b"}`,
		`{"engine":"","name":"shop"}`, `{"engine":"postgresql","name":"postgres"}`,
		`{"engine":"mariadb","name":"mysql"}`, `{"engine":"mariadb","name":"information_schema"}`, `{"engine":"mariadb","name":"root"}`,
		`{"engine":"mariadb","name":"shop","confirm":"shop"}`, `{"engine":"mariadb","name":"shop","extra":1}`, `[]`,
		`{"engine":"mariadb","name":"shop"} {}`, `{"engine":"mariadb","name":"-shop"}`, `{"engine":"mariadb","name":"sh op"}`,
	}
	for _, b := range bad {
		e, fs, r := dbEnv()
		if _, err := dbCall(DBCreate, e, b); err == nil {
			t.Errorf("accepted %s", b)
		}
		if len(r.argv) != 0 || len(r.stdin) != 0 || len(fs.files) != 0 {
			t.Errorf("%s had side effects", b)
		}
	}
}

func TestFailedCreateIsRolledBackAndNotRecorded(t *testing.T) {
	e, fs, r := dbEnv()
	r.failOn = "CREATE DATABASE"
	if _, err := dbCall(DBCreate, e, `{"engine":"postgresql","name":"shop"}`); err == nil {
		t.Fatal("expected failure")
	}
	joined := strings.Join(r.stdin, "\n")
	if !strings.Contains(joined, "DROP ROLE IF EXISTS shop;") {
		t.Fatalf("the role was not cleaned up: %v", r.stdin)
	}
	if _, ok := fs.files[databasesJSON]; ok {
		t.Fatal("a failed create was recorded")
	}
}

func TestOnlyPanelCreatedDatabasesCanBeDropped(t *testing.T) {
	e, _, r := dbEnv()
	if _, err := dbCall(DBDrop, e, `{"engine":"postgresql","name":"production","confirm":"production"}`); err == nil {
		t.Fatal("dropped a database the panel did not create")
	}
	if len(r.stdin) != 0 {
		t.Fatalf("statements ran: %v", r.stdin)
	}
	_, _ = dbCall(DBCreate, e, `{"engine":"postgresql","name":"shop"}`)
	r.stdin = nil
	if _, err := dbCall(DBDrop, e, `{"engine":"postgresql","name":"shop"}`); err == nil {
		t.Fatal("dropped without confirmation")
	}
	if _, err := dbCall(DBDrop, e, `{"engine":"postgresql","name":"shop","confirm":"other"}`); err == nil {
		t.Fatal("dropped with the wrong confirmation")
	}
	if len(r.stdin) != 0 {
		t.Fatalf("statements ran without confirmation: %v", r.stdin)
	}
	if _, err := dbCall(DBDrop, e, `{"engine":"postgresql","name":"shop","confirm":"shop"}`); err != nil {
		t.Fatal(err)
	}
	res, _ := dbCall(DBList, e, `{}`)
	if n := len(res.(map[string]any)["databases"].([]DBView)); n != 0 {
		t.Fatalf("%d databases remain", n)
	}
}

func TestDuplicateDatabasesAreRefusedAndListIsRecorded(t *testing.T) {
	e, fs, _ := dbEnv()
	_, _ = dbCall(DBCreate, e, `{"engine":"mariadb","name":"shop"}`)
	if _, err := dbCall(DBCreate, e, `{"engine":"mariadb","name":"shop"}`); err == nil {
		t.Fatal("duplicate accepted")
	}
	if _, err := dbCall(DBCreate, e, `{"engine":"postgresql","name":"shop"}`); err != nil {
		t.Fatalf("same name on another engine: %v", err)
	}
	if strings.Contains(string(fs.files[databasesJSON]), "password") {
		t.Fatal("a password was written to disk")
	}
}

func TestDatabaseRolesAndSensitivity(t *testing.T) {
	for _, d := range []*Def{DBCreate, DBDrop} {
		if d.MinRole != RoleAdmin || !d.Sensitive {
			t.Errorf("%s", d.Name)
		}
	}
	if DBList.MinRole != RoleOperator {
		t.Error("list role")
	}
}

func TestPasswordsAreRandomAndSafeToQuote(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 200; i++ {
		p, err := newPassword()
		if err != nil || len(p) != 24 || strings.ContainsAny(p, "'\"`\\;$ \n") || seen[p] {
			t.Fatalf("bad password %q %v", p, err)
		}
		seen[p] = true
	}
}

func TestChangingAPasswordIsForPanelDatabasesOnlyAndKeepsTheSecretOffTheCommandLine(t *testing.T) {
	for _, engine := range []string{"postgresql", "mariadb"} {
		e, _, r := dbEnv()
		first, err := dbCall(DBCreate, e, fmt.Sprintf(`{"engine":%q,"name":"shop"}`, engine))
		if err != nil {
			t.Fatal(err)
		}
		old := first.(map[string]string)["password"]
		r.argv, r.stdin = nil, nil
		res, err := dbCall(DBPassword, e, fmt.Sprintf(`{"engine":%q,"name":"shop"}`, engine))
		if err != nil {
			t.Fatal(err)
		}
		pass := res.(map[string]string)["password"]
		if len(pass) != 24 || pass == old {
			t.Fatalf("%s: new password %q (old %q)", engine, pass, old)
		}
		for _, a := range r.argv {
			if strings.Contains(a, pass) {
				t.Fatalf("%s: password in argv: %s", engine, a)
			}
		}
		want := "ALTER ROLE shop PASSWORD '" + pass + "';"
		if engine == "mariadb" {
			want = "ALTER USER 'shop'@'localhost' IDENTIFIED BY '" + pass + "';"
		}
		if len(r.stdin) != 1 || r.stdin[0] != want {
			t.Fatalf("%s: sent %q, want %q", engine, r.stdin, want)
		}
		// A database the panel did not make is not touched, and nothing is sent for it.
		r.argv, r.stdin = nil, nil
		for _, body := range []string{
			fmt.Sprintf(`{"engine":%q,"name":"other"}`, engine),
			fmt.Sprintf(`{"engine":%q,"name":"postgres"}`, engine),
			fmt.Sprintf(`{"engine":%q,"name":"shop","confirm":"x"}`, engine),
			`{"engine":"mysql","name":"shop"}`,
			fmt.Sprintf(`{"engine":%q,"name":"sh'op"}`, engine),
		} {
			if _, err := dbCall(DBPassword, e, body); err == nil {
				t.Errorf("accepted %s", body)
			}
		}
		if len(r.stdin) != 0 {
			t.Fatalf("%s: SQL was sent for a refused request: %v", engine, r.stdin)
		}
	}
	// If the engine fails the answer carries no password.
	e, _, r := dbEnv()
	if _, err := dbCall(DBCreate, e, `{"engine":"mariadb","name":"shop"}`); err != nil {
		t.Fatal(err)
	}
	r.failOn = "ALTER USER"
	res, err := dbCall(DBPassword, e, `{"engine":"mariadb","name":"shop"}`)
	if err == nil || res != nil {
		t.Fatalf("a failure must not return a password: %v %v", res, err)
	}
}
