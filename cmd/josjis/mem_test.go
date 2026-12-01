package main

import (
	"bufio"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// anonKiB reads the anonymous memory of a process: what the program itself
// holds, without the shared pages of its own binary.
func anonKiB(t *testing.T, pid int) int {
	t.Helper()
	f, err := os.Open("/proc/" + strconv.Itoa(pid) + "/status")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if strings.HasPrefix(sc.Text(), "RssAnon:") {
			n, _ := strconv.Atoi(strings.Fields(sc.Text())[1])
			return n
		}
	}
	t.Fatal("no RssAnon")
	return 0
}

// TestIdleMemoryBudget starts the real programs and checks what they hold when
// idle, so a change that makes them much heavier fails here instead of being
// noticed on a small server. It builds the binary, so it only runs when asked:
//
//	JOSJIS_MEMCHECK=1 go test ./cmd/josjis -run TestIdleMemoryBudget -v
func TestIdleMemoryBudget(t *testing.T) {
	if os.Getenv("JOSJIS_MEMCHECK") == "" {
		t.Skip("set JOSJIS_MEMCHECK=1 to build and measure the programs")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "josjis")
	if out, err := exec.Command("go", "build", "-trimpath", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	data := filepath.Join(dir, "data")
	u, _ := user.Current()
	cases := []struct {
		name  string
		args  []string
		limit int // KiB of anonymous memory
	}{
		{"panel", []string{"panel", "--listen", "127.0.0.1:18899", "--data", data, "--agent-socket", filepath.Join(dir, "none.sock")}, 20 * 1024},
		{"agent", []string{"agent", "--allow-non-root", "--panel-user", u.Username, "--socket", filepath.Join(dir, "a.sock"), "--audit", filepath.Join(dir, "audit.log")}, 16 * 1024},
	}
	for _, c := range cases {
		cmd := exec.Command(bin, c.args...)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		time.Sleep(4 * time.Second)
		got := anonKiB(t, cmd.Process.Pid)
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
		t.Logf("%s idle: %d KiB anonymous (limit %d)", c.name, got, c.limit)
		if got > c.limit {
			t.Errorf("%s holds %d KiB at idle, more than the budget of %d KiB", c.name, got, c.limit)
		}
	}
}
