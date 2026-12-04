package actions

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"sort"
	"strings"
	"time"

	"josjis/internal/validate"
)

// The schema-only push (docs/staging-generic-design.md, "Schema only, as
// built"): the structure of the staging database is compared with the live
// one and only what ADDS something is applied (new tables, new columns, new
// indexes, keys and constraints). Anything else that differs refuses the whole
// push before anything changes. The statements are built from the two
// databases' own catalog and dump output, never from the caller, and are loaded
// by the hardened loader (dbimport.go) behind the SQL guard.

const (
	schemaDumpLimit  = 8 << 20 // (buffered, then copied twice, in a 64 MiB agent) bytes of schema text read from one database
	schemaMaxChanges = 500
)

// schemaChange is one thing a schema-only push adds.
type schemaChange struct {
	Kind  string `json:"kind"` // table, column, index, key, constraint
	Table string `json:"table"`
	Name  string `json:"name,omitempty"`
	SQL   string `json:"sql,omitempty"`
}

// schemaPlan is what a schema-only push would do, or why it cannot.
type schemaPlan struct {
	Engine  string         `json:"engine"`
	Live    string         `json:"live_db"`
	Staging string         `json:"staging_db"`
	Changes []schemaChange `json:"changes"`
	Refused []string       `json:"refused"`
	SQL     string         `json:"sql"`
	Token   string         `json:"token,omitempty"`
}

// schemaItem is a column, index, key or constraint of a table.
type schemaItem struct {
	Kind string // column, index, key, constraint
	Name string
	Def  string // what is compared
	Add  string // the statement that adds it to the existing table ("" when it cannot be added)
	Why  string // why it cannot be added
}

type schemaTable struct {
	Name   string // MariaDB: the table; PostgreSQL: schema.table
	Items  []schemaItem
	Opts   string // MariaDB: the table options, compared
	Create string // MariaDB: the statement that creates it
	Bad    string // a reason this table cannot be handled at all
}

type schemaDB struct {
	Tables map[string]*schemaTable
	Order  []string
	// Other: PostgreSQL objects that are not tables, by kind and name, with
	// what is compared. Any difference refuses the push.
	Other map[string]string
}

func newSchemaDB() *schemaDB {
	return &schemaDB{Tables: map[string]*schemaTable{}, Other: map[string]string{}}
}

func (d *schemaDB) table(name string) *schemaTable {
	t := d.Tables[name]
	if t == nil {
		t = &schemaTable{Name: name}
		d.Tables[name] = t
		d.Order = append(d.Order, name)
	}
	return t
}

// oneStatement says whether a piece of SQL from the catalog can be put into a
// statement without ending it or starting another: no ";" and no line break.
func oneStatement(s string) bool {
	return !strings.ContainsAny(s, ";\n\r\x00")
}

// schemaDiff compares staging with live. adds are in the order they must run:
// columns, then tables, then indexes, keys and constraints.
func schemaDiff(stg, live *schemaDB) (cols, tables, parts []schemaChange, refused []string) {
	for _, n := range live.Order {
		if _, ok := stg.Tables[n]; !ok {
			refused = append(refused, "the table "+n+" is on live only; a schema-only push never drops a table")
		}
	}
	for _, n := range stg.Order {
		st := stg.Tables[n]
		lt, ok := live.Tables[n]
		if st.Bad != "" {
			refused = append(refused, st.Bad)
			continue
		}
		if !ok {
			tables = append(tables, schemaChange{Kind: "table", Table: n, SQL: st.Create})
			continue
		}
		if lt.Bad != "" {
			refused = append(refused, lt.Bad)
			continue
		}
		if st.Opts != lt.Opts {
			refused = append(refused, "the options of the table "+n+" differ (engine, character set, row format or comment); a schema-only push does not change them")
		}
		key := func(i schemaItem) string { return i.Kind + " " + i.Name }
		have := map[string]schemaItem{}
		for _, i := range lt.Items {
			have[key(i)] = i
		}
		want := map[string]bool{}
		for _, i := range st.Items {
			want[key(i)] = true
		}
		for _, i := range lt.Items {
			if !want[key(i)] {
				refused = append(refused, "the "+i.Kind+" "+n+"."+i.Name+" is on live only; a schema-only push never drops anything")
			}
		}
		for _, i := range st.Items {
			l, ok := have[key(i)]
			switch {
			case ok && l.Def != i.Def:
				refused = append(refused, "the "+i.Kind+" "+n+"."+i.Name+" differs between staging and live; a schema-only push only adds, it never changes what is there")
			case ok:
			case i.Add == "":
				refused = append(refused, "the new "+i.Kind+" "+n+"."+i.Name+" cannot be added: "+i.Why)
			case i.Kind == "column":
				cols = append(cols, schemaChange{Kind: i.Kind, Table: n, Name: i.Name, SQL: i.Add})
			default:
				parts = append(parts, schemaChange{Kind: i.Kind, Table: n, Name: i.Name, SQL: i.Add})
			}
		}
	}
	var keys []string
	for k := range stg.Other {
		keys = append(keys, k)
	}
	for k := range live.Other {
		if _, ok := stg.Other[k]; !ok {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		s, inS := stg.Other[k]
		l, inL := live.Other[k]
		switch {
		case !inL:
			refused = append(refused, "the "+k+" is on staging only; a schema-only push carries tables, columns, indexes and constraints only")
		case !inS:
			refused = append(refused, "the "+k+" is on live only; a schema-only push never drops anything")
		case s != l:
			refused = append(refused, "the "+k+" differs between staging and live; a schema-only push carries tables, columns, indexes and constraints only")
		}
	}
	return
}

// ---- MariaDB -----------------------------------------------------------------

var (
	mTableHeadRe = regexp.MustCompile("^CREATE TABLE `([A-Za-z0-9_]{1,64})` \\($")
	mColumnRe    = regexp.MustCompile("^`([A-Za-z0-9_]{1,64})` \\S.*$")
	mPrimaryRe   = regexp.MustCompile(`^PRIMARY KEY \(`)
	mKeyRe       = regexp.MustCompile("^((UNIQUE|FULLTEXT|SPATIAL|VECTOR) )?KEY `([A-Za-z0-9_]{1,64})` [(]")
	mConstrRe    = regexp.MustCompile("^CONSTRAINT `([A-Za-z0-9_]{1,64})` (FOREIGN KEY|CHECK|UNIQUE|PRIMARY KEY) ")
	mAutoIncRe   = regexp.MustCompile(` AUTO_INCREMENT=[0-9]+`)
)

const mSandboxLine = `/*M!999999\- enable the sandbox mode */`

// parseMariaSchema reads the output of mariadb-dump --no-data --compact: one
// CREATE TABLE per table, each column, key and option on a line of its own (the
// server's SHOW CREATE TABLE writes them so). Anything of another shape is an
// error: the push is refused rather than guessed.
func parseMariaSchema(text string) (*schemaDB, error) {
	d := newSchemaDB()
	var t *schemaTable
	var body []string
	inOpts := false
	opts := ""
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	for _, raw := range lines {
		l := strings.TrimRight(raw, " \t")
		switch {
		case t == nil:
			s := strings.TrimSpace(l)
			if s == "" || strings.HasPrefix(s, "-- ") || s == "--" {
				continue
			}
			if m := mTableHeadRe.FindStringSubmatch(s); m != nil {
				if _, dup := d.Tables[m[1]]; dup {
					return nil, errors.New("the table " + m[1] + " appears twice")
				}
				t, body, inOpts, opts = d.table(m[1]), nil, false, ""
				continue
			}
			// The client character set lines of the dump, and nothing else.
			if strings.HasPrefix(s, "/*!") && strings.HasSuffix(s, "*/;") && !strings.Contains(strings.ToUpper(s), "CREATE") {
				continue
			}
			// mariadb-dump of MariaDB 10.11.8+ and 11.x starts with this
			// comment (it puts the client in sandbox mode when loaded).
			if s == mSandboxLine {
				continue
			}
			return nil, errors.New("the schema has a statement the push does not handle: " + clipSchema(s))
		case inOpts:
			opts += "\n" + strings.TrimSpace(l)
			if strings.HasSuffix(l, ";") {
				if err := finishMariaTable(t, body, opts); err != nil {
					return nil, err
				}
				t = nil
			}
		default:
			s := strings.TrimSpace(l)
			if strings.HasPrefix(s, ")") {
				opts = s
				if strings.HasSuffix(s, ";") {
					if err := finishMariaTable(t, body, opts); err != nil {
						return nil, err
					}
					t = nil
				} else {
					inOpts = true
				}
				continue
			}
			body = append(body, strings.TrimSuffix(s, ","))
		}
	}
	if t != nil {
		return nil, errors.New("the schema ends inside the table " + t.Name)
	}
	return d, nil
}

func clipSchema(s string) string {
	if len(s) > 80 {
		return s[:80] + "…"
	}
	return s
}

func finishMariaTable(t *schemaTable, body []string, opts string) error {
	q := "`" + t.Name + "`"
	opts = mAutoIncRe.ReplaceAllString(opts, "")
	// The options must be one statement's end: ")" first, ";" last and nowhere else.
	if strings.Count(opts, ";") != 1 || !strings.HasSuffix(opts, ";") || strings.ContainsAny(opts, "\r\x00") {
		return errors.New("the options of the table " + t.Name + " are not understood")
	}
	t.Opts = opts
	prev := ""
	for _, l := range body {
		if l == "" || !oneStatement(l) {
			return errors.New("a line of the table " + t.Name + " is not understood")
		}
		var it schemaItem
		switch {
		case mColumnRe.MatchString(l):
			name := mColumnRe.FindStringSubmatch(l)[1]
			pos := " FIRST"
			if prev != "" {
				pos = " AFTER `" + prev + "`"
			}
			it = schemaItem{Kind: "column", Name: name, Def: l, Add: "ALTER TABLE " + q + " ADD COLUMN " + l + pos + ";"}
			prev = name
		case mPrimaryRe.MatchString(l):
			it = schemaItem{Kind: "key", Name: "PRIMARY", Def: l, Add: "ALTER TABLE " + q + " ADD " + l + ";"}
		case mKeyRe.MatchString(l):
			it = schemaItem{Kind: "key", Name: mKeyRe.FindStringSubmatch(l)[3], Def: l, Add: "ALTER TABLE " + q + " ADD " + l + ";"}
		case mConstrRe.MatchString(l):
			it = schemaItem{Kind: "constraint", Name: mConstrRe.FindStringSubmatch(l)[1], Def: l, Add: "ALTER TABLE " + q + " ADD " + l + ";"}
		default:
			return errors.New("a line of the table " + t.Name + " is not understood: " + clipSchema(l))
		}
		for _, o := range t.Items {
			if o.Kind == it.Kind && o.Name == it.Name {
				return errors.New("the table " + t.Name + " names " + it.Name + " twice")
			}
		}
		t.Items = append(t.Items, it)
	}
	if len(body) == 0 {
		return errors.New("the table " + t.Name + " has no columns")
	}
	t.Create = "CREATE TABLE " + q + " (\n  " + strings.Join(body, ",\n  ") + "\n" + opts
	return nil
}

// mariaSchemaDump reads the structure of a MariaDB database: tables only, no
// rows, no triggers, no routines.
func mariaSchemaDump(ctx context.Context, sr StreamRunner, db string) (string, error) {
	var buf bytes.Buffer
	w := &limitWriter{w: &buf, left: schemaDumpLimit + 1}
	if err := sr.RunStream(ctx, mariadbDump, w, "--no-data", "--compact", "--skip-triggers", "--skip-comments", db); err != nil {
		return "", err
	}
	if buf.Len() > schemaDumpLimit {
		return "", errors.New("the schema is larger than 8 MiB")
	}
	return buf.String(), nil
}

// ---- PostgreSQL --------------------------------------------------------------

var pgNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,62}$`)

func pgQ(name string) string { return `"` + name + `"` }

// pgCatalogSQL reads what a schema-only push compares, as one JSON document.
// search_path is pg_catalog only, so every type, table and function in the
// definitions comes out schema-qualified (as pg_dump does it).
const pgCatalogSQL = `SET search_path = pg_catalog;
WITH ns AS (
  SELECT n.oid, n.nspname FROM pg_namespace n
  WHERE n.nspname NOT IN ('pg_catalog', 'information_schema') AND n.nspname NOT LIKE 'pg\_toast%' AND n.nspname NOT LIKE 'pg\_temp\_%'
    AND NOT EXISTS (SELECT 1 FROM pg_depend e WHERE e.classid = 'pg_namespace'::regclass AND e.objid = n.oid AND e.deptype = 'e')
), ext AS (
  SELECT classid, objid FROM pg_depend WHERE deptype = 'e'
), tbl AS (
  SELECT c.oid, n.nspname, c.relname, c.relkind, c.relispartition FROM pg_class c JOIN ns n ON n.oid = c.relnamespace
  WHERE c.relkind IN ('r', 'p') AND NOT EXISTS (SELECT 1 FROM ext WHERE ext.classid = 'pg_class'::regclass AND ext.objid = c.oid)
)
SELECT json_build_object(
 'tables', (SELECT coalesce(json_agg(json_build_object('s', nspname, 't', relname, 'k', relkind::text, 'part', relispartition) ORDER BY nspname, relname), '[]'::json) FROM tbl),
 'columns', (SELECT coalesce(json_agg(json_build_object('s', t.nspname, 't', t.relname, 'c', a.attname, 'type', format_type(a.atttypid, a.atttypmod), 'nn', a.attnotnull,
     'def', pg_get_expr(d.adbin, d.adrelid), 'id', a.attidentity::text, 'gen', a.attgenerated::text,
     'coll', CASE WHEN a.attcollation <> 0 AND a.attcollation <> ty.typcollation THEN quote_ident(cn.nspname) || '.' || quote_ident(co.collname) END) ORDER BY t.nspname, t.relname, a.attnum), '[]'::json)
   FROM tbl t JOIN pg_attribute a ON a.attrelid = t.oid AND a.attnum > 0 AND NOT a.attisdropped
   JOIN pg_type ty ON ty.oid = a.atttypid
   LEFT JOIN pg_attrdef d ON d.adrelid = a.attrelid AND d.adnum = a.attnum
   LEFT JOIN pg_collation co ON co.oid = a.attcollation LEFT JOIN pg_namespace cn ON cn.oid = co.collnamespace),
 'indexes', (SELECT coalesce(json_agg(json_build_object('s', t.nspname, 't', t.relname, 'i', i.relname, 'def', pg_get_indexdef(i.oid)) ORDER BY t.nspname, t.relname, i.relname), '[]'::json)
   FROM tbl t JOIN pg_index x ON x.indrelid = t.oid JOIN pg_class i ON i.oid = x.indexrelid
   WHERE NOT EXISTS (SELECT 1 FROM pg_constraint k WHERE k.conindid = i.oid AND k.contype IN ('p', 'u', 'x'))),
 'constraints', (SELECT coalesce(json_agg(json_build_object('s', t.nspname, 't', t.relname, 'k', k.conname, 'def', pg_get_constraintdef(k.oid)) ORDER BY t.nspname, t.relname, k.conname), '[]'::json)
   FROM tbl t JOIN pg_constraint k ON k.conrelid = t.oid WHERE k.contype IN ('p', 'u', 'f', 'c', 'x')),
 'other', (SELECT coalesce(json_agg(json_build_object('k', o.k, 'def', o.def) ORDER BY o.k), '[]'::json) FROM (
   SELECT 'schema ' || nspname AS k, '' AS def FROM ns
   UNION ALL
   SELECT CASE c.relkind WHEN 'v' THEN 'view ' WHEN 'm' THEN 'materialized view ' WHEN 'S' THEN 'sequence ' WHEN 'f' THEN 'foreign table ' ELSE 'type ' END || n.nspname || '.' || c.relname,
          CASE WHEN c.relkind IN ('v', 'm') THEN coalesce(pg_get_viewdef(c.oid), '') ELSE '' END
     FROM pg_class c JOIN ns n ON n.oid = c.relnamespace
     WHERE c.relkind IN ('v', 'm', 'S', 'f', 'c') AND NOT EXISTS (SELECT 1 FROM ext WHERE ext.classid = 'pg_class'::regclass AND ext.objid = c.oid)
       AND NOT (c.relkind = 'S' AND EXISTS (SELECT 1 FROM pg_depend d WHERE d.classid = 'pg_class'::regclass AND d.objid = c.oid AND d.refclassid = 'pg_class'::regclass AND d.deptype IN ('a', 'i')))
   UNION ALL
   SELECT 'function ' || n.nspname || '.' || p.proname || '(' || pg_get_function_identity_arguments(p.oid) || ')',
          md5(coalesce(p.prosrc, '') || ' ' || p.prorettype::regtype::text || ' ' || p.prokind::text)
     FROM pg_proc p JOIN ns n ON n.oid = p.pronamespace
     WHERE NOT EXISTS (SELECT 1 FROM ext WHERE ext.classid = 'pg_proc'::regclass AND ext.objid = p.oid)
   UNION ALL
   SELECT 'type ' || n.nspname || '.' || t.typname,
          t.typtype::text || ' ' || coalesce((SELECT string_agg(e.enumlabel, ',' ORDER BY e.enumsortorder) FROM pg_enum e WHERE e.enumtypid = t.oid), '') || ' ' || coalesce(format_type(NULLIF(t.typbasetype, 0), t.typtypmod), '')
     FROM pg_type t JOIN ns n ON n.oid = t.typnamespace
     WHERE t.typtype IN ('e', 'd', 'r', 'm') AND NOT EXISTS (SELECT 1 FROM ext WHERE ext.classid = 'pg_type'::regclass AND ext.objid = t.oid)
   UNION ALL
   SELECT 'trigger ' || n.nspname || '.' || c.relname || '.' || g.tgname, pg_get_triggerdef(g.oid)
     FROM pg_trigger g JOIN pg_class c ON c.oid = g.tgrelid JOIN ns n ON n.oid = c.relnamespace WHERE NOT g.tgisinternal
   UNION ALL
   SELECT 'extension ' || extname, '' FROM pg_extension
 ) o)
);
`

type pgCatalog struct {
	Tables []struct {
		S, T, K string
		Part    bool
	} `json:"tables"`
	Columns []struct {
		S, T, C, Type string
		NN            bool   `json:"nn"`
		Def           string `json:"def"`
		ID            string `json:"id"`
		Gen           string `json:"gen"`
		Coll          string `json:"coll"`
	} `json:"columns"`
	Indexes []struct {
		S, T, I, Def string
	} `json:"indexes"`
	Constraints []struct {
		S, T, K, Def string
	} `json:"constraints"`
	Other []struct {
		K, Def string
	} `json:"other"`
}

// parsePGCatalog turns the catalog JSON into what is compared, with the
// statements that add each part to an existing table.
func parsePGCatalog(raw []byte) (*schemaDB, error) {
	var c pgCatalog
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, errors.New("the catalog could not be read")
	}
	d := newSchemaDB()
	badName := func(names ...string) bool {
		for _, n := range names {
			if !pgNameRe.MatchString(n) {
				return true
			}
		}
		return false
	}
	for _, t := range c.Tables {
		if badName(t.S, t.T) {
			return nil, errors.New("the database has a table whose name JosJis does not handle")
		}
		tb := d.table(t.S + "." + t.T)
		if t.K != "r" || t.Part {
			tb.Bad = "the table " + tb.Name + " is partitioned or a partition; a schema-only push does not handle partitions"
		}
	}
	for _, col := range c.Columns {
		if badName(col.S, col.T, col.C) {
			return nil, errors.New("the database has a column whose name JosJis does not handle")
		}
		tb, ok := d.Tables[col.S+"."+col.T]
		if !ok {
			return nil, errors.New("the catalog is not consistent")
		}
		def := col.Type
		if col.Coll != "" {
			def += " COLLATE " + col.Coll
		}
		if col.Def != "" {
			def += " DEFAULT " + col.Def
		}
		if col.NN {
			def += " NOT NULL"
		}
		it := schemaItem{Kind: "column", Name: col.C, Def: def + " |identity=" + col.ID + " |generated=" + col.Gen}
		switch {
		case col.ID != "" || col.Gen != "" || strings.Contains(strings.ToLower(col.Def), "nextval("):
			it.Why = "it needs its own sequence, an identity or a generated value; add it on live by hand or use replace everything"
		case !oneStatement(def):
			it.Why = "its definition holds a ; or a line break"
		case col.NN && col.Def == "":
			// Only reached for a new column of a table live already has: a new
			// table is made whole. Its rows are not counted; it would work on an
			// empty table, but a push cannot know the table stays empty.
			it.Why = "it is NOT NULL with no default, which PostgreSQL refuses on a table that has rows (it works only on an empty table); give it a default or allow NULL on staging, or add it on live by hand"
		default:
			it.Add = "ALTER TABLE ONLY " + pgQ(col.S) + "." + pgQ(col.T) + " ADD COLUMN " + pgQ(col.C) + " " + def + ";"
		}
		tb.Items = append(tb.Items, it)
	}
	for _, ix := range c.Indexes {
		if badName(ix.S, ix.T, ix.I) {
			return nil, errors.New("the database has an index whose name JosJis does not handle")
		}
		tb, ok := d.Tables[ix.S+"."+ix.T]
		if !ok {
			return nil, errors.New("the catalog is not consistent")
		}
		it := schemaItem{Kind: "index", Name: ix.I, Def: ix.Def}
		if oneStatement(ix.Def) && strings.HasPrefix(ix.Def, "CREATE ") {
			it.Add = ix.Def + ";"
		} else {
			it.Why = "its definition is not understood"
		}
		tb.Items = append(tb.Items, it)
	}
	for _, k := range c.Constraints {
		if badName(k.S, k.T, k.K) {
			return nil, errors.New("the database has a constraint whose name JosJis does not handle")
		}
		tb, ok := d.Tables[k.S+"."+k.T]
		if !ok {
			return nil, errors.New("the catalog is not consistent")
		}
		it := schemaItem{Kind: "constraint", Name: k.K, Def: k.Def}
		if oneStatement(k.Def) {
			it.Add = "ALTER TABLE ONLY " + pgQ(k.S) + "." + pgQ(k.T) + " ADD CONSTRAINT " + pgQ(k.K) + " " + k.Def + ";"
		} else {
			it.Why = "its definition holds a ; or a line break"
		}
		tb.Items = append(tb.Items, it)
	}
	for _, o := range c.Other {
		d.Other[o.K] = o.Def
	}
	return d, nil
}

// pgSchemaCatalog asks PostgreSQL for the catalog of one database, as the
// postgres user in the sandboxed unit of every query.
func pgSchemaCatalog(ctx context.Context, env *Env, db string) ([]byte, error) {
	if !sqlTableRe.MatchString(db) || reservedDBNames[db] {
		return nil, errors.New("that database cannot be read")
	}
	out, err := pgQuery(ctx, env, "\\connect "+db+"\n"+pgCatalogSQL)
	if err != nil {
		return nil, err
	}
	return []byte(out), nil
}

var pgRestrictLineRe = regexp.MustCompile(`^\\(un)?restrict [A-Za-z0-9]{1,100}$`)

// pgNewTablesDump is the structure of the new tables, as pg_dump writes it
// (their sequences, defaults, keys and indexes with them), without owners or
// grants. pg_dump's own lock on meta-commands (\restrict with a random key) is
// left out, so the same tables give the same text.
func pgNewTablesDump(ctx context.Context, sr StreamRunner, db string, tables []string) (string, error) {
	args := pgSandbox("--property=RestrictAddressFamilies=AF_UNIX", "--property=TimeoutStartSec=600",
		pgDump, "--schema-only", "--no-owner", "--no-acl", "--strict-names")
	for _, t := range tables {
		s, n, ok := strings.Cut(t, ".")
		if !ok || !pgNameRe.MatchString(s) || !pgNameRe.MatchString(n) {
			return "", errors.New("a table name is not valid")
		}
		args = append(args, "--table="+pgQ(s)+"."+pgQ(n))
	}
	args = append(args, db)
	var buf bytes.Buffer
	w := &limitWriter{w: &buf, left: schemaDumpLimit + 1}
	if err := sr.RunStream(ctx, systemdRun, w, args...); err != nil {
		return "", err
	}
	if buf.Len() > schemaDumpLimit {
		return "", errors.New("the schema is larger than 8 MiB")
	}
	var out []string
	for _, l := range strings.Split(buf.String(), "\n") {
		if pgRestrictLineRe.MatchString(strings.TrimRight(l, "\r")) {
			continue
		}
		out = append(out, l)
	}
	return strings.Join(out, "\n"), nil
}

// ---- the plan ----------------------------------------------------------------

// buildSchemaPlan compares the staging database with the live one and returns
// what a schema-only push would run. It only reads.
func buildSchemaPlan(ctx context.Context, env *Env, sr StreamRunner, engine, staging, live string) (*schemaPlan, error) {
	if validate.Identifier(staging) != nil || validate.Identifier(live) != nil || staging == live {
		return nil, invalid("the database pair is not valid")
	}
	p := &schemaPlan{Engine: engine, Live: live, Staging: staging, Changes: []schemaChange{}, Refused: []string{}}
	var stg, lv *schemaDB
	read := func(db string) (*schemaDB, error) {
		if engine == "postgresql" {
			raw, err := pgSchemaCatalog(ctx, env, db)
			if err != nil {
				return nil, &Error{Code: CodeFailed, Message: "the structure of " + db + " could not be read"}
			}
			d, err := parsePGCatalog(raw)
			if err != nil {
				return nil, invalid("the structure of %s: %s", db, err.Error())
			}
			return d, nil
		}
		text, err := mariaSchemaDump(ctx, sr, db)
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the structure of " + db + " could not be read"}
		}
		d, err := parseMariaSchema(text)
		if err != nil {
			return nil, invalid("the structure of %s: %s", db, err.Error())
		}
		return d, nil
	}
	var err error
	if stg, err = read(staging); err != nil {
		return nil, err
	}
	if lv, err = read(live); err != nil {
		return nil, err
	}
	cols, tables, parts, refused := schemaDiff(stg, lv)
	p.Refused = append(p.Refused, refused...)
	if n := len(cols) + len(tables) + len(parts); n > schemaMaxChanges {
		p.Refused = append(p.Refused, "more than 500 changes; use replace everything, or push in smaller steps")
	}
	if len(p.Refused) > 0 {
		return p, nil
	}
	var b strings.Builder
	if engine == "postgresql" {
		b.WriteString("SELECT pg_catalog.set_config('search_path', '', false);\n")
	}
	for _, c := range cols {
		b.WriteString(c.SQL + "\n")
	}
	if len(tables) > 0 {
		if engine == "postgresql" {
			var names []string
			for _, t := range tables {
				names = append(names, t.Table)
			}
			dump, err := pgNewTablesDump(ctx, sr, staging, names)
			if err != nil {
				return nil, &Error{Code: CodeFailed, Message: "the new tables of " + staging + " could not be read"}
			}
			b.WriteString(dump)
			if !strings.HasSuffix(dump, "\n") {
				b.WriteString("\n")
			}
			b.WriteString("SELECT pg_catalog.set_config('search_path', '', false);\n")
		} else {
			b.WriteString("SET FOREIGN_KEY_CHECKS=0;\n")
			for _, t := range tables {
				b.WriteString(t.SQL + "\n")
			}
			b.WriteString("SET FOREIGN_KEY_CHECKS=1;\n")
		}
	}
	for _, c := range parts {
		b.WriteString(c.SQL + "\n")
	}
	p.Changes = append(append(append(p.Changes, cols...), tables...), parts...)
	if len(p.Changes) == 0 {
		return p, nil
	}
	p.SQL = b.String()
	sum := sha256.Sum256([]byte(engine + "\x00" + staging + "\x00" + live + "\x00" + p.SQL))
	p.Token = hex.EncodeToString(sum[:])
	return p, nil
}

// schemaPairOf finds the database pair of a staging site and checks what every
// schema-only plan and push needs.
func schemaPairOf(ctx context.Context, env *Env, domain string) (Site, Site, *StageDB, error) {
	stg, err := stageFind(env, domain)
	if err != nil {
		return Site{}, Site{}, nil, err
	}
	if stg.StagingOf == "" || validate.Domain(stg.StagingOf) != nil || stg.StagingOf == domain {
		return Site{}, Site{}, nil, invalid("%s is not recorded as the staging copy of another site; link the pair first", domain)
	}
	live, err := stageFind(env, stg.StagingOf)
	if err != nil {
		return Site{}, Site{}, nil, err
	}
	if stg.StageDB == nil {
		return Site{}, Site{}, nil, invalid("no database is recorded for this pair; link it with the database pair first")
	}
	db := stg.StageDB
	for _, n := range []string{db.Live, db.Staging} {
		if err := stageDBKnown(env, db.Engine, n); err != nil {
			return Site{}, Site{}, nil, err
		}
		if err := dbPlainTables(ctx, env, db.Engine, n); err != nil {
			return Site{}, Site{}, nil, err
		}
	}
	if err := stageEngineInstalled(ctx, env, db.Engine); err != nil {
		return Site{}, Site{}, nil, err
	}
	return stg, live, db, nil
}

// SitePushPlan shows what a schema-only push from a staging site would change
// on its live database, and what it refuses. It only reads.
var SitePushPlan = &Def{
	Name: "site.push.plan", MinRole: RoleAdmin, Timeout: 2 * time.Minute, Target: stageTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p struct {
			Domain string `json:"domain"`
		}
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if validate.Domain(p.Domain) != nil {
			return nil, invalid("the domain is not valid")
		}
		sr, ok := env.Run.(StreamRunner)
		if !ok {
			return nil, &Error{Code: CodeFailed, Message: "reading the schema is not available here"}
		}
		stg, live, db, err := schemaPairOf(ctx, env, p.Domain)
		if err != nil {
			return nil, err
		}
		for _, s := range []Site{stg, live} {
			if err := stageEligible(env, s); err != nil {
				return nil, err
			}
		}
		plan, err := buildSchemaPlan(ctx, env, sr, db.Engine, db.Staging, db.Live)
		if err != nil {
			return nil, err
		}
		return map[string]any{"staging": stg.Domain, "live": live.Domain, "engine": plan.Engine, "live_db": plan.Live, "staging_db": plan.Staging,
			"changes": plan.Changes, "refused": plan.Refused, "sql": plan.SQL, "token": plan.Token}, nil
	},
}

func init() {
	RegisterDefs(SitePushPlan)
	permissionDocs["site.push.plan"] = permissionInfo{EffectRead, "Compares the structure of a staging copy's database with its live database and lists what a schema-only push would add (tables, columns, indexes, keys, constraints), the statements it would run, and what it refuses. Reads the two databases' structure only."}
}
