package actions

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"testing"

	"josjis/internal/version"
)

// updRunner plays the release server and systemd-run.
type updRunner struct {
	fs        *memFS
	latestURL string
	binary    []byte
	sums      string
	runOK     bool
	calls     []string
}

func (u *updRunner) Run(ctx context.Context, bin string, args ...string) ([]byte, error) {
	j := bin + " " + strings.Join(args, " ")
	u.calls = append(u.calls, j)
	switch {
	case strings.Contains(j, "%{url_effective}"):
		if u.latestURL == "" {
			return nil, errors.New("offline")
		}
		return []byte(u.latestURL), nil
	case strings.Contains(j, "--output") && strings.Contains(j, "/josjis-linux-"):
		for i, a := range args {
			if a == "--output" {
				u.fs.files[args[i+1]] = u.binary
			}
		}
		return nil, nil
	case strings.Contains(j, "SHA256SUMS"):
		return []byte(u.sums), nil
	case strings.HasSuffix(j, " version"):
		if !u.runOK {
			return nil, errors.New("exec format error")
		}
		return []byte("josjis " + strings.TrimPrefix(u.latestURL[strings.LastIndex(u.latestURL, "/")+1:], "v") + "\n"), nil
	}
	return nil, nil
}

func newer() string {
	return "9.9.9"
}

func updEnv(t *testing.T, good bool) (*Env, *updRunner, *memFS) {
	t.Helper()
	fs := newMemFS()
	bin := []byte("NEW-BINARY")
	sum := sha256.Sum256(bin)
	name := "josjis-linux-" + runtime.GOARCH
	r := &updRunner{fs: fs, latestURL: "https://github.com/mroyyan/josjis/releases/tag/v" + newer(), binary: bin, runOK: true,
		sums: hex.EncodeToString(sum[:]) + "  " + name + "\n" + strings.Repeat("a", 64) + "  other\n"}
	if !good {
		r.sums = strings.Repeat("0", 64) + "  " + name + "\n"
	}
	fs.files[binPath] = []byte("OLD-BINARY")
	e := env(&fakeRunner{})
	e.Run, e.Files = r, fs
	return e, r, fs
}

func TestUpdateCheckReadsTheLatestTag(t *testing.T) {
	e, r, _ := updEnv(t, true)
	res, err := UpdateCheck.Run(context.Background(), e, nil)
	if err != nil {
		t.Fatal(err)
	}
	st := res.(UpdateStatus)
	if st.Latest != newer() || !st.Newer || st.Current != version.Current() || st.CanRollback {
		t.Fatalf("%+v", st)
	}
	r.latestURL = "https://github.com/mroyyan/josjis/releases/tag/v0.0.1"
	st2, _ := UpdateCheck.Run(context.Background(), e, nil)
	if st2.(UpdateStatus).Newer {
		t.Fatal("an older release must not be offered")
	}
	for _, bad := range []string{"https://github.com/x/releases/tag/latest", "https://x/tag/v1.2", "", "https://x/tag/v1.2.3;rm -rf /"} {
		r.latestURL = bad
		if _, err := UpdateCheck.Run(context.Background(), e, nil); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestUpdateApplyInstallsAndKeepsThePreviousProgram(t *testing.T) {
	e, r, fs := updEnv(t, true)
	res, err := UpdateApply.Run(context.Background(), e, []byte(fmt.Sprintf(`{"version":"v%s"}`, newer())))
	if err != nil {
		t.Fatal(err)
	}
	if res.(map[string]string)["result"] != "installed" {
		t.Fatalf("%v", res)
	}
	if string(fs.files[binPath]) != "NEW-BINARY" || string(fs.files[binPrev]) != "OLD-BINARY" {
		t.Fatalf("bin=%q prev=%q", fs.files[binPath], fs.files[binPrev])
	}
	if _, ok := fs.files[binNew]; ok {
		t.Fatal("temporary file left behind")
	}
	last := r.calls[len(r.calls)-1]
	if !strings.Contains(last, "--on-active=") || !strings.Contains(last, "restart josjis-panel.service josjis-agent.service") {
		t.Fatalf("restart not scheduled: %s", last)
	}
	for f := range fs.files {
		if strings.HasPrefix(f, updateWork) {
			t.Fatalf("work file left: %s", f)
		}
	}
	// Every download is https only and runs without privileges.
	for _, c := range r.calls {
		if strings.Contains(c, "curl") && (!strings.Contains(c, "--proto =https") || !strings.Contains(c, "User=65534")) {
			t.Fatalf("download not sandboxed: %s", c)
		}
	}
}

func TestUpdateApplyRefusesBadDownloadsAndTouchesNothing(t *testing.T) {
	cases := map[string]func(*updRunner, *memFS){
		"checksum mismatch": func(r *updRunner, fs *memFS) { r.sums = strings.Repeat("0", 64) + "  josjis-linux-" + runtime.GOARCH },
		"no checksum line":  func(r *updRunner, fs *memFS) { r.sums = strings.Repeat("a", 64) + "  other" },
		"duplicate lines": func(r *updRunner, fs *memFS) {
			l := strings.Repeat("0", 64) + "  josjis-linux-" + runtime.GOARCH + "\n"
			r.sums += l + l
		},
		"does not start": func(r *updRunner, fs *memFS) { r.runOK = false },
		"empty download": func(r *updRunner, fs *memFS) { r.binary = nil },
	}
	for name, mod := range cases {
		e, r, fs := updEnv(t, true)
		mod(r, fs)
		if name == "empty download" {
			sum := sha256.Sum256(nil)
			r.sums = hex.EncodeToString(sum[:]) + "  josjis-linux-" + runtime.GOARCH
		}
		if _, err := UpdateApply.Run(context.Background(), e, []byte(fmt.Sprintf(`{"version":"v%s"}`, newer()))); err == nil {
			t.Errorf("%s: accepted", name)
		}
		if string(fs.files[binPath]) != "OLD-BINARY" {
			t.Errorf("%s: the program was changed", name)
		}
		if _, ok := fs.files[binPrev]; ok {
			t.Errorf("%s: a fallback was created", name)
		}
		for _, c := range r.calls {
			if strings.Contains(c, "restart") {
				t.Errorf("%s: restart scheduled", name)
			}
		}
	}
}

func TestUpdateApplyRejectsHostileOrNotNewerVersions(t *testing.T) {
	for _, v := range []string{"latest", "v1.2", "v9.9.9;reboot", "../../etc", "v0.0.1", "v" + version.Current(), "9.9.9", "", "v9.9.9 ", "v09.9.9", "$(id)"} {
		e, r, fs := updEnv(t, true)
		body, _ := jsonMarshal(map[string]string{"version": v})
		if _, err := UpdateApply.Run(context.Background(), e, body); err == nil {
			t.Errorf("accepted %q", v)
		}
		if len(r.calls) != 0 || string(fs.files[binPath]) != "OLD-BINARY" {
			t.Errorf("%q had side effects", v)
		}
	}
	e, r, _ := updEnv(t, true)
	if _, err := UpdateApply.Run(context.Background(), e, []byte(`{"version":"v9.9.9","extra":1}`)); err == nil || len(r.calls) != 0 {
		t.Error("unknown field accepted")
	}
}

func TestRollbackSwapsAndCanBeUndone(t *testing.T) {
	e, r, fs := updEnv(t, true)
	if _, err := UpdateRollback.Run(context.Background(), e, nil); err == nil {
		t.Fatal("rollback without a previous program")
	}
	if _, err := UpdateApply.Run(context.Background(), e, []byte(fmt.Sprintf(`{"version":"v%s"}`, newer()))); err != nil {
		t.Fatal(err)
	}
	if _, err := UpdateRollback.Run(context.Background(), e, nil); err != nil {
		t.Fatal(err)
	}
	if string(fs.files[binPath]) != "OLD-BINARY" || string(fs.files[binPrev]) != "NEW-BINARY" {
		t.Fatalf("bin=%q prev=%q", fs.files[binPath], fs.files[binPrev])
	}
	r.runOK = false
	if _, err := UpdateRollback.Run(context.Background(), e, nil); err == nil || string(fs.files[binPath]) != "OLD-BINARY" {
		t.Fatal("rolled back to a program that does not start")
	}
}

func TestUpdateActionsAreAdminOnlyAndNeedASecondFactor(t *testing.T) {
	for _, d := range []*Def{UpdateApply, UpdateRollback} {
		if d.MinRole != RoleAdmin || !d.Sensitive {
			t.Errorf("%s", d.Name)
		}
	}
	if UpdateCheck.MinRole != RoleOperator || UpdateCheck.Sensitive {
		t.Error("check")
	}
}

func jsonMarshal(v any) ([]byte, error) { return json.Marshal(v) }

// The downloader runs as an unprivileged user, so its work folder must be
// somewhere that user can reach. The agent's own state folder is mode 0700,
// which made the first real-server try fail.
func TestUpdateWorkFolderIsReachableByTheDownloader(t *testing.T) {
	if !strings.HasPrefix(updateWork, webRoot+"/") || strings.Contains(updateWork, "josjis-agent") {
		t.Fatalf("work folder %s", updateWork)
	}
}

func TestUpdateRefreshesUnitFilesFromTheNewProgramAndToleratesFailure(t *testing.T) {
	e, r, _ := updEnv(t, true)
	res, err := UpdateApply.Run(context.Background(), e, []byte(fmt.Sprintf(`{"version":"v%s"}`, newer())))
	if err != nil {
		t.Fatal(err)
	}
	if res.(map[string]string)["units"] != "refreshed" {
		t.Fatalf("%v", res)
	}
	refresh, restart := -1, -1
	for i, c := range r.calls {
		if strings.Contains(c, "setup --refresh-units") {
			refresh = i
			if !strings.Contains(c, updateVerified) || strings.Contains(c, updateWork) {
				t.Errorf("the units must come from the verified copy, never from the downloader's folder: %s", c)
			}
		}
		if strings.Contains(c, "--on-active=") {
			restart = i
		}
	}
	if refresh < 0 || restart < 0 || refresh > restart {
		t.Fatalf("refresh %d, restart %d: units must be rewritten before the restart", refresh, restart)
	}
	// A failing refresh must not stop the update.
	e2, r2, _ := updEnv(t, true)
	e2.Run = &refreshFails{r2}
	res2, err := UpdateApply.Run(context.Background(), e2, []byte(fmt.Sprintf(`{"version":"v%s"}`, newer())))
	if err != nil || !strings.Contains(res2.(map[string]string)["units"], "not refreshed") {
		t.Fatalf("%v %v", res2, err)
	}
}

type refreshFails struct{ inner *updRunner }

func (f *refreshFails) Run(ctx context.Context, bin string, args ...string) ([]byte, error) {
	if strings.Contains(strings.Join(args, " "), "--refresh-units") {
		return nil, errors.New("boom")
	}
	return f.inner.Run(ctx, bin, args...)
}
