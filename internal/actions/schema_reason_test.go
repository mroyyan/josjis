package actions

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
)

// A failed schema-only push says why the database refused it, in a short and
// safe form (found on a real server: PostgreSQL's "column ... contains null
// values" was only in the agent's journal).

func TestDBErrorTextKeepsOnlyTheDatabasesShortReason(t *testing.T) {
	const pass = "S3cretPass.word-123"
	for _, c := range []struct {
		engine, stderr, want string
	}{
		{"postgresql", "psql:<stdin>:3: ERROR:  column \"code\" of relation \"accounts\" contains null values\n",
			`column "code" of relation "accounts" contains null values`},
		// DETAIL, LINE, CONTEXT and HINT lines quote rows and statements: never shown.
		{"postgresql", "psql:/var/lib/josjis-agent/x.sql:9: ERROR:  could not create unique index \"accounts_email_key\"\nDETAIL:  Key (email)=(alice@example.com) is duplicated.\nCONTEXT: SQL statement\nLINE 1: ALTER TABLE ...\n",
			`could not create unique index "accounts_email_key"`},
		{"postgresql", "ERROR:  invalid input syntax for type integer: \"hello world\"\n",
			`invalid input syntax for type integer: "..."`},
		{"postgresql", "WARNING:  something\nNOTICE: x\n", ""},
		{"postgresql", "", ""},
		{"mariadb", "ERROR 1062 (23000) at line 2: Duplicate entry 'alice@example.com' for key 'email'\n",
			`Duplicate entry '...' for key 'email' (error 1062)`},
		{"mariadb", "ERROR 1138 (22004) at line 1: Invalid use of NULL value\n", "Invalid use of NULL value (error 1138)"},
		{"mariadb", "ERROR 1045 (28000): Access denied for user 'jjimp_0123456789ab'@'localhost' (using password: YES)\n",
			"Access denied for user 'jjimp_0123456789ab'@'localhost' (using password: YES) (error 1045)"},
		{"mariadb", "mariadb: [Warning] something\n", ""},
		// The load's password is taken out wherever it appears, quoted or not.
		{"postgresql", "ERROR:  password " + pass + " and '" + pass + "'\n", "password ... and '...'"},
		{"mariadb", "ERROR 1064 (42000) at line 1: near " + pass + " at line 1\n", "near ... at line 1 (error 1064)"},
		// Control characters and other bytes are dropped; spaces are collapsed.
		{"postgresql", "ERROR:  bad\x1b[31m\ttable\u00e9 \x00x\n", "bad[31mtable x"},
	} {
		if got := dbErrorText(c.engine, []byte(c.stderr), pass); got != c.want {
			t.Errorf("%s %q:\n got %q\nwant %q", c.engine, c.stderr, got, c.want)
		}
	}
	long := dbErrorText("postgresql", []byte("ERROR:  "+strings.Repeat("a", 1000)+"\n"))
	if len(long) != dbReasonMax+3 || !strings.HasSuffix(long, "...") {
		t.Errorf("long: %d %q", len(long), long)
	}
}

// The real runner hands a failed program's standard error to the caller, and
// only through the error's type: the error's text is unchanged.
func TestRunPipeKeepsTheStandardErrorOfAFailedProgram(t *testing.T) {
	err := SystemRunner{}.RunPipe(context.Background(), tarBinary, strings.NewReader("not a tar archive"), "--extract", "--file", "-", "-C", t.TempDir())
	var pf *pipeFailure
	if !errors.As(err, &pf) || !strings.Contains(string(pf.stderr), "tar") || strings.Contains(err.Error(), "tar:") {
		t.Fatalf("%v %q", err, pf)
	}
}

// failedLoad is what the real runner returns when the client exits with an error.
func failedLoad(stderr string) error {
	return &pipeFailure{err: errors.New("exit status 3"), stderr: []byte(stderr)}
}

// importSecret is the password of the running load, read from its root-only file.
func importSecret(t *testing.T, e *Env) string {
	t.Helper()
	names, _ := e.Files.ReadDir(dbImportDir)
	for _, n := range names {
		b, _ := e.Files.ReadFile(dbImportDir + "/" + n)
		for _, l := range strings.Split(string(b), "\n") {
			for _, p := range []string{"PGPASSWORD=", "password="} {
				if v, ok := strings.CutPrefix(l, p); ok && v != "" {
					return v
				}
			}
		}
	}
	t.Fatal("no password file during the load")
	return ""
}

func TestAFailedSchemaPushOfPostgreSQLSaysWhy(t *testing.T) {
	w := pgStagedWorld(t)
	sr := schemaWorld(t, w)
	sr.pgCat["pgdb"], sr.pgCat[stageDBName(sStg)] = pgLiveCat(t), pgStagingCat(t)
	sr.pgNew = "CREATE TABLE public.invoices (\n    id integer NOT NULL,\n    account_id integer\n);\n"
	tok := planOf(t, w)["token"].(string)
	before := dbCopy(w.r.pg["pgdb"])
	var secret string
	sr.failLoad = func() error {
		secret = importSecret(t, w.e)
		return failedLoad("psql:<stdin>:4: ERROR:  check constraint \"accounts_name_check\" of relation \"accounts\" is violated by some row " + secret + "\n" +
			"DETAIL:  Failing row contains (7, 'the secret row').\n")
	}
	_, err := w.call(SitePush, pushBody(w, map[string]any{"database": "schema", "schema_token": tok}))
	if err == nil || secret == "" {
		t.Fatal("the push did not fail")
	}
	msg := err.Error()
	for _, want := range []string{"the structure of the live database could not be changed; the database said: check constraint \"accounts_name_check\" of relation \"accounts\" is violated by some row ...", "put back"} {
		if !strings.Contains(msg, want) {
			t.Errorf("lacks %q: %s", want, msg)
		}
	}
	for _, never := range []string{secret, "secret row", "DETAIL", "psql:", "<stdin>"} {
		if strings.Contains(msg, never) {
			t.Errorf("shows %q: %s", never, msg)
		}
	}
	if !sameMap(w.r.pg["pgdb"], before) {
		t.Errorf("live: %v", w.r.pg["pgdb"])
	}
}

func TestAFailedSchemaPushOfMariaDBSaysWhy(t *testing.T) {
	w, _ := stagedWorld(t, "php")
	sr := schemaWorld(t, w)
	tok := planOf(t, w)["token"].(string)
	before := snapshotLive(t, w)
	var secret string
	sr.failLoad = func() error {
		secret = importSecret(t, w.e)
		return failedLoad("ERROR 1062 (23000) at line 3: Duplicate entry 'bob@example.com' for key 'email' " + secret + "\n")
	}
	_, err := w.call(SitePush, pushBody(w, map[string]any{"database": "schema", "schema_token": tok}))
	if err == nil || secret == "" {
		t.Fatal("the push did not fail")
	}
	if msg := err.Error(); !strings.Contains(msg, "the database said: Duplicate entry '...' for key 'email' ... (error 1062)") ||
		strings.Contains(msg, "bob@") || strings.Contains(msg, secret) {
		t.Errorf("%s", msg)
	}
	if !before.same(snapshotLive(t, w)) {
		t.Error("live was not put back")
	}
}

// A load that is not the plan's own statements (a whole copy, a restore) still
// says only the general reason: its rows could be in the database's words.
func TestOtherLoadsDoNotPassTheDatabasesWordsOn(t *testing.T) {
	err := &loadFailed{err: errors.New("exit status 1"), reason: "Duplicate entry 'x' for key 'y'"}
	if e := dumpError(err, "the staging database could not be loaded into the live one"); strings.Contains(e.Message, "Duplicate") {
		t.Fatal(e.Message)
	}
	if e := schemaLoadError(errors.New("exit status 1"), "fallback"); e.Message != "fallback" {
		t.Fatal(e.Message)
	}
	// A guard refusal keeps its own words.
	if e := schemaLoadError(&dumpRefused{why: "it holds to program"}, "fallback"); !strings.Contains(e.Message, "to program") {
		t.Fatal(e.Message)
	}
}

func TestSchemaPlanRefusesANewNotNullColumnWithoutADefault(t *testing.T) {
	live, _ := parsePGCatalog([]byte(pgLiveCat(t)))
	s, err := parsePGCatalog([]byte(pgStagingCat(t, [9]string{"public", "accounts", "code", "text", "t", "", "", "", ""})))
	if err != nil {
		t.Fatal(err)
	}
	cols, _, _, refused := schemaDiff(s, live)
	r := strings.Join(refused, "\n")
	if !strings.Contains(r, "column public.accounts.code cannot be added: it is NOT NULL with no default") || !strings.Contains(r, "empty table") {
		t.Errorf("%v", refused)
	}
	for _, c := range cols {
		if c.Name == "code" {
			t.Error("planned anyway")
		}
	}
	// With a default, or nullable, it is added; a NOT NULL column of a new table comes whole.
	for _, col := range [][9]string{
		{"public", "accounts", "code", "text", "t", "'x'::text", "", "", ""},
		{"public", "accounts", "code", "text", "f", "", "", "", ""},
		{"public", "invoices", "code", "text", "t", "", "", "", ""},
	} {
		s, _ := parsePGCatalog([]byte(pgStagingCat(t, col)))
		if _, _, _, refused := schemaDiff(s, live); len(refused) != 0 {
			t.Errorf("%v: %v", col, refused)
		}
	}
}

// The loader returns loadFailed only around a client failure, never around a guard refusal.
func TestTheLoaderCarriesTheReasonOfAFailedClient(t *testing.T) {
	d := &dbImport{engine: "postgresql", db: "pgdb", user: "jjimp_0123456789ab", secret: "pw-1234567890"}
	err := d.load(context.Background(), loadPipeFunc(func(in io.Reader) error {
		_, _ = io.Copy(io.Discard, in)
		return failedLoad("ERROR:  relation \"t\" already exists pw-1234567890\n")
	}), strings.NewReader("CREATE TABLE t (a int);\n"))
	var lf *loadFailed
	if !errors.As(err, &lf) || lf.reason != `relation "t" already exists ...` {
		t.Fatalf("%v %+v", err, lf)
	}
}

type loadPipeFunc func(in io.Reader) error

func (f loadPipeFunc) RunPipe(ctx context.Context, bin string, in io.Reader, args ...string) error {
	return f(in)
}

func TestDBErrorTextNeverShowsRowValues(t *testing.T) {
	cases := []struct{ engine, in, want string }{
		{"mariadb", "ERROR 1062 (23000) at line 1: Duplicate entry 'alice@example.com' for key 'users.email'", "alice"},
		{"mariadb", "ERROR 1366 (22007) at line 1: Incorrect integer value: 'secret-abc' for column `d`.`t`.`n` at row 1", "secret-abc"},
		{"postgresql", "psql:x:1: ERROR:  invalid input syntax for type integer: \"hunter2\"", "hunter2"},
	}
	for _, c := range cases {
		got := dbErrorText(c.engine, []byte(c.in))
		if strings.Contains(got, c.want) {
			t.Errorf("%s: %q still shows the row value in %q", c.engine, c.want, got)
		}
		if got == "" {
			t.Errorf("%s: no reason kept for %q", c.engine, c.in)
		}
	}
}
