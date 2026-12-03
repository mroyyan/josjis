package actions

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// Found on a real Debian 13 server: removing the Python component ran
// "apt-get remove python3 gunicorn", which also removed certbot, cloud-init,
// netplan.io and unattended-upgrades.
func TestRemovingAComponentNeverTakesOtherSoftwareWithIt(t *testing.T) {
	sim := "NOTE: This is only a simulation!\nRemv gunicorn [23.0.0-1]\n"
	var calls []string
	e, _, _ := deployEnv(t)
	e.Run = runnerFunc(func(ctx context.Context, bin string, args ...string) ([]byte, error) {
		c := strings.Join(args, " ")
		calls = append(calls, c)
		if strings.Contains(c, "apt-get -s ") {
			return []byte(sim), nil
		}
		return nil, nil
	})
	if _, err := ComponentRemove.Run(context.Background(), e, json.RawMessage(`{"id":"python"}`)); err != nil {
		t.Fatal(err)
	}
	if last := calls[len(calls)-1]; !strings.HasSuffix(last, "/usr/bin/apt-get remove -y -- gunicorn") {
		t.Fatalf("python3 must stay: %s", last)
	}
	// When apt would remove more than the component's own packages, nothing is removed.
	sim = "Remv certbot [4.0.0]\nRemv cloud-init [25.1]\nRemv nginx-common:amd64 [1.26]\nRemv nginx [1.26]\n"
	calls = nil
	_, err := ComponentRemove.Run(context.Background(), e, json.RawMessage(`{"id":"nginx"}`))
	if err == nil || !strings.Contains(err.Error(), "certbot, cloud-init, nginx-common") {
		t.Fatalf("err %v", err)
	}
	for _, c := range calls {
		if strings.Contains(c, "apt-get remove") {
			t.Fatalf("removed anyway: %v", calls)
		}
	}
}

// Found on a real Debian 13 server: removing Docker left containerd running.
// Its leftovers go only when apt's autoremove plan lists them; nothing else
// from that plan is removed.
func TestRemovingDockerTakesItsUnneededRuntimeWithIt(t *testing.T) {
	auto := "Remv containerd [1.7.24]\nRemv runc [1.1.15]\nRemv tini [0.19.0]\nRemv libfoo1 [1.0]\n"
	var calls []string
	e, _, _ := deployEnv(t)
	e.Run = runnerFunc(func(ctx context.Context, bin string, args ...string) ([]byte, error) {
		c := strings.Join(args, " ")
		calls = append(calls, c)
		switch {
		case strings.Contains(c, "apt-get -s -o Debug::NoLocking=1 autoremove"):
			return []byte(auto), nil
		case strings.Contains(c, "apt-get -s -o Debug::NoLocking=1 remove -- containerd runc tini"):
			return []byte("Remv containerd [1.7.24]\nRemv runc [1.1.15]\nRemv tini [0.19.0]\n"), nil
		case strings.Contains(c, "apt-get -s "):
			return []byte("Remv docker.io [26.1.5]\n"), nil
		}
		return nil, nil
	})
	if _, err := ComponentRemove.Run(context.Background(), e, json.RawMessage(`{"id":"docker"}`)); err != nil {
		t.Fatal(err)
	}
	all := strings.Join(calls, "\n")
	if !strings.Contains(all, "/usr/bin/apt-get remove -y -- docker.io") || !strings.Contains(all, "/usr/bin/apt-get remove -y -- containerd runc tini") {
		t.Fatalf("calls:\n%s", all)
	}
	if strings.Contains(all, "libfoo1") && strings.Contains(all, "remove -y -- libfoo1") {
		t.Fatal("something else from the autoremove plan was removed")
	}
	// containerd installed by hand (not in the autoremove plan) stays.
	auto, calls = "Remv tini [0.19.0]\n", nil
	if _, err := ComponentRemove.Run(context.Background(), e, json.RawMessage(`{"id":"docker"}`)); err != nil {
		t.Fatal(err)
	}
	for _, c := range calls {
		if strings.Contains(c, "remove -y --") && strings.Contains(c, "containerd") {
			t.Fatalf("a containerd apt does not list as unneeded was removed: %s", c)
		}
	}
}

func TestARuntimeThatAppsRunOnCannotBeRemoved(t *testing.T) {
	e, fs, r := deployEnv(t)
	fs.files[sitesPath] = []byte(`[{"domain":"n.example.com","kind":"app","port":3000,"runtime":"node","entry":"s.js"},{"domain":"g.example.com","kind":"app","port":3001,"runtime":"go"}]`)
	if _, err := ComponentRemove.Run(context.Background(), e, json.RawMessage(`{"id":"nodejs"}`)); err == nil || !strings.Contains(err.Error(), "n.example.com") {
		t.Fatalf("err %v", err)
	}
	if len(r.calls) != 0 {
		t.Fatalf("ran %v", r.calls)
	}
	if _, err := ComponentRemove.Run(context.Background(), e, json.RawMessage(`{"id":"python"}`)); err != nil {
		t.Fatalf("no Python app, removal refused: %v", err)
	}
}
