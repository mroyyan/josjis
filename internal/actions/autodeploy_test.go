package actions

import (
	"strings"
	"testing"
)

func TestAutoDeployOnlyRedeploysWhatTheAdministratorFixed(t *testing.T) {
	e, fs, r := deployEnv(t)
	if _, err := run(DeployAuto, e, `{"domain":"example.com"}`); err == nil {
		t.Fatal("deployed without being set up")
	}
	if len(r.calls) != 0 {
		t.Fatalf("ran %v", r.calls)
	}
	if _, err := run(DeployAutoSet, e, `{"domain":"example.com","repo":"https://github.com/acme/site.git","ref":"main","dir":"public","enabled":true}`); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(fs.files[autoDeployPath]), "acme/site.git") {
		t.Fatal("not saved")
	}
	fs.dirs["/var/www/example.com/releases/20261201-103002/public"] = true
	res, err := run(DeployAuto, e, `{"domain":"example.com"}`)
	if err != nil {
		t.Fatal(err)
	}
	if res.(map[string]string)["result"] != "live" {
		t.Fatalf("%v", res)
	}
	if !strings.Contains(r.calls[0], "--branch main -- https://github.com/acme/site.git") {
		t.Fatalf("%v", r.calls)
	}
	// It takes nothing but a domain: no way to choose another repository, branch or folder.
	for _, b := range []string{`{"domain":"example.com","repo":"https://evil.example/x.git"}`, `{"domain":"example.com","ref":"other"}`, `{"domain":"example.com","dir":"x"}`, `{"domain":"api.example.com"}`, `{"domain":"../x"}`} {
		n := len(r.calls)
		if _, err := run(DeployAuto, e, b); err == nil {
			t.Errorf("accepted %s", b)
		}
		if len(r.calls) != n {
			t.Errorf("%s ran something", b)
		}
	}
}

func TestAutoDeploySetValidatesAndCanBeTurnedOff(t *testing.T) {
	e, fs, r := deployEnv(t)
	bad := []string{
		`{"domain":"example.com","repo":"http://github.com/a/b.git","ref":"main","enabled":true}`,
		`{"domain":"example.com","repo":"https://github.com/a/b.git","ref":"--upload-pack=x","enabled":true}`,
		`{"domain":"example.com","repo":"https://github.com/a/b.git","ref":"main","dir":"../x","enabled":true}`,
		`{"domain":"example.com","repo":"git@github.com:a/b.git","ref":"main","enabled":true}`, // no deploy key yet
		`{"domain":"api.example.com","repo":"https://github.com/a/b.git","ref":"main","enabled":true}`,
		`{"domain":"example.com","repo":"https://github.com/a/b.git","enabled":false}`,
		`{"domain":"example.com","enabled":true,"x":1}`,
	}
	for _, b := range bad {
		if _, err := run(DeployAutoSet, e, b); err == nil {
			t.Errorf("accepted %s", b)
		}
	}
	if len(r.calls) != 0 || len(fs.files[autoDeployPath]) != 0 {
		t.Fatal("side effects")
	}
	_, _ = run(DeployAutoSet, e, `{"domain":"example.com","repo":"https://github.com/a/b.git","ref":"main","enabled":true}`)
	if _, err := run(DeployAutoSet, e, `{"domain":"example.com","enabled":false}`); err != nil {
		t.Fatal(err)
	}
	if _, err := run(DeployAuto, e, `{"domain":"example.com"}`); err == nil {
		t.Fatal("still deploys after being turned off")
	}
	st, _ := run(DeployAutoStatus, e, `{"domain":"example.com"}`)
	if st.(map[string]any)["enabled"] != false {
		t.Fatalf("%v", st)
	}
}

func TestAutoDeployRolesAreRight(t *testing.T) {
	if DeployAutoSet.MinRole != RoleAdmin || !DeployAutoSet.Sensitive {
		t.Error("setting it up needs an administrator and a fresh second factor")
	}
	if DeployAuto.MinRole != RoleOperator || DeployAuto.Sensitive {
		t.Error("deploy.auto must be callable by a webhook")
	}
}
