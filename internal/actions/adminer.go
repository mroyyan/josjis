package actions

import (
	"context"
	"crypto/rand"
	"crypto/sha512"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"
)

// Adminer is a database browser (one PHP file). It is never left running: a
// session starts it for ONE database with a temporary database user that
// can reach only that database, behind a secret key, in a sandbox that can
// reach nothing but the local database server, and everything goes away after
// half an hour or when the session is closed. The panel is the only door to it.

const (
	adminerVersion = "6.3.1"
	adminerURL     = "https://github.com/vrana/adminer/releases/download/v" + adminerVersion + "/adminer-" + adminerVersion + "-en.php"
	adminerPath    = "/usr/local/bin/josjis-adminer.php"
	adminerRouter  = "/usr/local/bin/josjis-adminer-router.php"
	adminerState   = "/var/lib/josjis-agent/adminer.json"
	adminerLife    = 30 * time.Minute
	maxAdminer     = 3
	adminerUnitPfx = "josjis-adminer-"
)

// adminerSHA512 is the SHA-512 of that release file. A variable only so a test
// can stand in a small file.
var adminerSHA512 = "8baad4487af6a62aae43b895be8af5afcc77b08a46b213156a5623b90ed7675f09695b367f053a1f0894398a745017ebc88c16d38fa4d618a8be158f4a16aa13"

// adminerRouterPHP answers every request, and only when it carries the session
// key (read from a credential only this service can see). Another local user
// that finds the port gets nothing.
const adminerRouterPHP = `<?php
$key = @file_get_contents(getenv("CREDENTIALS_DIRECTORY") . "/key");
if ($key === false || $key === "" || !hash_equals(trim($key), (string)($_SERVER["HTTP_X_JOSJIS_KEY"] ?? ""))) {
	http_response_code(403);
	echo "forbidden";
	return true;
}
include "` + adminerPath + `";
return true;
`

type adminerSession struct {
	ID      string `json:"id"`
	Engine  string `json:"engine"`
	DB      string `json:"db"`
	User    string `json:"user"`
	Expires int64  `json:"expires"`
}

var adminerMu sync.Mutex

func loadAdminer(env *Env) []adminerSession {
	var l []adminerSession
	if b, err := env.Files.ReadFile(adminerState); err == nil {
		_ = json.Unmarshal(b, &l)
	}
	return l
}

func saveAdminer(env *Env, l []adminerSession) {
	if b, err := json.Marshal(l); err == nil {
		_ = env.Files.WriteAtomic(adminerState, b, 0o600)
	}
}

func adminerKeyFile(id string) string { return "/var/lib/josjis-agent/adminer-" + id + ".key" }

func adminerOK(env *Env) bool {
	data, err := env.Files.ReadFile(adminerPath)
	if err != nil {
		return false
	}
	sum := sha512.Sum512(data)
	return hex.EncodeToString(sum[:]) == adminerSHA512
}

// ensureAdminer puts the pinned Adminer and the router in place.
func ensureAdminer(ctx context.Context, env *Env) error {
	if !adminerOK(env) {
		work := webRoot + "/.josjis-work-adminer"
		_ = env.Files.RemoveAll(work)
		if err := env.Files.MkdirAll(work, 0o755); err != nil {
			return &Error{Code: CodeFailed, Message: "the work folder could not be created"}
		}
		defer env.Files.RemoveAll(work)
		if err := env.Files.Chown(work, unprivileged, unprivileged); err != nil {
			return &Error{Code: CodeFailed, Message: "the work folder could not be prepared"}
		}
		file := work + "/adminer.php"
		args := []string{curlBin, "--fail", "--silent", "--show-error", "--location", "--proto", "=https", "--tlsv1.2", "--max-filesize", "2000000", "-o", file, adminerURL}
		if _, err := env.Run.Run(ctx, systemdRun, sandboxArgv(work, true, args...)...); err != nil {
			return &Error{Code: CodeFailed, Message: "Adminer could not be downloaded"}
		}
		data, err := env.Files.ReadFile(file)
		if err != nil {
			return &Error{Code: CodeFailed, Message: "the downloaded file could not be read"}
		}
		sum := sha512.Sum512(data)
		if hex.EncodeToString(sum[:]) != adminerSHA512 {
			return &Error{Code: CodeFailed, Message: "the Adminer download did not match its pinned checksum, so it was discarded"}
		}
		if err := env.Files.WriteAtomic(adminerPath, data, 0o644); err != nil {
			return &Error{Code: CodeFailed, Message: "Adminer could not be put in place"}
		}
	}
	if cur, _ := env.Files.ReadFile(adminerRouter); string(cur) != adminerRouterPHP {
		if err := env.Files.WriteAtomic(adminerRouter, []byte(adminerRouterPHP), 0o644); err != nil {
			return &Error{Code: CodeFailed, Message: "Adminer could not be put in place"}
		}
	}
	return nil
}

func adminerUnit(id string) string { return adminerUnitPfx + id + ".service" }

func adminerUnitArgs(id, php string, port int) []string {
	return []string{"--quiet", "--collect", "--unit=" + adminerUnitPfx + id,
		"--property=DynamicUser=yes", "--property=NoNewPrivileges=yes", "--property=CapabilityBoundingSet=",
		"--property=ProtectSystem=strict", "--property=ProtectHome=yes", "--property=PrivateTmp=yes", "--property=PrivateDevices=yes",
		"--property=ProtectKernelTunables=yes", "--property=ProtectKernelModules=yes", "--property=ProtectControlGroups=yes", "--property=ProtectProc=invisible", "--property=ProcSubset=pid",
		"--property=RestrictNamespaces=yes", "--property=LockPersonality=yes", "--property=RestrictSUIDSGID=yes",
		"--property=RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX",
		"--property=IPAddressDeny=any", "--property=IPAddressAllow=localhost",
		"--property=SystemCallFilter=@system-service", "--property=SystemCallFilter=~@privileged @resources",
		"--property=MemoryMax=256M", "--property=TasksMax=32",
		fmt.Sprintf("--property=RuntimeMaxSec=%d", int(adminerLife.Seconds())+60),
		"--property=LoadCredential=key:" + adminerKeyFile(id),
		"--property=InaccessiblePaths=-/var/lib/josjis -/var/lib/josjis-agent -/var/backups -/etc/letsencrypt -/etc/ssh -/var/www",
		php, "-d", "session.save_path=/tmp", "-d", "display_errors=0", "-d", "expose_php=0", "-S", fmt.Sprintf("127.0.0.1:%d", port), "-t", "/", adminerRouter}
}

func adminerSQL(engine, id, db, pass string, drop bool) []string {
	user := "jjadm_" + id
	if engine == "postgresql" {
		if drop {
			return []string{fmt.Sprintf("DROP ROLE IF EXISTS %s;", user)}
		}
		// Everything the session creates belongs to the database's own role, so nothing is left owned by the temporary one.
		return []string{
			fmt.Sprintf("CREATE ROLE %s LOGIN PASSWORD '%s' IN ROLE %s;", user, pass, db),
			fmt.Sprintf("ALTER ROLE %s SET role = '%s';", user, db),
		}
	}
	if drop {
		return []string{fmt.Sprintf("DROP USER IF EXISTS '%s'@'localhost';", user)}
	}
	return []string{
		fmt.Sprintf("CREATE USER '%s'@'localhost' IDENTIFIED BY '%s';", user, pass),
		fmt.Sprintf("GRANT ALL PRIVILEGES ON `%s`.* TO '%s'@'localhost';", db, user),
	}
}

// endAdminer stops one session and removes its user and key.
func endAdminer(ctx context.Context, env *Env, s adminerSession) {
	_, _ = env.Run.Run(ctx, systemctl, "stop", "--", adminerUnit(s.ID))
	for _, q := range adminerSQL(s.Engine, s.ID, s.DB, "", true) {
		_ = runSQL(ctx, env, s.Engine, q)
	}
	_ = env.Files.Remove(adminerKeyFile(s.ID))
}

// AdminerJanitor ends sessions that ran out of time or whose service is gone.
// The agent runs it every minute and when it starts.
func AdminerJanitor(ctx context.Context, env *Env) {
	adminerMu.Lock()
	defer adminerMu.Unlock()
	all := loadAdminer(env)
	if len(all) == 0 {
		return
	}
	now := time.Now()
	if env.Now != nil {
		now = env.Now()
	}
	keep := all[:0]
	for _, s := range all {
		active := false
		if out, err := env.Run.Run(ctx, systemctl, "is-active", "--", adminerUnit(s.ID)); err == nil && strings.TrimSpace(string(out)) == "active" {
			active = true
		}
		if s.Expires <= now.Unix() || !active {
			endAdminer(ctx, env, s)
			continue
		}
		keep = append(keep, s)
	}
	if len(keep) != len(all) {
		saveAdminer(env, keep)
	}
}

type adminerParams struct {
	Engine string `json:"engine"`
	Name   string `json:"name"`
	ID     string `json:"id,omitempty"`
}

func adminerTarget(raw json.RawMessage) string {
	var p adminerParams
	if json.Unmarshal(raw, &p) != nil {
		return "invalid"
	}
	if p.ID != "" {
		if !jobIDRe.MatchString(p.ID) {
			return "invalid"
		}
		return p.ID
	}
	if (dbParams{Engine: p.Engine, Name: p.Name}).validate() != nil {
		return "invalid"
	}
	return p.Engine + "/" + p.Name
}

func randomPort() (int, error) {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return 0, err
	}
	return 20000 + int(binary.BigEndian.Uint32(b[:])%40000), nil
}

// DBAdminerStart starts a session for one database the panel made.
var DBAdminerStart = &Def{
	Name: "db.adminer.start", MinRole: RoleAdmin, Sensitive: true, Timeout: 60 * time.Second, Target: adminerTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p adminerParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if p.ID != "" {
			return nil, invalid("unexpected field")
		}
		dp := dbParams{Engine: p.Engine, Name: p.Name}
		if err := dp.validate(); err != nil {
			return nil, err
		}
		dbMu.Lock()
		list, err := loadDBs(env)
		dbMu.Unlock()
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the database list could not be read"}
		}
		found := false
		for _, d := range list {
			found = found || (d.Engine == p.Engine && d.Name == p.Name)
		}
		if !found {
			return nil, invalid("no such database created by the panel")
		}
		ver, err := phpVersion(env)
		if err != nil {
			return nil, invalid("install PHP from Components first: Adminer runs on it")
		}
		ext, driver := "mysql", "server"
		if p.Engine == "postgresql" {
			ext, driver = "pgsql", "pgsql"
		}
		if _, ok := installedPackages2(ctx, env, "php"+ver+"-"+ext)["php"+ver+"-"+ext]; !ok {
			return nil, invalid("PHP %s needs its %s extension for this database. Install it from Components, PHP %s, Extensions", ver, ext, ver)
		}
		adminerMu.Lock()
		defer adminerMu.Unlock()
		all := loadAdminer(env)
		if len(all) >= maxAdminer {
			return nil, invalid("%d database sessions are already open; close one first", maxAdminer)
		}
		if err := ensureAdminer(ctx, env); err != nil {
			return nil, err
		}
		var rb [4]byte
		if _, err := rand.Read(rb[:]); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "could not create a session"}
		}
		id := hex.EncodeToString(rb[:])
		pass, err := newPassword()
		key, err2 := randomSecret(40)
		if err != nil || err2 != nil {
			return nil, &Error{Code: CodeFailed, Message: "could not create a secret"}
		}
		now := time.Now()
		if env.Now != nil {
			now = env.Now()
		}
		s := adminerSession{ID: id, Engine: p.Engine, DB: p.Name, User: "jjadm_" + id, Expires: now.Add(adminerLife).Unix()}
		undo := func() { endAdminer(ctx, env, s) }
		for _, q := range adminerSQL(p.Engine, id, p.Name, pass, false) {
			if err := runSQL(ctx, env, p.Engine, q); err != nil {
				undo()
				return nil, &Error{Code: CodeFailed, Message: "the temporary database user could not be created"}
			}
		}
		if err := env.Files.WriteAtomic(adminerKeyFile(id), []byte(key), 0o600); err != nil {
			undo()
			return nil, &Error{Code: CodeFailed, Message: "the session could not be prepared"}
		}
		var port int
		for try := 0; try < 3; try++ {
			if port, err = randomPort(); err != nil {
				break
			}
			if _, err = env.Run.Run(ctx, systemdRun, adminerUnitArgs(id, "/usr/bin/php"+ver, port)...); err == nil {
				break
			}
		}
		if err != nil {
			undo()
			return nil, &Error{Code: CodeFailed, Message: "Adminer could not be started"}
		}
		saveAdminer(env, append(all, s))
		return map[string]any{"id": id, "port": port, "key": key, "driver": driver, "server": "127.0.0.1", "username": s.User, "password": pass,
			"db": p.Name, "expires": s.Expires}, nil
	},
}

// installedPackages2 asks dpkg about specific packages.
func installedPackages2(ctx context.Context, env *Env, pkgs ...string) map[string]string {
	args := append([]string{"-W", "-f=${Package} ${db:Status-Abbrev} ${Version}\\n", "--"}, pkgs...)
	out, _ := env.Run.Run(ctx, dpkgQuery, args...)
	return parseDpkg(out)
}

// DBAdminerStop ends a session now.
var DBAdminerStop = &Def{
	Name: "db.adminer.stop", MinRole: RoleAdmin, Timeout: 40 * time.Second, Target: adminerTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p adminerParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if !jobIDRe.MatchString(p.ID) || p.Engine != "" || p.Name != "" {
			return nil, invalid("that is not a session")
		}
		adminerMu.Lock()
		defer adminerMu.Unlock()
		all := loadAdminer(env)
		keep := all[:0]
		for _, s := range all {
			if s.ID == p.ID {
				endAdminer(ctx, env, s)
				continue
			}
			keep = append(keep, s)
		}
		saveAdminer(env, keep)
		return map[string]string{"id": p.ID, "result": "closed"}, nil
	},
}
