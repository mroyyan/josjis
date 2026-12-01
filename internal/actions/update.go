package actions

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"regexp"
	"runtime"
	"strings"
	"time"

	"josjis/internal/version"
)

const (
	binPath = "/usr/local/bin/josjis"
	binNew  = binPath + ".new"
	binPrev = binPath + ".prev"
	// The unprivileged downloader must be able to reach it, which the agent's own
	// state folder (mode 0700) does not allow.
	updateWork = webRoot + "/.josjis-update"
	// The binary is about 15 MB; anything much larger is not ours.
	maxBinary = 60 << 20
)

// updateBase is where releases come from. Only a test build changes it, with
// -ldflags "-X josjis/internal/actions.updateBase=...", to try the update path
// against a server of its own; nothing at run time can.
var updateBase = "https://github.com/mroyyan/josjis/releases"

var tagRe = regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)

func updateCurl(ctx context.Context, env *Env, work string, args ...string) ([]byte, error) {
	base := []string{curlBin, "--fail", "--silent", "--show-error", "--proto", "=https", "--tlsv1.2", "--max-filesize", "60000000"}
	return env.Run.Run(ctx, systemdRun, sandboxArgv(work, true, append(base, args...)...)...)
}

// UpdateStatus is what the update page shows.
type UpdateStatus struct {
	Current     string `json:"current"`
	Latest      string `json:"latest"`
	Newer       bool   `json:"newer"`
	CanRollback bool   `json:"can_rollback"`
}

// UpdateCheck asks the release page which version is newest. Nothing is
// downloaded or changed.
var UpdateCheck = &Def{
	Name: "update.check", MinRole: RoleOperator, Timeout: 45 * time.Second,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var none struct{}
		if err := Decode(raw, &none); err != nil {
			return nil, err
		}
		out, err := updateCurl(ctx, env, "", "--head", "--location", "--output", "/dev/null", "--write-out", "%{url_effective}", updateBase+"/latest")
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the latest version could not be checked"}
		}
		tag := out2tag(string(out))
		if tag == "" {
			return nil, &Error{Code: CodeFailed, Message: "the release page answered in an unexpected way"}
		}
		latest := strings.TrimPrefix(tag, "v")
		cur := version.Current()
		return UpdateStatus{Current: cur, Latest: latest, Newer: version.Compare(latest, cur) > 0, CanRollback: env.Files.Exists(binPrev)}, nil
	},
}

// out2tag extracts a release tag from the final URL of the /latest redirect.
func out2tag(url string) string {
	i := strings.LastIndex(url, "/")
	if i < 0 {
		return ""
	}
	t := strings.TrimSpace(url[i+1:])
	if !tagRe.MatchString(t) {
		return ""
	}
	return t
}

type updateParams struct {
	Version string `json:"version"`
}

func updateTarget(raw json.RawMessage) string {
	var p updateParams
	if json.Unmarshal(raw, &p) != nil || !tagRe.MatchString(p.Version) {
		return "invalid"
	}
	return p.Version
}

// restartSoon restarts the panel and the agent a few seconds from now from a
// transient timer, so this call can still answer before the agent goes away.
func restartSoon(ctx context.Context, env *Env) error {
	_, err := env.Run.Run(ctx, systemdRun, "--quiet", "--no-block", "--collect", "--on-active=4s", "--unit=josjis-update-restart",
		systemctl, "restart", "josjis-panel.service", "josjis-agent.service")
	return err
}

func copyFile(env *Env, from, to string, mode os.FileMode) error {
	r, err := env.Files.Open(from)
	if err != nil {
		return err
	}
	defer r.Close()
	w, err := env.Files.Create(to, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(w, io.LimitReader(r, maxBinary+1)); err != nil {
		_ = w.Close()
		return err
	}
	return w.Close()
}

// verifyDownload checks the binary against the release's SHA256SUMS. The file
// is hashed as a stream and exactly one matching line must exist.
func verifyDownload(env *Env, file, sums, name string) error {
	size, err := env.Files.Size(file)
	if err != nil || size <= 0 || size > maxBinary {
		return &Error{Code: CodeFailed, Message: "the downloaded file has an unexpected size"}
	}
	r, err := env.Files.Open(file)
	if err != nil {
		return &Error{Code: CodeFailed, Message: "the downloaded file could not be read"}
	}
	defer r.Close()
	h := sha256.New()
	if _, err := io.Copy(h, r); err != nil {
		return &Error{Code: CodeFailed, Message: "the downloaded file could not be read"}
	}
	got := hex.EncodeToString(h.Sum(nil))
	want, n := "", 0
	for _, l := range strings.Split(sums, "\n") {
		f := strings.Fields(l)
		if len(f) == 2 && f[1] == name && len(f[0]) == 64 {
			want = strings.ToLower(f[0])
			n++
		}
	}
	if n != 1 {
		return &Error{Code: CodeFailed, Message: "the release has no usable checksum for this system"}
	}
	if want != got {
		return &Error{Code: CodeFailed, Message: "the download did not match its published checksum, so it was discarded"}
	}
	return nil
}

func runsAs(ctx context.Context, env *Env, bin, want string) bool {
	out, err := env.Run.Run(ctx, systemdRun, sandboxArgv("", false, bin, "version")...)
	return err == nil && strings.Contains(string(out), want)
}

// UpdateApply installs a newer release. The download is checked against the
// published checksums, started once in a sandbox, and the old binary is kept
// next to the new one so the change can be undone.
var UpdateApply = &Def{
	Name: "update.apply", MinRole: RoleAdmin, Sensitive: true, Timeout: 6 * time.Minute, Target: updateTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p updateParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if !tagRe.MatchString(p.Version) {
			return nil, invalid("the version is not valid")
		}
		want := strings.TrimPrefix(p.Version, "v")
		if version.Compare(want, version.Current()) <= 0 {
			return nil, invalid("only a newer version can be installed")
		}
		name := "josjis-linux-" + runtime.GOARCH
		_ = env.Files.RemoveAll(updateWork)
		if err := env.Files.MkdirAll(updateWork, 0o755); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the work folder could not be created"}
		}
		defer env.Files.RemoveAll(updateWork)
		if err := env.Files.Chown(updateWork, unprivileged, unprivileged); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the work folder could not be prepared"}
		}
		dl := updateWork + "/" + name
		if _, err := updateCurl(ctx, env, updateWork, "--location", "--output", dl, updateBase+"/download/"+p.Version+"/"+name); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the release could not be downloaded"}
		}
		sums, err := updateCurl(ctx, env, updateWork, "--location", updateBase+"/download/"+p.Version+"/SHA256SUMS")
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the checksum file could not be downloaded"}
		}
		if err := verifyDownload(env, dl, string(sums), name); err != nil {
			return nil, err
		}
		if err := env.Files.Chmod(dl, 0o755); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the download could not be prepared"}
		}
		if !runsAs(ctx, env, dl, want) {
			return nil, &Error{Code: CodeFailed, Message: "the downloaded program did not start correctly, so nothing was changed"}
		}
		// New versions may change how a service is sandboxed. Rewrite the unit
		// files from the new program now; they take effect at the restart below.
		unitsNote := "refreshed"
		if _, err := env.Run.Run(ctx, systemdRun, "--quiet", "--pipe", "--wait", "--collect", dl, "setup", "--refresh-units"); err != nil {
			unitsNote = "not refreshed; run: sudo josjis setup"
		}
		if err := copyFile(env, dl, binNew, 0o755); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the new program could not be put in place"}
		}
		// Two renames inside one folder: the old program becomes .prev, the new one takes its name.
		_ = env.Files.Remove(binPrev)
		if err := env.Files.Rename(binPath, binPrev); err != nil {
			_ = env.Files.Remove(binNew)
			return nil, &Error{Code: CodeFailed, Message: "the current program could not be kept as a fallback"}
		}
		if err := env.Files.Rename(binNew, binPath); err != nil {
			_ = env.Files.Rename(binPrev, binPath)
			return nil, &Error{Code: CodeFailed, Message: "the new program could not be activated; the old one was restored"}
		}
		if err := restartSoon(ctx, env); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "installed, but the restart could not be scheduled; restart josjis-panel and josjis-agent yourself"}
		}
		return map[string]string{"result": "installed", "version": want, "restart": "in a few seconds", "units": unitsNote}, nil
	},
}

// SwapBack exchanges the program with the kept previous one. Doing it twice
// returns to where it started.
func SwapBack(ctx context.Context, env *Env) error {
	if !env.Files.Exists(binPrev) {
		return &Error{Code: CodeFailed, Message: "there is no earlier version to go back to"}
	}
	if !runsAs(ctx, env, binPrev, "josjis") {
		return &Error{Code: CodeFailed, Message: "the earlier version does not start on this system"}
	}
	const tmp = binPath + ".swap"
	_ = env.Files.Remove(tmp)
	if err := env.Files.Rename(binPath, tmp); err != nil {
		return &Error{Code: CodeFailed, Message: "the current program could not be moved"}
	}
	if err := env.Files.Rename(binPrev, binPath); err != nil {
		_ = env.Files.Rename(tmp, binPath)
		return &Error{Code: CodeFailed, Message: "the earlier version could not be activated"}
	}
	if err := env.Files.Rename(tmp, binPrev); err != nil {
		return &Error{Code: CodeFailed, Message: "went back, but the newer version could not be kept"}
	}
	return nil
}

// UpdateRollback goes back to the previous program and restarts.
var UpdateRollback = &Def{
	Name: "update.rollback", MinRole: RoleAdmin, Sensitive: true, Timeout: 60 * time.Second,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var none struct{}
		if err := Decode(raw, &none); err != nil {
			return nil, err
		}
		if err := SwapBack(ctx, env); err != nil {
			return nil, err
		}
		if err := restartSoon(ctx, env); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "went back, but the restart could not be scheduled; restart josjis-panel and josjis-agent yourself"}
		}
		return map[string]string{"result": "rolled back", "restart": "in a few seconds"}, nil
	},
}
