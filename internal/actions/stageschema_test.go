package actions

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"testing"
)

// The schema-only push: the comparison and the statements it builds, and the
// push itself on the fake server of stage_test.go.

const mLiveSchema = "/*!40101 SET @saved_cs_client     = @@character_set_client */;\n" +
	"/*!40101 SET character_set_client = utf8mb4 */;\n" +
	"CREATE TABLE `users` (\n" +
	"  `id` int(11) NOT NULL AUTO_INCREMENT,\n" +
	"  `name` varchar(100) NOT NULL,\n" +
	"  PRIMARY KEY (`id`)\n" +
	") ENGINE=InnoDB AUTO_INCREMENT=3 DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci;\n" +
	"/*!40101 SET character_set_client = @saved_cs_client */;\n" +
	"CREATE TABLE `orders` (\n" +
	"  `id` int(11) NOT NULL AUTO_INCREMENT,\n" +
	"  `user_id` int(11) NOT NULL,\n" +
	"  PRIMARY KEY (`id`)\n" +
	") ENGINE=InnoDB AUTO_INCREMENT=9 DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci;\n"

const mStagingSchema = "/*!40101 SET @saved_cs_client     = @@character_set_client */;\n" +
	"/*!40101 SET character_set_client = utf8mb4 */;\n" +
	"CREATE TABLE `users` (\n" +
	"  `id` int(11) NOT NULL AUTO_INCREMENT,\n" +
	"  `name` varchar(100) NOT NULL,\n" +
	"  `email` varchar(200) DEFAULT NULL,\n" +
	"  PRIMARY KEY (`id`),\n" +
	"  UNIQUE KEY `email` (`email`)\n" +
	") ENGINE=InnoDB AUTO_INCREMENT=50 DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci;\n" +
	"/*!40101 SET character_set_client = @saved_cs_client */;\n" +
	"CREATE TABLE `orders` (\n" +
	"  `id` int(11) NOT NULL AUTO_INCREMENT,\n" +
	"  `user_id` int(11) NOT NULL,\n" +
	"  PRIMARY KEY (`id`),\n" +
	"  KEY `user_id` (`user_id`),\n" +
	"  CONSTRAINT `orders_user` FOREIGN KEY (`user_id`) REFERENCES `users` (`id`)\n" +
	") ENGINE=InnoDB AUTO_INCREMENT=12 DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci;\n" +
	"CREATE TABLE `coupons` (\n" +
	"  `id` int(11) NOT NULL AUTO_INCREMENT,\n" +
	"  `user_id` int(11) DEFAULT NULL,\n" +
	"  `code` varchar(20) NOT NULL,\n" +
	"  PRIMARY KEY (`id`),\n" +
	"  CONSTRAINT `coupons_user` FOREIGN KEY (`user_id`) REFERENCES `users` (`id`)\n" +
	") ENGINE=InnoDB AUTO_INCREMENT=4 DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci;\n"

func mariaPlan(t *testing.T, stg, live string) ([]schemaChange, []string, string) {
	t.Helper()
	s, err := parseMariaSchema(stg)
	if err != nil {
		t.Fatalf("staging: %v", err)
	}
	l, err := parseMariaSchema(live)
	if err != nil {
		t.Fatalf("live: %v", err)
	}
	cols, tables, parts, refused := schemaDiff(s, l)
	var all []schemaChange
	all = append(append(append(all, cols...), tables...), parts...)
	var b strings.Builder
	for _, c := range all {
		b.WriteString(c.SQL + "\n")
	}
	return all, refused, b.String()
}

func TestMariaDBSchemaPlanOnlyAdds(t *testing.T) {
	ch, refused, sql := mariaPlan(t, mStagingSchema, mLiveSchema)
	if len(refused) != 0 {
		t.Fatalf("refused: %v", refused)
	}
	var got []string
	for _, c := range ch {
		got = append(got, c.Kind+" "+c.Table+"."+c.Name)
	}
	want := "column users.email|table coupons.|key users.email|key orders.user_id|constraint orders.orders_user"
	if strings.Join(got, "|") != want {
		t.Fatalf("changes %q", strings.Join(got, "|"))
	}
	for _, s := range []string{
		"ALTER TABLE `users` ADD COLUMN `email` varchar(200) DEFAULT NULL AFTER `name`;",
		"ALTER TABLE `users` ADD UNIQUE KEY `email` (`email`);",
		"ALTER TABLE `orders` ADD CONSTRAINT `orders_user` FOREIGN KEY (`user_id`) REFERENCES `users` (`id`);",
		"CREATE TABLE `coupons` (\n  `id` int(11) NOT NULL AUTO_INCREMENT,",
		") ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci;",
	} {
		if !strings.Contains(sql, s) {
			t.Errorf("missing %q in\n%s", s, sql)
		}
	}
	if strings.Contains(sql, "AUTO_INCREMENT=") || strings.Contains(sql, "DROP") || strings.Contains(sql, "MODIFY") || strings.Contains(sql, "CHANGE") {
		t.Errorf("%s", sql)
	}
	// The same structure on both sides: nothing to do.
	ch, refused, _ = mariaPlan(t, mLiveSchema, strings.ReplaceAll(mLiveSchema, "AUTO_INCREMENT=9", "AUTO_INCREMENT=999"))
	if len(ch) != 0 || len(refused) != 0 {
		t.Errorf("%v %v", ch, refused)
	}
}

// The real output of mariadb-dump 11.8 (Debian 13) starts with a sandbox
// comment and a trailing space; the first build refused it as an unknown
// statement, so no MariaDB 11 server could plan a push.
func TestMariaDBSchemaParserReadsRealMariaDB11Output(t *testing.T) {
	real := "/*M!999999\\- enable the sandbox mode */ \n" +
		"/*!40101 SET @saved_cs_client     = @@character_set_client */;\n" +
		"/*!40101 SET character_set_client = utf8mb4 */;\n" +
		"CREATE TABLE `items` (\n" +
		"  `id` int(11) NOT NULL AUTO_INCREMENT,\n" +
		"  `name` varchar(100) NOT NULL,\n" +
		"  `price` decimal(10,2) NOT NULL DEFAULT 0.00,\n" +
		"  `created` timestamp NOT NULL DEFAULT current_timestamp(),\n" +
		"  `note` text DEFAULT NULL COMMENT 'free text, with a comma',\n" +
		"  PRIMARY KEY (`id`),\n" +
		"  KEY `name_idx` (`name`),\n" +
		"  KEY `created_idx` (`created`)\n" +
		") ENGINE=InnoDB AUTO_INCREMENT=2 DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_uca1400_ai_ci;\n" +
		"/*!40101 SET character_set_client = @saved_cs_client */;\n" +
		"/*!40101 SET @saved_cs_client     = @@character_set_client */;\n" +
		"/*!40101 SET character_set_client = utf8mb4 */;\n" +
		"CREATE TABLE `orders` (\n" +
		"  `id` bigint(20) unsigned NOT NULL AUTO_INCREMENT,\n" +
		"  `item_id` int(11) NOT NULL,\n" +
		"  `qty` int(11) NOT NULL DEFAULT 1 CHECK (`qty` > 0),\n" +
		"  `status` enum('new','paid','sent') NOT NULL DEFAULT 'new',\n" +
		"  PRIMARY KEY (`id`),\n" +
		"  KEY `item_idx` (`item_id`),\n" +
		"  CONSTRAINT `orders_item` FOREIGN KEY (`item_id`) REFERENCES `items` (`id`) ON DELETE CASCADE\n" +
		") ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_uca1400_ai_ci COMMENT='orders table';\n" +
		"/*!40101 SET character_set_client = @saved_cs_client */;\n"
	d, err := parseMariaSchema(real)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(d.Order, ",") != "items,orders" || len(d.Tables["items"].Items) != 8 || len(d.Tables["orders"].Items) != 7 {
		t.Fatalf("%v %d %d", d.Order, len(d.Tables["items"].Items), len(d.Tables["orders"].Items))
	}
	// Only that exact comment is skipped; another /*M! line is still refused.
	if _, err := parseMariaSchema("/*M!999999\\- enable the sandbox mode */ DROP TABLE x;\n"); err == nil {
		t.Error("a statement after the sandbox comment was accepted")
	}
	if _, err := parseMariaSchema("/*M!100000 DROP TABLE x */\n"); err == nil {
		t.Error("another versioned comment was accepted")
	}
}

func TestMariaDBSchemaPlanRefusesWhatWouldDropOrChange(t *testing.T) {
	for _, c := range []struct {
		name, stg, live, want string
	}{
		{"a dropped table", strings.SplitN(mLiveSchema, "/*!40101 SET character_set_client = @saved_cs_client */;\n", 2)[0], mLiveSchema, "table orders is on live only"},
		{"a dropped column", strings.Replace(mLiveSchema, "  `name` varchar(100) NOT NULL,\n", "", 1), mLiveSchema, "column users.name is on live only"},
		{"a changed type", strings.Replace(mLiveSchema, "`name` varchar(100) NOT NULL", "`name` varchar(20) NOT NULL", 1), mLiveSchema, "column users.name differs"},
		{"a column made NOT NULL", strings.Replace(mLiveSchema, "`user_id` int(11) NOT NULL", "`user_id` int(11) DEFAULT NULL", 1), mLiveSchema, "column orders.user_id differs"},
		{"a dropped primary key", strings.Replace(mLiveSchema, "  `name` varchar(100) NOT NULL,\n  PRIMARY KEY (`id`)\n", "  `name` varchar(100) NOT NULL\n", 1), mLiveSchema, "key users.PRIMARY is on live only"},
		{"other table options", strings.Replace(mLiveSchema, "ENGINE=InnoDB AUTO_INCREMENT=3", "ENGINE=MyISAM AUTO_INCREMENT=3", 1), mLiveSchema, "options of the table users differ"},
	} {
		_, refused, _ := mariaPlan(t, c.stg, c.live)
		if !strings.Contains(strings.Join(refused, "\n"), c.want) {
			t.Errorf("%s: %v", c.name, refused)
		}
	}
}

func TestMariaDBSchemaParserRefusesWhatItDoesNotKnow(t *testing.T) {
	head := "CREATE TABLE `t` (\n  `id` int(11) NOT NULL,\n"
	tail := ") ENGINE=InnoDB;\n"
	for _, c := range []struct{ name, text string }{
		{"a sequence", "CREATE SEQUENCE `s` start with 1;\n"},
		{"a view placeholder", "/*!50001 CREATE VIEW `v` AS select 1 */;\n"},
		{"a statement", "DROP TABLE `users`;\n"},
		{"a hostile table name", "CREATE TABLE `a``; DROP TABLE x; --` (\n  `id` int\n) ENGINE=InnoDB;\n"},
		{"a column with a second statement", head + "  `c` int DEFAULT 1; DROP TABLE `users`; --,\n" + tail},
		{"an unknown line", head + "  PERIOD FOR p (`a`, `b`)\n" + tail},
		{"a hostile key name", head + "  KEY `a b` (`id`)\n" + tail},
		{"options with a second statement", head + "  PRIMARY KEY (`id`)\n) ENGINE=InnoDB; DROP TABLE x;\n"},
		{"a table named twice", head + "  PRIMARY KEY (`id`)\n" + tail + head + "  PRIMARY KEY (`id`)\n" + tail},
		{"a column named twice", head + "  `id` int(11) NOT NULL\n" + tail},
		{"no end", head},
		{"no columns", "CREATE TABLE `t` (\n) ENGINE=InnoDB;\n"},
	} {
		if _, err := parseMariaSchema(c.text); err == nil {
			t.Errorf("%s: accepted", c.name)
		}
	}
	// A line that carries a ";" (inside quotes or not) is refused: each line must stay one piece of one statement.
	stg := strings.Replace(mLiveSchema, "  `name` varchar(100) NOT NULL,\n", "  `name` varchar(100) NOT NULL,\n  `x` varchar(5) DEFAULT 'a;b',\n", 1)
	if _, err := parseMariaSchema(stg); err == nil {
		t.Error("a column line with ; was accepted")
	}
}

// ---- PostgreSQL ----------------------------------------------------------------

func pgCatJSON(t *testing.T, tables [][3]string, cols [][9]string, idx, cons [][4]string, other [][2]string) string {
	t.Helper()
	m := map[string]any{}
	var tl []map[string]any
	for _, x := range tables {
		tl = append(tl, map[string]any{"s": x[0], "t": x[1], "k": x[2], "part": false})
	}
	var cl []map[string]any
	for _, x := range cols {
		cl = append(cl, map[string]any{"s": x[0], "t": x[1], "c": x[2], "type": x[3], "nn": x[4] == "t", "def": x[5], "id": x[6], "gen": x[7], "coll": x[8]})
	}
	var il, kl, ol []map[string]any
	for _, x := range idx {
		il = append(il, map[string]any{"s": x[0], "t": x[1], "i": x[2], "def": x[3]})
	}
	for _, x := range cons {
		kl = append(kl, map[string]any{"s": x[0], "t": x[1], "k": x[2], "def": x[3]})
	}
	for _, x := range other {
		ol = append(ol, map[string]any{"k": x[0], "def": x[1]})
	}
	m["tables"], m["columns"], m["indexes"], m["constraints"], m["other"] = tl, cl, il, kl, ol
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

var pgOther = [][2]string{{"schema public", ""}, {"extension plpgsql", ""}}

func pgLiveCat(t *testing.T) string {
	return pgCatJSON(t, [][3]string{{"public", "accounts", "r"}},
		[][9]string{
			{"public", "accounts", "id", "integer", "t", "nextval('public.accounts_id_seq'::regclass)", "", "", ""},
			{"public", "accounts", "name", "text", "f", "", "", "", ""},
		}, nil, [][4]string{{"public", "accounts", "accounts_pkey", "PRIMARY KEY (id)"}}, pgOther)
}

func pgStagingCat(t *testing.T, extraCols ...[9]string) string {
	cols := [][9]string{
		{"public", "accounts", "id", "integer", "t", "nextval('public.accounts_id_seq'::regclass)", "", "", ""},
		{"public", "accounts", "name", "text", "f", "", "", "", ""},
		{"public", "accounts", "email", "character varying(200)", "f", "", "", "", "pg_catalog.\"C\""},
		{"public", "accounts", "active", "boolean", "t", "true", "", "", ""},
		{"public", "invoices", "id", "integer", "t", "", "a", "", ""},
		{"public", "invoices", "account_id", "integer", "f", "", "", "", ""},
	}
	cols = append(cols, extraCols...)
	return pgCatJSON(t, [][3]string{{"public", "accounts", "r"}, {"public", "invoices", "r"}}, cols,
		[][4]string{{"public", "accounts", "accounts_email_idx", "CREATE INDEX accounts_email_idx ON public.accounts USING btree (email)"}},
		[][4]string{
			{"public", "accounts", "accounts_pkey", "PRIMARY KEY (id)"},
			{"public", "accounts", "accounts_name_check", "CHECK ((length(name) < 200))"},
			{"public", "invoices", "invoices_pkey", "PRIMARY KEY (id)"},
			{"public", "invoices", "invoices_account_fk", "FOREIGN KEY (account_id) REFERENCES public.accounts(id)"},
		}, pgOther)
}

func TestPostgreSQLSchemaPlanOnlyAdds(t *testing.T) {
	s, err := parsePGCatalog([]byte(pgStagingCat(t)))
	if err != nil {
		t.Fatal(err)
	}
	l, err := parsePGCatalog([]byte(pgLiveCat(t)))
	if err != nil {
		t.Fatal(err)
	}
	cols, tables, parts, refused := schemaDiff(s, l)
	if len(refused) != 0 {
		t.Fatalf("%v", refused)
	}
	if len(cols) != 2 || cols[0].SQL != `ALTER TABLE ONLY "public"."accounts" ADD COLUMN "email" character varying(200) COLLATE pg_catalog."C";` ||
		cols[1].SQL != `ALTER TABLE ONLY "public"."accounts" ADD COLUMN "active" boolean DEFAULT true NOT NULL;` {
		t.Errorf("columns %+v", cols)
	}
	// A new table comes whole from pg_dump (its identity column with it).
	if len(tables) != 1 || tables[0].Table != "public.invoices" {
		t.Errorf("tables %+v", tables)
	}
	var ps []string
	for _, p := range parts {
		ps = append(ps, p.SQL)
	}
	if strings.Join(ps, "\n") != "CREATE INDEX accounts_email_idx ON public.accounts USING btree (email);\n"+
		`ALTER TABLE ONLY "public"."accounts" ADD CONSTRAINT "accounts_name_check" CHECK ((length(name) < 200));` {
		t.Errorf("parts %q", ps)
	}
}

func TestPostgreSQLSchemaPlanRefusals(t *testing.T) {
	live, _ := parsePGCatalog([]byte(pgLiveCat(t)))
	for _, c := range []struct {
		name string
		cat  string
		want string
	}{
		{"a changed type", strings.Replace(pgStagingCat(t), `"c":"name","coll":"","def":"","gen":"","id":"","nn":false,"s":"public","t":"accounts","type":"text"`, `"c":"name","coll":"","def":"","gen":"","id":"","nn":false,"s":"public","t":"accounts","type":"character varying(10)"`, 1), "column public.accounts.name differs"},
		{"a column with its own sequence", pgStagingCat(t, [9]string{"public", "accounts", "n", "bigint", "t", "nextval('public.n_seq'::regclass)", "", "", ""}), "own sequence"},
		{"an identity column", pgStagingCat(t, [9]string{"public", "accounts", "n", "bigint", "t", "", "d", "", ""}), "identity"},
		{"a generated column", pgStagingCat(t, [9]string{"public", "accounts", "n", "bigint", "f", "(id * 2)", "", "s", ""}), "generated"},
		{"a default with a second statement", pgStagingCat(t, [9]string{"public", "accounts", "n", "text", "f", "'x'::text; DROP TABLE public.accounts; --", "", "", ""}), "holds a ;"},
		{"a dropped table", pgCatJSON(t, nil, nil, nil, nil, pgOther), "table public.accounts is on live only"},
		{"a new function", strings.Replace(pgStagingCat(t), `"other":[`, `"other":[{"def":"abc","k":"function public.f()"},`, 1), "function public.f() is on staging only"},
	} {
		s, err := parsePGCatalog([]byte(c.cat))
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		_, _, _, refused := schemaDiff(s, live)
		if !strings.Contains(strings.Join(refused, "\n"), c.want) {
			t.Errorf("%s: %v", c.name, refused)
		}
	}
	// Partitions, hostile names and broken JSON.
	part := strings.Replace(pgLiveCat(t), `"k":"r"`, `"k":"p"`, 1)
	s, _ := parsePGCatalog([]byte(part))
	if _, _, _, refused := schemaDiff(s, live); !strings.Contains(strings.Join(refused, " "), "partition") {
		t.Errorf("partitioned: %v", refused)
	}
	for _, bad := range []string{
		strings.Replace(pgLiveCat(t), `"t":"accounts","type":"text"`, `"t":"accounts\"; DROP TABLE x; --","type":"text"`, 1),
		strings.Replace(pgLiveCat(t), `"c":"name"`, `"c":"na me"`, 1),
		`{"tables":[{"s":"public","t":"a\"b","k":"r"}]}`,
		`{"tables":`,
		`{"columns":[{"s":"public","t":"nowhere","c":"x","type":"int"}]}`,
	} {
		if _, err := parsePGCatalog([]byte(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

// ---- the push, end to end ---------------------------------------------------------

// schemaRunner answers the schema reads of both engines on top of the staging
// fake, and records every load.
type schemaRunner struct {
	*stageRunner
	maria   map[string]string // mariadb-dump --no-data output per database
	pgCat   map[string]string // the catalog JSON per database
	pgNew   string            // pg_dump --schema-only of the new tables
	n       int
	loads   []string // what each load was given
	dumpArg []string
	// failLoad, when set, is the error of the next load (then it is cleared).
	failLoad func() error
}

func (r *schemaRunner) RunStream(ctx context.Context, bin string, w io.Writer, args ...string) error {
	switch {
	case bin == mariadbDump && has(args, "--no-data"):
		if err := r.log("schema " + strings.Join(args, " ")); err != nil {
			return err
		}
		_, err := io.WriteString(w, r.maria[args[len(args)-1]])
		return err
	case bin == systemdRun && has(args, pgDump) && has(args, "--schema-only"):
		if err := r.log("schema " + strings.Join(args, " ")); err != nil {
			return err
		}
		r.dumpArg = args
		r.n++
		key := fmt.Sprintf("k%d", r.n) // pg_dump's random key differs each time
		_, err := io.WriteString(w, "--\n-- PostgreSQL database dump\n--\n\\restrict "+key+"\nSET statement_timeout = 0;\n"+r.pgNew+"\\unrestrict "+key+"\n")
		return err
	}
	return r.stageRunner.RunStream(ctx, bin, w, args...)
}

func (r *schemaRunner) RunInput(ctx context.Context, bin string, in []byte, args ...string) ([]byte, error) {
	if bin == systemdRun && has(args, psqlBin) && bytes.Contains(in, []byte("json_build_object")) {
		if err := r.log("catalog " + strings.SplitN(string(in), "\n", 2)[0]); err != nil {
			return nil, err
		}
		db := strings.TrimPrefix(strings.SplitN(string(in), "\n", 2)[0], "\\connect ")
		return []byte(r.pgCat[db]), nil
	}
	return r.stageRunner.RunInput(ctx, bin, in, args...)
}

func (r *schemaRunner) Run(ctx context.Context, bin string, args ...string) ([]byte, error) {
	return r.RunInput(ctx, bin, nil, args...)
}

func (r *schemaRunner) RunPipe(ctx context.Context, bin string, in io.Reader, args ...string) error {
	b, _ := io.ReadAll(in)
	r.loads = append(r.loads, string(b))
	if f := r.failLoad; f != nil {
		r.failLoad = nil
		return f()
	}
	return r.stageRunner.RunPipe(ctx, bin, bytes.NewReader(b), args...)
}

func schemaWorld(t *testing.T, w *stageWorld) *schemaRunner {
	sr := &schemaRunner{stageRunner: w.r, maria: map[string]string{sLiveDB: mLiveSchema, stageDBName(sStg): mStagingSchema}, pgCat: map[string]string{}}
	w.e.Run = sr
	return sr
}

func planOf(t *testing.T, w *stageWorld) map[string]any {
	t.Helper()
	res, err := w.call(SitePushPlan, `{"domain":"`+sStg+`"}`)
	if err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(w.r.calls, "\n"))
	}
	return res
}

func TestSchemaPushAddsToTheLiveMariaDBAndKeepsItsRows(t *testing.T) {
	w, _ := stagedWorld(t, "php")
	sr := schemaWorld(t, w)
	rowsBefore := dbCopy(w.r.dbs[sLiveDB])
	plan := planOf(t, w)
	tok, _ := plan["token"].(string)
	if len(tok) != 64 || len(plan["refused"].([]any)) != 0 || len(plan["changes"].([]any)) != 5 {
		t.Fatalf("plan %v", plan)
	}
	inMaint := false
	w.r.onLoad = func(db string) {
		if db == sLiveDB {
			inMaint = w.site(t, sLive).Maintenance
		}
	}
	w.r.calls = nil
	res, err := w.call(SitePush, pushBody(w, map[string]any{"database": "schema", "schema_token": tok}))
	if err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(w.r.calls, "\n"))
	}
	// The rows are the live ones: nothing was emptied or loaded from staging.
	if !sameMap(w.r.dbs[sLiveDB], rowsBefore) {
		t.Errorf("live rows changed: %v", w.r.dbs[sLiveDB])
	}
	for _, c := range w.r.calls {
		if strings.Contains(c, "DROP TABLE") || (strings.HasPrefix(c, "stream "+mariadbDump) && strings.Contains(c, stageDBName(sStg)) && !strings.Contains(c, "--no-data")) {
			t.Errorf("a replace-everything step ran: %s", c)
		}
	}
	if !inMaint {
		t.Error("the structure changed outside maintenance mode")
	}
	// What ran is exactly the plan, through the restricted loader (never root).
	if len(sr.loads) != 1 || sr.loads[0] != plan["sql"].(string) {
		t.Fatalf("loads %q\nplan %q", sr.loads, plan["sql"])
	}
	load := indexOf(w.r.calls, " --binary-mode --local-infile=0 "+sLiveDB)
	bk := indexOf(w.r.calls, "--databases "+sLiveDB)
	if !(bk >= 0 && bk < load) || !strings.Contains(w.r.calls[load], "--defaults-extra-file="+dbImportDir+"/jjimp_") {
		t.Fatalf("backup %d load %d\n%s", bk, load, strings.Join(w.r.calls, "\n"))
	}
	bd := res["backup_database"].(string)
	if !prePushProtected(w.e)[bd] || res["database_mode"] != "schema" {
		t.Errorf("%v", res)
	}
	lp := w.site(t, sLive).LastPush
	if lp == nil || !lp.Database || lp.DBMode != "schema" || lp.BackupDB != bd || lp.InProgress {
		t.Fatalf("last push %+v", lp)
	}
	// Undo with the database restores the backup taken before the push.
	w.r.dbs[sLiveDB]["late"] = "after"
	if _, err := w.call(SitePushUndo, `{"domain":"`+sLive+`","database":true,"confirm":"`+sLive+`"}`); err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(w.r.calls, "\n"))
	}
	if !sameMap(w.r.dbs[sLiveDB], rowsBefore) {
		t.Errorf("after undo: %v", w.r.dbs[sLiveDB])
	}
}

func TestSchemaPushRunsOnlyThePlanItWasShown(t *testing.T) {
	w, _ := stagedWorld(t, "php")
	sr := schemaWorld(t, w)
	tok := planOf(t, w)["token"].(string)
	// Staging changes after the plan was shown.
	sr.maria[stageDBName(sStg)] = strings.Replace(sr.maria[stageDBName(sStg)], "`code` varchar(20)", "`code` varchar(40)", 1)
	before := snapshotLive(t, w)
	w.r.calls = nil
	_, err := w.call(SitePush, pushBody(w, map[string]any{"database": "schema", "schema_token": tok}))
	if err == nil || !strings.Contains(err.Error(), "changed since the plan was shown") {
		t.Fatalf("%v", err)
	}
	// A made-up token is refused the same way, and neither took a backup or changed anything.
	_, err = w.call(SitePush, pushBody(w, map[string]any{"database": "schema", "schema_token": strings.Repeat("0", 64)}))
	if err == nil || !strings.Contains(err.Error(), "changed since") {
		t.Fatalf("%v", err)
	}
	if !before.same(snapshotLive(t, w)) || len(sr.loads) != 0 {
		t.Error("the live site changed")
	}
	for _, c := range w.r.calls {
		if strings.Contains(c, "--databases") || strings.HasPrefix(c, "pipe ") {
			t.Errorf("ran %s", c)
		}
	}
}

func TestSchemaPushIsRefusedWhenItWouldDropOrChange(t *testing.T) {
	w, _ := stagedWorld(t, "php")
	sr := schemaWorld(t, w)
	sr.maria[stageDBName(sStg)] = strings.Replace(mLiveSchema, "`name` varchar(100)", "`name` varchar(10)", 1)
	plan := planOf(t, w)
	if plan["token"] != "" || !strings.Contains(fmt.Sprint(plan["refused"]), "users.name differs") || plan["sql"] != "" {
		t.Fatalf("%v", plan)
	}
	before := snapshotLive(t, w)
	_, err := w.call(SitePush, pushBody(w, map[string]any{"database": "schema", "schema_token": strings.Repeat("a", 64)}))
	if err == nil || !strings.Contains(err.Error(), "schema-only push is refused") || !strings.Contains(err.Error(), "users.name differs") {
		t.Fatalf("%v", err)
	}
	// Nothing to add is not a push either.
	sr.maria[stageDBName(sStg)] = mLiveSchema
	if p := planOf(t, w); p["token"] != "" || len(p["changes"].([]any)) != 0 {
		t.Fatalf("%v", p)
	}
	_, err = w.call(SitePush, pushBody(w, map[string]any{"database": "schema", "schema_token": strings.Repeat("a", 64)}))
	if err == nil || !strings.Contains(err.Error(), "nothing to push") {
		t.Fatalf("%v", err)
	}
	if !before.same(snapshotLive(t, w)) || len(sr.loads) != 0 {
		t.Error("the live site changed")
	}
}

func TestSchemaPushThatFailsPutsTheLiveDatabaseBack(t *testing.T) {
	w, _ := stagedWorld(t, "php")
	sr := schemaWorld(t, w)
	tok := planOf(t, w)["token"].(string)
	before := snapshotLive(t, w)
	// The first load into the live database fails (a NOT NULL column on a table with rows, say).
	w.r.failOn, w.r.failNth, w.r.seen = "pipe "+mariadbBin, 0, 0
	_, err := w.call(SitePush, pushBody(w, map[string]any{"database": "schema", "schema_token": tok}))
	if err == nil || !strings.Contains(err.Error(), "changing the structure of the live database") || !strings.Contains(err.Error(), "put back as it was") {
		t.Fatalf("%v", err)
	}
	if !before.same(snapshotLive(t, w)) {
		t.Errorf("live after the rollback: %v", w.r.dbs[sLiveDB])
	}
	// The rollback emptied the live database and restored the backup taken first.
	if indexOf(w.r.calls, "DROP TABLE IF EXISTS `"+sLiveDB+"`") < 0 || len(sr.loads) != 2 {
		t.Errorf("no restore:\n%s", strings.Join(w.r.calls, "\n"))
	}
}

func TestSchemaPushGoesThroughTheSQLGuard(t *testing.T) {
	w, _ := stagedWorld(t, "php")
	sr := schemaWorld(t, w)
	// A new column whose default reads a server file: one line, one statement, but
	// the guard refuses it before the client sees it, and the push is put back.
	sr.maria[stageDBName(sStg)] = strings.Replace(mLiveSchema, "  `name` varchar(100) NOT NULL,\n", "  `name` varchar(100) NOT NULL,\n  `x` text DEFAULT (load_file('/etc/shadow')),\n", 1)
	plan := planOf(t, w)
	tok, _ := plan["token"].(string)
	if tok == "" {
		t.Fatalf("%v", plan)
	}
	before := snapshotLive(t, w)
	_, err := w.call(SitePush, pushBody(w, map[string]any{"database": "schema", "schema_token": tok}))
	if err == nil || !strings.Contains(err.Error(), "refused") || !strings.Contains(err.Error(), "put back as it was") {
		t.Fatalf("%v", err)
	}
	if !before.same(snapshotLive(t, w)) {
		t.Error("the live site changed")
	}
}

func TestSchemaPushOfPostgreSQLRunsAsTheDatabasesRole(t *testing.T) {
	w := pgStagedWorld(t)
	sr := schemaWorld(t, w)
	sr.pgCat["pgdb"], sr.pgCat[stageDBName(sStg)] = pgLiveCat(t), pgStagingCat(t)
	sr.pgNew = "SELECT pg_catalog.set_config('search_path', '', false);\nCREATE TABLE public.invoices (\n    id integer NOT NULL,\n    account_id integer\n);\n"
	before := dbCopy(w.r.pg["pgdb"])
	p1 := planOf(t, w)
	p2 := planOf(t, w)
	tok, _ := p1["token"].(string)
	// pg_dump's random \restrict key does not change the plan.
	if tok == "" || tok != p2["token"] || strings.Contains(p1["sql"].(string), "restrict") {
		t.Fatalf("%v\n%v", p1, p2)
	}
	if !has(sr.dumpArg, `--table="public"."invoices"`) || !has(sr.dumpArg, "--no-owner") || !has(sr.dumpArg, "--strict-names") || sr.dumpArg[len(sr.dumpArg)-1] != stageDBName(sStg) {
		t.Errorf("pg_dump %v", sr.dumpArg)
	}
	sql := p1["sql"].(string)
	for _, s := range []string{`ADD COLUMN "email"`, "CREATE TABLE public.invoices", "CREATE INDEX accounts_email_idx", `ADD CONSTRAINT "accounts_name_check"`} {
		if !strings.Contains(sql, s) {
			t.Errorf("missing %s in %s", s, sql)
		}
	}
	if !(strings.Index(sql, `ADD COLUMN "email"`) < strings.Index(sql, "CREATE TABLE public.invoices") && strings.Index(sql, "CREATE TABLE public.invoices") < strings.Index(sql, "CREATE INDEX")) {
		t.Errorf("order: %s", sql)
	}
	w.r.pgRole, sr.loads = nil, nil
	res, err := w.call(SitePush, pushBody(w, map[string]any{"database": "schema", "schema_token": tok}))
	if err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(w.r.calls, "\n"))
	}
	if !sameMap(w.r.pg["pgdb"], before) {
		t.Errorf("live rows: %v", w.r.pg["pgdb"])
	}
	if len(w.r.pgRole) != 1 || w.r.pgRole[0] != "SET ROLE pgdb;" || len(sr.loads) != 1 || sr.loads[0] != "SET ROLE pgdb;\n"+sql {
		t.Fatalf("roles %v loads %q", w.r.pgRole, sr.loads)
	}
	if indexOf(w.r.calls, "DROP OWNED BY pgdb") >= 0 {
		t.Error("the live database was emptied")
	}
	if !strings.HasPrefix(res["backup_database"].(string), "db-postgresql-pgdb-") || w.site(t, sLive).LastPush.DBMode != "schema" {
		t.Errorf("%v", res)
	}
}

func TestSchemaPushOfPostgreSQLRefusesAHostileDefaultAtTheGuard(t *testing.T) {
	w := pgStagedWorld(t)
	sr := schemaWorld(t, w)
	sr.pgCat["pgdb"] = pgLiveCat(t)
	sr.pgCat[stageDBName(sStg)] = pgCatJSON(t, [][3]string{{"public", "accounts", "r"}}, [][9]string{
		{"public", "accounts", "id", "integer", "t", "nextval('public.accounts_id_seq'::regclass)", "", "", ""},
		{"public", "accounts", "name", "text", "f", "", "", "", ""},
		{"public", "accounts", "leak", "text", "f", "pg_read_file('/etc/passwd'::text)", "", "", ""},
	}, nil, [][4]string{{"public", "accounts", "accounts_pkey", "PRIMARY KEY (id)"}}, pgOther)
	before := dbCopy(w.r.pg["pgdb"])
	tok := planOf(t, w)["token"].(string)
	_, err := w.call(SitePush, pushBody(w, map[string]any{"database": "schema", "schema_token": tok}))
	if err == nil || !strings.Contains(err.Error(), "pg_read_file") || !strings.Contains(err.Error(), "put back") {
		t.Fatalf("%v", err)
	}
	if !sameMap(w.r.pg["pgdb"], before) || w.site(t, sLive).Maintenance {
		t.Errorf("live: %v", w.r.pg["pgdb"])
	}
}

func TestSchemaPlanRefusals(t *testing.T) {
	w, _ := stagedWorld(t, "php")
	schemaWorld(t, w)
	for _, c := range []struct{ body, want string }{
		{`{"domain":"` + sLive + `"}`, "not recorded as the staging copy"},
		{`{"domain":"nope.example.com"}`, "not a site"},
		{`{"domain":"../x"}`, "not valid"},
		{`{"domain":"` + sStg + `","sql":"DROP TABLE x"}`, "params are not valid"},
	} {
		if _, err := w.call(SitePushPlan, c.body); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", c.body, err)
		}
	}
	// A pair without a database.
	w2, _ := stagedWorld(t, "static")
	if _, err := w2.call(SitePushPlan, `{"domain":"`+sStg+`"}`); err == nil || !strings.Contains(err.Error(), "no database") {
		t.Errorf("%v", err)
	}
	// A view in the staging database refuses the plan, as it refuses every push.
	w.r.objs = map[string][]string{stageDBName(sStg): {"VIEW\tv\tx@localhost"}}
	if _, err := w.call(SitePushPlan, `{"domain":"`+sStg+`"}`); err == nil || !strings.Contains(err.Error(), "view") {
		t.Errorf("%v", err)
	}
}

func TestLastPushRecordRefusesAnUnknownDatabaseMode(t *testing.T) {
	s := Site{Domain: sLive, Kind: "php", LastPush: &LastPush{Staging: sStg, Database: true, DBMode: "drop"}}
	if s.validateStage() == nil {
		t.Error("an unknown mode was accepted")
	}
	s.LastPush.DBMode = "schema"
	if err := s.validateStage(); err != nil {
		t.Error(err)
	}
}
