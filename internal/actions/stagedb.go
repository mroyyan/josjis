package actions

import (
	"context"
	"io"
	"strings"
)

// The database side of staging (stage.go, stagepush.go): a dump of one database
// piped into another, a database emptied before it is filled, and a backup put
// back. Nothing here takes a command line from a client: the names are panel
// databases (checked against the list) in the form the panel itself creates, and
// every password travels on standard input, never in an argument.

// dbDump streams a logical dump of a database to w. MariaDB: tables and data,
// no triggers and no routines. PostgreSQL: pg_dump as the postgres user in a
// sandboxed unit, without owners or grants (the load makes the target's own
// role the owner).
func dbDump(ctx context.Context, sr StreamRunner, engine, name string, w io.Writer) error {
	if engine == "mariadb" {
		return sr.RunStream(ctx, mariadbDump, w, "--single-transaction", "--quick", "--skip-triggers", name)
	}
	return sr.RunStream(ctx, systemdRun, w, pgSandbox("--property=RestrictAddressFamilies=AF_UNIX", "--property=TimeoutStartSec=2300",
		pgDump, "--no-owner", "--no-acl", name)...)
}

// dbLoad reads SQL into a database. For PostgreSQL the first statement makes the
// session run as the database's own role, so everything that is created belongs
// to it, and the load is one transaction. A backup of a MariaDB database names
// its database itself, so it is loaded with no default one.
func dbLoad(ctx context.Context, pr PipeRunner, engine, name string, rd io.Reader, backup bool) error {
	if engine == "mariadb" {
		if backup {
			return pr.RunPipe(ctx, mariadbBin, rd, "--binary-mode")
		}
		return pr.RunPipe(ctx, mariadbBin, rd, "--binary-mode", name)
	}
	in := io.MultiReader(strings.NewReader("SET ROLE "+name+";\n"), rd)
	return pr.RunPipe(ctx, systemdRun, in, pgSandbox("--property=RestrictAddressFamilies=AF_UNIX", "--property=TimeoutStartSec=2300",
		psqlBin, "-X", "-q", "-v", "ON_ERROR_STOP=1", "--single-transaction", name)...)
}

// dbCopyData dumps one database into another.
func dbCopyData(ctx context.Context, sr StreamRunner, pr PipeRunner, engine, from, to string) error {
	rd, wr := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := dbDump(ctx, sr, engine, from, wr)
		wr.CloseWithError(err)
		done <- err
	}()
	err := dbLoad(ctx, pr, engine, to, rd, false)
	_ = rd.Close()
	if cerr := <-done; err == nil {
		err = cerr
	}
	return err
}

// dbWipe removes everything a database holds, so that a dump can take its
// place. MariaDB: every table (a database with views, triggers or routines is
// refused before this is ever called). PostgreSQL: everything its own role owns.
func dbWipe(ctx context.Context, env *Env, engine, name string) error {
	if engine == "postgresql" {
		return runSQL(ctx, env, engine, "\\connect "+name+"\nDROP OWNED BY "+name+";\n")
	}
	objs, err := dbObjects(ctx, env, name)
	if err != nil {
		return err
	}
	if len(objs) == 0 {
		return nil
	}
	var b strings.Builder
	b.WriteString("SET FOREIGN_KEY_CHECKS=0; ")
	for _, o := range objs {
		b.WriteString(o.dropSQL(name) + " ")
	}
	return runSQL(ctx, env, engine, b.String())
}

// dbRestore empties a database and puts a backup of it back.
func dbRestore(ctx context.Context, env *Env, pr PipeRunner, engine, name, backup string) error {
	rd, c, err := openBackup(env, backup)
	if err != nil {
		return err
	}
	defer c.Close()
	if err := dbWipe(ctx, env, engine, name); err != nil {
		return err
	}
	return dbLoad(ctx, pr, engine, name, rd, true)
}

// dbPlainTables refuses a MariaDB database that holds anything but tables: a
// view, trigger or routine carries the database user that made it, and a copy
// or a push would leave objects that run as another account (or a missing one).
func dbPlainTables(ctx context.Context, env *Env, engine, name string) error {
	if engine != "mariadb" {
		return nil
	}
	objs, err := dbObjects(ctx, env, name)
	if err != nil {
		if e, ok := err.(*Error); ok {
			return e
		}
		return &Error{Code: CodeFailed, Message: "the tables of " + name + " could not be listed"}
	}
	for _, o := range objs {
		if o.Kind != "TABLE" {
			return invalid("%s has a %s (%s); a copy and a push carry tables and data only, because views, triggers and routines belong to a database user", name, strings.ToLower(o.Kind), o.Name)
		}
	}
	return nil
}
