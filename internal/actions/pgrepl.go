package actions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// PostgreSQL streaming replication, stage 1 (see docs/ha-design.md): one
// primary and one replica, set up with PostgreSQL's own tools. Nothing switches
// by itself; promoting the replica is a deliberate action.

const (
	replRole  = "josjis_repl"
	replSlot  = "josjis_replica"
	replPort  = 5432
	hbaBegin  = "# BEGIN JosJis replication (managed, do not edit)"
	hbaEnd    = "# END JosJis replication"
	replConfN = "98-josjis-replication.conf"
)

var pgReplMu sync.Mutex

var replPassRe = regexp.MustCompile(`^[A-Za-z0-9]{24,64}$`)

// privateV4 parses an IPv4 address that is private or loopback. Replication
// runs over a private network only; a public address is refused.
func privateV4(s string) (netip.Addr, error) {
	a, err := netip.ParseAddr(s)
	if err != nil || !a.Is4() || a.String() != s {
		return netip.Addr{}, invalid("use an IPv4 address such as 10.0.0.2")
	}
	if !a.IsPrivate() && !a.IsLoopback() {
		return netip.Addr{}, invalid("replication runs over a private network; use a private address")
	}
	return a, nil
}

// pgCluster finds the PostgreSQL cluster the panel manages: the highest
// installed version's "main" cluster.
func pgCluster(env *Env) (version string, err error) {
	vers, _ := env.Files.ReadDir("/etc/postgresql")
	sort.Slice(vers, func(i, j int) bool {
		a, _ := strconv.Atoi(vers[i])
		b, _ := strconv.Atoi(vers[j])
		return a < b
	})
	for _, v := range vers {
		if validPGVersion(v) {
			version = v
		}
	}
	if version == "" {
		return "", invalid("install PostgreSQL first")
	}
	return version, nil
}

func pgConfDir(v string) string  { return "/etc/postgresql/" + v + "/main" }
func pgDataDir(v string) string  { return "/var/lib/postgresql/" + v + "/main" }
func pgBinDir(v string) string   { return "/usr/lib/postgresql/" + v + "/bin" }
func pgPassFile(v string) string { return pgConfDir(v) + "/josjis-repl.pgpass" }

// pgSandbox is the common set of properties for a throwaway unit that runs a
// PostgreSQL client as the postgres user.
func pgSandbox(extra ...string) []string {
	base := []string{
		"--quiet", "--pipe", "--wait", "--collect",
		"--property=User=postgres", "--property=NoNewPrivileges=yes", "--property=ProtectSystem=strict",
		"--property=ProtectHome=yes", "--property=PrivateTmp=yes", "--property=PrivateDevices=yes",
		"--property=CapabilityBoundingSet=",
	}
	return append(base, extra...)
}

// pgQuery runs one query as the postgres user over the local socket and
// returns its rows, one per line, columns separated by "|".
func pgQuery(ctx context.Context, env *Env, sql string) (string, error) {
	ir, ok := env.Run.(InputRunner)
	if !ok {
		return "", errors.New("actions: runner cannot take input")
	}
	args := pgSandbox("--property=RestrictAddressFamilies=AF_UNIX", "--property=TimeoutStartSec=40",
		psqlBin, "-X", "-q", "-At", "-F", "|", "-v", "ON_ERROR_STOP=1")
	out, err := ir.RunInput(ctx, systemdRun, []byte(sql), args...)
	return strings.TrimSpace(string(out)), err
}

func pgInRecovery(ctx context.Context, env *Env) (bool, error) {
	out, err := pgQuery(ctx, env, "SELECT pg_is_in_recovery();")
	if err != nil {
		return false, err
	}
	return out == "t", nil
}

// stripBlock removes a managed block from text, whatever it holds.
func stripBlock(text, begin, end string) string {
	var out []string
	skip := false
	for _, l := range strings.Split(text, "\n") {
		switch {
		case strings.TrimSpace(l) == begin:
			skip = true
		case skip && strings.TrimSpace(l) == end:
			skip = false
		case !skip:
			out = append(out, l)
		}
	}
	return strings.TrimRight(strings.Join(out, "\n"), "\n") + "\n"
}

func hbaWith(current string, replica netip.Addr) string {
	base := stripBlock(current, hbaBegin, hbaEnd)
	return base + hbaBegin + "\n" +
		fmt.Sprintf("hostssl replication %s %s/32 scram-sha-256\n", replRole, replica) +
		hbaEnd + "\n"
}

// writePGConf writes a file PostgreSQL itself reads (pg_hba.conf is only
// readable by its owner) and gives it to the postgres user, as the package
// installed it. Without this the server cannot start again.
func writePGConf(env *Env, path string, data []byte, mode os.FileMode) error {
	uid, gid, err := lookupUser(env, "postgres")
	if err != nil {
		return err
	}
	if err := env.Files.WriteAtomic(path, data, mode); err != nil {
		return err
	}
	return env.Files.Chown(path, uid, gid)
}

// restartPostgres restarts the service and waits until the server answers: on
// Debian the service unit returns before the cluster has finished starting.
func restartPostgres(ctx context.Context, env *Env) error {
	if _, err := env.Run.Run(ctx, systemctl, "restart", "--", serviceUnits["postgresql"]); err != nil {
		return err
	}
	var err error
	for i := 0; i < 30; i++ {
		if _, err = pgInRecovery(ctx, env); err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
	return err
}

// ---- primary -----------------------------------------------------------

type replPrimaryParams struct {
	Listen  string `json:"listen"`  // this server's private address
	Replica string `json:"replica"` // the replica's private address
}

func replPrimaryTarget(raw json.RawMessage) string {
	var p replPrimaryParams
	if json.Unmarshal(raw, &p) != nil {
		return ""
	}
	if _, err := privateV4(p.Replica); err != nil {
		return "invalid"
	}
	return "replica " + p.Replica
}

// PgReplPrimary prepares this server's PostgreSQL to feed one replica: the
// settings for streaming, a replication user with a random password, access for
// that one address over TLS, and a replication slot. It returns the password
// once; it is stored nowhere on this server except as PostgreSQL's own hash.
var PgReplPrimary = &Def{
	Name: "pgrepl.primary", MinRole: RoleAdmin, Sensitive: true, Timeout: 3 * time.Minute, Target: replPrimaryTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p replPrimaryParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		listen, err := privateV4(p.Listen)
		if err != nil {
			return nil, err
		}
		replica, err := privateV4(p.Replica)
		if err != nil {
			return nil, err
		}
		if listen == replica {
			return nil, invalid("the primary and the replica must be different servers")
		}
		pgReplMu.Lock()
		defer pgReplMu.Unlock()
		v, err := pgCluster(env)
		if err != nil {
			return nil, err
		}
		if rec, err := pgInRecovery(ctx, env); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "PostgreSQL does not answer; is it running?"}
		} else if rec {
			return nil, invalid("this server is already a replica")
		}
		pass, err := newPassword()
		if err != nil || !replPassRe.MatchString(pass) {
			return nil, &Error{Code: CodeFailed, Message: "could not create a password"}
		}
		confPath := pgConfDir(v) + "/conf.d/" + replConfN
		hbaPath := pgConfDir(v) + "/pg_hba.conf"
		oldHBA, err := env.Files.ReadFile(hbaPath)
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "pg_hba.conf could not be read"}
		}
		oldConf, _ := env.Files.ReadFile(confPath)
		conf := "# Managed by JosJis. Changes made here are overwritten.\n" +
			fmt.Sprintf("listen_addresses = 'localhost,%s'\n", listen) +
			"wal_level = replica\nmax_wal_senders = 5\nmax_replication_slots = 5\nwal_keep_size = 256MB\nssl = on\n"
		undo := func() {
			if oldConf == nil {
				_ = env.Files.Remove(confPath)
			} else {
				_ = env.Files.WriteAtomic(confPath, oldConf, 0o644)
			}
			_ = writePGConf(env, hbaPath, oldHBA, 0o640)
			_ = restartPostgres(context.Background(), env)
		}
		if err := env.Files.MkdirAll(pgConfDir(v)+"/conf.d", 0o755); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the settings folder could not be created"}
		}
		if err := env.Files.WriteAtomic(confPath, []byte(conf), 0o644); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the settings could not be written"}
		}
		if err := writePGConf(env, hbaPath, []byte(hbaWith(string(oldHBA), replica)), 0o640); err != nil {
			undo()
			return nil, &Error{Code: CodeFailed, Message: "pg_hba.conf could not be written"}
		}
		if err := restartPostgres(ctx, env); err != nil {
			undo()
			return nil, &Error{Code: CodeFailed, Message: "PostgreSQL did not restart with the new settings; the previous ones were restored"}
		}
		sql := fmt.Sprintf(`DO $$ BEGIN
IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = '%[1]s') THEN
  CREATE ROLE %[1]s REPLICATION LOGIN PASSWORD '%[2]s';
ELSE
  ALTER ROLE %[1]s REPLICATION LOGIN PASSWORD '%[2]s';
END IF;
END $$;
SELECT pg_create_physical_replication_slot('%[3]s') WHERE NOT EXISTS (SELECT 1 FROM pg_replication_slots WHERE slot_name = '%[3]s');
`, replRole, pass, replSlot)
		ir, ok := env.Run.(InputRunner)
		if !ok {
			undo()
			return nil, &Error{Code: CodeFailed, Message: "internal error"}
		}
		if _, err := ir.RunInput(ctx, systemdRun, []byte(sql), pgSandbox("--property=RestrictAddressFamilies=AF_UNIX", "--property=TimeoutStartSec=40", psqlBin, "-X", "-q", "-v", "ON_ERROR_STOP=1")...); err != nil {
			undo()
			return nil, &Error{Code: CodeFailed, Message: "the replication user could not be created"}
		}
		return map[string]any{"primary": p.Listen, "port": replPort, "user": replRole, "slot": replSlot, "password": pass}, nil
	},
}

// ---- replica -----------------------------------------------------------

type replReplicaParams struct {
	Primary  string `json:"primary"`
	Password string `json:"password"`
}

func replReplicaTarget(raw json.RawMessage) string {
	var p replReplicaParams
	if json.Unmarshal(raw, &p) != nil {
		return ""
	}
	if _, err := privateV4(p.Primary); err != nil {
		return "invalid"
	}
	return "primary " + p.Primary
}

// PgReplReplica turns this server's PostgreSQL into a replica of a primary. It
// only runs on a server with no databases of its own (the old data folder is
// kept next to the new one, not deleted), copies the primary with
// pg_basebackup over TLS, and starts it as a read-only standby.
var PgReplReplica = &Def{
	Name: "pgrepl.replica", MinRole: RoleAdmin, Sensitive: true, Timeout: 40 * time.Minute, Target: replReplicaTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p replReplicaParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		primary, err := privateV4(p.Primary)
		if err != nil {
			return nil, err
		}
		if !replPassRe.MatchString(p.Password) {
			return nil, invalid("the replication password is not valid")
		}
		pgReplMu.Lock()
		defer pgReplMu.Unlock()
		v, err := pgCluster(env)
		if err != nil {
			return nil, err
		}
		if rec, err := pgInRecovery(ctx, env); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "PostgreSQL does not answer; is it running?"}
		} else if rec {
			return nil, invalid("this server is already a replica")
		}
		// A server with data of its own would lose it to the copy.
		n, err := pgQuery(ctx, env, "SELECT count(*) FROM pg_database WHERE datname NOT IN ('postgres','template0','template1');")
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "PostgreSQL could not be asked about its databases"}
		}
		if n != "0" {
			return nil, invalid("this server already has databases; a replica must start empty")
		}
		uid, gid, err := lookupUser(env, "postgres")
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the postgres user was not found"}
		}
		pass := pgPassFile(v)
		line := fmt.Sprintf("%s:%d:replication:%s:%s\n", p.Primary, replPort, replRole, p.Password)
		if err := env.Files.WriteAtomic(pass, []byte(line), 0o600); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the password file could not be written"}
		}
		if err := env.Files.Chown(pass, uid, gid); err != nil {
			_ = env.Files.Remove(pass)
			return nil, &Error{Code: CodeFailed, Message: "the password file could not be protected"}
		}
		failed := func(msg string) (any, error) {
			_ = env.Files.Remove(pass)
			return nil, &Error{Code: CodeFailed, Message: msg}
		}
		data := pgDataDir(v)
		old := fmt.Sprintf("%s.josjis-old-%d", data, replNow(env).Unix())
		if _, err := env.Run.Run(ctx, systemctl, "stop", "--", serviceUnits["postgresql"]); err != nil {
			return failed("PostgreSQL could not be stopped")
		}
		restore := func() {
			c := context.Background()
			_, _ = env.Run.Run(c, systemdRun, pgSandbox("--property=ReadWritePaths=/var/lib/postgresql", "--property=TimeoutStartSec=60", "/usr/bin/rm", "-rf", "--", data)...)
			_, _ = env.Run.Run(c, systemdRun, pgSandbox("--property=ReadWritePaths=/var/lib/postgresql", "--property=TimeoutStartSec=60", "/usr/bin/mv", "--", old, data)...)
			_, _ = env.Run.Run(c, systemctl, "start", "--", serviceUnits["postgresql"])
		}
		if _, err := env.Run.Run(ctx, systemdRun, pgSandbox("--property=ReadWritePaths=/var/lib/postgresql", "--property=TimeoutStartSec=60", "/usr/bin/mv", "--", data, old)...); err != nil {
			_, _ = env.Run.Run(context.Background(), systemctl, "start", "--", serviceUnits["postgresql"])
			return failed("the old data folder could not be moved aside")
		}
		conninfo := fmt.Sprintf("host=%s port=%d user=%s sslmode=require passfile=%s application_name=%s", p.Primary, replPort, replRole, pass, replSlot)
		_, err = env.Run.Run(ctx, systemdRun, pgSandbox(
			"--property=ReadWritePaths=/var/lib/postgresql", "--property=TimeoutStartSec=2400",
			"--property=RestrictAddressFamilies=AF_INET", "--property=IPAddressDeny=any", "--property=IPAddressAllow="+primary.String(),
			pgBinDir(v)+"/pg_basebackup", "-d", conninfo, "-D", data, "-X", "stream", "-S", replSlot, "-R", "-w")...)
		if err != nil {
			restore()
			return failed("the copy from the primary failed; the old data folder was put back")
		}
		conf := "# Managed by JosJis. Changes made here are overwritten.\nhot_standby = on\n"
		if err := env.Files.MkdirAll(pgConfDir(v)+"/conf.d", 0o755); err == nil {
			_ = env.Files.WriteAtomic(pgConfDir(v)+"/conf.d/"+replConfN, []byte(conf), 0o644)
		}
		if _, err := env.Run.Run(ctx, systemctl, "start", "--", serviceUnits["postgresql"]); err != nil {
			restore()
			return failed("the replica did not start; the old data folder was put back")
		}
		var rec bool
		for i := 0; i < 20; i++ {
			if rec, err = pgInRecovery(ctx, env); err == nil && rec {
				break
			}
			select {
			case <-ctx.Done():
			case <-time.After(2 * time.Second):
			}
		}
		if !rec {
			return failed("the replica started but is not in recovery; check the PostgreSQL log")
		}
		return map[string]any{"result": "replica", "primary": p.Primary, "old_data": old}, nil
	},
}

// ---- status, promote, disable ------------------------------------------

// PgReplStatus reports what role this server's PostgreSQL has and how
// replication is doing.
var PgReplStatus = &Def{
	Name: "pgrepl.status", MinRole: RoleOperator, Timeout: 30 * time.Second,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var none struct{}
		if err := Decode(raw, &none); err != nil {
			return nil, err
		}
		v, err := pgCluster(env)
		if err != nil {
			return map[string]any{"installed": false, "role": "none"}, nil
		}
		out := map[string]any{"installed": true, "version": v, "role": "standalone"}
		managed := env.Files.Exists(pgConfDir(v) + "/conf.d/" + replConfN)
		rec, err := pgInRecovery(ctx, env)
		if err != nil {
			out["running"] = false
			return out, nil
		}
		out["running"] = true
		switch {
		case rec:
			out["role"] = "replica"
			row, _ := pgQuery(ctx, env, "SELECT coalesce(status,''), coalesce(sender_host,''), coalesce(extract(epoch FROM now() - pg_last_xact_replay_timestamp())::int, -1), coalesce(pg_wal_lsn_diff(pg_last_wal_receive_lsn(), pg_last_wal_replay_lsn())::bigint, -1) FROM pg_stat_wal_receiver;")
			f := strings.Split(row, "|")
			if len(f) == 4 {
				out["receiver"] = f[0]
				out["primary"] = f[1]
				// Seconds since the last change was applied: it grows while the
				// primary is idle, so it is not a measure of lag by itself.
				if n, err := strconv.Atoi(f[2]); err == nil && n >= 0 {
					out["last_change_seconds"] = n
				}
				// Data received but not applied yet: this is the replay backlog.
				if n, err := strconv.ParseInt(f[3], 10, 64); err == nil && n >= 0 {
					out["backlog_bytes"] = n
				}
			} else {
				out["receiver"] = "not connected"
			}
		case managed:
			out["role"] = "primary"
			rows, _ := pgQuery(ctx, env, "SELECT coalesce(host(client_addr),''), state, coalesce(pg_wal_lsn_diff(pg_current_wal_lsn(), replay_lsn)::bigint, -1) FROM pg_stat_replication;")
			var reps []map[string]any
			for _, l := range strings.Split(rows, "\n") {
				f := strings.Split(l, "|")
				if len(f) != 3 {
					continue
				}
				r := map[string]any{"address": f[0], "state": f[1]}
				if n, err := strconv.ParseInt(f[2], 10, 64); err == nil && n >= 0 {
					r["lag_bytes"] = n
				}
				reps = append(reps, r)
			}
			out["replicas"] = reps
		}
		return out, nil
	},
}

// replDial tries one TCP connection; tests replace it. It sends nothing.
//
// The agent itself may only use Unix sockets (RestrictAddressFamilies=AF_UNIX
// in its unit), so a dial from this process always fails; seen on a real
// server, where every probe from a replica's agent said "unreachable" for a
// primary that was streaming to it. The connection is made by a throwaway
// unit instead: a dynamic user, no capabilities, IPv4 only, and only this one
// address reachable. Its program is this binary's own `probe-tcp`.
var replDial = func(ctx context.Context, env *Env, addr string) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return err
	}
	out, err := env.Run.Run(ctx, "/usr/bin/systemd-run", probeArgv(host, addr)...)
	switch strings.TrimSpace(string(out)) {
	case "ok":
		return nil
	case "refused":
		return syscall.ECONNREFUSED
	case "timeout":
		return context.DeadlineExceeded
	}
	if err == nil {
		err = errors.New("the probe did not answer")
	}
	return err
}

// probeArgv is the throwaway unit for one probe.
func probeArgv(host, addr string) []string {
	return []string{
		"--quiet", "--pipe", "--wait", "--collect",
		"--property=DynamicUser=yes",
		"--property=NoNewPrivileges=yes", "--property=ProtectSystem=strict",
		"--property=ProtectHome=yes", "--property=PrivateTmp=yes", "--property=PrivateDevices=yes",
		"--property=RestrictAddressFamilies=AF_INET", "--property=IPAddressDeny=any", "--property=IPAddressAllow=" + host,
		"--property=CapabilityBoundingSet=", "--property=TimeoutStartSec=15",
		"/usr/local/bin/josjis", "probe-tcp", addr,
	}
}

// ProbeTCP is what `josjis probe-tcp ADDR:PORT` prints: one word for one TCP
// connection, nothing sent. It runs in the throwaway unit above.
func ProbeTCP(ctx context.Context, addr string) string {
	d := net.Dialer{Timeout: 3 * time.Second}
	c, err := d.DialContext(ctx, "tcp4", addr)
	switch {
	case err == nil:
		_ = c.Close()
		return "ok"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "refused"
	case errors.Is(err, context.DeadlineExceeded), os.IsTimeout(err):
		return "timeout"
	}
	return "unreachable"
}

// probePrimary reports whether something accepts connections on PostgreSQL's
// port at a private address, and in one word why not.
func probePrimary(ctx context.Context, env *Env, addr netip.Addr) (bool, string) {
	return probePort(ctx, env, addr, replPort)
}

// probePort is probePrimary for a fixed database port.
func probePort(ctx context.Context, env *Env, addr netip.Addr, port int) (bool, string) {
	err := replDial(ctx, env, net.JoinHostPort(addr.String(), strconv.Itoa(port)))
	if err == nil {
		return true, ""
	}
	switch {
	case errors.Is(err, syscall.ECONNREFUSED):
		return false, "refused"
	case errors.Is(err, context.DeadlineExceeded), os.IsTimeout(err):
		return false, "timeout"
	}
	return false, "unreachable"
}

type replProbeParams struct {
	Addr string `json:"addr"`
}

// PgReplProbe checks from this server whether a primary's PostgreSQL port
// answers. It is one fixed port on a private address and sends no data, so it
// cannot be used to scan or to talk to anything.
var PgReplProbe = &Def{
	Name: "pgrepl.probe", MinRole: RoleOperator, Timeout: 15 * time.Second,
	Target: func(raw json.RawMessage) string {
		var p replProbeParams
		if json.Unmarshal(raw, &p) != nil {
			return "invalid"
		}
		if _, err := privateV4(p.Addr); err != nil {
			return "invalid"
		}
		return p.Addr
	},
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p replProbeParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		a, err := privateV4(p.Addr)
		if err != nil {
			return nil, err
		}
		ok, why := probePrimary(ctx, env, a)
		out := map[string]any{"addr": p.Addr, "reachable": ok}
		if why != "" {
			out["reason"] = why
		}
		return out, nil
	},
}

var primaryHostRe = regexp.MustCompile(`(?:^|\s)host=([0-9.]+)(?:\s|$)`)

type replPromoteParams struct {
	// Fence makes the replica refuse while the primary it follows still answers
	// on its PostgreSQL port, as seen from this server.
	Fence bool `json:"fence"`
}

// PgReplPromote makes a replica a writable primary. It cannot be undone
// without rebuilding the old primary as a replica, so it needs a fresh code.
var PgReplPromote = &Def{
	Name: "pgrepl.promote", MinRole: RoleAdmin, Sensitive: true, Timeout: 2 * time.Minute,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p replPromoteParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		pgReplMu.Lock()
		defer pgReplMu.Unlock()
		rec, err := pgInRecovery(ctx, env)
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "PostgreSQL does not answer; is it running?"}
		}
		if !rec {
			return nil, invalid("this server is not a replica")
		}
		if p.Fence {
			// Two writers would diverge: do not promote while the old one answers.
			out, err := pgQuery(ctx, env, "SHOW primary_conninfo;")
			m := primaryHostRe.FindStringSubmatch(out)
			if err != nil || m == nil {
				return nil, &Error{Code: CodeFailed, Message: "the primary this replica follows could not be read, so it cannot be checked; promote by hand only when you are sure it is off"}
			}
			a, perr := privateV4(m[1])
			if perr != nil {
				return nil, perr
			}
			if up, _ := probePrimary(ctx, env, a); up {
				return nil, invalid("the old primary at %s still answers on port %d from this server; stop it (or cut it off) first. Two primaries would diverge", m[1], replPort)
			}
		}
		if _, err := pgQuery(ctx, env, "SELECT pg_promote(true, 60);"); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the promotion failed"}
		}
		if rec, err := pgInRecovery(ctx, env); err != nil || rec {
			return nil, &Error{Code: CodeFailed, Message: "the replica is still in recovery"}
		}
		return map[string]string{"result": "promoted", "note": "Point your sites at this server's database. The old primary must be rebuilt as a replica before it is used again."}, nil
	},
}

// PgReplDisable takes the replication access off a primary: the user, the
// slot, the address rule and the extra settings.
var PgReplDisable = &Def{
	Name: "pgrepl.disable", MinRole: RoleAdmin, Sensitive: true, Timeout: 3 * time.Minute,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var none struct{}
		if err := Decode(raw, &none); err != nil {
			return nil, err
		}
		pgReplMu.Lock()
		defer pgReplMu.Unlock()
		v, err := pgCluster(env)
		if err != nil {
			return nil, err
		}
		confPath := pgConfDir(v) + "/conf.d/" + replConfN
		if !env.Files.Exists(confPath) {
			return nil, invalid("replication is not set up here")
		}
		if rec, err := pgInRecovery(ctx, env); err == nil && rec {
			return nil, invalid("this server is a replica; promote it or rebuild it instead")
		}
		sql := fmt.Sprintf("SELECT pg_drop_replication_slot('%[1]s') WHERE EXISTS (SELECT 1 FROM pg_replication_slots WHERE slot_name = '%[1]s' AND NOT active);\nDROP ROLE IF EXISTS %[2]s;\n", replSlot, replRole)
		if ir, ok := env.Run.(InputRunner); ok {
			if _, err := ir.RunInput(ctx, systemdRun, []byte(sql), pgSandbox("--property=RestrictAddressFamilies=AF_UNIX", "--property=TimeoutStartSec=40", psqlBin, "-X", "-q", "-v", "ON_ERROR_STOP=1")...); err != nil {
				return nil, &Error{Code: CodeFailed, Message: "the replication user or slot could not be removed; is the replica still connected?"}
			}
		}
		hbaPath := pgConfDir(v) + "/pg_hba.conf"
		if b, err := env.Files.ReadFile(hbaPath); err == nil {
			_ = writePGConf(env, hbaPath, []byte(stripBlock(string(b), hbaBegin, hbaEnd)), 0o640)
		}
		_ = env.Files.Remove(confPath)
		if err := restartPostgres(ctx, env); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "PostgreSQL did not restart"}
		}
		return map[string]string{"result": "disabled"}, nil
	},
}

// replNow is the time to stamp the kept data folder with; the real agent
// leaves Env.Now empty.
func replNow(env *Env) time.Time {
	if env.Now != nil {
		return env.Now()
	}
	return time.Now()
}
