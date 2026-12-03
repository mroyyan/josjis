package actions

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"net/netip"
	"sort"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// mdbRunner is a scripted MariaDB: it answers the queries the replication
// actions send and records every program, statement, stream and pipe.
type mdbRunner struct {
	mu        sync.Mutex
	calls     []string // programs with their arguments
	sqls      []string // what went to the mariadb client on standard input
	pipes     []string // loads: arguments, then ": ", then the whole input
	version   string
	down      bool
	slave     map[string]string
	schemata  []string
	accounts  string // batch answer about the databases' accounts
	replAccts string // batch answer about josjis_repl / josjis_copy
	wait      string // MASTER_GTID_WAIT's answer
	readOnly  string
	dump      string
	dumpErr   error
	failSQL   string
	loadFail  string // the database whose load fails
	dumpArgs  []string
}

func (r *mdbRunner) Run(ctx context.Context, bin string, args ...string) ([]byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, bin+" "+strings.Join(args, " "))
	if bin == mariadbBin && strings.Join(args, " ") == "--no-defaults --help" {
		return []byte("  --sandbox  Disallow commands that access the file system\n"), nil
	}
	return nil, nil
}

func (r *mdbRunner) RunInput(ctx context.Context, bin string, in []byte, args ...string) ([]byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	sql := string(in)
	r.calls = append(r.calls, bin+" "+strings.Join(args, " "))
	r.sqls = append(r.sqls, sql)
	if r.down {
		return nil, errors.New("cannot connect")
	}
	if r.failSQL != "" && strings.Contains(sql, r.failSQL) {
		return nil, errors.New("ERROR 1064")
	}
	has := func(s string) bool { return strings.Contains(sql, s) }
	var out string
	switch {
	case has("SELECT VERSION(), @@global"):
		ro := r.readOnly
		if ro == "" {
			ro = "0"
		}
		out = r.version + "\t" + ro + "\t0-1-50\t0-1-48\t0-1-50\t167772163"
	case has("SELECT VERSION();"):
		out = r.version
	case has("SHOW SLAVE STATUS"):
		if r.slave != nil {
			keys := make([]string, 0, len(r.slave))
			for k := range r.slave {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			vals := make([]string, len(keys))
			for i, k := range keys {
				vals[i] = strings.NewReplacer("\\", `\\`, "\t", `\t`, "\n", `\n`).Replace(r.slave[k])
			}
			out = strings.Join(keys, "\t") + "\n" + strings.Join(vals, "\t")
		}
	case has("information_schema.schemata"):
		out = strings.Join(r.schemata, "\n")
	case has("Host='localhost' AND User IN"):
		out = r.accounts
	case has("WHERE User IN ('josjis_repl'"):
		out = r.replAccts
	case has("MASTER_GTID_WAIT"):
		out = r.wait
	case has("SELECT @@global.read_only"):
		out = r.readOnly
	case has("SELECT @@global.gtid_binlog_pos"):
		out = "0-1-50"
	case has("SELECT @@global.gtid_current_pos"):
		out = "0-2-61"
	case has("SELECT 1;"):
		out = "1"
	case has("PROCESSLIST"):
		out = "10.0.0.3:41234\nip-10-0-0-4.ap-southeast-3.compute.internal:56406\nbad host; DROP:1"
	case has("COUNT(*) FROM mysql.user"):
		out = "1"
	}
	if has("CHANGE MASTER") {
		r.slave = map[string]string{"Slave_IO_Running": "Yes", "Slave_SQL_Running": "Yes", "Master_Host": "10.0.0.2", "Gtid_IO_Pos": "0-1-42"}
	}
	if has("RESET SLAVE ALL") && !has("CHANGE MASTER") {
		r.slave = nil
	}
	if has("SET GLOBAL read_only = ON") {
		r.readOnly = "1"
	}
	if has("SET GLOBAL read_only = OFF") {
		r.readOnly = "0"
	}
	return []byte(out + "\n"), nil
}

func (r *mdbRunner) RunStream(ctx context.Context, bin string, w io.Writer, args ...string) error {
	r.mu.Lock()
	r.calls = append(r.calls, bin+" "+strings.Join(args, " "))
	r.dumpArgs = args
	dump, derr := r.dump, r.dumpErr
	r.mu.Unlock()
	if _, err := io.WriteString(w, dump); err != nil {
		return err
	}
	return derr
}

func (r *mdbRunner) RunPipe(ctx context.Context, bin string, in io.Reader, args ...string) error {
	b, _ := io.ReadAll(in)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, bin+" "+strings.Join(args, " "))
	r.pipes = append(r.pipes, strings.Join(args, " ")+": "+string(b))
	if r.loadFail != "" && args[len(args)-1] == r.loadFail {
		return errors.New("exit 1")
	}
	return nil
}

func (r *mdbRunner) all() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return strings.Join(r.calls, "\n") + "\n" + strings.Join(r.sqls, "\n")
}

func (r *mdbRunner) allSQL() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return strings.Join(r.sqls, "\n")
}

var (
	hashShop = "*" + strings.Repeat("A1", 20)
	hashBlog = "*" + strings.Repeat("B2", 20)
)

func mdbEnv(r *mdbRunner, panelDBs ...string) (*Env, *memFS) {
	fs := newMemFS()
	fs.dirs["/etc/mysql/mariadb.conf.d"] = true
	var l []Database
	for _, n := range panelDBs {
		l = append(l, Database{Engine: "mariadb", Name: n, User: n, Created: 1})
	}
	if l != nil {
		b, _ := json.Marshal(l)
		fs.files[databasesJSON] = b
	}
	e := env(&fakeRunner{})
	e.Run, e.Files = r, fs
	e.LookupUser = func(string) (int, int, error) { return 120, 121, nil }
	mariadbCaps.Lock()
	mariadbCaps.known = false
	mariadbCaps.Unlock()
	return e, fs
}

func primaryRunner() *mdbRunner {
	return &mdbRunner{
		version:   "10.11.6-MariaDB-0+deb12u1",
		schemata:  []string{"information_schema", "mysql", "performance_schema", "sys", "shop", "blog"},
		accounts:  "User\tplugin\tauthentication_string\nshop\tmysql_native_password\t" + hashShop + "\nblog\tmysql_native_password\t" + hashBlog,
		replAccts: "User\tHost\njosjis_copy\t10.0.0.9\njosjis_repl\t10.0.0.9\njosjis_repl\tlocalhost' OR '1",
	}
}

func mdbRun(d *Def, e *Env, body string) (any, error) {
	return d.Run(context.Background(), e, json.RawMessage(body))
}

func TestMariaDBPrimaryMakesNarrowAccountsOverTLSAndKeepsThemOffTheBinaryLog(t *testing.T) {
	r := primaryRunner()
	e, fs := mdbEnv(r, "shop", "blog")
	res, err := mdbRun(MdbReplPrimary, e, primaryBody)
	if err != nil {
		t.Fatal(err)
	}
	out := res.(map[string]any)
	pass, _ := out["password"].(string)
	copyPass, _ := out["copy_password"].(string)
	if !replPassRe.MatchString(pass) || !replPassRe.MatchString(copyPass) || pass == copyPass {
		t.Fatalf("passwords %q %q", pass, copyPass)
	}
	// The certificate names the primary's private address and can be pinned.
	cert, err := mdbPinnedCert(out["cert"].(string), netip.MustParseAddr("10.0.0.2"))
	if err != nil || len(cert) == 0 {
		t.Fatalf("certificate: %v", err)
	}
	if fs.modes[mdbKeyPath] != 0o600 || fs.owner[mdbKeyPath] != [2]int{120, 121} {
		t.Fatalf("the key must be the mysql user's alone: %v %v", fs.modes[mdbKeyPath], fs.owner[mdbKeyPath])
	}
	conf := string(fs.files[mdbConfPath])
	// The binary log goes in the data folder: Debian 13 has no /var/log/mysql,
	// MariaDB does not start with log_bin there, and the agent may not make
	// folders in /var/log (seen on a real server).
	if strings.Contains(conf, "/var/log") {
		t.Errorf("the binary log must not be in /var/log:\n%s", conf)
	}
	for _, want := range []string{"server_id = 167772162", "bind_address = 127.0.0.1,10.0.0.2", "log_bin = mariadb-bin\n", "log_bin_index = mariadb-bin.index\n", "log_bin_trust_function_creators = ON\n", "binlog_format = ROW", "gtid_strict_mode = ON", "ssl_cert = " + mdbCertPath, "ssl_key = " + mdbKeyPath} {
		if !strings.Contains(conf, want) {
			t.Errorf("settings lack %q:\n%s", want, conf)
		}
	}
	if strings.Contains(conf, "read_only") {
		t.Error("a primary is not read-only")
	}
	dbs := out["databases"].([]map[string]string)
	if len(dbs) != 2 || dbs[0]["name"] != "blog" || dbs[0]["hash"] != hashBlog || dbs[1]["hash"] != hashShop {
		t.Fatalf("databases: %v", dbs)
	}
	all := r.all()
	for _, secret := range []string{pass, copyPass, hashShop} {
		r.mu.Lock()
		calls := strings.Join(r.calls, "\n")
		r.mu.Unlock()
		if strings.Contains(calls, secret) {
			t.Fatalf("a secret is in a command line:\n%s", calls)
		}
	}
	sql := r.allSQL()
	var create string
	for _, s := range r.sqls {
		if strings.Contains(s, "CREATE USER") {
			create = s
		}
	}
	if !strings.HasPrefix(create, "SET SESSION sql_log_bin = 0;\n") {
		t.Fatalf("account changes would reach the replica:\n%s", create)
	}
	for _, want := range []string{
		"CREATE USER 'josjis_repl'@'10.0.0.3' IDENTIFIED BY '" + pass + "' REQUIRE SSL;",
		"GRANT REPLICATION SLAVE ON *.* TO 'josjis_repl'@'10.0.0.3';",
		"CREATE USER 'josjis_copy'@'10.0.0.3' IDENTIFIED BY '" + copyPass + "' REQUIRE SSL WITH MAX_USER_CONNECTIONS 2;",
		"GRANT SELECT, SHOW VIEW, TRIGGER, EVENT, LOCK TABLES ON `shop`.* TO 'josjis_copy'@'10.0.0.3';",
	} {
		if !strings.Contains(create, want) {
			t.Errorf("missing %s in\n%s", want, create)
		}
	}
	for _, bad := range []string{"ALL PRIVILEGES", "SUPER", "GRANT OPTION", "FILE", "'%'"} {
		if strings.Contains(create, bad) {
			t.Errorf("the accounts get %s:\n%s", bad, create)
		}
	}
	// Earlier accounts are dropped, but only those with an address for a host.
	if !strings.Contains(sql, "DROP USER IF EXISTS 'josjis_repl'@'10.0.0.9';") || strings.Contains(sql, "OR '1") {
		t.Fatalf("drops:\n%s", sql)
	}
	if !strings.Contains(all, "restart -- mariadb.service") {
		t.Fatal("MariaDB was not restarted")
	}
}

func TestMariaDBPrimaryRefusesWithoutChangingAnything(t *testing.T) {
	type c struct {
		name string
		body string
		set  func(*mdbRunner)
		dbs  []string
		want string
	}
	for _, x := range []c{
		{"public replica", `{"listen":"10.0.0.2","replica":"8.8.8.8"}`, nil, []string{"shop", "blog"}, "private"},
		{"same address", `{"listen":"10.0.0.2","replica":"10.0.0.2"}`, nil, []string{"shop", "blog"}, "different"},
		{"ipv6", `{"listen":"::1","replica":"10.0.0.3"}`, nil, []string{"shop", "blog"}, "IPv4"},
		{"quote in address", `{"listen":"10.0.0.2","replica":"10.0.0.3' OR '1"}`, nil, []string{"shop", "blog"}, "IPv4"},
		{"unknown field", `{"listen":"10.0.0.2","replica":"10.0.0.3","sql":"DROP"}`, nil, []string{"shop", "blog"}, "not valid"},
		{"old MariaDB", primaryBody, func(r *mdbRunner) { r.version = "10.6.18-MariaDB" }, []string{"shop", "blog"}, "10.11"},
		{"MySQL", primaryBody, func(r *mdbRunner) { r.version = "8.0.36" }, []string{"shop", "blog"}, "not MariaDB"},
		{"already a replica", primaryBody, func(r *mdbRunner) { r.slave = map[string]string{"Slave_IO_Running": "Yes"} }, []string{"shop", "blog"}, "replica"},
		{"a hand-made database", primaryBody, func(r *mdbRunner) { r.schemata = append(r.schemata, "legacy") }, []string{"shop", "blog"}, "legacy"},
		{"no panel database", primaryBody, nil, nil, "create one first"},
		{"an ed25519 account", primaryBody, func(r *mdbRunner) {
			r.accounts = "User\tplugin\tauthentication_string\nshop\ted25519\tabc\nblog\tmysql_native_password\t" + hashBlog
		}, []string{"shop", "blog"}, "password type"},
		{"a missing account", primaryBody, func(r *mdbRunner) {
			r.accounts = "User\tplugin\tauthentication_string\nblog\tmysql_native_password\t" + hashBlog
		}, []string{"shop", "blog"}, "missing"},
		{"MariaDB down", primaryBody, func(r *mdbRunner) { r.down = true }, []string{"shop", "blog"}, "does not answer"},
	} {
		r := primaryRunner()
		if x.set != nil {
			x.set(r)
		}
		e, fs := mdbEnv(r, x.dbs...)
		before := snapshotFS(fs)
		_, err := mdbRun(MdbReplPrimary, e, x.body)
		if err == nil || !strings.Contains(err.Error(), x.want) {
			t.Errorf("%s: %v", x.name, err)
		}
		if snapshotFS(fs) != before || strings.Contains(r.allSQL(), "CREATE USER") || strings.Contains(r.all(), "restart") {
			t.Errorf("%s: something changed", x.name)
		}
	}
}

func TestMariaDBPrimaryPutsTheOldSettingsBackWhenTheRestartFails(t *testing.T) {
	r := primaryRunner()
	e, fs := mdbEnv(r, "shop", "blog")
	fs.files[mdbConfPath] = []byte("# old\n")
	// MariaDB stops answering after the restart.
	e.Run = &restartBreaks{r}
	if _, err := mdbRun(MdbReplPrimary, e, primaryBody); err == nil || !strings.Contains(err.Error(), "restored") {
		t.Fatalf("%v", err)
	}
	if string(fs.files[mdbConfPath]) != "# old\n" || fs.files[mdbKeyPath] != nil || fs.files[mdbCertPath] != nil {
		t.Fatalf("not restored: %q", fs.files[mdbConfPath])
	}
}

type restartBreaks struct{ *mdbRunner }

func (b *restartBreaks) Run(ctx context.Context, bin string, args ...string) ([]byte, error) {
	if strings.Contains(strings.Join(args, " "), "restart") {
		b.mu.Lock()
		b.down = true
		b.mu.Unlock()
		return nil, errors.New("job failed")
	}
	return b.mdbRunner.Run(ctx, bin, args...)
}

// ---- the dump splitter ----------------------------------------------------

func dumpOf(gtid string, parts ...string) string {
	var b strings.Builder
	b.WriteString("-- MariaDB dump 10.19  Distrib 10.11.6-MariaDB\n--\n/*!40101 SET @OLD_CHARACTER_SET_CLIENT=@@CHARACTER_SET_CLIENT */;\n/*!40101 SET NAMES utf8mb4 */;\n\n")
	b.WriteString("--\n-- Position to start replication or point-in-time recovery from\n--\n\n-- CHANGE MASTER TO MASTER_LOG_FILE='mariadb-bin.000002', MASTER_LOG_POS=344;\n\n")
	for _, p := range parts {
		name, body, _ := strings.Cut(p, ":")
		b.WriteString("--\n-- Current Database: `" + name + "`\n--\n\nCREATE DATABASE /*!32312 IF NOT EXISTS*/ `" + name + "` /*!40100 DEFAULT CHARACTER SET utf8mb4 */;\n\nUSE `" + name + "`;\n" + body + "\n")
	}
	// Like the real mariadb-dump: the position comes at the very end.
	if gtid != "-" {
		b.WriteString("\n--\n-- The deferred gtid setting for slave follows\n--\n\n-- SET GLOBAL gtid_slave_pos='" + gtid + "';\n\n")
	}
	b.WriteString("/*!40101 SET CHARACTER_SET_CLIENT=@OLD_CHARACTER_SET_CLIENT */;\n\n-- Dump completed on 2026-12-03 10:00:00\n")
	return b.String()
}

func collect(dump string, want []string, fail string) (string, map[string]string, error) {
	var mu sync.Mutex
	got := map[string]string{}
	gtid, err := splitDump(strings.NewReader(dump), want, func(db string, rd io.Reader) error {
		if db == fail {
			return errors.New("load of " + db + " failed")
		}
		b, err := io.ReadAll(rd)
		mu.Lock()
		got[db] += string(b)
		mu.Unlock()
		return err
	})
	return gtid, got, err
}

func TestSplitDumpGivesEachDatabaseOnlyItsOwnPart(t *testing.T) {
	long := "INSERT INTO `t` VALUES ('" + strings.Repeat("x", 200<<10) + "\\n-- Current Database: `blog`');"
	dump := dumpOf("0-1-42,1-2-7", "shop:CREATE TABLE `t` (a int);\n"+long, "blog:CREATE TABLE `p` (b int);")
	gtid, got, err := collect(dump, []string{"shop", "blog"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if gtid != "0-1-42,1-2-7" {
		t.Fatalf("gtid %q", gtid)
	}
	if !strings.Contains(got["shop"], "SET NAMES utf8mb4") || !strings.Contains(got["blog"], "SET NAMES utf8mb4") {
		t.Fatal("the header is not in front of every part")
	}
	if !strings.Contains(got["shop"], "USE `shop`") || strings.Contains(got["shop"], "USE `blog`") || strings.Contains(got["shop"], "CREATE TABLE `p`") {
		t.Fatalf("shop's part:\n%.300s", got["shop"])
	}
	if !strings.Contains(got["blog"], "CREATE TABLE `p`") || strings.Contains(got["blog"], "CREATE TABLE `t`") || !strings.Contains(got["blog"], "Dump completed") {
		t.Fatalf("blog's part:\n%s", got["blog"])
	}
	// A boundary-looking text inside a long value is not a boundary.
	if !strings.Contains(got["shop"], long) {
		t.Fatal("the long row was cut")
	}
}

// mariadb-dump writes every database a second time at the end when any of
// them has a view ("Final view structure"), seen on a real server: that pass
// is loaded as each database's own account too.
func TestSplitDumpTakesMariadbDumpsViewPass(t *testing.T) {
	view := "/*!50001 CREATE ALGORITHM=UNDEFINED */\n/*!50013 DEFINER=`shop`@`localhost` SQL SECURITY DEFINER */\n/*!50001 VIEW `v` AS select 1 */;"
	dump := dumpOf("0-1-9", "shop:CREATE TABLE `t` (a int);", "blog:CREATE TABLE `p` (b int);", "shop:"+view, "blog:")
	var mu sync.Mutex
	loads := map[string]int{}
	got := map[string]string{}
	gtid, err := splitDump(strings.NewReader(dump), []string{"shop", "blog"}, func(db string, rd io.Reader) error {
		b, err := io.ReadAll(rd)
		mu.Lock()
		loads[db]++
		got[db] += string(b)
		mu.Unlock()
		return err
	})
	if err != nil || gtid != "0-1-9" {
		t.Fatalf("%q %v", gtid, err)
	}
	if loads["shop"] != 2 || loads["blog"] != 2 || !strings.Contains(got["shop"], "VIEW `v`") || strings.Contains(got["blog"], "VIEW `v`") {
		t.Fatalf("loads %v\nshop:\n%s", loads, got["shop"])
	}
}

// A primary that has logged nothing yet (the usual first setup: the binary
// log was just switched on) has an empty position; mariadb-dump still writes
// the line, with ” (seen on a real server). A line inside a routine body
// comes before the real one and does not win.
func TestSplitDumpTakesAnEmptyPositionAndTheLastLine(t *testing.T) {
	gtid, _, err := collect(dumpOf("", "shop:SELECT 1;", "blog:SELECT 1;"), []string{"shop", "blog"}, "")
	if err != nil || gtid != "" {
		t.Fatalf("%q %v", gtid, err)
	}
	forged := "CREATE PROCEDURE p() BEGIN\n-- SET GLOBAL gtid_slave_pos='0-9-9';\nSELECT 1; END;"
	gtid, _, err = collect(dumpOf("0-1-5", "shop:"+forged, "blog:SELECT 1;"), []string{"shop", "blog"}, "")
	if err != nil || gtid != "0-1-5" {
		t.Fatalf("%q %v", gtid, err)
	}
}

func TestSplitDumpRefusesWhatItWasNotAskedFor(t *testing.T) {
	cases := map[string]string{
		"unknown database":     dumpOf("0-1-1", "shop:SELECT 1;", "mysql:SELECT 1;", "blog:SELECT 1;"),
		"database again early": dumpOf("0-1-1", "shop:SELECT 1;", "shop:SELECT 2;", "blog:SELECT 1;"),
		"database three times": dumpOf("0-1-1", "shop:SELECT 1;", "blog:SELECT 1;", "shop:SELECT 2;", "shop:SELECT 3;"),
		"missing database":     dumpOf("0-1-1", "shop:SELECT 1;"),
		"no position":          dumpOf("-", "shop:SELECT 1;", "blog:SELECT 1;"),
		"forged position":      dumpOf("0-1-1'; DROP DATABASE shop; --", "shop:SELECT 1;", "blog:SELECT 1;"),
		"cut short":            strings.TrimSuffix(dumpOf("0-1-1", "shop:SELECT 1;", "blog:SELECT 1;"), "-- Dump completed on 2026-12-03 10:00:00\n"),
		"name with backtick":   dumpOf("0-1-1", "shop:SELECT 1;", "blog` ; DROP:SELECT 1;"),
	}
	for name, dump := range cases {
		if _, _, err := collect(dump, []string{"shop", "blog"}, ""); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// A load that fails stops everything, and its error comes back.
	if _, _, err := collect(dumpOf("0-1-1", "shop:SELECT 1;", "blog:SELECT 1;"), []string{"shop", "blog"}, "shop"); err == nil || !strings.Contains(err.Error(), "load of shop failed") {
		t.Fatalf("%v", err)
	}
	// A dump that dies in the middle.
	_, err := splitDump(io.MultiReader(strings.NewReader(dumpOf("0-1-1", "shop:SELECT 1;")[:300]), errReader{}), []string{"shop"}, func(db string, rd io.Reader) error {
		_, err := io.ReadAll(rd)
		return err
	})
	if err == nil {
		t.Fatal("a broken stream was accepted")
	}
}

// ---- the replica ------------------------------------------------------------

func replicaRunner() *mdbRunner {
	return &mdbRunner{
		version:  "11.8.3-MariaDB-0+deb13u1",
		schemata: []string{"information_schema", "mysql", "performance_schema", "sys"},
		dump:     dumpOf("0-1-42", "blog:CREATE TABLE `p` (b int);", "shop:CREATE TABLE `t` (a int);\nINSERT INTO `t` VALUES (1);"),
	}
}

func mdbReplicaBody(t *testing.T, mut func(map[string]any)) string {
	t.Helper()
	cert, _, err := mdbSelfSigned(netip.MustParseAddr("10.0.0.2"), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	p := map[string]any{
		"primary": "10.0.0.2", "self": "10.0.0.3",
		"password": "Abcdefghijkmnopqrstuvwxy", "copy_password": "Zyxwvutsrqponmkjihgfedcb",
		"cert":      string(cert),
		"databases": []map[string]string{{"name": "blog", "hash": hashBlog}, {"name": "shop", "hash": hashShop}},
	}
	if mut != nil {
		mut(p)
	}
	b, _ := json.Marshal(p)
	return string(b)
}

func TestMariaDBReplicaCopiesAsEachDatabasesOwnAccountAndStartsReplication(t *testing.T) {
	r := replicaRunner()
	e, fs := mdbEnv(r)
	res, err := mdbRun(MdbReplReplica, e, mdbReplicaBody(t, nil))
	if err != nil {
		t.Fatal(err)
	}
	if res.(map[string]any)["gtid_slave_pos"] != "0-1-42" {
		t.Fatalf("%v", res)
	}
	// The dump runs sandboxed, reaches only the primary, checks its certificate,
	// and no secret is on its command line.
	argv := strings.Join(r.dumpArgs, " ")
	for _, want := range []string{"--property=DynamicUser=yes", "--property=IPAddressAllow=10.0.0.2", "--property=IPAddressDeny=any", "--property=EnvironmentFile=" + mdbCopyEnv, "--property=CapabilityBoundingSet=", "--ssl-verify-server-cert", "--ssl-ca=" + mdbCAPath, "--user=josjis_copy", "--gtid", "--master-data=2", "--single-transaction", "--databases blog shop"} {
		if !strings.Contains(argv, want) {
			t.Errorf("the dump lacks %s:\n%s", want, argv)
		}
	}
	r.mu.Lock()
	calls := strings.Join(r.calls, "\n")
	pipes := append([]string(nil), r.pipes...)
	r.mu.Unlock()
	for _, secret := range []string{"Abcdefghijkmnopqrstuvwxy", "Zyxwvutsrqponmkjihgfedcb", hashShop} {
		if strings.Contains(calls, secret) {
			t.Fatalf("a secret is in a command line:\n%s", calls)
		}
	}
	if _, ok := fs.files[mdbCopyEnv]; ok {
		t.Fatal("the copy password file was left behind")
	}
	// Each part is loaded as that database's own account, through the guard,
	// with only its own part.
	if len(pipes) != 2 {
		t.Fatalf("loads: %v", pipes)
	}
	for _, p := range pipes {
		args, input, _ := strings.Cut(p, ": ")
		db := args[strings.LastIndex(args, " ")+1:]
		for _, want := range []string{"--user=" + db, "--binary-mode", "--local-infile=0", "--sandbox"} {
			if !strings.Contains(args, want) {
				t.Errorf("load of %s lacks %s: %s", db, want, args)
			}
		}
		if strings.Contains(args, "root") || !strings.Contains(input, "USE `"+db+"`") {
			t.Errorf("load of %s: %s", db, p)
		}
		other := map[string]string{"shop": "blog", "blog": "shop"}[db]
		if strings.Contains(input, "USE `"+other+"`") {
			t.Errorf("load of %s got %s's part", db, other)
		}
	}
	sql := r.allSQL()
	for _, want := range []string{
		"CREATE DATABASE `shop`", "CREATE USER 'shop'@'localhost'",
		"ALTER USER 'shop'@'localhost' IDENTIFIED BY PASSWORD '" + hashShop + "';",
		"RESET MASTER;\nSET GLOBAL gtid_slave_pos = '0-1-42';",
		"MASTER_HOST='10.0.0.2', MASTER_PORT=3306, MASTER_USER='josjis_repl', MASTER_PASSWORD='Abcdefghijkmnopqrstuvwxy', MASTER_SSL=1, MASTER_SSL_CA='" + mdbCAPath + "', MASTER_SSL_VERIFY_SERVER_CERT=1, MASTER_USE_GTID=slave_pos",
		"SET GLOBAL read_only = ON;\nSTART SLAVE;",
	} {
		if !strings.Contains(sql, want) {
			t.Errorf("missing %s", want)
		}
	}
	conf := string(fs.files[mdbConfPath])
	if !strings.Contains(conf, "server_id = 167772163") || !strings.Contains(conf, "read_only = ON") || strings.Contains(conf, "bind_address") {
		t.Fatalf("replica settings:\n%s", conf)
	}
	if blk, _ := pem.Decode(fs.files[mdbCAPath]); blk == nil {
		t.Fatal("the primary's certificate was not pinned")
	} else if c, err := x509.ParseCertificate(blk.Bytes); err != nil || c.IPAddresses[0].String() != "10.0.0.2" {
		t.Fatal("pinned the wrong certificate")
	}
	l, _ := loadDBs(e)
	if len(l) != 2 {
		t.Fatalf("the replica's list: %v", l)
	}
}

func TestMariaDBReplicaRefusesHostileFieldsBeforeTouchingAnything(t *testing.T) {
	other, _, _ := mdbSelfSigned(netip.MustParseAddr("10.0.0.7"), time.Now())
	muts := map[string]func(map[string]any){
		"public primary":    func(p map[string]any) { p["primary"] = "1.1.1.1" },
		"same address":      func(p map[string]any) { p["self"] = "10.0.0.2" },
		"quote in password": func(p map[string]any) { p["password"] = "abcdefghijklmnopqrstuv'x" },
		"short password":    func(p map[string]any) { p["copy_password"] = "short" },
		"cert for another":  func(p map[string]any) { p["cert"] = string(other) },
		"cert garbage":      func(p map[string]any) { p["cert"] = "-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n" },
		"two certs":         func(p map[string]any) { p["cert"] = p["cert"].(string) + string(other) },
		"no databases":      func(p map[string]any) { p["databases"] = []any{} },
		"injected name": func(p map[string]any) {
			p["databases"] = []map[string]string{{"name": "shop`; DROP DATABASE mysql; --", "hash": hashShop}}
		},
		"reserved name": func(p map[string]any) { p["databases"] = []map[string]string{{"name": "mysql", "hash": hashShop}} },
		"injected hash": func(p map[string]any) {
			p["databases"] = []map[string]string{{"name": "shop", "hash": "*A' OR 1=1 --"}}
		},
		"twice": func(p map[string]any) {
			p["databases"] = []map[string]string{{"name": "shop", "hash": hashShop}, {"name": "shop", "hash": hashShop}}
		},
		"extra field": func(p map[string]any) {
			p["databases"] = []map[string]any{{"name": "shop", "hash": hashShop, "grant": "ALL"}}
		},
		"sql field": func(p map[string]any) { p["sql"] = "DROP DATABASE x" },
	}
	for name, mut := range muts {
		r := replicaRunner()
		e, fs := mdbEnv(r)
		before := snapshotFS(fs)
		if _, err := mdbRun(MdbReplReplica, e, mdbReplicaBody(t, mut)); err == nil {
			t.Errorf("%s: accepted", name)
		}
		if len(r.calls) != 0 || snapshotFS(fs) != before {
			t.Errorf("%s: something ran: %v", name, r.calls)
		}
	}
}

func TestMariaDBReplicaRefusesAServerThatIsNotEmpty(t *testing.T) {
	for name, set := range map[string]func(*mdbRunner, *memFS){
		"own database": func(r *mdbRunner, _ *memFS) { r.schemata = append(r.schemata, "mine") },
		"panel's list": func(_ *mdbRunner, fs *memFS) {
			fs.files[databasesJSON] = []byte(`[{"engine":"mariadb","name":"x","user":"x"}]`)
		},
		"a replica": func(r *mdbRunner, _ *memFS) { r.slave = map[string]string{"Slave_IO_Running": "Yes"} },
		"too old":   func(r *mdbRunner, _ *memFS) { r.version = "10.5.2-MariaDB" },
	} {
		r := replicaRunner()
		e, fs := mdbEnv(r)
		set(r, fs)
		before := snapshotFS(fs)
		if _, err := mdbRun(MdbReplReplica, e, mdbReplicaBody(t, nil)); err == nil {
			t.Errorf("%s: accepted", name)
		}
		if snapshotFS(fs) != before || strings.Contains(r.allSQL(), "CREATE") {
			t.Errorf("%s: changed something", name)
		}
	}
}

func TestMariaDBReplicaRemovesWhatItMadeWhenTheCopyFails(t *testing.T) {
	for name, set := range map[string]func(*mdbRunner){
		"hostile dump": func(r *mdbRunner) {
			r.dump = dumpOf("0-1-42", "blog:GRANT ALL ON *.* TO 'x'@'%';", "shop:SELECT 1;")
		},
		"a load fails":   func(r *mdbRunner) { r.loadFail = "shop" },
		"the dump fails": func(r *mdbRunner) { r.dumpErr = errors.New("exit 2") },
		"no position":    func(r *mdbRunner) { r.dump = dumpOf("-", "blog:SELECT 1;", "shop:SELECT 1;") },
		"change master":  func(r *mdbRunner) { r.failSQL = "CHANGE MASTER" },
		"a forged part": func(r *mdbRunner) {
			r.dump = dumpOf("0-1-42", "blog:SELECT 1;", "mysql:DELETE FROM user;", "shop:SELECT 1;")
		},
		"the hashes fail": func(r *mdbRunner) { r.failSQL = "IDENTIFIED BY PASSWORD" },
	} {
		r := replicaRunner()
		set(r)
		e, fs := mdbEnv(r)
		_, err := mdbRun(MdbReplReplica, e, mdbReplicaBody(t, nil))
		if err == nil {
			t.Errorf("%s: accepted", name)
			continue
		}
		sql := r.allSQL()
		if !strings.Contains(sql, "DROP DATABASE IF EXISTS `shop`") || !strings.Contains(sql, "DROP USER IF EXISTS 'shop'@'localhost'") {
			t.Errorf("%s: what was made stayed:\n%s", name, sql)
		}
		if fs.files[mdbConfPath] != nil || fs.files[mdbCAPath] != nil || fs.files[mdbCopyEnv] != nil {
			t.Errorf("%s: files stayed", name)
		}
		if l, _ := loadDBs(e); len(l) != 0 {
			t.Errorf("%s: list kept %v", name, l)
		}
		for _, p := range r.pipes {
			if strings.Contains(p, "mysql:") || strings.Contains(p, "--user=root") {
				t.Errorf("%s: %s", name, p)
			}
		}
	}
}

// ---- fence, promote, status -------------------------------------------------

func replicaState() map[string]string {
	return map[string]string{"Slave_IO_Running": "Yes", "Slave_SQL_Running": "Yes", "Master_Host": "10.0.0.2", "Gtid_IO_Pos": "0-1-50", "Last_SQL_Error": "", "Seconds_Behind_Master": "0"}
}

func promoteEnv(conf string) (*Env, *memFS, *mdbRunner) {
	r := &mdbRunner{version: "10.11.6-MariaDB", slave: replicaState(), wait: "0", readOnly: "1"}
	e, fs := mdbEnv(r)
	if conf != "" {
		fs.files[mdbConfPath] = []byte(conf)
	}
	return e, fs, r
}

func withProbe(t *testing.T, up bool) *[]string {
	var dialed []string
	old := replDial
	replDial = func(ctx context.Context, env *Env, addr string) error {
		dialed = append(dialed, addr)
		if up {
			return nil
		}
		return &net.OpError{Op: "dial", Err: syscall.ECONNREFUSED}
	}
	t.Cleanup(func() { replDial = old })
	return &dialed
}

func TestMariaDBFencedPromoteWaitsForTheOldPrimarysLastPosition(t *testing.T) {
	withProbe(t, true) // the fenced primary still answers; that is fine here
	e, fs, r := promoteEnv(mdbConf(1, "", false, true))
	res, err := mdbRun(MdbReplPromote, e, `{"mode":"fenced","wait_gtid":"0-1-50"}`)
	if err != nil {
		t.Fatal(err)
	}
	sql := r.allSQL()
	wait := strings.Index(sql, "MASTER_GTID_WAIT('0-1-50', 60)")
	stop := strings.Index(sql, "STOP SLAVE;\nRESET SLAVE ALL;\nSET GLOBAL read_only = OFF;")
	if wait < 0 || stop < 0 || wait > stop || !strings.Contains(sql, "STOP SLAVE IO_THREAD") {
		t.Fatalf("order:\n%s", sql)
	}
	if strings.Contains(string(fs.files[mdbConfPath]), "read_only") {
		t.Fatal("the settings file keeps the new primary read-only")
	}
	if res.(map[string]any)["result"] != "promoted" {
		t.Fatalf("%v", res)
	}
}

func TestMariaDBPromoteRefusesWithoutChangingAnything(t *testing.T) {
	type c struct {
		name  string
		body  string
		set   func(*mdbRunner)
		probe bool
	}
	for _, x := range []c{
		{"the position is not reached", `{"mode":"fenced","wait_gtid":"0-1-50"}`, func(r *mdbRunner) { r.wait = "-1" }, false},
		{"unknown lag not accepted", `{"mode":"unknown_lag"}`, nil, false},
		{"unknown lag with a position", `{"mode":"unknown_lag","wait_gtid":"0-1-1","accept_unknown_lag":true}`, nil, false},
		{"fenced and accept", `{"mode":"fenced","wait_gtid":"0-1-1","accept_unknown_lag":true}`, nil, false},
		{"the old primary still answers", `{"mode":"unknown_lag","accept_unknown_lag":true}`, nil, true},
		{"not a replica", `{"mode":"fenced"}`, func(r *mdbRunner) { r.slave = nil }, false},
		{"an SQL error", `{"mode":"fenced"}`, func(r *mdbRunner) {
			r.slave["Slave_SQL_Running"], r.slave["Last_SQL_Error"] = "No", "Error 'Duplicate entry' on query"
		}, false},
		{"a forged master host", `{"mode":"unknown_lag","accept_unknown_lag":true}`, func(r *mdbRunner) { r.slave["Master_Host"] = "db1.example.com" }, false},
		{"injected position", `{"mode":"fenced","wait_gtid":"0-1-1', 0); DROP DATABASE shop; --"}`, nil, false},
		{"unknown mode", `{"mode":"force"}`, nil, false},
		{"MariaDB down", `{"mode":"fenced"}`, func(r *mdbRunner) { r.down = true }, false},
	} {
		withProbe(t, x.probe)
		e, fs, r := promoteEnv(mdbConf(1, "", false, true))
		if x.set != nil {
			x.set(r)
		}
		before := snapshotFS(fs)
		if _, err := mdbRun(MdbReplPromote, e, x.body); err == nil {
			t.Errorf("%s: promoted", x.name)
		}
		if strings.Contains(r.allSQL(), "RESET SLAVE") || strings.Contains(r.allSQL(), "read_only = OFF") || snapshotFS(fs) != before {
			t.Errorf("%s: changed something:\n%s", x.name, r.allSQL())
		}
	}
}

func TestMariaDBPromoteWithUnknownLagChecksTheOldPrimaryFromHere(t *testing.T) {
	dialed := withProbe(t, false)
	e, _, r := promoteEnv(mdbConf(1, "", false, true))
	r.slave["Slave_IO_Running"] = "Connecting"
	if _, err := mdbRun(MdbReplPromote, e, `{"mode":"unknown_lag","accept_unknown_lag":true}`); err != nil {
		t.Fatal(err)
	}
	if len(*dialed) != 1 || (*dialed)[0] != "10.0.0.2:3306" {
		t.Fatalf("probed %v", *dialed)
	}
	// Everything received is applied before the link is cut.
	if !strings.Contains(r.allSQL(), "MASTER_GTID_WAIT('0-1-50', 60)") {
		t.Fatal("did not wait for what was received")
	}
}

func TestMariaDBFenceAndUnfence(t *testing.T) {
	e, fs, r := promoteEnv(mdbConf(1, "10.0.0.2", true, false))
	r.slave, r.readOnly = nil, "0"
	res, err := mdbRun(MdbReplFence, e, `{}`)
	if err != nil {
		t.Fatal(err)
	}
	out := res.(map[string]any)
	if out["gtid_binlog_pos"] != "0-1-50" || out["running"] != true || r.readOnly != "1" {
		t.Fatalf("%v", out)
	}
	if !strings.Contains(string(fs.files[mdbConfPath]), "\nread_only = ON\n") {
		t.Fatal("a restart would undo the fence")
	}
	// Twice is fine and keeps one line.
	if _, err := mdbRun(MdbReplFence, e, `{}`); err != nil || strings.Count(string(fs.files[mdbConfPath]), "read_only") != 1 {
		t.Fatalf("%v", err)
	}
	if _, err := mdbRun(MdbReplUnfence, e, `{}`); err != nil || strings.Contains(string(fs.files[mdbConfPath]), "read_only") || r.readOnly != "0" {
		t.Fatalf("%v", err)
	}
	// A stopped server is fenced in its settings file only.
	r.down = true
	res, err = mdbRun(MdbReplFence, e, `{}`)
	if err != nil || res.(map[string]any)["running"] != false || !strings.Contains(string(fs.files[mdbConfPath]), "read_only = ON") {
		t.Fatalf("%v %v", res, err)
	}
	// Not set up, or a replica: refused.
	e2, _, r2 := promoteEnv("")
	if _, err := mdbRun(MdbReplFence, e2, `{}`); err == nil {
		t.Fatal("fenced a server without replication")
	}
	e3, _, _ := promoteEnv(mdbConf(1, "", false, true))
	if _, err := mdbRun(MdbReplFence, e3, `{}`); err == nil {
		t.Fatal("fenced a replica")
	}
	if _, err := mdbRun(MdbReplUnfence, e3, `{}`); err == nil {
		t.Fatal("unfenced a replica")
	}
	_ = r2
}

func TestMariaDBStatusOfAReplicaAndAPrimary(t *testing.T) {
	e, _, r := promoteEnv(mdbConf(1, "", false, true))
	r.slave["Last_IO_Error"] = "error connecting to master 'josjis_repl@10.0.0.2:3306'\tretry"
	r.slave["Seconds_Behind_Master"] = "7"
	r.slave["Using_Gtid"] = "Slave_Pos"
	res, err := mdbRun(MdbReplStatus, e, `{}`)
	if err != nil {
		t.Fatal(err)
	}
	out := res.(map[string]any)
	if out["role"] != "replica" || out["seconds_behind"] != 7 || out["io_running"] != "Yes" || out["gtid_slave_pos"] != "0-1-48" || out["gtid_io_pos"] != "0-1-50" || out["all_applied"] != false {
		t.Fatalf("%v", out)
	}
	if !strings.Contains(out["last_io_error"].(string), "\tretry") {
		t.Fatalf("escapes: %q", out["last_io_error"])
	}
	r.slave = nil
	res, _ = mdbRun(MdbReplStatus, e, `{}`)
	out = res.(map[string]any)
	if out["role"] != "primary" || out["copy_account"] != true || len(out["replicas"].([]string)) != 2 {
		t.Fatalf("%v", out)
	}
	r.down = true
	res, _ = mdbRun(MdbReplStatus, e, `{}`)
	if out = res.(map[string]any); out["running"] != false {
		t.Fatalf("%v", out)
	}
}

func TestMariaDBDisableAndCleanup(t *testing.T) {
	e, fs, r := promoteEnv(mdbConf(1, "10.0.0.2", true, false))
	r.slave = nil
	r.replAccts = "User\tHost\njosjis_copy\t10.0.0.3\njosjis_repl\t10.0.0.3"
	if _, err := mdbRun(MdbReplCleanup, e, `{}`); err != nil {
		t.Fatal(err)
	}
	sql := r.allSQL()
	if !strings.Contains(sql, "SET SESSION sql_log_bin = 0;\nDROP USER IF EXISTS 'josjis_copy'@'10.0.0.3';\n") || strings.Contains(sql, "'josjis_repl'@'10.0.0.3';") {
		t.Fatalf("cleanup:\n%s", sql)
	}
	fs.files[mdbCertPath], fs.files[mdbKeyPath] = []byte("c"), []byte("k")
	if _, err := mdbRun(MdbReplDisable, e, `{}`); err != nil {
		t.Fatal(err)
	}
	if fs.files[mdbConfPath] != nil || fs.files[mdbKeyPath] != nil || !strings.Contains(r.allSQL(), "DROP USER IF EXISTS 'josjis_repl'@'10.0.0.3'") {
		t.Fatal("not disabled")
	}
	// A replica is not disabled.
	e2, _, _ := promoteEnv(mdbConf(1, "", false, true))
	if _, err := mdbRun(MdbReplDisable, e2, `{}`); err == nil {
		t.Fatal("disabled a replica")
	}
}

func TestParseBatchAndConfReadOnly(t *testing.T) {
	rows := parseBatch("a\tb\nx\\ty\tline\\nbreak\\\\\nshort\n")
	if len(rows) != 1 || rows[0]["a"] != "x\ty" || rows[0]["b"] != "line\nbreak\\" {
		t.Fatalf("%v", rows)
	}
	if parseBatch("") != nil {
		t.Fatal("empty")
	}
	c := confReadOnly(confReadOnly("a = 1\n", true), true)
	if c != "a = 1\nread_only = ON\n" || confReadOnly(c, false) != "a = 1\n" {
		t.Fatalf("%q", c)
	}
	if mdbServerID(netip.MustParseAddr("10.0.0.2")) == mdbServerID(netip.MustParseAddr("10.0.0.3")) {
		t.Fatal("server ids collide")
	}
}
