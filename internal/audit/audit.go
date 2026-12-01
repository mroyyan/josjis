// Package audit holds the tamper evident log format shared by the panel and
// the agent. Every entry carries the hash of the one before it, so removing,
// changing or inserting an entry breaks the chain.
package audit

import (
	"bufio"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Genesis is the previous hash of the first entry.
const Genesis = "0000000000000000000000000000000000000000000000000000000000000000"

// Hash computes the hash of an entry. Every field is length prefixed so that
// two different entries can never produce the same encoding.
func Hash(prev string, ts int64, actor, action, target, ip, result, detail string) string {
	h := sha256.New()
	write := func(s string) {
		var n [8]byte
		binary.BigEndian.PutUint64(n[:], uint64(len(s)))
		h.Write(n[:])
		h.Write([]byte(s))
	}
	write("josjis/audit/v1")
	write(prev)
	var t [8]byte
	binary.BigEndian.PutUint64(t[:], uint64(ts))
	h.Write(t[:])
	for _, s := range []string{actor, action, target, ip, result, detail} {
		write(s)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// Entry is one line of the file log.
type Entry struct {
	Seq    int64  `json:"seq"`
	TS     int64  `json:"ts"`
	Actor  string `json:"actor"`
	Action string `json:"action"`
	Target string `json:"target"`
	IP     string `json:"ip"`
	Result string `json:"result"`
	Detail string `json:"detail"`
	Prev   string `json:"prev"`
	Hash   string `json:"hash"`
}

const maxDetail = 2000

// FileLog is an append only, hash chained log stored as JSON lines.
type FileLog struct {
	mu   sync.Mutex
	f    *os.File
	seq  int64
	prev string
	now  func() time.Time
}

var ErrBroken = errors.New("audit: log chain is broken")

// OpenFile opens or creates the log. The file must be mode 0600. The existing
// chain is verified first and a broken log makes opening fail, so the caller
// refuses to run rather than append to a log that was tampered with.
func OpenFile(path string, now func() time.Time) (*FileLog, error) {
	if now == nil {
		now = time.Now
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	fi, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	if fi.Mode().Perm()&0o077 != 0 {
		_ = f.Close()
		return nil, fmt.Errorf("audit: %s must not be accessible by group or others", path)
	}
	seq, prev, err := verifyReader(io.NewSectionReader(f, 0, fi.Size()))
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return &FileLog{f: f, seq: seq, prev: prev, now: now}, nil
}

// Append adds an entry and flushes it to disk before returning.
func (l *FileLog) Append(actor, action, target, ip, result, detail string) (int64, error) {
	if len(detail) > maxDetail {
		detail = detail[:maxDetail]
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	ts := l.now().Unix()
	e := Entry{Seq: l.seq + 1, TS: ts, Actor: actor, Action: action, Target: target, IP: ip, Result: result, Detail: detail, Prev: l.prev}
	e.Hash = Hash(e.Prev, e.TS, e.Actor, e.Action, e.Target, e.IP, e.Result, e.Detail)
	line, err := json.Marshal(e)
	if err != nil {
		return 0, err
	}
	line = append(line, '\n')
	if _, err := l.f.Write(line); err != nil {
		return 0, err
	}
	if err := l.f.Sync(); err != nil {
		return 0, err
	}
	l.seq = e.Seq
	l.prev = e.Hash
	return e.Seq, nil
}

func (l *FileLog) Close() error { return l.f.Close() }

// VerifyFile checks a log file and returns the number of entries.
func VerifyFile(path string) (int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	n, _, err := verifyReader(f)
	return n, err
}

func verifyReader(r io.Reader) (int64, string, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 256*1024)
	prev := Genesis
	var n int64
	for sc.Scan() {
		var e Entry
		dec := json.NewDecoder(bytesReader(sc.Bytes()))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&e); err != nil {
			return n, prev, fmt.Errorf("%w: line %d is not valid", ErrBroken, n+1)
		}
		if e.Seq != n+1 {
			return n, prev, fmt.Errorf("%w: entry %d is out of order (an entry was removed or inserted)", ErrBroken, e.Seq)
		}
		if e.Prev != prev {
			return n, prev, fmt.Errorf("%w: entry %d does not link to the previous entry", ErrBroken, e.Seq)
		}
		if Hash(e.Prev, e.TS, e.Actor, e.Action, e.Target, e.IP, e.Result, e.Detail) != e.Hash {
			return n, prev, fmt.Errorf("%w: entry %d was modified", ErrBroken, e.Seq)
		}
		prev = e.Hash
		n++
	}
	if err := sc.Err(); err != nil {
		return n, prev, fmt.Errorf("%w: %v", ErrBroken, err)
	}
	return n, prev, nil
}

type byteReader struct {
	b []byte
	i int
}

func bytesReader(b []byte) *byteReader { return &byteReader{b: b} }

func (r *byteReader) Read(p []byte) (int, error) {
	if r.i >= len(r.b) {
		return 0, io.EOF
	}
	n := copy(p, r.b[r.i:])
	r.i += n
	return n, nil
}
