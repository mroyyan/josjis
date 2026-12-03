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
