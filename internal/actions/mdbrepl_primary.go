package actions

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// mdbDropAccounts drops the replication and copy accounts named in users,
// from whatever address they were made for, without writing it to the
// binary log: account changes for the pair never reach the replica.
func mdbDropAccounts(ctx context.Context, env *Env, users ...string) error {
	want := map[string]bool{}
	for _, u := range users {
		want[u] = true
	}
	rows, err := mdbRows(ctx, env, "SELECT User, Host FROM mysql.user WHERE User IN ('"+mdbReplUser+"','"+mdbCopyUser+"');")
	if err != nil {
		return err
	}
	var b strings.Builder
	for _, r := range rows {
		if want[r["User"]] && mdbAcctHostRe.MatchString(r["Host"]) {
			fmt.Fprintf(&b, "DROP USER IF EXISTS '%s'@'%s';\n", r["User"], r["Host"])
		}
	}
	if b.Len() == 0 {
		return nil
	}
	return runSQL(ctx, env, "mariadb", "SET SESSION sql_log_bin = 0;\n"+b.String())
}

// mdbAccountHashes reads the mysql_native_password hash of each panel-made
// database's account. A hash is as good as a password: it is returned once,
// to the panel, and never logged.
func mdbAccountHashes(ctx context.Context, env *Env, dbs []string) (map[string]string, error) {
	quoted := make([]string, len(dbs))
	for i, d := range dbs {
		quoted[i] = "'" + d + "'"
	}
	rows, err := mdbRows(ctx, env, "SELECT User, plugin, authentication_string FROM mysql.user WHERE Host='localhost' AND User IN ("+strings.Join(quoted, ",")+");")
	if err != nil {
		return nil, &Error{Code: CodeFailed, Message: "the database accounts could not be read"}
	}
	got := map[string]string{}
	for _, r := range rows {
		if r["plugin"] == "mysql_native_password" && mdbHashRe.MatchString(r["authentication_string"]) {
			got[r["User"]] = r["authentication_string"]
		} else {
			got[r["User"]] = ""
		}
	}
	for _, d := range dbs {
		h, ok := got[d]
		if !ok {
			return nil, invalid("the account of database %s is missing", d)
		}
		if h == "" {
			return nil, invalid("the account of database %s uses a password type the copy cannot carry; give it a new password from the panel first", d)
		}
	}
	return got, nil
}

// MdbReplPrimary prepares this server's MariaDB to feed one replica: a binary
// log with GTIDs, its own TLS certificate, a listening private address, a
// replication account (REPLICATION SLAVE only) and a copy account for the first
// copy, both from the replica's address only and over TLS. It returns the two
// passwords, the certificate and the panel-made databases with their account
// hashes, once.
var MdbReplPrimary = &Def{
	Name: "mdbrepl.primary", MinRole: RoleAdmin, Sensitive: true, Timeout: 3 * time.Minute, Target: replPrimaryTarget,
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
		mdbReplMu.Lock()
		defer mdbReplMu.Unlock()
		if err := mdbReady(ctx, env); err != nil {
			return nil, err
		}
		if _, rep, err := mdbSlave(ctx, env); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "MariaDB could not be asked whether it is a replica"}
		} else if rep {
			return nil, invalid("this server is a replica")
		}
		panel, err := mdbPanelDBs(env)
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the database list could not be read"}
		}
		if len(panel) == 0 {
			return nil, invalid("there is no MariaDB database made by the panel here; create one first")
		}
		all, err := mdbSchemata(ctx, env)
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "MariaDB could not be asked about its databases"}
		}
		known := map[string]bool{}
		for _, d := range panel {
			known[d] = true
		}
		var extra []string
		for _, d := range all {
			if !mdbSystemDBs[d] && !known[d] {
				if sqlTableRe.MatchString(d) {
					extra = append(extra, d)
				} else {
					extra = append(extra, "(a database with an unusual name)")
				}
			}
		}
		if len(extra) > 0 {
			sort.Strings(extra)
			if len(extra) > 5 {
				extra = append(extra[:5], "...")
			}
			return nil, invalid("this server has databases the panel did not make (%s); they would not be copied and would stop the replica. Move them away first", strings.Join(extra, ", "))
		}
		hashes, err := mdbAccountHashes(ctx, env, panel)
		if err != nil {
			return nil, err
		}
		pass, err1 := newPassword()
		copyPass, err2 := newPassword()
		if err1 != nil || err2 != nil || !replPassRe.MatchString(pass) || !replPassRe.MatchString(copyPass) {
			return nil, &Error{Code: CodeFailed, Message: "could not create a password"}
		}
		cert, key, err := mdbSelfSigned(listen, replNow(env))
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "could not create the TLS certificate"}
		}
		uid, gid, err := lookupUser(env, "mysql")
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the mysql user was not found"}
		}
		old := map[string][]byte{}
		for _, f := range []string{mdbConfPath, mdbCertPath, mdbKeyPath} {
			if b, err := env.Files.ReadFile(f); err == nil {
				old[f] = b
			}
		}
		undo := func() {
			for f, mode := range map[string]os.FileMode{mdbConfPath: 0o644, mdbCertPath: 0o644, mdbKeyPath: 0o600} {
				if b, ok := old[f]; ok {
					_ = env.Files.WriteAtomic(f, b, mode)
				} else {
					_ = env.Files.Remove(f)
				}
			}
			if _, ok := old[mdbKeyPath]; ok {
				_ = env.Files.Chown(mdbKeyPath, uid, gid)
			}
			c, cancel := cleanupCtx(ctx)
			defer cancel()
			_ = mdbRestart(c, env)
		}
		if err := env.Files.MkdirAll(mdbTLSDir, 0o755); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the TLS folder could not be created"}
		}
		if err := env.Files.WriteAtomic(mdbKeyPath, key, 0o600); err != nil {
			undo()
			return nil, &Error{Code: CodeFailed, Message: "the TLS key could not be written"}
		}
		if err := env.Files.Chown(mdbKeyPath, uid, gid); err != nil {
			undo()
			return nil, &Error{Code: CodeFailed, Message: "the TLS key could not be given to MariaDB"}
		}
		if err := env.Files.WriteAtomic(mdbCertPath, cert, 0o644); err != nil {
			undo()
			return nil, &Error{Code: CodeFailed, Message: "the TLS certificate could not be written"}
		}
		if err := env.Files.WriteAtomic(mdbConfPath, []byte(mdbConf(mdbServerID(listen), p.Listen, true, false)), 0o644); err != nil {
			undo()
			return nil, &Error{Code: CodeFailed, Message: "the settings could not be written"}
		}
		if err := mdbRestart(ctx, env); err != nil {
			undo()
			return nil, &Error{Code: CodeFailed, Message: "MariaDB did not restart with the new settings; the previous ones were restored"}
		}
		if err := mdbDropAccounts(ctx, env, mdbReplUser, mdbCopyUser); err != nil {
			undo()
			return nil, &Error{Code: CodeFailed, Message: "earlier replication accounts could not be removed"}
		}
		var b strings.Builder
		b.WriteString("SET SESSION sql_log_bin = 0;\n")
		fmt.Fprintf(&b, "CREATE USER '%s'@'%s' IDENTIFIED BY '%s' REQUIRE SSL;\n", mdbReplUser, p.Replica, pass)
		fmt.Fprintf(&b, "GRANT REPLICATION SLAVE ON *.* TO '%s'@'%s';\n", mdbReplUser, p.Replica)
		fmt.Fprintf(&b, "CREATE USER '%s'@'%s' IDENTIFIED BY '%s' REQUIRE SSL WITH MAX_USER_CONNECTIONS 2;\n", mdbCopyUser, p.Replica, copyPass)
		fmt.Fprintf(&b, "GRANT RELOAD, BINLOG MONITOR ON *.* TO '%s'@'%s';\n", mdbCopyUser, p.Replica)
		fmt.Fprintf(&b, "GRANT SELECT ON `mysql`.`proc` TO '%s'@'%s';\n", mdbCopyUser, p.Replica)
		for _, d := range panel {
			fmt.Fprintf(&b, "GRANT SELECT, SHOW VIEW, TRIGGER, EVENT, LOCK TABLES ON `%s`.* TO '%s'@'%s';\n", d, mdbCopyUser, p.Replica)
		}
		if err := runSQL(ctx, env, "mariadb", b.String()); err != nil {
			_ = mdbDropAccounts(context.WithoutCancel(ctx), env, mdbReplUser, mdbCopyUser)
			undo()
			return nil, &Error{Code: CodeFailed, Message: "the replication accounts could not be created"}
		}
		dbs := make([]map[string]string, 0, len(panel))
		for _, d := range panel {
			dbs = append(dbs, map[string]string{"name": d, "hash": hashes[d]})
		}
		return map[string]any{"primary": p.Listen, "port": mdbPort, "user": mdbReplUser, "password": pass, "copy_password": copyPass, "cert": string(cert), "databases": dbs}, nil
	},
}

// MdbReplCleanup drops the copy account once the first copy is over, whether
// it worked or not.
var MdbReplCleanup = &Def{
	Name: "mdbrepl.cleanup", MinRole: RoleAdmin, Sensitive: true, Timeout: time.Minute,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var none struct{}
		if err := Decode(raw, &none); err != nil {
			return nil, err
		}
		mdbReplMu.Lock()
		defer mdbReplMu.Unlock()
		if err := mdbDropAccounts(ctx, env, mdbCopyUser); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the copy account could not be removed; is MariaDB running?"}
		}
		return map[string]string{"result": "removed"}, nil
	},
}

// MdbReplDisable takes replication off a primary: both accounts, the settings
// file and the TLS files. MariaDB is restarted without a binary log.
var MdbReplDisable = &Def{
	Name: "mdbrepl.disable", MinRole: RoleAdmin, Sensitive: true, Timeout: 3 * time.Minute,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var none struct{}
		if err := Decode(raw, &none); err != nil {
			return nil, err
		}
		mdbReplMu.Lock()
		defer mdbReplMu.Unlock()
		if !env.Files.Exists(mdbConfPath) {
			return nil, invalid("replication is not set up here")
		}
		_, rep, err := mdbSlave(ctx, env)
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "MariaDB does not answer; is it running?"}
		}
		if rep {
			return nil, invalid("this server is a replica; promote it or rebuild it instead")
		}
		if err := mdbDropAccounts(ctx, env, mdbReplUser, mdbCopyUser); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the replication accounts could not be removed"}
		}
		for _, f := range []string{mdbConfPath, mdbCertPath, mdbKeyPath, mdbCAPath} {
			_ = env.Files.Remove(f)
		}
		if err := mdbRestart(ctx, env); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "MariaDB did not restart"}
		}
		return map[string]string{"result": "disabled"}, nil
	},
}

var mdbHostRe = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?$`)

// MdbReplStatus reports this server's MariaDB role and, for a replica, its
// threads, lag, errors and GTID positions.
var MdbReplStatus = &Def{
	Name: "mdbrepl.status", MinRole: RoleOperator, Timeout: 30 * time.Second,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var none struct{}
		if err := Decode(raw, &none); err != nil {
			return nil, err
		}
		out := map[string]any{"engine": "mariadb", "installed": env.Files.Exists("/etc/mysql/mariadb.conf.d"), "role": "standalone", "running": false}
		g, err := mdbOut(ctx, env, "SELECT VERSION(), @@global.read_only, @@global.gtid_binlog_pos, @@global.gtid_slave_pos, @@global.gtid_current_pos, @@global.server_id;", "-N", "-B")
		f := strings.Split(g, "\t")
		if err != nil || len(f) != 6 {
			if !out["installed"].(bool) {
				out["role"] = "none"
			}
			return out, nil
		}
		out["installed"], out["running"], out["version"] = true, true, f[0]
		if h, err := env.Proc.Hostname(); err == nil && mdbHostRe.MatchString(h) {
			out["hostname"] = h // what mdbrepl.abandon asks to be typed
		}
		out["read_only"] = f[1] == "1"
		if mdbGTIDListRe.MatchString(f[2]) {
			out["gtid_binlog_pos"] = f[2]
		}
		if mdbGTIDListRe.MatchString(f[4]) {
			out["gtid_current_pos"] = f[4]
		}
		managed := env.Files.Exists(mdbConfPath)
		out["managed"] = managed
		st, rep, err := mdbSlave(ctx, env)
		switch {
		case err != nil:
			out["error"] = "the replica status could not be read"
		case rep:
			out["role"] = "replica"
			out["primary"] = st["Master_Host"]
			out["io_running"] = st["Slave_IO_Running"]
			out["sql_running"] = st["Slave_SQL_Running"]
			out["sql_state"] = clip(st["Slave_SQL_Running_State"], 200)
			if n, err := strconv.Atoi(st["Seconds_Behind_Master"]); err == nil && n >= 0 {
				out["seconds_behind"] = n
			}
			if e := st["Last_IO_Error"]; e != "" {
				out["last_io_error"] = clip(e, 300)
			}
			if e := st["Last_SQL_Error"]; e != "" {
				out["last_sql_error"] = clip(e, 300)
			}
			io := st["Gtid_IO_Pos"]
			if mdbGTIDListRe.MatchString(io) {
				out["gtid_io_pos"] = io
			}
			if mdbGTIDListRe.MatchString(f[3]) {
				out["gtid_slave_pos"] = f[3]
				out["all_applied"] = io == f[3]
			}
			out["using_gtid"] = st["Using_Gtid"]
		case managed:
			out["role"] = "primary"
			hosts, _ := mdbOut(ctx, env, "SELECT HOST FROM information_schema.PROCESSLIST WHERE COMMAND LIKE 'Binlog Dump%';", "-N", "-B")
			reps := []string{}
			for _, h := range strings.Split(hosts, "\n") {
				h, _, _ = strings.Cut(strings.TrimSpace(h), ":")
				// MariaDB shows a replica by its name when it can resolve
				// one (seen on a real server), by its address otherwise.
				if _, err := privateV4(h); err == nil || (len(h) <= 253 && mdbHostRe.MatchString(h)) {
					reps = append(reps, h)
				}
			}
			out["replicas"] = reps
			n, _ := mdbScalar(ctx, env, "SELECT COUNT(*) FROM mysql.user WHERE User='"+mdbCopyUser+"';")
			out["copy_account"] = n != "" && n != "0"
		}
		return out, nil
	},
}

func clip(s string, n int) string {
	if len(s) > n {
		return s[:n] + "..."
	}
	return s
}

// MdbReplProbe checks from this server whether a primary's MariaDB port
// answers. One fixed port on a private address, no data sent.
var MdbReplProbe = &Def{
	Name: "mdbrepl.probe", MinRole: RoleOperator, Timeout: 15 * time.Second,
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
		ok, why := probePort(ctx, env, a, mdbPort)
		out := map[string]any{"addr": p.Addr, "reachable": ok}
		if why != "" {
			out["reason"] = why
		}
		return out, nil
	},
}
