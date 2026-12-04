package actions

import (
	"context"
	"encoding/json"
	"strings"
	"time"
)

// mdbAbandonParams is the one field of mdbrepl.abandon: this server's own host
// name, typed by the person, so the wrong server cannot be abandoned by a click.
type mdbAbandonParams struct {
	Confirm string `json:"confirm"`
}

// MdbReplAbandon turns replication off on a replica that cannot be promoted or
// disabled any more (found on a real server: root wrote on a read-only replica,
// and with gtid_strict_mode the SQL thread stopped for good). The replica stays
// a standalone server with whatever data it has and is no longer a copy of
// anything. It only ever acts on the server it runs on, and never on a primary.
var MdbReplAbandon = &Def{
	Name: "mdbrepl.abandon", MinRole: RoleAdmin, Sensitive: true, Timeout: 3 * time.Minute,
	Target: func(raw json.RawMessage) string {
		// The typed name is not echoed: the audit line names the action and the
		// server it ran on, and a value from the caller is never a target.
		var p mdbAbandonParams
		if json.Unmarshal(raw, &p) != nil {
			return "invalid"
		}
		return "this replica"
	},
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p mdbAbandonParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		host, err := env.Proc.Hostname()
		if err != nil || host == "" {
			return nil, &Error{Code: CodeFailed, Message: "this server's name could not be read"}
		}
		if !strings.EqualFold(strings.TrimSpace(p.Confirm), host) {
			return nil, invalid("type this server's name (%s) to confirm that it stops being a replica and keeps only the data it has now", host)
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
		if !rep {
			return nil, invalid("this server is not a replica; a primary is never abandoned (use disable to take replication off it)")
		}
		// Stop and forget the link, and let the server take writes: from here it
		// is a standalone server. Nothing is sent to the old primary.
		if err := runSQL(ctx, env, "mariadb", "STOP SLAVE;\nRESET SLAVE ALL;\nSET GLOBAL read_only = OFF;\n"); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "replication could not be stopped; check this server with josjis replication mariadb before anything else"}
		}
		if _, still, err := mdbSlave(ctx, env); err != nil || still {
			return nil, &Error{Code: CodeFailed, Message: "replication is still configured on this server; check it with josjis replication mariadb"}
		}
		if err := mdbDropAccounts(ctx, env, mdbReplUser, mdbCopyUser); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "replication is off, but the replication accounts could not be removed; run disable on this server to finish"}
		}
		for _, f := range []string{mdbConfPath, mdbCertPath, mdbKeyPath, mdbCAPath} {
			_ = env.Files.Remove(f)
		}
		if err := mdbRestart(ctx, env); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "replication is off and its files are removed, but MariaDB did not restart; start it by hand"}
		}
		return map[string]string{
			"result": "abandoned",
			"note":   "This server is a standalone MariaDB now, writable, with the data it had. It is no longer a copy of the old primary. The old primary still allows the replication account: run disable there (or set up a new replica) when you have no use for it.",
		}, nil
	},
}

func init() {
	RegisterDefs(MdbReplAbandon)
	permissionDocs["mdbrepl.abandon"] = permissionInfo{EffectDestructive, "Takes a MariaDB replica out of replication for good: stops it, forgets its primary, removes the replication settings and TLS files, makes it writable and restarts MariaDB. It stays a standalone server with the data it has and is no longer a copy of anything. Needs this server's name typed. Only on a replica, never on a primary, and nothing is sent to the old primary."}
}
