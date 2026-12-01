package audit

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func newLog(t *testing.T) (*FileLog, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "agent", "audit.log")
	l, err := OpenFile(path, func() time.Time { return time.Unix(1_800_000_000, 0) })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return l, path
}

func fill(t *testing.T, l *FileLog, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		if _, err := l.Append("owner", "service.restart", "nginx", "127.0.0.1", "ok", ""); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAppendAndVerify(t *testing.T) {
	l, path := newLog(t)
	fill(t, l, 6)
	n, err := VerifyFile(path)
	if err != nil || n != 6 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	fi, _ := os.Stat(path)
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", fi.Mode().Perm())
	}
}

func TestReopenContinuesTheChain(t *testing.T) {
	l, path := newLog(t)
	fill(t, l, 3)
	_ = l.Close()
	l2, err := OpenFile(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer l2.Close()
	if seq, _ := l2.Append("a", "b", "c", "d", "ok", ""); seq != 4 {
		t.Fatalf("seq %d", seq)
	}
	if n, err := VerifyFile(path); err != nil || n != 4 {
		t.Fatalf("n=%d err=%v", n, err)
	}
}

func rewrite(t *testing.T, path string, f func(lines []string) []string) {
	t.Helper()
	b, _ := os.ReadFile(path)
	lines := strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
	out := strings.Join(f(lines), "\n") + "\n"
	if err := os.WriteFile(path, []byte(out), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestTamperingIsDetectedAndOpenFailsClosed(t *testing.T) {
	cases := map[string]func([]string) []string{
		"modify":  func(l []string) []string { l[1] = strings.Replace(l[1], `"result":"ok"`, `"result":"x"`, 1); return l },
		"delete":  func(l []string) []string { return append(l[:1], l[2:]...) },
		"reorder": func(l []string) []string { l[1], l[2] = l[2], l[1]; return l },
		"garbage": func(l []string) []string { return append(l, "not json") },
		"truncate-middle": func(l []string) []string {
			return append([]string{}, l[0], l[2], l[3])
		},
	}
	for name, mut := range cases {
		t.Run(name, func(t *testing.T) {
			l, path := newLog(t)
			fill(t, l, 4)
			_ = l.Close()
			rewrite(t, path, mut)
			if _, err := VerifyFile(path); !errors.Is(err, ErrBroken) {
				t.Fatalf("verify did not detect %s: %v", name, err)
			}
			if _, err := OpenFile(path, nil); !errors.Is(err, ErrBroken) {
				t.Fatalf("open must refuse a broken log (%s): %v", name, err)
			}
		})
	}
}

func TestRemovingTheTailIsNotDetectableByChainAloneButSequenceContinues(t *testing.T) {
	// Dropping the newest entries keeps a valid prefix. This documents that
	// limit: operators should ship the head hash elsewhere or use chattr +a.
	l, path := newLog(t)
	fill(t, l, 4)
	_ = l.Close()
	rewrite(t, path, func(l []string) []string { return l[:2] })
	if n, err := VerifyFile(path); err != nil || n != 2 {
		t.Fatalf("prefix must verify: n=%d err=%v", n, err)
	}
}

func TestRefusesOpenPermissions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.log")
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenFile(path, nil); err == nil {
		t.Fatal("a readable log file must be refused")
	}
}

func TestConcurrentAppends(t *testing.T) {
	l, path := newLog(t)
	var wg sync.WaitGroup
	for i := 0; i < 30; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := l.Append("a", "b", "c", "d", "ok", ""); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if n, err := VerifyFile(path); err != nil || n != 30 {
		t.Fatalf("n=%d err=%v", n, err)
	}
}

func TestHashIsUnambiguousAndDetailIsBounded(t *testing.T) {
	if Hash("p", 1, "ab", "c", "t", "i", "r", "d") == Hash("p", 1, "a", "bc", "t", "i", "r", "d") {
		t.Fatal("field boundaries must matter")
	}
	l, path := newLog(t)
	_, _ = l.Append("a", "b", "c", "d", "ok", strings.Repeat("x", 50000))
	b, _ := os.ReadFile(path)
	if len(b) > 4000 {
		t.Fatalf("log line too large: %d", len(b))
	}
	if _, err := VerifyFile(path); err != nil {
		t.Fatal(err)
	}
}

func TestNewlinesInFieldsCannotForgeEntries(t *testing.T) {
	l, path := newLog(t)
	evil := "x\n{\"seq\":2,\"ts\":1,\"actor\":\"root\",\"action\":\"fake\",\"target\":\"\",\"ip\":\"\",\"result\":\"ok\",\"detail\":\"\",\"prev\":\"a\",\"hash\":\"b\"}"
	_, _ = l.Append(evil, "act", "t", "ip", "ok", evil)
	_, _ = l.Append("a", "b", "c", "d", "ok", "")
	n, err := VerifyFile(path)
	if err != nil || n != 2 {
		t.Fatalf("JSON encoding must escape newlines: n=%d err=%v", n, err)
	}
}
