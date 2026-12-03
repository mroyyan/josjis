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

// importDump loads rd into the database db. own is the password of the
// database's own account when the caller knows it ("" when not).
func importDump(ctx context.Context, env *Env, pr PipeRunner, engine, db string, rd io.Reader, own string) error {
	if !sqlTableRe.MatchString(db) || reservedDBNames[db] {
		return invalid("that database cannot be loaded")
	}
	if err := env.Files.MkdirAll(dbImportDir, 0o700); err != nil {
		return errors.New("the import folder could not be made")
	}
	if engine == "postgresql" {
		return importPostgres(ctx, env, pr, db, rd)
	}
	return importMariaDB(ctx, env, pr, db, rd, own)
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

func importMariaDB(ctx context.Context, env *Env, pr PipeRunner, db string, rd io.Reader, own string) error {
	user, pass, definer := db, own, "`"+db+"`@`localhost`"
	if !optionSafePassword.MatchString(own) {
		var err error
		if user, pass, err = tempDBUser(); err != nil {
			return err
		}
		definer = ""
		if err := runSQL(ctx, env, "mariadb", "CREATE USER '"+user+"'@'localhost' IDENTIFIED BY '"+pass+"'; "+
			"GRANT ALL PRIVILEGES ON `"+db+"`.* TO '"+user+"'@'localhost';"); err != nil {
			dropTempMariaDBUser(ctx, env, user)
			return errors.New("the import account could not be made")
		}
		defer dropTempMariaDBUser(ctx, env, user)
	}
	cnf := dbImportDir + "/" + user + ".cnf"
	if err := env.Files.WriteAtomic(cnf, []byte("[client]\nuser="+user+"\npassword="+pass+"\n"), 0o600); err != nil {
		return errors.New("the import account could not be written down")
	}
	defer func() { _ = env.Files.Remove(cnf) }()
	// --defaults-extra-file must come first; --user on the command line wins
	// over any option file, so the load can never sign in as anyone else.
	args := []string{"--defaults-extra-file=" + cnf, "--user=" + user, "--binary-mode", "--local-infile=0"}
	if mariadbSandbox(ctx, env) {
		args = append(args, "--sandbox")
	}
	args = append(args, db)
	g := newSQLGuard(rd, "mariadb", db, definer)
	err := pr.RunPipe(ctx, mariadbBin, g, args...)
	if gerr := g.Err(); gerr != nil {
		return gerr
	}
	return err
}

func dropTempMariaDBUser(ctx context.Context, env *Env, user string) {
	if !tempDBUserRe.MatchString(user) {
		return
	}
	c, cancel := cleanupCtx(ctx)
	defer cancel()
	_ = runSQL(c, env, "mariadb", "DROP USER IF EXISTS '"+user+"'@'localhost';")
}

// pgImportArgv is the sandboxed unit psql runs in for a load: a dynamic user
// named like the throwaway role (so peer authentication matches it), the
// role's password in a root-only environment file systemd reads, the local
// socket only, nothing of the panel, the agent or the sites in sight.
func pgImportArgv(role, envFile, db string) []string {
	return []string{
		"--quiet", "--pipe", "--wait", "--collect",
		"--property=DynamicUser=yes", "--property=User=" + role,
		"--property=EnvironmentFile=" + envFile,
		"--property=NoNewPrivileges=yes", "--property=ProtectSystem=strict",
		"--property=ProtectHome=yes", "--property=PrivateTmp=yes", "--property=PrivateDevices=yes",
		"--property=RestrictAddressFamilies=AF_UNIX", "--property=CapabilityBoundingSet=",
		"--property=InaccessiblePaths=-/var/www -/var/lib/josjis-agent -/var/lib/josjis -/var/backups/josjis",
		"--property=TimeoutStartSec=2300",
		psqlBin, "-X", "-q", "-v", "ON_ERROR_STOP=1", "--single-transaction", "-U", role, db,
	}
}

func importPostgres(ctx context.Context, env *Env, pr PipeRunner, db string, rd io.Reader) error {
	role, pass, err := tempDBUser()
	if err != nil {
		return err
	}
	now := time.Now()
	if env.Now != nil {
		now = env.Now()
	}
	until := now.UTC().Add(4 * time.Hour).Format("2006-01-02 15:04:05+00")
	if err := runSQL(ctx, env, "postgresql", "CREATE ROLE "+role+" LOGIN NOINHERIT CONNECTION LIMIT 1 PASSWORD '"+pass+"' VALID UNTIL '"+until+"';\n"+
		"GRANT "+db+" TO "+role+";\n"); err != nil {
		dropTempPGRole(ctx, env, role, db)
		return errors.New("the import role could not be made")
	}
	defer dropTempPGRole(ctx, env, role, db)
	envFile := dbImportDir + "/" + role + ".env"
	if err := env.Files.WriteAtomic(envFile, []byte("PGPASSWORD="+pass+"\n"), 0o600); err != nil {
		return errors.New("the import role could not be written down")
	}
	defer func() { _ = env.Files.Remove(envFile) }()
	g := newSQLGuard(rd, "postgresql", db, "")
	in := io.MultiReader(strings.NewReader("SET ROLE "+db+";\n"), g)
	err = pr.RunPipe(ctx, systemdRun, in, pgImportArgv(role, envFile, db)...)
	if gerr := g.Err(); gerr != nil {
		return gerr
	}
	return err
}

// dropTempPGRole hands whatever the throwaway role made to the database's own
// role and drops it. If it cannot be dropped (it made something in another
// database) it can at least no longer sign in.
func dropTempPGRole(ctx context.Context, env *Env, role, db string) {
	if !tempDBUserRe.MatchString(role) {
		return
	}
	c, cancel := cleanupCtx(ctx)
	defer cancel()
	if runSQL(c, env, "postgresql", "\\connect "+db+"\nREASSIGN OWNED BY "+role+" TO "+db+";\nDROP OWNED BY "+role+";\nDROP ROLE IF EXISTS "+role+";\n") != nil {
		_ = runSQL(c, env, "postgresql", "ALTER ROLE "+role+" NOLOGIN;\n")
	}
}
