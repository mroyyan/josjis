package actions

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/netip"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// MariaDB primary/replica replication with GTIDs (docs/replication.md, the
// MariaDB section). One primary, one replica, set up with MariaDB's own
// replication; the first copy goes through the hardened loader (dbimport.go,
// sqlguard.go) so nothing from the primary runs with more rights than one
// database's own account. Nothing switches by itself: promoting is a
// deliberate action that the panel fences first.

const (
	mdbReplUser = "josjis_repl"
	mdbCopyUser = "josjis_copy"
	mdbPort     = 3306
	mdbConfPath = "/etc/mysql/mariadb.conf.d/98-josjis-replication.cnf"
	mdbTLSDir   = "/etc/mysql/josjis-repl"
	// The binary log lives in MariaDB's data folder (a name without a folder
	// is relative to it). Not /var/log/mysql: Debian 13's package does not make
	// that folder, MariaDB then refuses to start, and the agent may not create
	// folders in /var/log (seen on a real server).
	mdbLogBin     = "mariadb-bin"
	mdbCertPath   = mdbTLSDir + "/server-cert.pem"
	mdbKeyPath    = mdbTLSDir + "/server-key.pem"
	mdbCAPath     = mdbTLSDir + "/primary-ca.pem"
	mdbCopyEnv    = dbImportDir + "/mdbrepl-copy.env"
	mdbWaitSecs   = 60
	mdbReadOnlyOn = "read_only = ON"
	mdbMaxCert    = 8 << 10
	mdbMaxGTID    = 2000
	mdbDumpMark   = "-- Current Database: `"
	mdbDumpDone   = "-- Dump completed"
	mdbMaxHeader  = 1 << 20
)

var (
	mdbReplMu sync.Mutex

	mdbHashRe     = regexp.MustCompile(`^\*[0-9A-F]{40}$`)
	mdbGTIDListRe = regexp.MustCompile(`^(\d{1,10}-\d{1,10}-\d{1,20}(,\d{1,10}-\d{1,10}-\d{1,20})*)?$`)
	mdbVersionRe  = regexp.MustCompile(`^(\d+)\.(\d+)\.\d+-MariaDB`)
	mdbGTIDLineRe = regexp.MustCompile(`^-- SET GLOBAL gtid_slave_pos='([0-9,-]*)';$`)
	mdbAcctHostRe = regexp.MustCompile(`^[0-9.]{7,15}$`)

	mdbSystemDBs = map[string]bool{"mysql": true, "information_schema": true, "performance_schema": true, "sys": true}
)

// ---- talking to MariaDB ----------------------------------------------------

// mdbOut runs SQL as root over the local socket and returns what the client
// printed. Statements go on standard input, so nothing reaches a command line.
func mdbOut(ctx context.Context, env *Env, sql string, args ...string) (string, error) {
	ir, ok := env.Run.(InputRunner)
	if !ok {
		return "", errors.New("actions: runner cannot take input")
	}
	out, err := ir.RunInput(ctx, mariadbBin, []byte(sql), args...)
	return strings.TrimRight(string(out), "\n"), err
}

// mdbScalar returns the first line of a query's answer, without column names.
func mdbScalar(ctx context.Context, env *Env, sql string) (string, error) {
	out, err := mdbOut(ctx, env, sql, "-N", "-B")
	if err != nil {
		return "", err
	}
	line, _, _ := strings.Cut(out, "\n")
	return strings.TrimSpace(line), nil
}

// mdbRows runs one query in batch mode and returns its rows by column name.
func mdbRows(ctx context.Context, env *Env, sql string) ([]map[string]string, error) {
	out, err := mdbOut(ctx, env, sql, "-B")
	if err != nil {
		return nil, err
	}
	return parseBatch(out), nil
}

// parseBatch reads the mariadb client's batch output: a tab-separated header
// line, then one line per row, with tabs, newlines and backslashes escaped.
func parseBatch(out string) []map[string]string {
	lines := strings.Split(out, "\n")
	if len(lines) < 2 || lines[0] == "" {
		return nil
	}
	head := strings.Split(lines[0], "\t")
	var rows []map[string]string
	for _, l := range lines[1:] {
		if l == "" {
			continue
		}
		f := strings.Split(l, "\t")
		if len(f) != len(head) {
			continue
		}
		row := make(map[string]string, len(head))
		for i, h := range head {
			row[h] = unescapeBatch(f[i])
		}
		rows = append(rows, row)
	}
	return rows
}

func unescapeBatch(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '\\' || i+1 == len(s) {
			b.WriteByte(s[i])
			continue
		}
		i++
		switch s[i] {
		case 't':
			b.WriteByte('\t')
		case 'n':
			b.WriteByte('\n')
		case '0':
			b.WriteByte(0)
		default:
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

// mdbReady checks that MariaDB answers and is new enough: 10.11 is the first
// release that takes several addresses in bind_address and keeps accounts
// with SUPER out of a read_only server unless they have READ_ONLY ADMIN.
func mdbReady(ctx context.Context, env *Env) error {
	v, err := mdbScalar(ctx, env, "SELECT VERSION();")
	if err != nil {
		return &Error{Code: CodeFailed, Message: "MariaDB does not answer; is it installed and running?"}
	}
	m := mdbVersionRe.FindStringSubmatch(v)
	if m == nil {
		return invalid("this is not MariaDB")
	}
	major, _ := strconv.Atoi(m[1])
	minor, _ := strconv.Atoi(m[2])
	if major < 10 || (major == 10 && minor < 11) {
		return invalid("replication needs MariaDB 10.11 or newer; this server has %s.%s", m[1], m[2])
	}
	return nil
}

// mdbSlave returns the replica status row and whether this server is a replica.
func mdbSlave(ctx context.Context, env *Env) (map[string]string, bool, error) {
	rows, err := mdbRows(ctx, env, "SHOW SLAVE STATUS;")
	if err != nil {
		return nil, false, err
	}
	if len(rows) == 0 {
		return nil, false, nil
	}
	return rows[0], true, nil
}

// mdbSchemata lists every database on the server.
func mdbSchemata(ctx context.Context, env *Env) ([]string, error) {
	out, err := mdbOut(ctx, env, "SELECT schema_name FROM information_schema.schemata;", "-N", "-B")
	if err != nil {
		return nil, err
	}
	var names []string
	for _, l := range strings.Split(out, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			names = append(names, l)
		}
	}
	return names, nil
}

// mdbPanelDBs is the panel's list of MariaDB databases on this server.
func mdbPanelDBs(env *Env) ([]string, error) {
	dbMu.Lock()
	defer dbMu.Unlock()
	l, err := loadDBs(env)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, d := range l {
		if d.Engine == "mariadb" {
			out = append(out, d.Name)
		}
	}
	sort.Strings(out)
	return out, nil
}

// mdbRestart restarts MariaDB and waits until it answers.
func mdbRestart(ctx context.Context, env *Env) error {
	if _, err := env.Run.Run(ctx, systemctl, "restart", "--", serviceUnits["mariadb"]); err != nil {
		return err
	}
	var err error
	for i := 0; i < 30; i++ {
		if _, err = mdbScalar(ctx, env, "SELECT 1;"); err == nil {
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

// mdbServerID makes the server_id from the server's private address, so the
// two servers of a pair never share one.
func mdbServerID(a netip.Addr) uint32 {
	b := a.As4()
	return binary.BigEndian.Uint32(b[:])
}

// mdbConf is the managed settings file. Both sides keep a binary log with
// GTIDs: the replica needs it to become a primary after a promote.
func mdbConf(id uint32, listen string, primary, readOnly bool) string {
	var b strings.Builder
	b.WriteString("# Managed by JosJis (MariaDB replication). Changes made here are overwritten.\n[mysqld]\n")
	fmt.Fprintf(&b, "server_id = %d\n", id)
	b.WriteString("log_bin = " + mdbLogBin + "\nlog_bin_index = " + mdbLogBin + ".index\n" +
		"binlog_format = ROW\nlog_slave_updates = ON\ngtid_strict_mode = ON\nbinlog_expire_logs_seconds = 604800\n" +
		// With a binary log, MariaDB refuses CREATE TRIGGER and CREATE FUNCTION
		// from accounts without SUPER (error 1419): the first copy, loaded as each
		// database's own account, stopped at its first trigger, and sites on the
		// primary would lose the same right (seen on a real server). With ROW
		// events the bodies are not replayed on the replica, so trusting them is
		// what MariaDB's own documentation allows.
		"log_bin_trust_function_creators = ON\n")
	if primary {
		fmt.Fprintf(&b, "bind_address = 127.0.0.1,%s\nssl_cert = %s\nssl_key = %s\n", listen, mdbCertPath, mdbKeyPath)
	}
	if readOnly {
		b.WriteString(mdbReadOnlyOn + "\n")
	}
	return b.String()
}

// confReadOnly turns the read_only line of the managed file on or off.
func confReadOnly(text string, on bool) string {
	var out []string
	for _, l := range strings.Split(strings.TrimRight(text, "\n"), "\n") {
		if strings.TrimSpace(l) != mdbReadOnlyOn {
			out = append(out, l)
		}
	}
	if on {
		out = append(out, mdbReadOnlyOn)
	}
	return strings.Join(out, "\n") + "\n"
}

// mdbSelfSigned makes the primary's TLS certificate: its own trust anchor,
// named by the primary's private address, so the replica can pin and check it.
func mdbSelfSigned(ip netip.Addr, now time.Time) (certPEM, keyPEM []byte, err error) {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		return nil, nil, err
	}
	tpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: ip.String(), Organization: []string{"JosJis MariaDB replication"}},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.AddDate(10, 0, 0),
		IPAddresses:           []net.IP{net.IP(ip.AsSlice())},
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &k.PublicKey, k)
	if err != nil {
		return nil, nil, err
	}
	kb, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		return nil, nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kb}), nil
}
