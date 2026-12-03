package actions

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"time"

	"josjis/internal/tuning"
)

// The MongoDB driver (docs/mongodb-design.md). MongoDB comes from the vendor's
// repository (mongorepo.go). Josjis writes the whole mongod configuration
// (tuning.MongoDB: 127.0.0.1 and a unix socket only, logins always required,
// server-side JavaScript off) and a systemd sandbox drop-in that lets mongod
// reach the loopback address and nothing else, so no setting in the panel can
// make it listen publicly.
//
// The agent manages it as josjis-admin, a user with the root role whose
// random password is in a root-only environment file. Every client runs in a
// throwaway sandboxed unit; passwords reach mongosh as environment variables
// from root-only files that systemd reads, and reach mongodump and
// mongorestore as a systemd credential. No password is ever on a command line.

const (
	mongodConf      = "/etc/josjis-mongodb/mongod.conf"
	mongodDropIn    = "/etc/systemd/system/mongod.service.d/99-josjis.conf"
	mongoAdminEnv   = "/var/lib/josjis-agent/mongodb-admin.env"
	mongoAdminUser  = "josjis-admin"
	mongoshBin      = "/usr/bin/mongosh"
	mongodumpBin    = "/usr/bin/mongodump"
	mongorestoreBin = "/usr/bin/mongorestore"
	mongoSocket     = "/run/mongodb/mongodb-27017.sock"
	mongoUnit       = "mongod.service"
)

// mongoRetryDelay is the pause between checks while mongod starts (tests set it to 0).
var mongoRetryDelay = time.Second

// mongoDropInText is the systemd drop-in for mongod.service: Josjis's
// configuration file and a sandbox. While the first user is being made
// (bootstrap) mongod may not even reach the loopback address, so nothing on
// the server can use the "localhost exception" to make a user of its own: the
// agent makes it over the unix socket, which only the mongodb user can open.
func mongoDropInText(bootstrap bool) string {
	var b strings.Builder
	b.WriteString(tuneHeader + " Changes made here are overwritten.\n")
	b.WriteString("[Service]\nExecStart=\nExecStart=/usr/bin/mongod --config " + mongodConf + "\n")
	b.WriteString("RuntimeDirectory=mongodb\nRuntimeDirectoryMode=0750\nUMask=0077\n")
	b.WriteString("NoNewPrivileges=yes\nCapabilityBoundingSet=\nAmbientCapabilities=\n")
	b.WriteString("ProtectSystem=strict\nReadWritePaths=/var/lib/mongodb /var/log/mongodb\n")
	b.WriteString("ProtectHome=yes\nPrivateTmp=yes\nPrivateDevices=yes\n")
	b.WriteString("ProtectKernelTunables=yes\nProtectKernelModules=yes\nProtectKernelLogs=yes\nProtectControlGroups=yes\nProtectHostname=yes\nProtectClock=yes\n")
	b.WriteString("RestrictNamespaces=yes\nRestrictRealtime=yes\nRestrictSUIDSGID=yes\nLockPersonality=yes\n")
	b.WriteString("RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6 AF_NETLINK\n")
	b.WriteString("IPAddressDeny=any\n")
	if !bootstrap {
		b.WriteString("IPAddressAllow=localhost\n")
	}
	return b.String()
}

// mongoMode is how a client unit reaches mongod.
type mongoMode int

const (
	mongoTCP       mongoMode = iota // 127.0.0.1, a dynamic user, loopback only
	mongoViaSocket                  // the unix socket, as the mongodb user (first-user bootstrap only)
)

// mongoUnitProps are the sandbox of every MongoDB client unit.
func mongoUnitProps(mode mongoMode) []string {
	a := []string{"--quiet", "--pipe", "--wait", "--collect"}
	if mode == mongoViaSocket {
		a = append(a, "--property=User=mongodb", "--property=RestrictAddressFamilies=AF_UNIX")
	} else {
		a = append(a, "--property=DynamicUser=yes", "--property=RestrictAddressFamilies=AF_INET AF_UNIX", "--property=IPAddressAllow=localhost")
	}
	return append(a,
		"--property=IPAddressDeny=any",
		"--property=NoNewPrivileges=yes", "--property=CapabilityBoundingSet=",
		"--property=ProtectSystem=strict", "--property=ProtectHome=yes",
		"--property=PrivateTmp=yes", "--property=PrivateDevices=yes", "--property=LockPersonality=yes",
		"--property=InaccessiblePaths=-/var/www -/var/lib/josjis-agent -/var/lib/josjis -/var/backups/josjis",
		"--setenv=HOME=/tmp",
	)
}

// jsString quotes a value for a mongosh script. Names are validated
// identifiers before they get here; this is a second fence.
func jsString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// mongoConnect is the start of every script: a connection as the admin (auth)
// or as nobody. The password comes from the environment, never the script.
func mongoConnect(mode mongoMode, auth bool) string {
	host := "127.0.0.1:27017"
	if mode == mongoViaSocket {
		host = `" + encodeURIComponent(` + jsString(mongoSocket) + `) + "`
	}
	cred := ""
	if auth {
		cred = `" + encodeURIComponent(` + jsString(mongoAdminUser) + `) + ":" + encodeURIComponent(process.env.JJ_MONGO_PASS) + "@`
	}
	opts := "directConnection=true"
	if auth {
		opts = "authSource=admin&" + opts
	}
	return `const db0 = connect("mongodb://` + cred + host + `/admin?` + opts + `");` + "\n"
}

// mongosh runs one fixed script and returns the last line it printed. extra
// is a root-only environment file for a password the script sets.
func mongosh(ctx context.Context, env *Env, mode mongoMode, auth bool, extra, script string) (string, error) {
	argv := mongoUnitProps(mode)
	argv = append(argv, "--property=MemoryMax=384M", "--property=TasksMax=32", "--property=TimeoutStartSec=60")
	if auth {
		argv = append(argv, "--property=EnvironmentFile="+mongoAdminEnv)
	}
	if extra != "" {
		argv = append(argv, "--property=EnvironmentFile="+extra)
	}
	argv = append(argv, mongoshBin, "--quiet", "--norc", "--nodb", "--eval", mongoConnect(mode, auth)+script)
	out, err := env.Run.Run(ctx, systemdRun, argv...)
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	last := strings.TrimSpace(lines[len(lines)-1])
	if err != nil {
		return last, errors.New("mongosh failed")
	}
	return last, nil
}

// mongoAdminSecret reads the admin password, or makes a new one (fresh) and
// writes it down.
func mongoAdminSecret(env *Env, fresh bool) (string, error) {
	if !fresh {
		if b, err := env.Files.ReadFile(mongoAdminEnv); err == nil {
			if v, ok := strings.CutPrefix(strings.TrimSpace(string(b)), "JJ_MONGO_PASS="); ok && optionSafePassword.MatchString(v) {
				return v, nil
			}
		}
		return "", errors.New("no MongoDB admin password")
	}
	pass, err := newPassword()
	if err != nil {
		return "", err
	}
	if err := env.Files.MkdirAll("/var/lib/josjis-agent", 0o700); err != nil {
		return "", err
	}
	return pass, env.Files.WriteAtomic(mongoAdminEnv, []byte("JJ_MONGO_PASS="+pass+"\n"), 0o600)
}

// mongoSecretFile writes a one-off root-only file with a password for one
// command and returns its path; the caller removes it.
func mongoSecretFile(env *Env, kind, content string) (string, error) {
	if err := env.Files.MkdirAll(mongoStage, 0o700); err != nil {
		return "", err
	}
	h, err := randomHex(8)
	if err != nil {
		return "", err
	}
	p := mongoStage + "/" + kind + "-" + h
	return p, env.Files.WriteAtomic(p, []byte(content), 0o600)
}

func mongoAdminWorks(ctx context.Context, env *Env, mode mongoMode) bool {
	out, err := mongosh(ctx, env, mode, true, "", `const s = db0.runCommand({connectionStatus: 1}); print(s.authInfo.authenticatedUsers.map(function (u) { return u.user; }).join(","));`)
	return err == nil && out == mongoAdminUser
}

// mongoLocked says whether a client that does not log in is refused.
func mongoLocked(ctx context.Context, env *Env) bool {
	out, err := mongosh(ctx, env, mongoTCP, false, "", `try { db0.adminCommand({listDatabases: 1}); print("open"); } catch (e) { print("locked"); }`)
	return err == nil && out == "locked"
}

// mongoWait waits until check is true or about 40 seconds have passed.
func mongoWait(ctx context.Context, check func() bool) bool {
	for i := 0; i < 40; i++ {
		if check() {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(mongoRetryDelay):
		}
	}
	return false
}

func mongoReload(ctx context.Context, env *Env, bootstrap bool) error {
	if err := env.Files.MkdirAll("/etc/systemd/system/mongod.service.d", 0o755); err != nil {
		return err
	}
	if err := env.Files.WriteAtomic(mongodDropIn, []byte(mongoDropInText(bootstrap)), 0o644); err != nil {
		return err
	}
	if _, err := env.Run.Run(ctx, systemctl, "daemon-reload"); err != nil {
		return err
	}
	_, err := env.Run.Run(ctx, systemctl, "restart", "--", mongoUnit)
	return err
}

// mongoWriteConf puts the configuration file in place. /etc is outside the
// agent's own sandbox, so a throwaway unit copies it from the agent's folder.
func mongoWriteConf(ctx context.Context, env *Env, text string) error {
	if err := env.Files.MkdirAll(mongoStage, 0o700); err != nil {
		return err
	}
	if err := env.Files.WriteAtomic(mongoStage+"/mongod.conf", []byte(text), 0o644); err != nil {
		return err
	}
	return asRoot(ctx, env, installBin, "-D", "-m", "0644", "--", mongoStage+"/mongod.conf", mongodConf)
}

// mongoCurrentConf is the configuration file as it is now ("" when there is none).
func mongoCurrentConf(env *Env) string {
	b, err := env.Proc.ReadFile(mongodConf)
	if err != nil {
		return ""
	}
	return string(b)
}

// mongoSetup configures a freshly installed MongoDB: the configuration, the
// sandbox, the admin user, and a check that a client without a login is
// refused. It is safe to run again on a server where it already ran.
func mongoSetup(ctx context.Context, env *Env) error {
	fail := func(msg string) error { return &Error{Code: CodeFailed, Message: msg} }
	cur := mongoCurrentConf(env)
	if cur != "" && !strings.HasPrefix(cur, tuneHeader) {
		return fail("a MongoDB configuration that Josjis did not write is in " + mongodConf + "; remove it first")
	}
	conf, _ := tuning.MongoDB(serverFacts(env))
	if err := mongoWriteConf(ctx, env, conf); err != nil {
		return fail("MongoDB was installed but its configuration could not be written")
	}
	if _, err := env.Run.Run(ctx, systemctl, "enable", "--", mongoUnit); err != nil {
		return fail("MongoDB was installed but could not be enabled")
	}
	// First start: loopback closed, the socket open to the mongodb user only.
	if err := mongoReload(ctx, env, true); err != nil {
		return fail("MongoDB was installed but did not start with Josjis's configuration; see journalctl -u mongod")
	}
	ping := func() bool {
		out, err := mongosh(ctx, env, mongoViaSocket, false, "", `print(db0.runCommand({ping: 1}).ok);`)
		return err == nil && out == "1"
	}
	if !mongoWait(ctx, ping) {
		return fail("MongoDB did not answer after it started; see journalctl -u mongod")
	}
	if _, err := mongoAdminSecret(env, false); err != nil || !mongoAdminWorks(ctx, env, mongoViaSocket) {
		if _, err := mongoAdminSecret(env, true); err != nil {
			return fail("the MongoDB admin password could not be written")
		}
		script := `db0.createUser({user: ` + jsString(mongoAdminUser) + `, pwd: process.env.JJ_MONGO_PASS, roles: [{role: "root", db: "admin"}]}); print("ok");`
		// Without a login: this works only while MongoDB has no user at all.
		if _, err := mongosh(ctx, env, mongoViaSocket, false, mongoAdminEnv, script); err != nil || !mongoAdminWorks(ctx, env, mongoViaSocket) {
			return fail("the MongoDB admin user could not be made. If this server's MongoDB data (/var/lib/mongodb) already has users from an earlier installation, Josjis cannot manage it; MongoDB stays closed to the network")
		}
	}
	// Now the loopback address too, still nothing else.
	if err := mongoReload(ctx, env, false); err != nil {
		return fail("MongoDB did not restart with its final sandbox; see journalctl -u mongod")
	}
	if !mongoWait(ctx, func() bool { return mongoAdminWorks(ctx, env, mongoTCP) }) {
		return fail("MongoDB did not accept the admin login after the restart; see journalctl -u mongod")
	}
	if !mongoLocked(ctx, env) {
		_, _ = env.Run.Run(ctx, systemctl, "stop", "--", mongoUnit)
		return fail("MongoDB answered a client that did not log in, so it was stopped")
	}
	return nil
}

// mongoApplyConf writes a new configuration and restarts MongoDB, putting the
// previous one back if it does not come up.
func mongoApplyConf(ctx context.Context, env *Env, t tuneTarget) error {
	if err := mongoWriteConf(ctx, env, t.Desired); err != nil {
		return &Error{Code: CodeFailed, Message: "the tuning file could not be written"}
	}
	_, err := env.Run.Run(ctx, systemctl, "restart", "--", mongoUnit)
	if err == nil && mongoWait(ctx, func() bool { return mongoAdminWorks(ctx, env, mongoTCP) }) {
		return nil
	}
	if t.Current != "" {
		_ = mongoWriteConf(ctx, env, t.Current)
	}
	_, _ = env.Run.Run(ctx, systemctl, "restart", "--", mongoUnit)
	return &Error{Code: CodeFailed, Message: "it did not restart with the new settings; the previous ones were restored"}
}

// mongoWithPassword runs an admin script that sets a password, which it reads
// as JJ_NEW_PASS from a one-off root-only file.
func mongoWithPassword(ctx context.Context, env *Env, pass, script string) error {
	f, err := mongoSecretFile(env, "op", "JJ_NEW_PASS="+pass+"\n")
	if err != nil {
		return err
	}
	defer func() { _ = env.Files.Remove(f) }()
	out, err := mongosh(ctx, env, mongoTCP, true, f, script)
	if err != nil || out != "ok" {
		return errors.New("mongosh: the script did not finish")
	}
	return nil
}

// mongoUserRoles are the rights of a database's own user: its data and its
// indexes and collection options, in that one database and nowhere else.
func mongoUserRoles(name string) string {
	return `[{role: "readWrite", db: ` + jsString(name) + `}, {role: "dbAdmin", db: ` + jsString(name) + `}]`
}

func mongoCreateDB(ctx context.Context, env *Env, name, pass string) error {
	n := jsString(name)
	err := mongoWithPassword(ctx, env, pass, `db0.getSiblingDB(`+n+`).createUser({user: `+n+`, pwd: process.env.JJ_NEW_PASS, roles: `+mongoUserRoles(name)+`}); print("ok");`)
	if err != nil {
		_ = mongoDropDB(ctx, env, name, false)
	}
	return err
}

// mongoDropDB removes a database's users (its own and any throwaway import
// user left behind) and, with data, the database itself.
func mongoDropDB(ctx context.Context, env *Env, name string, data bool) error {
	n := jsString(name)
	script := `const d = db0.getSiblingDB(` + n + `); d.dropAllUsers();`
	if data {
		script += ` d.dropDatabase();`
	}
	out, err := mongosh(ctx, env, mongoTCP, true, "", script+` print("ok");`)
	if err != nil || out != "ok" {
		return errors.New("mongosh: the database could not be dropped")
	}
	return nil
}

func mongoSetPassword(ctx context.Context, env *Env, name, pass string) error {
	n := jsString(name)
	return mongoWithPassword(ctx, env, pass, `db0.getSiblingDB(`+n+`).changeUserPassword(`+n+`, process.env.JJ_NEW_PASS); print("ok");`)
}

// mongoSizes is the size on disk of each database, in bytes. It asks only
// when MongoDB was set up by Josjis.
func mongoSizes(ctx context.Context, env *Env) map[string]int64 {
	out := map[string]int64{}
	if env.Files == nil || !env.Files.Exists(mongoAdminEnv) {
		return out
	}
	line, err := mongosh(ctx, env, mongoTCP, true, "", `print(JSON.stringify(db0.adminCommand({listDatabases: 1}).databases.map(function (d) { return [d.name, Number(d.sizeOnDisk)]; })));`)
	if err != nil {
		return out
	}
	var rows [][2]any
	if json.Unmarshal([]byte(line), &rows) != nil {
		return out
	}
	for _, r := range rows {
		name, _ := r[0].(string)
		size, _ := r[1].(float64)
		if name != "" && size >= 0 {
			out[name] = int64(size)
		}
	}
	return out
}

// mongoToolArgv runs mongodump or mongorestore in a throwaway sandboxed unit
// with a dynamic user. The password reaches it as a systemd credential (a
// root-only file systemd copies for that unit alone) named in --config.
func mongoToolArgv(unit, credFile, bin string, args ...string) []string {
	a := []string{"--unit=" + unit}
	a = append(a, mongoUnitProps(mongoTCP)...)
	a = append(a, "--property=LoadCredential=mongo:"+credFile, "--property=MemoryMax=1G", "--property=TasksMax=64", "--property=TimeoutStartSec=2300",
		bin, "--quiet", "--host=127.0.0.1", "--port=27017", "--config=/run/credentials/"+unit+".service/mongo")
	return append(a, args...)
}

// mongoToolUnit is a fresh unit name, so the credential path is known.
func mongoToolUnit(kind string) (string, error) {
	h, err := randomHex(6)
	if err != nil {
		return "", err
	}
	return "josjis-mongo" + kind + "-" + h, nil
}

// mongoDump writes an archive of one database to w, read as the admin.
func mongoDump(ctx context.Context, env *Env, sr StreamRunner, name string, w io.Writer) error {
	pass, err := mongoAdminSecret(env, false)
	if err != nil {
		return err
	}
	cred, err := mongoSecretFile(env, "dump", "password: "+pass+"\n")
	if err != nil {
		return err
	}
	defer func() { _ = env.Files.Remove(cred) }()
	unit, err := mongoToolUnit("dump")
	if err != nil {
		return err
	}
	return sr.RunStream(ctx, systemdRun, w, mongoToolArgv(unit, cred, mongodumpBin,
		"--username="+mongoAdminUser, "--authenticationDatabase=admin", "--db="+name, "--archive")...)
}

// mongoRestore loads an archive into one database. It never signs in as the
// admin: a throwaway user with the database's own rights (readWrite and
// dbAdmin on that database only) does the load, and --nsInclude keeps every
// other database out of reach even of a forged archive. The user goes when the
// load ends.
func mongoRestore(ctx context.Context, env *Env, pr PipeRunner, name string, r io.Reader) error {
	if (dbParams{Engine: "mongodb", Name: name}).validateAny() != nil {
		return invalid("that database cannot be loaded")
	}
	user, pass, err := tempDBUser()
	if err != nil {
		return err
	}
	n, u := jsString(name), jsString(user)
	if err := mongoWithPassword(ctx, env, pass, `db0.getSiblingDB(`+n+`).createUser({user: `+u+`, pwd: process.env.JJ_NEW_PASS, roles: `+mongoUserRoles(name)+`}); print("ok");`); err != nil {
		return errors.New("the import account could not be made")
	}
	defer func() {
		c, cancel := cleanupCtx(ctx)
		defer cancel()
		_, _ = mongosh(c, env, mongoTCP, true, "", `db0.getSiblingDB(`+n+`).dropUser(`+u+`); print("ok");`)
	}()
	cred, err := mongoSecretFile(env, "restore", "password: "+pass+"\n")
	if err != nil {
		return err
	}
	defer func() { _ = env.Files.Remove(cred) }()
	unit, err := mongoToolUnit("restore")
	if err != nil {
		return err
	}
	return pr.RunPipe(ctx, systemdRun, r, mongoToolArgv(unit, cred, mongorestoreBin,
		"--username="+user, "--authenticationDatabase="+name, "--archive", "--drop", "--stopOnError", "--nsInclude="+name+".*")...)
}
