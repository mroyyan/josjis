package actions

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"josjis/internal/validate"
)

// Per-site Redis credentials.
//
// The server's one Redis is started with an ACL file that only the agent
// writes (/etc/josjis-redis/users.acl, root:redis 0640). In it:
//
//   - the default user is off and has no password, so a connection that does
//     not log in can do nothing at all;
//   - josjis-admin, whose password only the agent knows (in a root-only
//     environment file that systemd reads; never on a command line), is what
//     the agent itself uses to reload the file and to delete a site's keys;
//   - one user per WordPress site with the object cache on, named after its
//     key prefix (jj + 12 hex digits), limited to keys that start with that
//     prefix, to the commands the Redis Object Cache plugin needs, and with a
//     random password of its own that is written into that site's
//     wp-config.php and nowhere else. The ACL file holds only its SHA-256.
//
// The file is the configuration: Redis reads it when it starts (the systemd
// drop-in that starts Redis adds --aclfile), and the agent has it re-read
// with ACL LOAD after a change. ACL SAVE and CONFIG REWRITE are never used.

const (
	redisACLDir    = "/etc/josjis-redis"
	redisACLFile   = redisACLDir + "/users.acl"
	redisStatePath = "/var/lib/josjis-agent/redis-acl.json"
	redisAdminEnv  = "/var/lib/josjis-agent/redis-admin.env"
	redisAdminUser = "josjis-admin"
	redisCLIBin    = "/usr/bin/redis-cli"
	redisACLFlag   = " --aclfile " + redisACLFile
	// redisExecStart is how Debian and Ubuntu start Redis; the drop-in repeats it.
	redisExecStart = "ExecStart=/usr/bin/redis-server /etc/redis/redis.conf --supervised systemd --daemonize no --busy-reply-threshold 2000"
)

// redisSiteRules is everything a site's user may do besides its key pattern:
// strings, hashes, lists, sets and the rest (read and write), expiry and SCAN
// (the plugin's prefix-scoped flush runs SCAN and DEL in a script),
// AUTH/SELECT/PING, MULTI/EXEC, and EVAL. Everything administrative or marked
// dangerous by Redis (CONFIG, FLUSHALL, FLUSHDB, KEYS, DEBUG, ACL, SHUTDOWN,
// MODULE, INFO, CLIENT LIST/KILL, MIGRATE, ...) is taken away last, so no
// earlier category can bring it back. No Pub/Sub channels.
const redisSiteRules = "resetchannels -@all +@read +@write +@keyspace +@connection +@transaction +eval +evalsha -@admin -@dangerous"

// redisDefaultRules turns off the user that connections start as.
const redisDefaultRules = "off resetpass resetkeys resetchannels -@all"

var (
	redisUserRe   = regexp.MustCompile(`^jj[0-9a-f]{12}$`)
	redisHashRe   = regexp.MustCompile(`^[0-9a-f]{64}$`)
	redisSecretRe = regexp.MustCompile(`^[A-Za-z0-9]{40}$`)
	redisEnvRe    = regexp.MustCompile(`^REDISCLI_AUTH=([A-Za-z0-9]{40})\n$`)
	redisIntRe    = regexp.MustCompile(`^[0-9]{1,12}$`)
	// redisSocketRe is the only socket path that goes into a wp-config.php.
	redisSocketRe = regexp.MustCompile(`^/run/josjis-redis-p[0-9a-f]{10}/redis\.sock$`)
)

// redisMu serializes changes to the ACL file and its state. It is never held
// while waiting for the site list's lock.
var redisMu sync.Mutex

// redisACLState is the agent's record, root-only: hashes, never passwords.
type redisACLState struct {
	AdminHash string            `json:"admin_hash"`
	Sites     map[string]string `json:"sites"` // domain -> SHA-256 of its password
}

// redisUser is the ACL user of a site: its key prefix without the colon.
func redisUser(domain string) string { return strings.TrimSuffix(redisPrefix(domain), ":") }

func redisHash(secret string) string {
	h := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(h[:])
}

// redisSecret is 40 letters and digits (about 238 bits), drawn without bias.
func redisSecret() (string, error) {
	const alpha = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	out := make([]byte, 0, 40)
	buf := make([]byte, 64)
	for len(out) < 40 {
		if _, err := rand.Read(buf); err != nil {
			return "", err
		}
		for _, b := range buf {
			if int(b) < 248 && len(out) < 40 { // 248 = 4*62: no modulo bias
				out = append(out, alpha[int(b)%62])
			}
		}
	}
	return string(out), nil
}

// renderRedisACL is the whole ACL file. Every name and hash is checked again
// here, so not even a hand-edited state file can add a rule of its own.
func renderRedisACL(st redisACLState) (string, error) {
	if !redisHashRe.MatchString(st.AdminHash) {
		return "", errors.New("redis: bad admin hash")
	}
	var b strings.Builder
	b.WriteString("user default " + redisDefaultRules + "\n")
	b.WriteString("user " + redisAdminUser + " on #" + st.AdminHash + " ~* &* +@all\n")
	domains := make([]string, 0, len(st.Sites))
	for d := range st.Sites {
		domains = append(domains, d)
	}
	sort.Strings(domains)
	seen := map[string]bool{}
	for _, d := range domains {
		if validate.Domain(d) != nil {
			return "", errors.New("redis: bad domain in state")
		}
		h := st.Sites[d]
		u := redisUser(d)
		if !redisHashRe.MatchString(h) || !redisUserRe.MatchString(u) || seen[u] {
			return "", errors.New("redis: bad site entry in state")
		}
		seen[u] = true
		b.WriteString("user " + u + " on #" + h + " ~" + u + ":* " + redisSiteRules + "\n")
	}
	return b.String(), nil
}

func loadRedisState(env *Env) (redisACLState, error) {
	st := redisACLState{Sites: map[string]string{}}
	b, err := env.Files.ReadFile(redisStatePath)
	if errors.Is(err, fs.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return st, err
	}
	if err := json.Unmarshal(b, &st); err != nil {
		return st, err
	}
	if st.Sites == nil {
		st.Sites = map[string]string{}
	}
	return st, nil
}

func saveRedisState(env *Env, st redisACLState) error {
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	return env.Files.WriteAtomic(redisStatePath, b, 0o600)
}

// redisAdminSecret returns the admin password from its environment file,
// creating one when there is none (or it is not in the expected form).
func redisAdminSecret(env *Env) (string, error) {
	if b, err := env.Files.ReadFile(redisAdminEnv); err == nil {
		if m := redisEnvRe.FindSubmatch(b); m != nil {
			return string(m[1]), nil
		}
	}
	s, err := redisSecret()
	if err != nil {
		return "", err
	}
	if err := env.Files.WriteAtomic(redisAdminEnv, []byte("REDISCLI_AUTH="+s+"\n"), 0o600); err != nil {
		return "", err
	}
	return s, nil
}

// redisCLIArgv runs redis-cli in a throwaway unit with a user of its own, no
// privileges, and only the loopback network. As admin, the password reaches
// it as REDISCLI_AUTH from an environment file that systemd reads as root;
// it is never on this command line. Without admin it logs in as nobody.
func redisCLIArgv(admin bool, args ...string) []string {
	a := []string{
		"--quiet", "--pipe", "--wait", "--collect",
		"--property=DynamicUser=yes",
		"--property=NoNewPrivileges=yes", "--property=CapabilityBoundingSet=",
		"--property=ProtectSystem=strict", "--property=ProtectHome=yes",
		"--property=PrivateTmp=yes", "--property=PrivateDevices=yes", "--property=LockPersonality=yes",
		"--property=RestrictAddressFamilies=AF_INET AF_UNIX",
		"--property=IPAddressDeny=any", "--property=IPAddressAllow=localhost",
		"--property=MemoryMax=64M", "--property=TasksMax=8", "--property=TimeoutStartSec=60",
	}
	if admin {
		a = append(a, "--property=EnvironmentFile="+redisAdminEnv)
	}
	a = append(a, redisCLIBin, "-h", "127.0.0.1", "-p", "6379")
	if admin {
		a = append(a, "--user", redisAdminUser)
	}
	return append(a, args...)
}

// redisCLI runs one command and returns its one-line answer. An error answer
// is an error; what Redis said is not passed on.
func redisCLI(ctx context.Context, env *Env, admin bool, args ...string) (string, error) {
	return redisCLIExec(ctx, env, redisCLIArgv(admin, args...))
}

// redisCLIExec runs a ready redis-cli command line (shared Redis or an
// instance) and judges the answer.
func redisCLIExec(ctx context.Context, env *Env, argv []string) (string, error) {
	out, err := env.Run.Run(ctx, systemdRun, argv...)
	reply := strings.TrimSpace(string(out))
	if err != nil {
		return reply, errors.New("redis-cli failed")
	}
	for _, bad := range []string{"ERR", "NOPERM", "NOAUTH", "WRONGPASS", "WRONGTYPE", "BUSY", "NOSCRIPT", "(error)", "Could not connect", "AUTH failed"} {
		if strings.HasPrefix(reply, bad) || strings.Contains(reply, "\n"+bad) {
			return reply, errors.New("redis-cli: error reply")
		}
	}
	return reply, nil
}

// redisAdminWorks tells whether Redis runs with this ACL file and the agent
// can log in as admin.
func redisAdminWorks(ctx context.Context, env *Env) bool {
	out, err := redisCLI(ctx, env, true, "ACL", "WHOAMI")
	return err == nil && out == redisAdminUser
}

// redisLocked tells whether a connection that does not log in is refused.
func redisLocked(ctx context.Context, env *Env) bool {
	out, _ := redisCLI(ctx, env, false, "PING")
	return strings.Contains(out, "NOAUTH")
}

// redisDropInText is the systemd drop-in with --aclfile added to Redis's
// command line. A drop-in that JosJis wrote (tuning) keeps everything else.
func redisDropInText(current string) (string, error) {
	if current == "" {
		return tuneHeader + " Changes made here are overwritten.\n[Service]\nExecStart=\n" + redisExecStart + redisACLFlag + "\n", nil
	}
	if !strings.HasPrefix(current, tuneHeader) {
		return "", invalid("a Redis drop-in that JosJis did not write is in place (%s); remove it first", redisDropIn)
	}
	out := withRedisACL(current)
	if !strings.Contains(out, redisACLFlag) {
		return "", invalid("the Redis drop-in has no command line to add the ACL file to")
	}
	return out, nil
}

// withRedisACL adds --aclfile to every redis-server command line in a drop-in.
func withRedisACL(text string) string {
	lines := strings.Split(text, "\n")
	for i, l := range lines {
		if strings.HasPrefix(l, "ExecStart=/usr/bin/redis-server ") && !strings.Contains(l, redisACLFlag) {
			lines[i] = l + redisACLFlag
		}
	}
	return strings.Join(lines, "\n")
}

// writeRedisACL writes the ACL file, readable by Redis's group only.
func writeRedisACL(env *Env, text string) error {
	_, gid, err := lookupUser(env, "redis")
	if err != nil {
		return &Error{Code: CodeFailed, Message: "the redis account could not be found"}
	}
	if err := env.Files.MkdirAll(redisACLDir, 0o755); err != nil {
		return &Error{Code: CodeFailed, Message: "the Redis ACL folder could not be created"}
	}
	if err := env.Files.WriteAtomic(redisACLFile, []byte(text), 0o640); err != nil {
		return &Error{Code: CodeFailed, Message: "the Redis ACL file could not be written"}
	}
	if err := env.Files.Chown(redisACLFile, 0, gid); err != nil {
		return &Error{Code: CodeFailed, Message: "the Redis ACL file could not be given to Redis"}
	}
	return nil
}

// applyRedisACL writes the file for st and makes Redis use it: ACL LOAD, or a
// restart when Redis is not running with it yet (or LOAD did not work). It
// checks that the agent can log in and that anonymous connections are refused,
// and puts the previous file back if anything fails.
func applyRedisACL(ctx context.Context, env *Env, st redisACLState, restart bool) error {
	text, err := renderRedisACL(st)
	if err != nil {
		return &Error{Code: CodeFailed, Message: "the Redis ACL state is not valid"}
	}
	old, oldErr := env.Files.ReadFile(redisACLFile)
	if err := writeRedisACL(env, text); err != nil {
		return err
	}
	restore := func() {
		if oldErr == nil {
			_ = writeRedisACL(env, string(old))
		} else {
			_ = env.Files.Remove(redisACLFile)
		}
	}
	if !restart {
		if out, err := redisCLI(ctx, env, true, "ACL", "LOAD"); err != nil || out != "OK" {
			restart = true
		}
	}
	if restart {
		if _, err := env.Run.Run(ctx, systemctl, "restart", "--", serviceUnits["redis"]); err != nil {
			restore()
			_, _ = env.Run.Run(ctx, systemctl, "restart", "--", serviceUnits["redis"])
			return &Error{Code: CodeFailed, Message: "Redis did not start with the new ACL file; the previous one was put back"}
		}
	}
	if !redisAdminWorks(ctx, env) || !redisLocked(ctx, env) {
		restore()
		if restart {
			_, _ = env.Run.Run(ctx, systemctl, "restart", "--", serviceUnits["redis"])
		} else {
			_, _ = redisCLI(ctx, env, true, "ACL", "LOAD")
		}
		return &Error{Code: CodeFailed, Message: "Redis did not take the new ACL file; the previous one was put back"}
	}
	return nil
}

// redisSecureLocked makes Redis use the ACL file: the admin user, the default
// user off, and the sites already in the state. It restarts Redis only when
// the drop-in changes or Redis does not run with the file yet. Callers hold
// redisMu.
func redisSecureLocked(ctx context.Context, env *Env) (redisACLState, bool, error) {
	st, err := loadRedisState(env)
	if err != nil {
		return st, false, &Error{Code: CodeFailed, Message: "the Redis ACL state could not be read"}
	}
	if _, ok := installedPackages(ctx, env)["redis-server"]; !ok {
		return st, false, invalid("install Redis from Components first")
	}
	pass, err := redisAdminSecret(env)
	if err != nil {
		return st, false, &Error{Code: CodeFailed, Message: "the Redis admin password could not be created"}
	}
	st.AdminHash = redisHash(pass)
	cur, curErr := env.Files.ReadFile(redisDropIn)
	if curErr != nil && !errors.Is(curErr, fs.ErrNotExist) {
		return st, false, &Error{Code: CodeFailed, Message: "the Redis drop-in could not be read"}
	}
	drop, err := redisDropInText(string(cur))
	if err != nil {
		return st, false, err
	}
	restart := false
	if drop != string(cur) {
		if err := env.Files.MkdirAll("/etc/systemd/system/redis-server.service.d", 0o755); err != nil {
			return st, false, &Error{Code: CodeFailed, Message: "the Redis drop-in folder could not be created"}
		}
		if err := env.Files.WriteAtomic(redisDropIn, []byte(drop), 0o644); err != nil {
			return st, false, &Error{Code: CodeFailed, Message: "the Redis drop-in could not be written"}
		}
		_, _ = env.Run.Run(ctx, systemctl, "daemon-reload")
		restart = true
	} else if !redisAdminWorks(ctx, env) {
		restart = true
	}
	if err := applyRedisACL(ctx, env, st, restart); err != nil {
		if drop != string(cur) {
			if curErr == nil {
				_ = env.Files.WriteAtomic(redisDropIn, cur, 0o644)
			} else {
				_ = env.Files.Remove(redisDropIn)
			}
			_, _ = env.Run.Run(ctx, systemctl, "daemon-reload")
			_, _ = env.Run.Run(ctx, systemctl, "restart", "--", serviceUnits["redis"])
		}
		return st, false, err
	}
	if err := saveRedisState(env, st); err != nil {
		return st, restart, &Error{Code: CodeFailed, Message: "the Redis ACL state could not be saved"}
	}
	return st, restart, nil
}

// redisGrantLocked gives a site a new ACL user and password and returns the
// password, for its wp-config.php only.
func redisGrantLocked(ctx context.Context, env *Env, st *redisACLState, domain string) (string, error) {
	if validate.Domain(domain) != nil {
		return "", invalid("the domain is not valid")
	}
	pass, err := redisSecret()
	if err != nil {
		return "", &Error{Code: CodeFailed, Message: "could not create a password"}
	}
	prev, had := st.Sites[domain]
	st.Sites[domain] = redisHash(pass)
	undo := func() {
		if had {
			st.Sites[domain] = prev
		} else {
			delete(st.Sites, domain)
		}
	}
	if err := applyRedisACL(ctx, env, *st, false); err != nil {
		undo()
		return "", err
	}
	if err := saveRedisState(env, *st); err != nil {
		undo()
		_ = applyRedisACL(ctx, env, *st, false)
		return "", &Error{Code: CodeFailed, Message: "the Redis ACL state could not be saved"}
	}
	return pass, nil
}

// redisRevokeLocked removes a site's ACL user (its open connections go with
// it) and then its keys. Nothing to do is not an error.
func redisRevokeLocked(ctx context.Context, env *Env, st *redisACLState, domain string, purgeCalls int) error {
	if _, ok := st.Sites[domain]; ok {
		delete(st.Sites, domain)
		if err := applyRedisACL(ctx, env, *st, false); err != nil {
			return err
		}
		if err := saveRedisState(env, *st); err != nil {
			return &Error{Code: CodeFailed, Message: "the Redis ACL state could not be saved"}
		}
	}
	_, err := redisPurgeKeys(ctx, env, domain, purgeCalls)
	return err
}

// redisPurgeScript deletes up to ARGV[2] keys matching ARGV[1] in every
// database, with SCAN (never KEYS) and UNLINK. No value from a site is in it.
const redisPurgeScript = "local n=0 local max=tonumber(ARGV[2]) for db=0,15 do if n>=max then break end if pcall(redis.call,'SELECT',db) then local c='0' repeat local r=redis.call('SCAN',c,'MATCH',ARGV[1],'COUNT',1000) c=r[1] for _,k in ipairs(r[2]) do redis.call('UNLINK',k) n=n+1 end until c=='0' or n>=max end end return n"

const redisPurgeBatch = 20000

// redisPurgeKeys deletes a site's keys in batches, at most calls batches, so
// Redis is never blocked for long. It reports how many were deleted.
func redisPurgeKeys(ctx context.Context, env *Env, domain string, calls int) (int, error) {
	u := redisUser(domain)
	if !redisUserRe.MatchString(u) {
		return 0, invalid("the domain is not valid")
	}
	total := 0
	for i := 0; i < calls; i++ {
		out, err := redisCLI(ctx, env, true, "EVAL", redisPurgeScript, "0", u+":*", strconv.Itoa(redisPurgeBatch))
		if err != nil || !redisIntRe.MatchString(out) {
			return total, &Error{Code: CodeFailed, Message: "the site's keys could not be deleted from Redis"}
		}
		n, _ := strconv.Atoi(out)
		total += n
		if n < redisPurgeBatch {
			break
		}
	}
	return total, nil
}

// redisAuthLineRe finds the lines of wp-config.php that set the Redis login.
var redisAuthLineRe = regexp.MustCompile(`(?m)^[ \t]*define\(\s*['"](?:WP_REDIS_USERNAME|WP_REDIS_PASSWORD|WP_REDIS_SELECTIVE_FLUSH|WP_REDIS_SCHEME|WP_REDIS_PATH)['"]\s*,[^\n]*(?:\n|$)`)

const redisAuthMark = " // Managed by JosJis: this site's own Redis login\n"

// setRedisAuth puts the login lines at the top of wp-config.php (an earlier
// define wins in PHP) after removing any others; user "" only removes them.
// Selective flush makes the plugin's "flush" delete only this site's keys
// (SCAN and DEL), because FLUSHDB is not allowed.
func setRedisAuth(config, user, pass string) (string, error) {
	return setRedisAuthAt(config, user, pass, "")
}

// setRedisAuthAt is setRedisAuth for a site that may use its own Redis
// instance: a socket path (see redisInstSocket) adds WP_REDIS_SCHEME 'unix'
// and WP_REDIS_PATH, which make the plugin ignore the host and port. An
// empty socket (the shared Redis) writes none, and removes any that were there.
func setRedisAuthAt(config, user, pass, socket string) (string, error) {
	out := redisAuthLineRe.ReplaceAllString(config, "")
	if user == "" {
		return out, nil
	}
	if !redisUserRe.MatchString(user) || !redisSecretRe.MatchString(pass) {
		return config, errors.New("redis: bad login")
	}
	if socket != "" && !redisSocketRe.MatchString(socket) {
		return config, errors.New("redis: bad socket path")
	}
	i := strings.Index(out, "<?php")
	if i < 0 {
		return config, errors.New("redis: no <?php in wp-config.php")
	}
	block := "define( 'WP_REDIS_USERNAME', '" + user + "' );" + redisAuthMark +
		"define( 'WP_REDIS_PASSWORD', '" + pass + "' );" + redisAuthMark +
		"define( 'WP_REDIS_SELECTIVE_FLUSH', true );" + redisAuthMark
	if socket != "" {
		block += "define( 'WP_REDIS_SCHEME', 'unix' );" + redisAuthMark +
			"define( 'WP_REDIS_PATH', '" + socket + "' );" + redisAuthMark
	}
	j := strings.IndexByte(out[i:], '\n')
	if j < 0 {
		return out + "\n" + block, nil
	}
	at := i + j + 1
	return out[:at] + block + out[at:], nil
}

// writeRedisAuth changes the site's wp-config.php through a handle that stays
// inside its folder, keeping the owner the code mode gives it.
func writeRedisAuth(ctx context.Context, env *Env, s Site, user, pass string) error {
	_, err := editWPConfig(ctx, env, s, func(cur string) (string, error) { return setRedisAuth(cur, user, pass) })
	return err
}

// editWPConfig applies edit to the site's wp-config.php and writes the result
// the way writeRedisAuth always did. It returns the text that was there, so a
// caller that fails later can put it back (edit returning that text).
func editWPConfig(ctx context.Context, env *Env, s Site, edit func(string) (string, error)) (string, error) {
	root, err := env.siteFiles().OpenRoot(webRoot + "/" + s.Domain + "/public")
	if err != nil {
		return "", &Error{Code: CodeFailed, Message: "the site folder could not be opened"}
	}
	defer root.Close()
	data, _, err := root.Read("wp-config.php", 1<<20)
	if err != nil {
		return "", &Error{Code: CodeFailed, Message: "wp-config.php could not be read"}
	}
	text, err := edit(string(data))
	if err != nil {
		return string(data), invalid("wp-config.php is not in a form JosJis can edit")
	}
	if text == string(data) {
		return string(data), nil
	}
	uid, gid, err := lookupUser(env, siteUser(s.Domain))
	if err != nil {
		return string(data), invalid("the site has no user yet")
	}
	if s.ReadOnlyCode {
		uid = 0
	} else if ws, err := activeServer(ctx, env); err == nil {
		if _, wg, err := lookupUser(env, ws.User()); err == nil {
			gid = wg
		}
	}
	if err := root.Write("wp-config.php", []byte(text), uid, gid, 0o640, true); err != nil {
		return string(data), &Error{Code: CodeFailed, Message: "wp-config.php could not be written"}
	}
	return string(data), nil
}

// redisMigrateLocked gives every site that has the object cache on but no
// login yet (it was turned on before logins existed) its own user and
// password. A site that fails keeps no user: its cache stops working until
// redis.secure runs again, which is safe.
func redisMigrateLocked(ctx context.Context, env *Env, st *redisACLState) []map[string]string {
	list, _ := loadSites(env)
	var out []map[string]string
	for _, s := range list {
		// A site with an instance of its own has no user in the shared Redis.
		if !s.RedisCache || s.Kind != "php" || s.RedisInstance {
			continue
		}
		if _, ok := st.Sites[s.Domain]; ok {
			continue
		}
		res := map[string]string{"domain": s.Domain, "result": "secured"}
		pass, err := redisGrantLocked(ctx, env, st, s.Domain)
		if err == nil {
			if err = writeRedisAuth(ctx, env, s, redisUser(s.Domain), pass); err != nil {
				_ = redisRevokeLocked(ctx, env, st, s.Domain, 0)
			}
		}
		if err != nil {
			res["result"] = "failed"
			var e *Error
			if errors.As(err, &e) {
				res["error"] = e.Message
			}
		}
		out = append(out, res)
	}
	return out
}

// redisSecureAll locks Redis down and gives the sites that need one a login.
func redisSecureAll(ctx context.Context, env *Env) (bool, []map[string]string, error) {
	redisMu.Lock()
	defer redisMu.Unlock()
	st, restarted, err := redisSecureLocked(ctx, env)
	if err != nil {
		return false, nil, err
	}
	return restarted, redisMigrateLocked(ctx, env, &st), nil
}

// redisForgetSite removes a removed site's Redis user and keys. It never
// fails the removal: a user left behind has a password nobody knows.
func redisForgetSite(ctx context.Context, env *Env, domain string) {
	if !env.Files.Exists(redisStatePath) {
		return
	}
	redisMu.Lock()
	defer redisMu.Unlock()
	st, err := loadRedisState(env)
	if err != nil {
		return
	}
	if _, ok := st.Sites[domain]; !ok {
		return
	}
	// Two batches at most: the removal has a short time limit. Keys left over
	// can no longer be reached by any site; redis.secure does not see them.
	_ = redisRevokeLocked(ctx, env, &st, domain, 2)
}

// RedisSecure locks the server's Redis down (or repairs it) and gives every
// WordPress site with the object cache on its own login. Logins of sites
// that are gone or have the cache off are removed with their keys.
var RedisSecure = &Def{
	Name: "redis.secure", MinRole: RoleAdmin, Sensitive: true, Timeout: 30 * time.Minute,
	Target: func(json.RawMessage) string { return "redis" },
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var none struct{}
		if err := Decode(raw, &none); err != nil {
			return nil, err
		}
		redisMu.Lock()
		defer redisMu.Unlock()
		st, restarted, err := redisSecureLocked(ctx, env)
		if err != nil {
			return nil, err
		}
		list, _ := loadSites(env)
		keep := map[string]bool{}
		for _, s := range list {
			if s.RedisCache && s.Kind == "php" && !s.RedisInstance {
				keep[s.Domain] = true
			}
		}
		removed := 0
		for d := range st.Sites {
			if !keep[d] {
				if redisRevokeLocked(ctx, env, &st, d, 5) == nil {
					removed++
				}
			}
		}
		sites := redisMigrateLocked(ctx, env, &st)
		if sites == nil {
			sites = []map[string]string{}
		}
		return map[string]any{"result": "secured", "restarted": restarted, "sites": sites, "removed": removed, "users": len(st.Sites)}, nil
	},
}

func init() {
	RegisterDefs(RedisSecure)
	permissionDocs["redis.secure"] = permissionInfo{EffectChange, "Locks the server's Redis down with an ACL file (no access without a login; restarts Redis the first time), and gives every WordPress site with the object cache on (and no Redis instance of its own) its own Redis user, limited to its key prefix, with a new password in its wp-config.php. Logins of sites that no longer use the cache are removed with their keys."}
}

// redisStatus is what the Performance tab shows about the lockdown.
func redisStatus(env *Env) string {
	if env.Files.Exists(redisACLFile) {
		return "locked"
	}
	return "open"
}
