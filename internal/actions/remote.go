package actions

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"josjis/internal/s3"
)

const (
	remotePath = "/var/lib/josjis-agent/remote.json"
	remoteSent = "/var/lib/josjis-agent/remote-sent.json"
)

// RemoteConfig is where backups are copied to. Only the agent reads the file;
// the secret key is never sent to the panel or shown again.
type RemoteConfig struct {
	s3.Config
	Enabled bool `json:"enabled"` // copy every new backup automatically
}

var remoteMu sync.Mutex

func loadRemote(env *Env) (RemoteConfig, bool) {
	var c RemoteConfig
	b, err := env.Files.ReadFile(remotePath)
	if err != nil || json.Unmarshal(b, &c) != nil || c.Endpoint == "" {
		return RemoteConfig{}, false
	}
	return c, true
}

func loadSent(env *Env) map[string]bool {
	var names []string
	b, err := env.Files.ReadFile(remoteSent)
	if err == nil {
		_ = json.Unmarshal(b, &names)
	}
	m := map[string]bool{}
	for _, n := range names {
		m[n] = true
	}
	return m
}

func saveSent(env *Env, m map[string]bool) {
	names := make([]string, 0, len(m))
	for n := range m {
		if backupNameRe.MatchString(n) {
			names = append(names, n)
		}
	}
	if b, err := json.Marshal(names); err == nil {
		_ = env.Files.WriteAtomic(remoteSent, b, 0o600)
	}
}

func markSent(env *Env, name string) {
	remoteMu.Lock()
	defer remoteMu.Unlock()
	m := loadSent(env)
	m[name] = true
	saveSent(env, m)
}

// remoteUnitArgs runs "josjis remote-<mode>" in a throwaway sandbox: no
// privileges, nothing visible but its own config and the one backup file, and
// the network as the only way out.
func remoteUnitArgs(mode string, file string, name string) []string {
	a := []string{"--quiet", "--pipe", "--wait", "--collect",
		"--property=NoNewPrivileges=yes", "--property=CapabilityBoundingSet=",
		"--property=ProtectSystem=strict", "--property=ProtectHome=yes", "--property=PrivateTmp=yes", "--property=PrivateDevices=yes",
		"--property=LockPersonality=yes", "--property=RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX",
		"--property=MemoryMax=256M", "--property=TasksMax=32", "--property=TimeoutStartSec=3400",
		"--property=TemporaryFileSystem=/var/lib/josjis-agent:ro",
		"--property=BindReadOnlyPaths=" + remotePath,
		"--property=InaccessiblePaths=-/var/lib/josjis -/etc/ssh -/etc/letsencrypt",
	}
	if file != "" {
		a = append(a, "--property=TemporaryFileSystem=/var/backups:ro", "--property=BindReadOnlyPaths="+file)
	}
	a = append(a, binPath, "remote-"+mode, "--config", remotePath)
	if file != "" {
		a = append(a, "--file", file)
	}
	return append(a, "--name", name)
}

// remoteError keeps the last line a sandboxed upload printed, which is the reason.
func remoteError(out []byte) string {
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	last := strings.TrimPrefix(strings.TrimSpace(lines[len(lines)-1]), "error: ")
	if len(last) > 200 {
		last = last[:200]
	}
	if last == "" {
		return "the upload failed"
	}
	return last
}

func pushBackup(ctx context.Context, env *Env, name string) error {
	c, ok := loadRemote(env)
	if !ok {
		return fmt.Errorf("remote storage is not set up")
	}
	_ = c
	if !backupNameRe.MatchString(name) {
		return fmt.Errorf("that is not a backup file")
	}
	file := backupDir + "/" + name
	if !env.Files.Exists(file) {
		return fmt.Errorf("no such backup")
	}
	out, err := env.Run.Run(ctx, systemdRun, remoteUnitArgs("put", file, name)...)
	if err != nil {
		return fmt.Errorf("%s", remoteError(out))
	}
	markSent(env, name)
	return nil
}

type remoteSetParams struct {
	Endpoint  string `json:"endpoint"`
	Region    string `json:"region"`
	Bucket    string `json:"bucket"`
	Prefix    string `json:"prefix"`
	AccessKey string `json:"access_key"`
	SecretKey string `json:"secret_key"`
	PathStyle bool   `json:"path_style"`
	Enabled   bool   `json:"enabled"`
}

func remoteView(c RemoteConfig, ok bool) map[string]any {
	if !ok {
		return map[string]any{"configured": false}
	}
	return map[string]any{"configured": true, "endpoint": c.Endpoint, "region": c.Region, "bucket": c.Bucket, "prefix": c.Prefix,
		"access_key": c.AccessKey, "path_style": c.PathStyle, "enabled": c.Enabled}
}

// RemoteGet shows the remote storage settings without the secret.
var RemoteGet = &Def{
	Name: "remote.get", MinRole: RoleOperator, Timeout: 10 * time.Second,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var none struct{}
		if err := Decode(raw, &none); err != nil {
			return nil, err
		}
		c, ok := loadRemote(env)
		return remoteView(c, ok), nil
	},
}

// RemoteSet saves the remote storage settings. An empty secret key keeps the one that is stored.
var RemoteSet = &Def{
	Name: "remote.set", MinRole: RoleAdmin, Sensitive: true, Timeout: 10 * time.Second,
	Target: func(json.RawMessage) string { return "s3" },
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p remoteSetParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		remoteMu.Lock()
		defer remoteMu.Unlock()
		old, had := loadRemote(env)
		c := RemoteConfig{Config: s3.Config{Endpoint: strings.TrimRight(p.Endpoint, "/"), Region: p.Region, Bucket: p.Bucket,
			Prefix: strings.Trim(p.Prefix, "/"), AccessKey: p.AccessKey, SecretKey: p.SecretKey, PathStyle: p.PathStyle}, Enabled: p.Enabled}
		if c.SecretKey == "" && had {
			c.SecretKey = old.SecretKey
		}
		if err := c.Validate(true); err != nil {
			return nil, invalid("%s", err.Error())
		}
		b, _ := json.Marshal(c)
		if err := env.Files.MkdirAll("/var/lib/josjis-agent", 0o700); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the settings could not be saved"}
		}
		if err := env.Files.WriteAtomic(remotePath, b, 0o600); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the settings could not be saved"}
		}
		return remoteView(c, true), nil
	},
}

// RemoteClear forgets the remote storage settings, secret included.
var RemoteClear = &Def{
	Name: "remote.clear", MinRole: RoleAdmin, Sensitive: true, Timeout: 10 * time.Second,
	Target: func(json.RawMessage) string { return "s3" },
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var none struct{}
		if err := Decode(raw, &none); err != nil {
			return nil, err
		}
		remoteMu.Lock()
		defer remoteMu.Unlock()
		_ = env.Files.Remove(remotePath)
		_ = env.Files.Remove(remoteSent)
		return map[string]string{"result": "removed"}, nil
	},
}

// RemoteTest writes and deletes a small object to prove that the settings work.
var RemoteTest = &Def{
	Name: "remote.test", MinRole: RoleAdmin, Timeout: 2 * time.Minute,
	Target: func(json.RawMessage) string { return "s3" },
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var none struct{}
		if err := Decode(raw, &none); err != nil {
			return nil, err
		}
		if _, ok := loadRemote(env); !ok {
			return nil, invalid("set up remote storage first")
		}
		name := fmt.Sprintf("josjis-test-%d.txt", time.Now().Unix())
		out, err := env.Run.Run(ctx, systemdRun, remoteUnitArgs("test", "", name)...)
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: remoteError(out)}
		}
		return map[string]string{"result": "ok"}, nil
	},
}

// RemotePush copies one backup to the remote storage.
var RemotePush = &Def{
	Name: "remote.push", MinRole: RoleOperator, Timeout: 58 * time.Minute, Target: backupFileTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		name, err := backupFile(raw)
		if err != nil {
			return nil, err
		}
		if err := pushBackup(ctx, env, name); err != nil {
			return nil, &Error{Code: CodeFailed, Message: err.Error()}
		}
		return map[string]string{"file": name, "result": "uploaded"}, nil
	},
}

func backupFileTarget(raw json.RawMessage) string {
	var p backupParams
	if json.Unmarshal(raw, &p) != nil || !backupNameRe.MatchString(p.File) {
		return "invalid"
	}
	return p.File
}
