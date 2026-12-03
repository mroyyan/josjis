package actions

import (
	"bufio"
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"strings"
	"time"
)

type mdbDB struct {
	Name string `json:"name"`
	Hash string `json:"hash"`
}

type mdbReplicaParams struct {
	Primary      string  `json:"primary"`       // the primary's private address
	Self         string  `json:"self"`          // this server's private address (its server_id)
	Password     string  `json:"password"`      // josjis_repl
	CopyPassword string  `json:"copy_password"` // josjis_copy, for the first copy only
	Cert         string  `json:"cert"`          // the primary's certificate, pinned
	Databases    []mdbDB `json:"databases"`
}

// mdbReplicaLimit bounds the replica's parameters: up to maxDatabases names
// and hashes and one certificate.
const mdbReplicaLimit = 64 << 10

func (p mdbReplicaParams) check() (primary, self netip.Addr, cert []byte, err error) {
	if primary, err = privateV4(p.Primary); err != nil {
		return
	}
	if self, err = privateV4(p.Self); err != nil {
		return
	}
	if primary == self {
		err = invalid("the primary and the replica must be different servers")
		return
	}
	if !replPassRe.MatchString(p.Password) || !replPassRe.MatchString(p.CopyPassword) {
		err = invalid("the replication passwords are not valid")
		return
	}
	if cert, err = mdbPinnedCert(p.Cert, primary); err != nil {
		return
	}
	if len(p.Databases) == 0 || len(p.Databases) > maxDatabases {
		err = invalid("the list of databases is not valid")
		return
	}
	seen := map[string]bool{}
	for _, d := range p.Databases {
		if (dbParams{Engine: "mariadb", Name: d.Name}).validate() != nil || seen[d.Name] {
			err = invalid("a database name is not valid")
			return
		}
		if !mdbHashRe.MatchString(d.Hash) {
			err = invalid("an account hash is not valid")
			return
		}
		seen[d.Name] = true
	}
	return
}

// mdbPinnedCert accepts exactly one certificate, named by the primary's
// address, and returns it encoded again from its parsed form.
func mdbPinnedCert(s string, primary netip.Addr) ([]byte, error) {
	if len(s) == 0 || len(s) > mdbMaxCert {
		return nil, invalid("the primary's certificate is not valid")
	}
	blk, rest := pem.Decode([]byte(s))
	if blk == nil || blk.Type != "CERTIFICATE" || len(bytes.TrimSpace(rest)) != 0 {
		return nil, invalid("the primary's certificate is not valid")
	}
	c, err := x509.ParseCertificate(blk.Bytes)
	if err != nil {
		return nil, invalid("the primary's certificate is not valid")
	}
	named := false
	for _, ip := range c.IPAddresses {
		if a, ok := netip.AddrFromSlice(ip); ok && a.Unmap() == primary {
			named = true
		}
	}
	if !named {
		return nil, invalid("the primary's certificate is not for %s", primary)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.Raw}), nil
}

func mdbReplicaTarget(raw json.RawMessage) string {
	var p mdbReplicaParams
	if json.Unmarshal(raw, &p) != nil {
		return ""
	}
	if _, err := privateV4(p.Primary); err != nil {
		return "invalid"
	}
	return "primary " + p.Primary
}

// mdbDumpArgv is the throwaway unit the first copy is read in: a dynamic user
// with no capabilities, the copy password in a root-only environment file
// that systemd reads, TLS with the primary's certificate pinned and checked,
// and only the primary's address reachable.
func mdbDumpArgv(primary netip.Addr, dbs []string) []string {
	argv := []string{
		"--quiet", "--pipe", "--wait", "--collect",
		"--property=DynamicUser=yes",
		"--property=EnvironmentFile=" + mdbCopyEnv,
		"--property=NoNewPrivileges=yes", "--property=ProtectSystem=strict",
		"--property=ProtectHome=yes", "--property=PrivateTmp=yes", "--property=PrivateDevices=yes",
		"--property=RestrictAddressFamilies=AF_INET", "--property=IPAddressDeny=any", "--property=IPAddressAllow=" + primary.String(),
		"--property=CapabilityBoundingSet=",
		"--property=InaccessiblePaths=-/var/www -/var/lib/josjis-agent -/var/lib/josjis -/var/backups/josjis",
		"--property=TimeoutStartSec=2300",
		mariadbDump, "--no-defaults", "--host=" + primary.String(), fmt.Sprintf("--port=%d", mdbPort), "--user=" + mdbCopyUser,
		"--ssl", "--ssl-ca=" + mdbCAPath, "--ssl-verify-server-cert",
		"--single-transaction", "--quick", "--gtid", "--master-data=2", "--routines", "--events", "--triggers",
		"--databases",
	}
	return append(argv, dbs...)
}

var errLoadEnded = errors.New("the load ended")

// splitDump reads one `mariadb-dump --databases` stream and hands each
// database's part, with the dump's header in front, to load, one database at
// a time. It returns the GTID position mariadb-dump writes at the end. It refuses a
// part for a database that is not in want, a second part for one database, a
// missing part, a dump without its completion line, and a dump without a
// position. The parts are cut at mariadb-dump's own "-- Current Database:"
// lines, which only it writes at the start of a line (it escapes line breaks
// inside values); a forged dump can only move rows between the listed
// databases, each of which is loaded as its own account.
func splitDump(r io.Reader, want []string, load func(db string, rd io.Reader) error) (string, error) {
	allowed := map[string]bool{}
	for _, w := range want {
		allowed[w] = true
	}
	// seen counts the parts of each database. mariadb-dump writes every
	// database once, and when any of them has views it writes them all a
	// second time at the end ("Final view structure", after every table
	// exists; seen on a real server). So a second part is accepted only after
	// every database had its first, and a third never.
	seen := map[string]int{}
	firsts := 0
	br := bufio.NewReaderSize(r, 64<<10)
	var header bytes.Buffer
	gtid, hasGTID, completed := "", false, false
	var cur *io.PipeWriter
	var done chan error
	closeCur := func(cause error) error {
		if cur == nil {
			return nil
		}
		if cause != nil {
			cur.CloseWithError(cause)
		} else {
			cur.Close()
		}
		err := <-done
		cur = nil
		return err
	}
	fail := func(err error) (string, error) {
		_ = closeCur(err)
		return "", err
	}
	write := func(b []byte) error {
		if _, err := cur.Write(b); err != nil {
			if lerr := closeCur(err); lerr != nil {
				return lerr
			}
			return err
		}
		return nil
	}
	atStart := true
	for {
		chunk, rerr := br.ReadSlice('\n')
		whole := atStart && rerr == nil
		if len(chunk) > 0 {
			// mariadb-dump writes the GTID position at the very end, after
			// every database ("The deferred gtid setting"; seen on a real
			// server), and an empty one (`''`) when the primary has logged
			// nothing yet. The last such line wins: anything a database's own
			// routine bodies could print comes before mariadb-dump's own.
			if whole {
				if m := mdbGTIDLineRe.FindSubmatch(bytes.TrimRight(chunk, "\r\n")); m != nil {
					gtid, hasGTID = string(m[1]), true
				}
			}
			switch {
			case whole && bytes.HasPrefix(chunk, []byte(mdbDumpMark)):
				name, ok := strings.CutSuffix(strings.TrimRight(string(chunk[len(mdbDumpMark):]), "\r\n"), "`")
				if !ok || !allowed[name] || seen[name] >= 2 || (seen[name] == 1 && firsts < len(allowed)) {
					return fail(&dumpRefused{why: "it holds a database that was not asked for, or one out of mariadb-dump's order"})
				}
				if err := closeCur(nil); err != nil {
					return "", err
				}
				if seen[name] == 0 {
					firsts++
				}
				seen[name]++
				pr, pw := io.Pipe()
				cur, done = pw, make(chan error, 1)
				go func(db string) {
					err := load(db, pr)
					pr.CloseWithError(errLoadEnded)
					done <- err
				}(name)
				if err := write(header.Bytes()); err != nil {
					return "", err
				}
				if err := write(chunk); err != nil {
					return "", err
				}
			case cur == nil:
				if header.Len()+len(chunk) > mdbMaxHeader {
					return fail(&dumpRefused{why: "its header is too long"})
				}
				header.Write(chunk)
			default:
				if whole && bytes.HasPrefix(chunk, []byte(mdbDumpDone)) {
					completed = true
				}
				if err := write(chunk); err != nil {
					return "", err
				}
			}
		}
		atStart = rerr == nil
		if errors.Is(rerr, bufio.ErrBufferFull) {
			continue
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return fail(rerr)
		}
	}
	if !completed {
		return fail(errors.New("the dump ended early"))
	}
	if err := closeCur(nil); err != nil {
		return "", err
	}
	for _, w := range want {
		if seen[w] == 0 {
			return "", &dumpRefused{why: "the database " + w + " is missing from it"}
		}
	}
	if !hasGTID || !mdbGTIDListRe.MatchString(gtid) || len(gtid) > mdbMaxGTID {
		return "", &dumpRefused{why: "it has no GTID position; is the primary's binary log on?"}
	}
	return gtid, nil
}

// MdbReplReplica turns this server's empty MariaDB into a read-only replica of
// a primary: the panel-made databases and their accounts, a first copy loaded
// as each database's own account through the SQL guard, the primary's password
// hashes, then GTID replication over TLS with the primary's certificate pinned.
var MdbReplReplica = &Def{
	Name: "mdbrepl.replica", MinRole: RoleAdmin, Sensitive: true, Timeout: 50 * time.Minute, Target: mdbReplicaTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p mdbReplicaParams
		if err := DecodeLimit(raw, &p, mdbReplicaLimit); err != nil {
			return nil, err
		}
		primary, self, cert, err := p.check()
		if err != nil {
			return nil, err
		}
		sr, ok1 := env.Run.(StreamRunner)
		pr, ok2 := env.Run.(PipeRunner)
		if !ok1 || !ok2 {
			return nil, &Error{Code: CodeFailed, Message: "internal error"}
		}
		mdbReplMu.Lock()
		defer mdbReplMu.Unlock()
		if err := mdbReady(ctx, env); err != nil {
			return nil, err
		}
		if _, rep, err := mdbSlave(ctx, env); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "MariaDB could not be asked whether it is a replica"}
		} else if rep {
			return nil, invalid("this server is already a replica")
		}
		// The copy only adds databases; a server with its own would mix them.
		all, err := mdbSchemata(ctx, env)
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "MariaDB could not be asked about its databases"}
		}
		for _, d := range all {
			if !mdbSystemDBs[d] {
				return nil, invalid("this server already has databases; a replica must start empty")
			}
		}
		if mine, err := mdbPanelDBs(env); err != nil || len(mine) > 0 {
			return nil, invalid("this server already has databases in the panel's list; a replica must start empty")
		}
		names := make([]string, len(p.Databases))
		for i, d := range p.Databases {
			names[i] = d.Name
		}

		oldConf, _ := env.Files.ReadFile(mdbConfPath)
		var made []string
		recorded := false
		undo := func() {
			c, cancel := cleanupCtx(ctx)
			defer cancel()
			_ = runSQL(c, env, "mariadb", "STOP SLAVE;\nRESET SLAVE ALL;\nSET GLOBAL read_only = OFF;\n")
			for _, n := range made {
				for _, s := range dropSQL("mariadb", n) {
					_ = runSQL(c, env, "mariadb", s)
				}
			}
			if recorded {
				dbMu.Lock()
				if l, err := loadDBs(env); err == nil {
					keep := l[:0]
					for _, d := range l {
						if d.Engine != "mariadb" || !containsString(made, d.Name) {
							keep = append(keep, d)
						}
					}
					_ = saveDBs(env, keep)
				}
				dbMu.Unlock()
			}
			_ = env.Files.Remove(mdbCopyEnv)
			_ = env.Files.Remove(mdbCAPath)
			if oldConf != nil {
				_ = env.Files.WriteAtomic(mdbConfPath, oldConf, 0o644)
			} else {
				_ = env.Files.Remove(mdbConfPath)
			}
			_ = mdbRestart(c, env)
		}
		failed := func(msg string) (any, error) {
			undo()
			return nil, &Error{Code: CodeFailed, Message: msg}
		}

		if err := env.Files.MkdirAll(mdbTLSDir, 0o755); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the TLS folder could not be created"}
		}
		if err := env.Files.WriteAtomic(mdbCAPath, cert, 0o644); err != nil {
			return failed("the primary's certificate could not be written")
		}
		if err := env.Files.WriteAtomic(mdbConfPath, []byte(mdbConf(mdbServerID(self), "", false, false)), 0o644); err != nil {
			return failed("the settings could not be written")
		}
		if err := mdbRestart(ctx, env); err != nil {
			return failed("MariaDB did not restart with the replica settings; they were removed again")
		}

		// Each database and its account, with a temporary password the load
		// signs in with (what db.create does).
		own := map[string]string{}
		for _, n := range names {
			pass, err := newPassword()
			if err != nil {
				return failed("could not create a password")
			}
			made = append(made, n)
			for _, stmt := range createSQL("mariadb", n, pass) {
				if err := runSQL(ctx, env, "mariadb", stmt); err != nil {
					return failed("the database " + n + " could not be created")
				}
			}
			own[n] = pass
		}

		// The first copy: one consistent dump, read over TLS from the primary
		// as the copy account, cut per database and loaded as each database's
		// own account through the SQL guard.
		if err := env.Files.MkdirAll(dbImportDir, 0o700); err != nil {
			return failed("the import folder could not be made")
		}
		if err := env.Files.WriteAtomic(mdbCopyEnv, []byte("MYSQL_PWD="+p.CopyPassword+"\n"), 0o600); err != nil {
			return failed("the copy account could not be written down")
		}
		rd, wr := io.Pipe()
		dumped := make(chan struct{})
		go func() {
			defer close(dumped)
			err := sr.RunStream(ctx, systemdRun, wr, mdbDumpArgv(primary, names)...)
			if err != nil {
				wr.CloseWithError(fmt.Errorf("the dump from the primary failed: %w", err))
				return
			}
			wr.Close()
		}()
		gtid, err := splitDump(rd, names, func(db string, in io.Reader) error {
			return importDump(ctx, env, pr, "mariadb", db, in, own[db])
		})
		rd.CloseWithError(errLoadEnded)
		<-dumped
		_ = env.Files.Remove(mdbCopyEnv)
		if err != nil {
			undo()
			return nil, dumpError(err, "the first copy from the primary failed; what was made here was removed again")
		}

		// The sites' passwords: each account gets the primary's hash.
		var b strings.Builder
		for _, d := range p.Databases {
			fmt.Fprintf(&b, "ALTER USER '%s'@'localhost' IDENTIFIED BY PASSWORD '%s';\n", d.Name, d.Hash)
		}
		if err := runSQL(ctx, env, "mariadb", b.String()); err != nil {
			return failed("the database accounts could not be given the primary's passwords")
		}
		dbMu.Lock()
		l, err := loadDBs(env)
		if err == nil {
			now := replNow(env).Unix()
			for _, n := range names {
				l = append(l, Database{Engine: "mariadb", Name: n, User: n, Created: now})
			}
			err = saveDBs(env, l)
		}
		dbMu.Unlock()
		recorded = true
		if err != nil {
			return failed("the databases could not be recorded")
		}

		sql := fmt.Sprintf("STOP SLAVE;\nRESET SLAVE ALL;\nRESET MASTER;\nSET GLOBAL gtid_slave_pos = '%s';\n"+
			"CHANGE MASTER TO MASTER_HOST='%s', MASTER_PORT=%d, MASTER_USER='%s', MASTER_PASSWORD='%s', "+
			"MASTER_SSL=1, MASTER_SSL_CA='%s', MASTER_SSL_VERIFY_SERVER_CERT=1, MASTER_USE_GTID=slave_pos, MASTER_CONNECT_RETRY=10;\n"+
			"SET GLOBAL read_only = ON;\nSTART SLAVE;\n", gtid, primary, mdbPort, mdbReplUser, p.Password, mdbCAPath)
		if err := runSQL(ctx, env, "mariadb", sql); err != nil {
			return failed("replication could not be configured; what was made here was removed again")
		}
		// From here on the copy stays: replication is configured.
		if err := env.Files.WriteAtomic(mdbConfPath, []byte(mdbConf(mdbServerID(self), "", false, true)), 0o644); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "replication runs, but read_only could not be written to the settings file; it is on until the next restart"}
		}
		var st map[string]string
		for i := 0; i < 20; i++ {
			st, _, _ = mdbSlave(ctx, env)
			if st["Slave_IO_Running"] == "Yes" && st["Slave_SQL_Running"] == "Yes" {
				return map[string]any{"result": "replica", "primary": p.Primary, "gtid_slave_pos": gtid, "databases": names}, nil
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(2 * time.Second):
			}
		}
		why := clip(st["Last_IO_Error"]+" "+st["Last_SQL_Error"], 300)
		return nil, &Error{Code: CodeFailed, Message: "the copy is in place and replication is configured, but it is not running yet: " + strings.TrimSpace(why) + ". Check it with josjis replication mariadb on this server"}
	},
}

func containsString(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}
