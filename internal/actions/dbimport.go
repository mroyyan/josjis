package actions

import (
	"bytes"
	"context"
	"errors"
	"io"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Loading SQL that a site, a staging copy or another server could have shaped
// (a copy, a push, a rollback, a restore, a transfer) never happens in a
// session that has more rights than the target database's own account:
//
//   - MariaDB: the client signs in as the database's own user when its
//     password is known (a database that was just made, or WordPress's
//     wp-config.php), otherwise as a throwaway user with every right on that one
//     database and nothing else (no GRANT OPTION, no FILE, no SUPER, no other
//     database); the account goes when the load ends. The client runs with
//     --binary-mode (no client commands but DELIMITER), --local-infile=0 (no
//     reading the agent's files into a table) and --sandbox where the
//     installed client has it. The password is in a root-only option file.
//   - PostgreSQL: psql runs in a throwaway sandboxed unit as a dynamic,
//     unprivileged system user, and signs in over the local socket as a
//     throwaway login role of the same name (peer, or the password from a
//     root-only environment file) that is a member of the database's own role
//     and nothing else; the first statement is SET ROLE to that role, the load
//     is one transaction, and the throwaway role is dropped afterwards (what it
//     may have made is handed to the database's own role first). A function in
//     the dump that resets the role ends up as an ordinary login role, never
//     the superuser, so COPY ... PROGRAM and untrusted languages are refused by
//     the server itself.
//
// On top of that every dump goes through the SQL guard (sqlguard.go).

const dbImportDir = "/var/lib/josjis-agent/dbimport"

var tempDBUserRe = regexp.MustCompile(`^jjimp_[0-9a-f]{12}$`)

// optionSafePassword is a password that can be written into a MariaDB option
// file without changing its meaning: no quotes, comments, spaces, newlines or
// backslashes. Anything else (a hand-edited wp-config.php) uses a throwaway
// user instead.
var optionSafePassword = regexp.MustCompile(`^[A-Za-z0-9._~@%^*+=,:/-]{8,128}$`)

var mariadbCaps struct {
	sync.Mutex
	known, sandbox bool
}

// mariadbSandbox says whether the installed mariadb client takes --sandbox
// (MariaDB 10.5.25, 10.6.18, 10.11.8, 11.0.6, 11.1.5, 11.2.4, 11.4.2 and later).
// It asks once; a failed question is asked again next time.
func mariadbSandbox(ctx context.Context, env *Env) bool {
	mariadbCaps.Lock()
	defer mariadbCaps.Unlock()
	if mariadbCaps.known {
		return mariadbCaps.sandbox
	}
	out, err := env.Run.Run(ctx, mariadbBin, "--no-defaults", "--help")
	if err != nil || len(out) == 0 {
		return false
	}
	mariadbCaps.known = true
	mariadbCaps.sandbox = bytes.Contains(out, []byte("--sandbox"))
	return mariadbCaps.sandbox
}

// dumpError turns a load failure into words: a refusal says why, anything
// else gets the caller's message.
func dumpError(err error, fallback string) *Error {
	var r *dumpRefused
	if errors.As(err, &r) {
		return &Error{Code: CodeFailed, Message: fallback + "; " + r.Error()}
	}
	return &Error{Code: CodeFailed, Message: fallback}
}

// schemaLoadError is dumpError for the statements of a schema-only plan. They
// hold no rows, only the structure the plan showed, so the database's own
// reason (cut down by dbErrorText) is passed on as well.
func schemaLoadError(err error, fallback string) *Error {
	var l *loadFailed
	if errors.As(err, &l) && l.reason != "" {
		return &Error{Code: CodeFailed, Message: fallback + "; the database said: " + l.reason}
	}
	return dumpError(err, fallback)
}

// dbImport is one load being prepared, run and cleaned up. It is prepared
// before a dump starts streaming (preparing runs commands of its own) and
// closed after the dump has ended.
type dbImport struct {
	env     *Env
	engine  string
	db      string
	user    string // the account the load signs in as
	temp    bool   // a throwaway account, dropped by close
	definer string // MariaDB: the only DEFINER the guard lets through
	file    string // the root-only file with the password
	secret  string // that password, never let out in an error's text
	sandbox bool
}

// newDBImport prepares a load into db. own is the password of the database's
// own account when the caller knows it ("" when not).
func newDBImport(ctx context.Context, env *Env, engine, db, own string) (*dbImport, error) {
	if !sqlTableRe.MatchString(db) || reservedDBNames[db] {
		return nil, invalid("that database cannot be loaded")
	}
	if engine != "postgresql" && engine != "mariadb" {
		return nil, invalid("only SQL can be loaded this way")
	}
	if err := env.Files.MkdirAll(dbImportDir, 0o700); err != nil {
		return nil, errors.New("the import folder could not be made")
	}
	d := &dbImport{env: env, engine: engine, db: db}
	if engine == "postgresql" {
		return d, d.preparePostgres(ctx)
	}
	return d, d.prepareMariaDB(ctx, own)
}

// importDump loads rd into the database db (see newDBImport).
func importDump(ctx context.Context, env *Env, pr PipeRunner, engine, db string, rd io.Reader, own string) error {
	d, err := newDBImport(ctx, env, engine, db, own)
	if d != nil {
		defer d.close(ctx)
	}
	if err != nil {
		return err
	}
	return d.load(ctx, pr, rd)
}

func tempDBUser() (string, string, error) {
	h, err := randomHex(6)
	if err != nil {
		return "", "", err
	}
	pass, err := newPassword()
	if err != nil {
		return "", "", err
	}
	return "jjimp_" + h, pass, nil
}

// cleanupCtx keeps the clean-up running when the load's own time ran out.
func cleanupCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), 90*time.Second)
}

func (d *dbImport) prepareMariaDB(ctx context.Context, own string) error {
	user, pass := d.db, own
	d.definer = "`" + d.db + "`@`localhost`"
	if !optionSafePassword.MatchString(own) {
		var err error
		if user, pass, err = tempDBUser(); err != nil {
			return err
		}
		d.user, d.temp, d.definer = user, true, ""
		if err := runSQL(ctx, d.env, "mariadb", "CREATE USER '"+user+"'@'localhost' IDENTIFIED BY '"+pass+"'; "+
			"GRANT ALL PRIVILEGES ON `"+d.db+"`.* TO '"+user+"'@'localhost';"); err != nil {
			return errors.New("the import account could not be made")
		}
	}
	d.user, d.secret = user, pass
	d.file = dbImportDir + "/" + user + ".cnf"
	if err := d.env.Files.WriteAtomic(d.file, []byte("[client]\nuser="+user+"\npassword="+pass+"\n"), 0o600); err != nil {
		return errors.New("the import account could not be written down")
	}
	d.sandbox = mariadbSandbox(ctx, d.env)
	return nil
}

func (d *dbImport) preparePostgres(ctx context.Context) error {
	role, pass, err := tempDBUser()
	if err != nil {
		return err
	}
	d.user, d.temp, d.secret = role, true, pass
	now := time.Now()
	if d.env.Now != nil {
		now = d.env.Now()
	}
	until := now.UTC().Add(4 * time.Hour).Format("2006-01-02 15:04:05+00")
	if err := runSQL(ctx, d.env, "postgresql", "CREATE ROLE "+role+" LOGIN NOINHERIT CONNECTION LIMIT 1 PASSWORD '"+pass+"' VALID UNTIL '"+until+"';\n"+
		"GRANT "+d.db+" TO "+role+";\n"); err != nil {
		return errors.New("the import role could not be made")
	}
	d.file = dbImportDir + "/" + role + ".env"
	if err := d.env.Files.WriteAtomic(d.file, []byte("PGPASSWORD="+pass+"\n"), 0o600); err != nil {
		return errors.New("the import role could not be written down")
	}
	return nil
}

// load runs the client once over rd, through the SQL guard. It runs nothing
// else, so it can read a dump that another goroutine is still writing.
func (d *dbImport) load(ctx context.Context, pr PipeRunner, rd io.Reader) error {
	var err error
	var g *sqlGuard
	if d.engine == "postgresql" {
		g = newSQLGuard(rd, "postgresql", d.db, "")
		in := io.MultiReader(strings.NewReader("SET ROLE "+d.db+";\n"), g)
		err = pr.RunPipe(ctx, systemdRun, in, pgImportArgv(d.user, d.file, d.db)...)
	} else {
		// --defaults-extra-file must come first; --user on the command line
		// wins over any option file, so the load never signs in as anyone else.
		args := []string{"--defaults-extra-file=" + d.file, "--user=" + d.user, "--binary-mode", "--local-infile=0"}
		if d.sandbox {
			args = append(args, "--sandbox")
		}
		args = append(args, d.db)
		g = newSQLGuard(rd, "mariadb", d.db, d.definer)
		err = pr.RunPipe(ctx, mariadbBin, g, args...)
	}
	if gerr := g.Err(); gerr != nil {
		return gerr
	}
	if err != nil {
		var pf *pipeFailure
		if errors.As(err, &pf) {
			return &loadFailed{err: err, reason: dbErrorText(d.engine, pf.stderr, d.secret)}
		}
	}
	return err
}

// loadFailed is a load the database refused, with the database's own reason
// in a short, safe form (dbErrorText). Its text is the error alone; only a
// caller whose statements hold no rows (the schema-only push) shows the reason.
type loadFailed struct {
	err    error
	reason string
}

func (l *loadFailed) Error() string { return l.err.Error() }
func (l *loadFailed) Unwrap() error { return l.err }

const dbReasonMax = 160

var (
	mariaErrRe  = regexp.MustCompile(`^ERROR ([0-9]{1,5}) \(([0-9A-Z]{5})\)(?: at line [0-9]+)?: (.*)$`)
	quotedRe    = regexp.MustCompile(`'[^']*'|"[^"]*"`)
	plainNameRe = regexp.MustCompile(`^[A-Za-z0-9_$.]{1,64}$`)
)

// dbErrorText is the reason a database client gave for a failed load, from
// its standard error, made safe to show: only the first ERROR line (never the
// DETAIL, LINE or CONTEXT lines, which quote rows and statements), without
// psql's file and line prefix, with the load's password taken out, every
// quoted text that is not a plain name (a value of a row) replaced by "...",
// printable ASCII only and at most dbReasonMax characters. "" when there is
// no such line.
// rowValueRe finds a quoted value that follows the words a database uses for
// row data: "entry", "value" or a colon.
var rowValueRe = regexp.MustCompile(`(?i)((?:\bentry|\bvalue:?|:)\s+)(['"])[^'"]*['"]`)

func dbErrorText(engine string, stderr []byte, secrets ...string) string {
	line := ""
	text := strings.ReplaceAll(string(redact(stderr, secrets...)), "…", "...")
	for _, l := range strings.Split(text, "\n") {
		l = strings.TrimRight(l, "\r")
		if engine == "postgresql" {
			if i := strings.Index(l, "ERROR:"); i >= 0 {
				line = l[i+len("ERROR:"):]
				break
			}
			continue
		}
		if m := mariaErrRe.FindStringSubmatch(l); m != nil {
			line = m[3] + " (error " + m[1] + ")"
			break
		}
	}
	line = strings.Map(func(r rune) rune {
		if r < 0x20 || r > 0x7e {
			return -1
		}
		return r
	}, line)
	// A value from a row is data, not a name: "Duplicate entry 'alice'", "Incorrect
	// integer value: 'abc'", `invalid input syntax for type integer: "abc"`.
	line = rowValueRe.ReplaceAllString(line, "${1}${2}...${2}")
	line = quotedRe.ReplaceAllStringFunc(line, func(q string) string {
		if plainNameRe.MatchString(q[1 : len(q)-1]) {
			return q
		}
		return q[:1] + "..." + q[:1]
	})
	line = strings.Join(strings.Fields(line), " ")
	if len(line) > dbReasonMax {
		line = line[:dbReasonMax] + "..."
	}
	return line
}

// close removes the password file and the throwaway account.
func (d *dbImport) close(ctx context.Context) {
	if d.file != "" {
		_ = d.env.Files.Remove(d.file)
	}
	if !d.temp || !tempDBUserRe.MatchString(d.user) {
		return
	}
	c, cancel := cleanupCtx(ctx)
	defer cancel()
	if d.engine == "postgresql" {
		// What the throwaway role made goes to the database's own role; if it
		// cannot be dropped (it made something elsewhere) it can no longer sign in.
		if runSQL(c, d.env, "postgresql", "\\connect "+d.db+"\nREASSIGN OWNED BY "+d.user+" TO "+d.db+";\nDROP OWNED BY "+d.user+";\nDROP ROLE IF EXISTS "+d.user+";\n") != nil {
			_ = runSQL(c, d.env, "postgresql", "ALTER ROLE "+d.user+" NOLOGIN;\n")
		}
		return
	}
	_ = runSQL(c, d.env, "mariadb", "DROP USER IF EXISTS '"+d.user+"'@'localhost';")
}

// pgImportArgv is the sandboxed unit psql runs in for a load: a dynamic user
// named like the throwaway role, the role's password in a root-only
// environment file systemd reads, and a password (scram) login over the
// loopback address only: a dynamic user has no name that peer authentication on
// the unix socket could match (found on a real server). Nothing of the panel,
// the agent or the sites is in sight, and no other address can be reached.
func pgImportArgv(role, envFile, db string) []string {
	return []string{
		"--quiet", "--pipe", "--wait", "--collect",
		"--property=DynamicUser=yes", "--property=User=" + role,
		"--property=EnvironmentFile=" + envFile,
		"--property=NoNewPrivileges=yes", "--property=ProtectSystem=strict",
		"--property=ProtectHome=yes", "--property=PrivateTmp=yes", "--property=PrivateDevices=yes",
		"--property=RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6", "--property=IPAddressDeny=any", "--property=IPAddressAllow=localhost",
		"--property=CapabilityBoundingSet=",
		"--property=InaccessiblePaths=-/var/www -/var/lib/josjis-agent -/var/lib/josjis -/var/backups/josjis",
		"--property=TimeoutStartSec=2300",
		psqlBin, "-X", "-q", "-v", "ON_ERROR_STOP=1", "--single-transaction", "-h", "127.0.0.1", "-U", role, db,
	}
}
