package actions

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// socketRunner turns the agent's redis-cli calls (systemd-run, TCP port 6379)
// into the same redis-cli call against a throwaway instance on a unix socket.
type socketRunner struct {
	sock, secret string
}

func (r socketRunner) cli(ctx context.Context, args ...string) *exec.Cmd {
	a := append([]string{"-s", r.sock, "--user", redisAdminUser}, args...)
	c := exec.CommandContext(ctx, "redis-cli", a...)
	c.Env = append(os.Environ(), "REDISCLI_AUTH="+r.secret)
	return c
}

func (r socketRunner) Run(ctx context.Context, bin string, args ...string) ([]byte, error) {
	i := 0
	for i < len(args) && args[i] != redisCLIBin {
		i++
	}
	if i == len(args) {
		return nil, os.ErrInvalid
	}
	rest := args[i+1:]
	for len(rest) > 0 && (rest[0] == "-h" || rest[0] == "-p" || rest[0] == "--user") {
		rest = rest[2:]
	}
	return r.cli(ctx, rest...).CombinedOutput()
}

// Opt-in: skipped unless redis-server and redis-cli are installed. It starts
// its own Redis on a unix socket in a temp dir (no TCP port, no systemd).
func TestRedisUnstickRealRedis(t *testing.T) {
	srv, err := exec.LookPath("redis-server")
	if err != nil {
		t.Skip("no redis-server binary")
	}
	if _, err := exec.LookPath("redis-cli"); err != nil {
		t.Skip("no redis-cli binary")
	}
	dir := t.TempDir()
	secret, err := redisSecret()
	if err != nil {
		t.Fatal(err)
	}
	acl, err := renderRedisACL(redisACLState{AdminHash: redisHash(secret), Sites: map[string]string{}})
	if err != nil {
		t.Fatal(err)
	}
	aclPath := filepath.Join(dir, "users.acl")
	if err := os.WriteFile(aclPath, []byte(acl), 0o600); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(dir, "redis.sock")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cmd := exec.CommandContext(ctx, srv, "--port", "0", "--unixsocket", sock, "--unixsocketperm", "700",
		"--dir", dir, "--aclfile", aclPath, "--busy-reply-threshold", "200", "--save", "", "--appendonly", "no", "--daemonize", "no")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cancel(); _ = cmd.Wait() }()

	run := socketRunner{sock: sock, secret: secret}
	ping := func() string {
		out, _ := run.cli(ctx, "PING").CombinedOutput()
		return strings.TrimSpace(string(out))
	}
	ready := false
	for i := 0; i < 100 && !ready; i++ {
		ready = ping() == "PONG"
		if !ready {
			time.Sleep(50 * time.Millisecond)
		}
	}
	if !ready {
		t.Fatal("the test Redis did not start")
	}

	// The endless script runs from a second connection.
	script := run.cli(ctx, "EVAL", "while true do end", "0")
	if err := script.Start(); err != nil {
		t.Fatal(err)
	}
	scriptDone := make(chan error, 1)
	go func() { scriptDone <- script.Wait() }()
	busy := false
	for i := 0; i < 100 && !busy; i++ {
		busy = redisBusy(ping())
		if !busy {
			time.Sleep(50 * time.Millisecond)
		}
	}
	if !busy {
		t.Fatal("Redis never answered BUSY")
	}

	fs := newMemFS()
	fs.files[redisACLFile] = []byte(acl)
	e := env(&fakeRunner{})
	e.Run = run
	e.Files = fs
	fastUnstick(t)
	res, err := RedisUnstick.Run(ctx, e, json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("unstick: %v", err)
	}
	if res.(map[string]any)["result"] != "unstuck" {
		t.Fatalf("result: %v", res)
	}
	if p := ping(); p != "PONG" {
		t.Fatalf("Redis still not answering: %q", p)
	}
	select {
	case <-scriptDone:
	case <-time.After(5 * time.Second):
		t.Fatal("the script's connection did not end")
	}
}
