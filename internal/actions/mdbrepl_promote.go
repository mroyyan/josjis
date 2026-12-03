package actions

import (
	"context"
	"encoding/json"
	"fmt"
	"time"
)

// Fencing and promotion for MariaDB replication. The panel decides which plan
// applies (see assessMariaPromote in internal/web); these actions check their
// own side again and refuse rather than guess.

// mdbSetReadOnly writes read_only into the managed settings file (so a restart
// keeps it) and, when MariaDB answers, sets it live.
func mdbSetReadOnly(ctx context.Context, env *Env, on bool) (running bool, err error) {
	text, rerr := env.Files.ReadFile(mdbConfPath)
	if rerr != nil {
		return false, invalid("replication is not set up here")
	}
	if err := env.Files.WriteAtomic(mdbConfPath, []byte(confReadOnly(string(text), on)), 0o644); err != nil {
		return false, &Error{Code: CodeFailed, Message: "the settings file could not be written"}
	}
	if _, err := mdbScalar(ctx, env, "SELECT 1;"); err != nil {
		return false, nil
	}
	v := "OFF"
	if on {
		v = "ON"
	}
	if err := runSQL(ctx, env, "mariadb", "SET GLOBAL read_only = "+v+";\n"); err != nil {
		return true, &Error{Code: CodeFailed, Message: "read_only could not be set"}
	}
	return true, nil
}

// MdbReplFence makes the old primary read-only before its replica is promoted:
// live, and in its settings file so a restart keeps it. It answers with the
// last position it wrote, for the replica to wait for.
var MdbReplFence = &Def{
	Name: "mdbrepl.fence", MinRole: RoleAdmin, Sensitive: true, Timeout: 2 * time.Minute,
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
		if _, rep, err := mdbSlave(ctx, env); err == nil && rep {
			return nil, invalid("this server is a replica, not the primary")
		}
		running, err := mdbSetReadOnly(ctx, env, true)
		if err != nil {
			return nil, err
		}
		out := map[string]any{"fenced": true, "running": running}
		if !running {
			out["note"] = "MariaDB is not running here; read_only is in its settings file, so it starts read-only"
			return out, nil
		}
		pos, err := mdbScalar(ctx, env, "SELECT @@global.gtid_binlog_pos;")
		if err != nil || !mdbGTIDListRe.MatchString(pos) || len(pos) > mdbMaxGTID {
			return nil, &Error{Code: CodeFailed, Message: "the server is read-only now, but its last position could not be read"}
		}
		out["gtid_binlog_pos"] = pos
		return out, nil
	},
}

// MdbReplUnfence makes a fenced primary writable again. The panel calls it
// only when the replica refused to promote and changed nothing.
var MdbReplUnfence = &Def{
	Name: "mdbrepl.unfence", MinRole: RoleAdmin, Sensitive: true, Timeout: time.Minute,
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
			return nil, invalid("this server is a replica; it stays read-only")
		}
		if _, err := mdbSetReadOnly(ctx, env, false); err != nil {
			return nil, err
		}
		return map[string]any{"fenced": false}, nil
	},
}

type mdbPromoteParams struct {
	// Mode "fenced": the old primary was made read-only and WaitGTID is its
	// last position (empty when it never wrote). Mode "unknown_lag": the old
	// primary is gone, nobody knows what it wrote last, and the person
	// accepted that (AcceptUnknownLag).
	Mode             string `json:"mode"`
	WaitGTID         string `json:"wait_gtid,omitempty"`
	AcceptUnknownLag bool   `json:"accept_unknown_lag,omitempty"`
}

func (p mdbPromoteParams) validate() error {
	switch p.Mode {
	case "fenced":
		if p.AcceptUnknownLag || !mdbGTIDListRe.MatchString(p.WaitGTID) || len(p.WaitGTID) > mdbMaxGTID {
			return invalid("the old primary's position is not valid")
		}
	case "unknown_lag":
		if p.WaitGTID != "" {
			return invalid("a position is only given in the fenced mode")
		}
		if !p.AcceptUnknownLag {
			return invalid("how far behind this replica is cannot be known; promoting may lose the old primary's last writes, and that must be accepted explicitly")
		}
	default:
		return invalid("the mode must be fenced or unknown_lag")
	}
	return nil
}

// mdbWait waits until this server has applied pos, for up to mdbWaitSecs.
func mdbWait(ctx context.Context, env *Env, pos string) bool {
	if pos == "" {
		return true
	}
	r, err := mdbScalar(ctx, env, fmt.Sprintf("SELECT MASTER_GTID_WAIT('%s', %d);", pos, mdbWaitSecs))
	return err == nil && r == "0"
}

// MdbReplPromote makes a replica a writable primary after its own checks. In
// the fenced mode it waits until it has applied the old primary's last
// position; in the unknown-lag mode it refuses while the primary it follows
// still answers. Either way it applies everything it received first.
var MdbReplPromote = &Def{
	Name: "mdbrepl.promote", MinRole: RoleAdmin, Sensitive: true, Timeout: 4 * time.Minute,
	Target: func(raw json.RawMessage) string {
		var p mdbPromoteParams
		if json.Unmarshal(raw, &p) != nil || (p.Mode != "fenced" && p.Mode != "unknown_lag") {
			return "invalid"
		}
		return p.Mode
	},
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p mdbPromoteParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if err := p.validate(); err != nil {
			return nil, err
		}
		mdbReplMu.Lock()
		defer mdbReplMu.Unlock()
		st, rep, err := mdbSlave(ctx, env)
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "MariaDB does not answer; is it running?"}
		}
		if !rep {
			return nil, invalid("this server is not a replica")
		}
		if st["Slave_SQL_Running"] != "Yes" && st["Last_SQL_Error"] != "" {
			return nil, invalid("the replica's SQL thread stopped with an error; promoting would drop what it could not apply: %s", clip(st["Last_SQL_Error"], 200))
		}
		switch p.Mode {
		case "fenced":
			if !mdbWait(ctx, env, p.WaitGTID) {
				return nil, invalid("the replica did not reach the old primary's last position within %d seconds; nothing was changed", mdbWaitSecs)
			}
		case "unknown_lag":
			a, err := privateV4(st["Master_Host"])
			if err != nil {
				return nil, &Error{Code: CodeFailed, Message: "the primary this replica follows could not be read, so it cannot be checked"}
			}
			if up, _ := probePort(ctx, env, a, mdbPort); up {
				return nil, invalid("the old primary at %s still answers on port %d from this server; stop it (or cut it off) first. Two primaries would diverge", a, mdbPort)
			}
		}
		// Apply everything already received before cutting the link.
		if err := runSQL(ctx, env, "mariadb", "STOP SLAVE IO_THREAD;\n"); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the replica's I/O thread could not be stopped"}
		}
		st, _, _ = mdbSlave(ctx, env)
		if io := st["Gtid_IO_Pos"]; !mdbGTIDListRe.MatchString(io) || len(io) > mdbMaxGTID || !mdbWait(ctx, env, io) {
			_ = runSQL(context.WithoutCancel(ctx), env, "mariadb", "START SLAVE IO_THREAD;\n")
			return nil, invalid("the replica could not apply everything it received within %d seconds; nothing was promoted", mdbWaitSecs)
		}
		if err := runSQL(ctx, env, "mariadb", "STOP SLAVE;\nRESET SLAVE ALL;\nSET GLOBAL read_only = OFF;\n"); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the promotion failed half-way; check this server with josjis replication mariadb before anything else"}
		}
		if text, err := env.Files.ReadFile(mdbConfPath); err == nil {
			if err := env.Files.WriteAtomic(mdbConfPath, []byte(confReadOnly(string(text), false)), 0o644); err != nil {
				return nil, &Error{Code: CodeFailed, Message: "promoted, but read_only could not be removed from the settings file; it comes back read-only after a restart"}
			}
		}
		_, still, err := mdbSlave(ctx, env)
		ro, rerr := mdbScalar(ctx, env, "SELECT @@global.read_only;")
		if err != nil || still || rerr != nil || ro != "0" {
			return nil, &Error{Code: CodeFailed, Message: "the promotion could not be confirmed; check this server with josjis replication mariadb"}
		}
		pos, _ := mdbScalar(ctx, env, "SELECT @@global.gtid_current_pos;")
		out := map[string]any{"result": "promoted", "note": "Point your sites at this server's database. The old primary must be rebuilt as a replica before it is used again."}
		if mdbGTIDListRe.MatchString(pos) {
			out["gtid_current_pos"] = pos
		}
		return out, nil
	},
}

func init() {
	RegisterDefs(MdbReplPrimary, MdbReplReplica, MdbReplCleanup, MdbReplStatus, MdbReplProbe, MdbReplFence, MdbReplUnfence, MdbReplPromote, MdbReplDisable)
	permissionDocs["mdbrepl.primary"] = permissionInfo{EffectChange, "Prepares MariaDB (10.11 or newer, only panel-made databases) to feed one replica: a binary log with GTIDs, its own TLS certificate, listening on one private address, a replication account (REPLICATION SLAVE only) and a temporary read-only copy account, both from the replica's address only and over TLS, with random passwords. Restarts MariaDB."}
	permissionDocs["mdbrepl.replica"] = permissionInfo{EffectDestructive, "Turns an empty MariaDB into a read-only replica: creates the primary's panel-made databases and accounts, copies them (mariadb-dump over pinned TLS in a sandbox that reaches only the primary, loaded as each database's own account through the SQL guard), sets the accounts' password hashes and starts GTID replication. What it made is removed again if it fails."}
	permissionDocs["mdbrepl.cleanup"] = permissionInfo{EffectChange, "Removes the temporary copy account from a MariaDB primary after the first copy."}
	permissionDocs["mdbrepl.status"] = permissionInfo{EffectRead, "Shows whether MariaDB is a primary or a replica: replication threads, lag, last errors and GTID positions."}
	permissionDocs["mdbrepl.probe"] = permissionInfo{EffectRead, "Tries to open a TCP connection to MariaDB's port on one private address, to tell whether the primary answers from this server. Sends no data."}
	permissionDocs["mdbrepl.fence"] = permissionInfo{EffectChange, "Makes a MariaDB primary read-only (live and in its settings file) before its replica is promoted, and reports its last position."}
	permissionDocs["mdbrepl.unfence"] = permissionInfo{EffectChange, "Makes a fenced MariaDB primary writable again, after its replica refused to promote."}
	permissionDocs["mdbrepl.promote"] = permissionInfo{EffectChange, "Makes a MariaDB replica a writable primary, after waiting for the fenced primary's last position or, when that is unknown, only if explicitly accepted and the old primary no longer answers."}
	permissionDocs["mdbrepl.disable"] = permissionInfo{EffectChange, "Removes the replication accounts, settings and TLS files from a MariaDB primary and restarts it."}
}
