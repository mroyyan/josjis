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

// dbLoad reads SQL into a database, in a session that can reach that database
// only and never as a superuser (dbimport.go): for PostgreSQL the session runs
// as the database's own role, so everything that is created belongs to it, and
// the load is one transaction. pass is the database's own password when the
// caller knows it.
func dbLoad(ctx context.Context, env *Env, pr PipeRunner, engine, name string, rd io.Reader, pass string) error {
	return importDump(ctx, env, pr, engine, name, rd, pass)
}

// dbCopyData dumps one database into another. pass is the target's own
// password when the caller knows it.
func dbCopyData(ctx context.Context, env *Env, sr StreamRunner, pr PipeRunner, engine, from, to, pass string) error {
	imp, err := newDBImport(ctx, env, engine, to, pass)
	if imp != nil {
		defer imp.close(ctx)
	}
	if err != nil {
		return err
	}
	return pipeDump(func(w io.Writer) error { return dbDump(ctx, sr, engine, from, w) }, func(rd io.Reader) error { return imp.load(ctx, pr, rd) })
}

// pipeDump runs a dump into a load and waits for both.
func pipeDump(dump func(io.Writer) error, load func(io.Reader) error) error {
	rd, wr := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := dump(wr)
		wr.CloseWithError(err)
		done <- err
	}()
	err := load(rd)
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
	return dbLoad(ctx, env, pr, engine, name, rd, "")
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
