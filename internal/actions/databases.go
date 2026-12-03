package actions

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"josjis/internal/validate"
)

const (
	psqlBin       = "/usr/bin/psql"
	mariadbBin    = "/usr/bin/mariadb"
	databasesJSON = "/var/lib/josjis-agent/databases.json"
	maxDatabases  = 100
)

// Database is a database the panel created. Only these can be dropped by the
// panel: it never touches databases it did not make.
type Database struct {
	Engine  string `json:"engine"` // postgresql, mariadb or mongodb
	Name    string `json:"name"`
	User    string `json:"user"`
	Created int64  `json:"created"`
}

var (
	dbMu sync.Mutex

	reservedDBNames = map[string]bool{
		"postgres": true, "template0": true, "template1": true, "mysql": true, "root": true,
		"information_schema": true, "performance_schema": true, "sys": true, "admin": true, "test": true,
		"local": true, "config": true, // MongoDB's own
	}
)

type dbParams struct {
	Engine  string `json:"engine"`
	Name    string `json:"name"`
	Confirm string `json:"confirm,omitempty"`
}

// validate accepts the SQL engines only. Everything that loads SQL, copies a
// database for staging or opens Adminer uses it, so MongoDB never reaches
// code written for SQL.
func (p dbParams) validate() error {
	if p.Engine != "postgresql" && p.Engine != "mariadb" {
		return invalid("the engine must be postgresql or mariadb")
	}
	return p.validateName()
}

// validateAny also accepts MongoDB: for creating, listing, dropping, a new
// password and backups, which have a MongoDB path of their own.
func (p dbParams) validateAny() error {
	if p.Engine != "postgresql" && p.Engine != "mariadb" && p.Engine != "mongodb" {
		return invalid("the engine must be postgresql, mariadb or mongodb")
	}
	return p.validateName()
}

func (p dbParams) validateName() error {
	if err := validate.Identifier(p.Name); err != nil || len(p.Name) > 32 || reservedDBNames[p.Name] {
		return invalid("the name must be 2 to 32 lowercase letters, digits or underscores and not reserved")
	}
	if len(p.Name) < 2 {
		return invalid("the name is too short")
	}
	return nil
}

func dbTarget(raw json.RawMessage) string {
	var p dbParams
	if json.Unmarshal(raw, &p) != nil || p.validateAny() != nil {
		return "invalid"
	}
	return p.Engine + "/" + p.Name
}

const passAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz23456789"

// newPassword returns 24 random characters from an alphabet that needs no
// quoting in SQL.
func newPassword() (string, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	for i := range b {
		b[i] = passAlphabet[int(b[i])%len(passAlphabet)] // slight bias is irrelevant at 24 chars
	}
	return string(b), nil
}

func loadDBs(env *Env) ([]Database, error) {
	b, err := env.Files.ReadFile(databasesJSON)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var l []Database
	return l, json.Unmarshal(b, &l)
}

func saveDBs(env *Env, l []Database) error {
	sort.Slice(l, func(i, j int) bool { return l[i].Engine+l[i].Name < l[j].Engine+l[j].Name })
	b, err := json.Marshal(l)
	if err != nil {
		return err
	}
	return env.Files.WriteAtomic(databasesJSON, b, 0o600)
}

// runSQL feeds statements to the database client on standard input, so a
// password is never part of a command line.
func runSQL(ctx context.Context, env *Env, engine, sql string) error {
	ir, ok := env.Run.(InputRunner)
	if !ok {
		return errors.New("actions: runner cannot take input")
	}
	var err error
	switch engine {
	case "postgresql":
		// A throwaway sandboxed unit running as the postgres user: no PAM, no
		// su, and no setuid calls inside the agent.
		_, err = ir.RunInput(ctx, systemdRun, []byte(sql),
			"--quiet", "--pipe", "--wait", "--collect",
			"--property=User=postgres", "--property=NoNewPrivileges=yes", "--property=ProtectSystem=strict",
			"--property=ProtectHome=yes", "--property=PrivateTmp=yes", "--property=PrivateDevices=yes",
			"--property=RestrictAddressFamilies=AF_UNIX", "--property=CapabilityBoundingSet=",
			"--property=TimeoutStartSec=40",
			psqlBin, "-X", "-q", "-v", "ON_ERROR_STOP=1")
	default:
		_, err = ir.RunInput(ctx, mariadbBin, []byte(sql))
	}
	return err
}

func createSQL(engine, name, pass string) []string {
	if engine == "postgresql" {
		// CREATE DATABASE cannot share a transaction with other statements.
		return []string{
			fmt.Sprintf("CREATE ROLE %s LOGIN PASSWORD '%s';", name, pass),
			fmt.Sprintf("CREATE DATABASE %s OWNER %s;", name, name),
		}
	}
	return []string{
		fmt.Sprintf("CREATE DATABASE `%s` CHARACTER SET utf8mb4;", name),
		fmt.Sprintf("CREATE USER '%s'@'localhost' IDENTIFIED BY '%s';", name, pass),
		fmt.Sprintf("GRANT ALL PRIVILEGES ON `%s`.* TO '%s'@'localhost';", name, name),
	}
}

// createSQLFor is createSQL for the SQL engines and nothing for MongoDB.
func createSQLFor(engine, name, pass string) []string {
	if engine == "mongodb" {
		return nil
	}
	return createSQL(engine, name, pass)
}

func dropSQL(engine, name string) []string {
	if engine == "postgresql" {
		return []string{fmt.Sprintf("DROP DATABASE IF EXISTS %s;", name), fmt.Sprintf("DROP ROLE IF EXISTS %s;", name)}
	}
	return []string{fmt.Sprintf("DROP DATABASE IF EXISTS `%s`;", name), fmt.Sprintf("DROP USER IF EXISTS '%s'@'localhost';", name)}
}

// DBView is a database as listed: what the panel recorded and its size now.
type DBView struct {
	Database
	Size int64 `json:"size,omitempty"`
}

// DBList returns the databases the panel created.
var DBList = &Def{
	Name: "db.list", MinRole: RoleOperator, Timeout: 10 * time.Second,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var none struct{}
		if err := Decode(raw, &none); err != nil {
			return nil, err
		}
		dbMu.Lock()
		defer dbMu.Unlock()
		l, err := loadDBs(env)
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the database list could not be read"}
		}
		sizes := dbSizes(ctx, env)
		out := make([]DBView, 0, len(l))
		for _, d := range l {
			out = append(out, DBView{d, sizes[d.Engine+"/"+d.Name]})
		}
		return map[string]any{"databases": out}, nil
	},
}

// DBCreate creates a database and a user of the same name with a random password.
var DBCreate = &Def{
	Name: "db.create", MinRole: RoleAdmin, Sensitive: true, Timeout: 60 * time.Second, Target: dbTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p dbParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if p.Confirm != "" {
			return nil, invalid("unexpected field")
		}
		if err := p.validateAny(); err != nil {
			return nil, err
		}
		pass, err := createDatabase(ctx, env, p.Engine, p.Name)
		if err != nil {
			return nil, err
		}
		// The password is returned once and stored nowhere.
		return map[string]string{"engine": p.Engine, "name": p.Name, "user": p.Name, "password": pass}, nil
	},
}

// createDatabase makes a database and a user of the same name with a random
// password, and records it. The password is returned and stored nowhere.
func createDatabase(ctx context.Context, env *Env, engine, name string) (string, error) {
	dbMu.Lock()
	defer dbMu.Unlock()
	cur, err := loadDBs(env)
	if err != nil {
		return "", &Error{Code: CodeFailed, Message: "the database list could not be read"}
	}
	if len(cur) >= maxDatabases {
		return "", invalid("too many databases")
	}
	for _, d := range cur {
		if d.Engine == engine && d.Name == name {
			return "", invalid("that database already exists")
		}
	}
	pass, err := newPassword()
	if err != nil {
		return "", &Error{Code: CodeFailed, Message: "could not create a password"}
	}
	if engine == "mongodb" {
		if err := mongoCreateDB(ctx, env, name, pass); err != nil {
			return "", &Error{Code: CodeFailed, Message: "the database could not be created; is MongoDB installed and running?"}
		}
	}
	for _, stmt := range createSQLFor(engine, name, pass) {
		if err := runSQL(ctx, env, engine, stmt); err != nil {
			// Undo what was made so a retry starts clean.
			for _, d := range dropSQL(engine, name) {
				_ = runSQL(ctx, env, engine, d)
			}
			return "", &Error{Code: CodeFailed, Message: "the database could not be created; is the engine installed and running?"}
		}
	}
	now := time.Now()
	if env.Now != nil {
		now = env.Now()
	}
	next := append(cur, Database{Engine: engine, Name: name, User: name, Created: now.Unix()})
	if err := saveDBs(env, next); err != nil {
		return "", &Error{Code: CodeFailed, Message: "the database was created but could not be recorded"}
	}
	return pass, nil
}

// DBDrop deletes a database the panel created, after the caller types its name.
var DBDrop = &Def{
	Name: "db.drop", MinRole: RoleAdmin, Sensitive: true, Timeout: 60 * time.Second, Target: dbTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p dbParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if err := p.validateAny(); err != nil {
			return nil, err
		}
		if p.Confirm != p.Name {
			return nil, invalid("type the database name to confirm")
		}
		dbMu.Lock()
		defer dbMu.Unlock()
		cur, err := loadDBs(env)
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the database list could not be read"}
		}
		next := make([]Database, 0, len(cur))
		found := false
		for _, d := range cur {
			if d.Engine == p.Engine && d.Name == p.Name {
				found = true
				continue
			}
			next = append(next, d)
		}
		if !found {
			return nil, invalid("no such database created by the panel")
		}
		if p.Engine == "mongodb" {
			if err := mongoDropDB(ctx, env, p.Name, true); err != nil {
				return nil, &Error{Code: CodeFailed, Message: "the database could not be dropped"}
			}
		} else {
			for _, stmt := range dropSQL(p.Engine, p.Name) {
				if err := runSQL(ctx, env, p.Engine, stmt); err != nil {
					return nil, &Error{Code: CodeFailed, Message: "the database could not be dropped"}
				}
			}
		}
		if err := saveDBs(env, next); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the database was dropped but the list could not be saved"}
		}
		return map[string]string{"engine": p.Engine, "name": p.Name, "result": "dropped"}, nil
	},
}

// dbSizes asks each engine how big its databases are, in bytes, keyed by
// "engine/name". It is best effort: an engine that is stopped or not
// installed just has no sizes.
func dbSizes(ctx context.Context, env *Env) map[string]int64 {
	out := map[string]int64{}
	c, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	if rows, err := pgQuery(c, env, "SELECT datname, pg_database_size(datname) FROM pg_database WHERE NOT datistemplate;"); err == nil {
		for _, l := range strings.Split(rows, "\n") {
			if f := strings.Split(l, "|"); len(f) == 2 {
				if n, err := strconv.ParseInt(strings.TrimSpace(f[1]), 10, 64); err == nil {
					out["postgresql/"+f[0]] = n
				}
			}
		}
	}
	for name, n := range mongoSizes(c, env) {
		out["mongodb/"+name] = n
	}
	if ir, ok := env.Run.(InputRunner); ok {
		q := []byte("SELECT table_schema, COALESCE(SUM(data_length + index_length), 0) FROM information_schema.tables GROUP BY table_schema;")
		if b, err := ir.RunInput(c, mariadbBin, q, "-N", "-B"); err == nil {
			for _, l := range strings.Split(string(b), "\n") {
				if f := strings.Fields(l); len(f) == 2 {
					if n, err := strconv.ParseInt(f[1], 10, 64); err == nil {
						out["mariadb/"+f[0]] = n
					}
				}
			}
		}
	}
	return out
}

// DBPassword gives a database's user a new random password, shown once. The
// old password stops working at once, so whatever uses it has to be updated.
var DBPassword = &Def{
	Name: "db.password", MinRole: RoleAdmin, Sensitive: true, Timeout: 40 * time.Second, Target: dbTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p dbParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if p.Confirm != "" {
			return nil, invalid("unexpected field")
		}
		if err := p.validateAny(); err != nil {
			return nil, err
		}
		dbMu.Lock()
		defer dbMu.Unlock()
		cur, err := loadDBs(env)
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the database list could not be read"}
		}
		found := false
		for _, d := range cur {
			if d.Engine == p.Engine && d.Name == p.Name {
				found = true
			}
		}
		if !found {
			return nil, invalid("no such database created by the panel")
		}
		pass, err := newPassword()
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "could not create a password"}
		}
		switch p.Engine {
		case "mongodb":
			err = mongoSetPassword(ctx, env, p.Name, pass)
		case "mariadb":
			err = runSQL(ctx, env, p.Engine, fmt.Sprintf("ALTER USER '%s'@'localhost' IDENTIFIED BY '%s';", p.Name, pass))
		default:
			err = runSQL(ctx, env, p.Engine, fmt.Sprintf("ALTER ROLE %s PASSWORD '%s';", p.Name, pass))
		}
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the password could not be changed; is the engine running?"}
		}
		return map[string]string{"engine": p.Engine, "name": p.Name, "user": p.Name, "password": pass}, nil
	},
}
