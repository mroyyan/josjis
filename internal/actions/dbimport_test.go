package actions

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
)

// guardAll runs a dump through the guard and returns what the client would get.
func guardAll(t *testing.T, engine, db, definer, dump string) (string, error) {
	t.Helper()
	g := newSQLGuard(strings.NewReader(dump), engine, db, definer)
	out, err := io.ReadAll(g)
	if err != nil {
		t.Fatal(err)
	}
	return string(out), g.Err()
}

const mariaDumpOK = "/*M!999999\\- enable the sandbox mode */ \n" +
	"-- MariaDB dump 10.19  Distrib 10.11.6-MariaDB, for debian-linux-gnu (x86_64)\n" +
	"--\n-- Host: localhost    Database: wp_shop\n" +
	"/*!40101 SET @OLD_CHARACTER_SET_CLIENT=@@CHARACTER_SET_CLIENT */;\n" +
	"/*!40101 SET NAMES utf8mb4 */;\n" +
	"/*!40103 SET @OLD_TIME_ZONE=@@TIME_ZONE */;\n" +
	"/*!40014 SET @OLD_UNIQUE_CHECKS=@@UNIQUE_CHECKS, UNIQUE_CHECKS=0 */;\n" +
	"/*!40101 SET @OLD_SQL_MODE=@@SQL_MODE, SQL_MODE='NO_AUTO_VALUE_ON_ZERO' */;\n" +
	"/*M!100616 SET @OLD_NOTE_VERBOSITY=@@NOTE_VERBOSITY, NOTE_VERBOSITY=0 */;\n" +
	"CREATE DATABASE /*!32312 IF NOT EXISTS*/ `wp_shop` /*!40100 DEFAULT CHARACTER SET utf8mb4 */;\n" +
	"USE `wp_shop`;\n" +
	"DROP TABLE IF EXISTS `wp_posts`;\n" +
	"/*!40101 SET @saved_cs_client     = @@character_set_client */;\n" +
	"/*!40101 SET character_set_client = utf8 */;\n" +
	"CREATE TABLE `wp_posts` (\n  `ID` bigint(20) unsigned NOT NULL AUTO_INCREMENT,\n  `post_content` longtext NOT NULL,\n  PRIMARY KEY (`ID`)\n) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;\n" +
	"/*!40101 SET character_set_client = @saved_cs_client */;\n" +
	"LOCK TABLES `wp_posts` WRITE;\n/*!40000 ALTER TABLE `wp_posts` DISABLE KEYS */;\n" +
	"INSERT INTO `wp_posts` VALUES (1,'How to GRANT ALL; and \\\\! id\\nUSE mysql; it\\'s fine'),(2,'-- not a comment; DEFINER=`root`@`%` INTO OUTFILE \\'/x\\'');\n" +
	"/*!40000 ALTER TABLE `wp_posts` ENABLE KEYS */;\nUNLOCK TABLES;\n" +
	"/*!50003 SET @saved_sql_mode       = @@sql_mode */ ;\n" +
	"DELIMITER ;;\n" +
	"/*!50003 CREATE*/ /*!50017 DEFINER=`wp_shop`@`localhost`*/ /*!50003 TRIGGER `t1` BEFORE INSERT ON `wp_posts` FOR EACH ROW BEGIN SET NEW.post_content = CONCAT(NEW.post_content, ';'); END */;;\n" +
	"DELIMITER ;\n" +
	"/*!50003 SET sql_mode              = @saved_sql_mode */ ;\n" +
	"/*!40103 SET TIME_ZONE=@OLD_TIME_ZONE */;\n" +
	"-- Dump completed on 2026-12-03 10:00:00\n"

func TestTheGuardPassesARealMariaDBDumpUnchanged(t *testing.T) {
	out, err := guardAll(t, "mariadb", "wp_shop", "`wp_shop`@`localhost`", mariaDumpOK)
	if err != nil {
		t.Fatal(err)
	}
	if out != mariaDumpOK {
		t.Fatalf("the dump changed:\n%q\n%q", out, mariaDumpOK)
	}
	// Without the right to name its own user as a definer, the trigger is refused.
	if _, err := guardAll(t, "mariadb", "wp_shop", "", mariaDumpOK); err == nil || !strings.Contains(err.Error(), "runs as") {
		t.Fatalf("a trigger with a definer passed a throwaway user's load: %v", err)
	}
}

func TestTheGuardRefusesHostileMariaDBDumpsBeforeTheStatementIsSent(t *testing.T) {
	head := "CREATE TABLE `t` (`a` int);\nINSERT INTO `t` VALUES (1);\n"
	for name, bad := range map[string]string{
		"shell":                                 "\\! id\n",
		"shell mid line":                        "SELECT 1 \\! id\n;\n",
		"system in a cve-style comment newline": "-- Table structure for table `x`\n\\! touch /root/pwned\n",
		"other database":                        "USE `mysql`;\n",
		"create another":                        "CREATE DATABASE `evil`;\n",
		"drop database":                         "DROP DATABASE `wp_shop`;\n",
		"grant":                                 "GRANT ALL ON *.* TO 'wp_shop'@'localhost';\n",
		"grant in exec cmt":                     "/*!50000 GRANT ALL ON *.* TO 'x'@'%' */;\n",
		"create user":                           "CREATE USER 'x'@'%' IDENTIFIED BY 'y';\n",
		"set global":                            "SET GLOBAL general_log_file='/var/www/x.php';\n",
		"@@global":                              "SET @@global.local_infile=1;\n",
		"outfile":                               "SELECT '<?php' INTO OUTFILE '/var/www/a/x.php';\n",
		"load data":                             "LOAD DATA LOCAL INFILE '/etc/shadow' INTO TABLE `t`;\n",
		"load_file":                             "UPDATE `t` SET a=LOAD_FILE('/etc/shadow');\n",
		"udf":                                   "CREATE FUNCTION sys_exec RETURNS int SONAME 'lib.so';\n",
		"install":                               "INSTALL SONAME 'ha_connect';\n",
		"root definer":                          "/*!50003 CREATE*/ /*!50017 DEFINER=`root`@`localhost`*/ /*!50003 TRIGGER `x` BEFORE INSERT ON `t` FOR EACH ROW SET @a=1 */;\n",
		"quoted definer":                        "CREATE DEFINER='wp_shop'@'localhost' VIEW v AS SELECT 1;\n",
		"no backslash":                          "SET sql_mode='NO_BACKSLASH_ESCAPES';\n",
		"ansi quotes":                           "/*!40101 SET SQL_MODE='ANSI_QUOTES' */;\n",
		"multibyte names":                       "SET NAMES sjis;\n",
		"odd delimiter":                         "DELIMITER \\\n",
		"prepare":                               "PREPARE s FROM @q;\n",
		"unterminated quote":                    "INSERT INTO `t` VALUES ('abc\n",
		"change master":                         "CHANGE MASTER TO MASTER_HOST='x';\n",
		"sql_log_bin":                           "SET SQL_LOG_BIN=0;\n",
	} {
		out, err := guardAll(t, "mariadb", "wp_shop", "`wp_shop`@`localhost`", head+bad)
		var r *dumpRefused
		if !errors.As(err, &r) {
			t.Errorf("%s: not refused (%v)", name, err)
			continue
		}
		if name == "unterminated quote" {
			continue // the row was already handed on; the client fails on it
		}
		if strings.Contains(out, strings.TrimSpace(bad)) {
			t.Errorf("%s: the refused statement reached the client:\n%s", name, out)
		}
		if !strings.HasPrefix(out, head) || !strings.Contains(out, "josjis_refused_the_dump") {
			t.Errorf("%s: no failing statement after a refusal:\n%s", name, out)
		}
	}
}

const pgDumpOK = "--\n-- PostgreSQL database dump\n--\n\n\\restrict AbC123xyz\n\n" +
	"SET statement_timeout = 0;\nSET lock_timeout = 0;\nSET client_encoding = 'UTF8';\nSET standard_conforming_strings = on;\n" +
	"SELECT pg_catalog.set_config('search_path', '', false);\nSET check_function_bodies = false;\nSET client_min_messages = warning;\nSET row_security = off;\n" +
	"CREATE EXTENSION IF NOT EXISTS pgcrypto WITH SCHEMA public;\n" +
	"COMMENT ON EXTENSION pgcrypto IS 'cryptographic functions';\n" +
	"CREATE FUNCTION public.bump() RETURNS trigger\n    LANGUAGE plpgsql\n    AS $$\nBEGIN\n  IF NEW.n ~ '^\\d+$' THEN NEW.n := NEW.n || ';'; END IF;\n  RETURN NEW;\nEND;\n$$;\n" +
	"CREATE FUNCTION public.f2(integer) RETURNS integer\n    LANGUAGE sql\n    AS $_$ SELECT $1 + 1 $_$;\n" +
	"SET default_tablespace = '';\n" +
	"CREATE TABLE public.items (\n    id integer NOT NULL,\n    n text,\n    CONSTRAINT items_n_check CHECK ((length(n) < 100))\n);\n" +
	"COMMENT ON TABLE public.items IS 'it''s E''\\x'' fine';\n" +
	"COPY public.items (id, n) FROM stdin;\n1\t\\\\! not a command\n2\tCOPY x TO PROGRAM 'y'\n3\t\\N\n\\.\n\n" +
	"SELECT pg_catalog.setval('public.items_id_seq', 3, true);\n" +
	"ALTER TABLE ONLY public.items\n    ADD CONSTRAINT items_pkey PRIMARY KEY (id);\n" +
	"CREATE TRIGGER t BEFORE INSERT ON public.items FOR EACH ROW EXECUTE FUNCTION public.bump();\n" +
	"GRANT SELECT ON TABLE public.items TO PUBLIC;\n" +
	"\\unrestrict AbC123xyz\n"

func TestTheGuardPassesARealPostgresDumpUnchanged(t *testing.T) {
	out, err := guardAll(t, "postgresql", "shopdb", "", pgDumpOK)
	if err != nil {
		t.Fatal(err)
	}
	if out != pgDumpOK {
		t.Fatalf("the dump changed:\n%s", out)
	}
}

func TestTheGuardRefusesHostilePostgresDumps(t *testing.T) {
	head := "SET client_encoding = 'UTF8';\nCREATE TABLE public.t (a int);\n"
	for name, bad := range map[string]string{
		// The reviewed attack: a function that leaves the role and runs a program,
		// called from a CHECK constraint while COPY loads the rows.
		"reset role and program": "CREATE FUNCTION public.f(int) RETURNS boolean LANGUAGE plpgsql AS $$ BEGIN RESET ROLE; COPY (SELECT 1) TO PROGRAM 'id > /tmp/x'; RETURN true; END $$;\n",
		"program alone":          "COPY public.t TO PROGRAM 'sh -c id';\n",
		"copy to a file":         "COPY public.t TO '/var/lib/postgresql/x';\n",
		"shell":                  "\\! id\n",
		"meta mid statement":     "SELECT 1 \\g |id\n",
		"connect":                "\\connect postgres\n",
		"copy inside parens":     "SELECT (1;\nCOPY public.t FROM stdin;\n\\! id\n\\.\n);\n",
		"copy inside a body":     "CREATE FUNCTION public.g() RETURNS void LANGUAGE sql AS $$\nCOPY public.t FROM stdin;\n$$;\n\\! id\n",
		"copy inside begin":      "CREATE FUNCTION public.h() RETURNS void LANGUAGE sql BEGIN ATOMIC SELECT 1; COPY public.t FROM stdin;\n\\! id\n",
		"set role":               "SET ROLE postgres;\n",
		"session authorization":  "SET SESSION AUTHORIZATION postgres;\n",
		"set_config role":        "SELECT set_config('role', 'postgres', false);\n",
		"owner to":               "ALTER TABLE public.t OWNER TO postgres;\n",
		"untrusted extension":    "CREATE EXTENSION plpython3u;\n",
		"adminpack":              "CREATE EXTENSION IF NOT EXISTS adminpack;\n",
		"untrusted language":     "CREATE FUNCTION public.x() RETURNS int LANGUAGE plpython3u AS $$ return 1 $$;\n",
		"c function":             "CREATE FUNCTION public.y() RETURNS int AS 'libc.so.6', 'system' LANGUAGE c;\n",
		"create language":        "CREATE TRUSTED LANGUAGE plsh HANDLER x;\n",
		"strings off":            "SET standard_conforming_strings = off;\n",
		"sjis":                   "SET client_encoding = 'SJIS';\n",
		"lo_export":              "SELECT lo_export(1, '/tmp/x');\n",
		"read file":              "SELECT pg_read_file('/etc/shadow');\n",
		"alter system":           "ALTER SYSTEM SET archive_command = 'id';\n",
		"create role":            "CREATE ROLE evil SUPERUSER;\n",
		"alter role":             "ALTER ROLE shopdb SUPERUSER;\n",
		"create database":        "CREATE DATABASE other;\n",
		"event trigger":          "CREATE EVENT TRIGGER e ON ddl_command_start EXECUTE FUNCTION public.f();\n",
		"load library":           "LOAD '/tmp/evil.so';\n",
		"unterminated body":      "CREATE FUNCTION public.z() RETURNS int AS $$ SELECT 1;\n",
		"text after copy":        "COPY public.t FROM stdin; SELECT 1;\n1\n\\.\n",
	} {
		out, err := guardAll(t, "postgresql", "shopdb", "", head+bad)
		var r *dumpRefused
		if !errors.As(err, &r) {
			t.Errorf("%s: not refused (%v)", name, err)
			continue
		}
		if strings.Contains(out, "\\! id") || strings.Contains(out, "PROGRAM") || strings.Contains(out, "\\g") || strings.Contains(out, "\\connect") {
			t.Errorf("%s: the refused statement reached psql:\n%s", name, out)
		}
		if !strings.HasPrefix(out, head) || !strings.Contains(out, "SELECT 1/0 AS josjis_refused_the_dump") {
			t.Errorf("%s: no failing statement after the refusal:\n%s", name, out)
		}
	}
}

func TestAGuardThatLosesItsSourceEndsWithAFailingStatement(t *testing.T) {
	src := io.MultiReader(strings.NewReader("COPY public.t (a) FROM stdin;\n1\n2"), errReader{})
	g := newSQLGuard(src, "postgresql", "shopdb", "")
	out, _ := io.ReadAll(g)
	if g.Err() == nil || !strings.HasSuffix(string(out), "\n\\.\n\n;\nSELECT 1/0 AS josjis_refused_the_dump;\n") {
		t.Fatalf("%v %q", g.Err(), out)
	}
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("the dump died") }

// importRunner records what a load runs.
type importRunner struct {
	help   string
	inputs []string // runSQL statements
	pipes  []string // command line + ": " + stdin
	fail   bool
}

func (r *importRunner) Run(ctx context.Context, bin string, args ...string) ([]byte, error) {
	if bin == mariadbBin && strings.Join(args, " ") == "--no-defaults --help" {
		return []byte(r.help), nil
	}
	return nil, nil
}

func (r *importRunner) RunInput(ctx context.Context, bin string, in []byte, args ...string) ([]byte, error) {
	r.inputs = append(r.inputs, bin+" "+strings.Join(args, " ")+": "+string(in))
	return nil, nil
}

func (r *importRunner) RunPipe(ctx context.Context, bin string, in io.Reader, args ...string) error {
	b, _ := io.ReadAll(in)
	r.pipes = append(r.pipes, bin+" "+strings.Join(args, " ")+": "+string(b))
	if r.fail {
		return errors.New("exit 1")
	}
	return nil
}

func importEnv(r *importRunner) (*Env, *memFS) {
	e := env(&fakeRunner{})
	fs := newMemFS()
	e.Run, e.Files = r, fs
	mariadbCaps.Lock()
	mariadbCaps.known = false
	mariadbCaps.Unlock()
	return e, fs
}

func TestAMariaDBLoadSignsInAsTheDatabasesOwnUser(t *testing.T) {
	r := &importRunner{help: "  --sandbox    Disallow commands that access the file system\n"}
	e, fs := importEnv(r)
	if err := importDump(context.Background(), e, r, "mariadb", "wp_shop", strings.NewReader("CREATE TABLE `t` (a int);\n"), "Abcdefgh23456789"); err != nil {
		t.Fatal(err)
	}
	want := mariadbBin + " --defaults-extra-file=" + dbImportDir + "/wp_shop.cnf --user=wp_shop --binary-mode --local-infile=0 --sandbox wp_shop: CREATE TABLE `t` (a int);\n"
	if len(r.pipes) != 1 || r.pipes[0] != want {
		t.Fatalf("%q", r.pipes)
	}
	if len(r.inputs) != 0 {
		t.Errorf("no account should be made: %v", r.inputs)
	}
	if _, ok := fs.files[dbImportDir+"/wp_shop.cnf"]; ok {
		t.Error("the option file with the password was left behind")
	}
}

func TestAMariaDBLoadWithoutThePasswordUsesAThrowawayUserOfThatDatabaseOnly(t *testing.T) {
	for _, own := range []string{"", "has space", "quote'd", "new\nline", "back\\slash", "short"} {
		r := &importRunner{}
		e, fs := importEnv(r)
		if err := importDump(context.Background(), e, r, "mariadb", "wp_shop", strings.NewReader("SELECT 1;\n"), own); err != nil {
			t.Fatal(err)
		}
		if len(r.inputs) != 2 || len(r.pipes) != 1 {
			t.Fatalf("%q: %v %v", own, r.inputs, r.pipes)
		}
		mk, drop, load := r.inputs[0], r.inputs[1], r.pipes[0]
		user := strings.TrimPrefix(strings.SplitN(load, " --user=", 2)[1][:18], "")
		if !tempDBUserRe.MatchString(user) {
			t.Fatalf("user %q", user)
		}
		if !strings.Contains(mk, "CREATE USER '"+user+"'@'localhost' IDENTIFIED BY '") || !strings.Contains(mk, "GRANT ALL PRIVILEGES ON `wp_shop`.* TO '"+user+"'@'localhost';") ||
			strings.Contains(mk, "*.*") || strings.Contains(mk, "WITH GRANT OPTION") || strings.Contains(mk, "SUPER") || strings.Contains(mk, "FILE") {
			t.Errorf("the throwaway user: %s", mk)
		}
		if !strings.Contains(drop, "DROP USER IF EXISTS '"+user+"'@'localhost';") {
			t.Errorf("not dropped: %s", drop)
		}
		if strings.Contains(load, "--sandbox") || !strings.Contains(load, " --binary-mode --local-infile=0 wp_shop: ") || strings.Contains(load, "root") {
			t.Errorf("load: %s", load)
		}
		for k := range fs.files {
			if strings.HasPrefix(k, dbImportDir) {
				t.Errorf("left behind: %s", k)
			}
		}
	}
}

func TestAFailedOrRefusedMariaDBLoadStillDropsTheThrowawayUser(t *testing.T) {
	r := &importRunner{}
	e, _ := importEnv(r)
	err := importDump(context.Background(), e, r, "mariadb", "wp_shop", strings.NewReader("GRANT ALL ON *.* TO 'x'@'%';\n"), "")
	var ref *dumpRefused
	if !errors.As(err, &ref) {
		t.Fatalf("%v", err)
	}
	if len(r.inputs) != 2 || !strings.Contains(r.inputs[1], "DROP USER") {
		t.Errorf("%v", r.inputs)
	}
	if strings.Contains(r.pipes[0], "GRANT") {
		t.Errorf("the GRANT reached the client: %s", r.pipes[0])
	}
	if got := dumpError(err, "the database could not be restored").Message; !strings.Contains(got, "changes accounts") && !strings.Contains(got, "GRANT") {
		t.Errorf("the reason is lost: %s", got)
	}
}

func TestAPostgresLoadNeverRunsAsTheSuperuser(t *testing.T) {
	r := &importRunner{}
	e, fs := importEnv(r)
	if err := importDump(context.Background(), e, r, "postgresql", "shopdb", strings.NewReader("CREATE TABLE public.t (a int);\n"), "ignored"); err != nil {
		t.Fatal(err)
	}
	if len(r.pipes) != 1 || len(r.inputs) != 2 {
		t.Fatalf("%v\n%v", r.inputs, r.pipes)
	}
	load := r.pipes[0]
	role := strings.SplitN(strings.SplitN(load, "--property=User=", 2)[1], " ", 2)[0]
	if !tempDBUserRe.MatchString(role) {
		t.Fatalf("role %q", role)
	}
	for _, want := range []string{
		systemdRun + " --quiet --pipe --wait --collect --property=DynamicUser=yes --property=User=" + role + " --property=EnvironmentFile=" + dbImportDir + "/" + role + ".env",
		"--property=NoNewPrivileges=yes", "--property=RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6", "--property=IPAddressDeny=any", "--property=IPAddressAllow=localhost", "--property=CapabilityBoundingSet=",
		psqlBin + " -X -q -v ON_ERROR_STOP=1 --single-transaction -h 127.0.0.1 -U " + role + " shopdb: SET ROLE shopdb;\nCREATE TABLE public.t (a int);\n",
	} {
		if !strings.Contains(load, want) {
			t.Errorf("load lacks %q:\n%s", want, load)
		}
	}
	if strings.Contains(load, "User=postgres") {
		t.Error("psql runs as the postgres user")
	}
	mk, drop := r.inputs[0], r.inputs[1]
	if !strings.Contains(mk, "CREATE ROLE "+role+" LOGIN NOINHERIT CONNECTION LIMIT 1 PASSWORD '") || !strings.Contains(mk, "VALID UNTIL '") || !strings.Contains(mk, "GRANT shopdb TO "+role+";") ||
		strings.Contains(mk, "SUPERUSER") || strings.Contains(mk, "CREATEROLE") {
		t.Errorf("role: %s", mk)
	}
	if !strings.Contains(drop, "\\connect shopdb\nREASSIGN OWNED BY "+role+" TO shopdb;\nDROP OWNED BY "+role+";\nDROP ROLE IF EXISTS "+role+";") {
		t.Errorf("clean-up: %s", drop)
	}
	if _, ok := fs.files[dbImportDir+"/"+role+".env"]; ok {
		t.Error("the password file was left behind")
	}
}

func TestAHostilePostgresDumpIsRefusedAndTheRoleIsDropped(t *testing.T) {
	r := &importRunner{}
	e, _ := importEnv(r)
	err := importDump(context.Background(), e, r, "postgresql", "shopdb", strings.NewReader("CREATE FUNCTION public.f() RETURNS boolean LANGUAGE plpgsql AS $$ BEGIN RESET ROLE; COPY (SELECT 1) TO PROGRAM 'id'; RETURN true; END $$;\n"), "")
	var ref *dumpRefused
	if !errors.As(err, &ref) {
		t.Fatalf("%v", err)
	}
	if strings.Contains(r.pipes[0], "PROGRAM") || !strings.Contains(r.pipes[0], "SELECT 1/0") {
		t.Errorf("%s", r.pipes[0])
	}
	if len(r.inputs) != 2 || !strings.Contains(r.inputs[1], "DROP ROLE IF EXISTS") {
		t.Errorf("%v", r.inputs)
	}
}

func TestImportRefusesNamesItCannotQuote(t *testing.T) {
	r := &importRunner{}
	e, _ := importEnv(r)
	for _, db := range []string{"", "a b", "x;DROP", "postgres", "mysql", "a`b"} {
		if err := importDump(context.Background(), e, r, "mariadb", db, strings.NewReader(""), ""); err == nil {
			t.Errorf("%q accepted", db)
		}
	}
	if len(r.pipes)+len(r.inputs) != 0 {
		t.Errorf("ran: %v %v", r.pipes, r.inputs)
	}
}

func TestBackupRestoreOfAPostgresDatabaseLoadsAsItsOwnRole(t *testing.T) {
	s := wpSecEnv()
	file := "db-postgresql-shopdb-20261201-030000.sql.gz.jjbk"
	s.fs.files[backupDir+"/"+file] = sealed(t, s.Env, "CREATE TABLE public.t (a int);\n")
	s.fs.files[databasesJSON] = []byte(`[{"engine":"postgresql","name":"shopdb","user":"shopdb"}]`)
	if _, err := secCall(BackupRestore, s.Env, `{"file":"`+file+`"}`); err != nil {
		t.Fatal(err)
	}
	found := false
	for c, in := range s.r.piped {
		if strings.Contains(c, psqlBin) {
			found = true
			if strings.Contains(c, "User=postgres") || !strings.Contains(c, "DynamicUser=yes") || !strings.HasPrefix(in, "SET ROLE shopdb;\n") || !strings.Contains(c, "--single-transaction") {
				t.Errorf("%s: %q", c, in)
			}
		}
	}
	if !found {
		t.Fatalf("%v", s.r.piped)
	}
}
