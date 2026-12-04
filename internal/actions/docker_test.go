package actions

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// dockerRunner plays dpkg-query and docker.
type dockerRunner struct {
	installed bool
	ps        string
	calls     []string
	stdin     []string
	failRun   bool
}

func (d *dockerRunner) Run(ctx context.Context, bin string, args ...string) ([]byte, error) {
	if bin == dpkgQuery {
		if d.installed {
			return []byte("docker.io ii  26.1\n"), nil
		}
		return nil, errors.New("none")
	}
	c := bin + " " + strings.Join(args, " ")
	d.calls = append(d.calls, c)
	if strings.Contains(c, " ps -a ") {
		return []byte(d.ps), nil
	}
	return nil, nil
}

func (d *dockerRunner) RunInput(ctx context.Context, bin string, in []byte, args ...string) ([]byte, error) {
	d.stdin = append(d.stdin, string(in))
	if d.failRun {
		d.calls = append(d.calls, bin+" "+strings.Join(args, " "))
		return nil, errors.New("boom")
	}
	return d.Run(ctx, bin, args...)
}

func dockerEnv(installed bool, ps string) (*Env, *dockerRunner) {
	r := &dockerRunner{installed: installed, ps: ps}
	e := env(&fakeRunner{})
	e.Run, e.Files = r, newMemFS()
	return e, r
}

const psOne = `{"Names":"web","Image":"nginx:1.27","State":"running","Status":"Up 3 hours","Ports":"127.0.0.1:8081->80/tcp"}` + "\n"

func TestDockerNeedsTheComponent(t *testing.T) {
	e, r := dockerEnv(false, "")
	for _, d := range []*Def{DockerList, DockerRun, DockerOp, DockerLogs} {
		if _, err := run(d, e, `{"name":"web","image":"nginx","op":"start"}`); err == nil {
			t.Errorf("%s ran without Docker", d.Name)
		}
	}
	if len(r.calls) != 0 {
		t.Fatalf("calls %v", r.calls)
	}
}

func TestDockerRunUsesFixedConservativeFlags(t *testing.T) {
	e, r := dockerEnv(true, "")
	_, err := run(DockerRun, e, `{"name":"web","image":"nginx:1.27","host_port":8081,"container_port":80,"memory_mb":128,"env":{"B":"2","A":"s3cret value"}}`)
	if err != nil {
		t.Fatal(err)
	}
	c := r.calls[len(r.calls)-1]
	for _, want := range []string{"/usr/bin/docker run -d --name web --label josjis=1", "--restart unless-stopped", "--memory 128m", "--memory-swap 128m",
		"--security-opt no-new-privileges", "--cap-drop ALL --cap-add CHOWN --cap-add SETUID --cap-add SETGID --cap-add DAC_OVERRIDE --cap-add FOWNER --cap-add NET_BIND_SERVICE --cap-add KILL", "--pids-limit 256", "-p 127.0.0.1:8081:80/tcp", "--env-file /dev/stdin", "-- nginx:1.27"} {
		if !strings.Contains(c, want) {
			t.Errorf("argv lacks %q\n%s", want, c)
		}
	}
	for _, bad := range []string{"--privileged", "--network host", "--net=host", "-v ", "--volume", "--pid=", "--pid host", "--cap-add SYS_ADMIN", "--cap-add NET_RAW", "--cap-add ALL", "0.0.0.0", "s3cret"} {
		if strings.Contains(c, bad) {
			t.Errorf("argv contains %q", bad)
		}
	}
	if len(r.stdin) != 1 || r.stdin[0] != "A=s3cret value\nB=2\n" {
		t.Fatalf("stdin %q", r.stdin)
	}
}

func TestDockerRunRefusesHostileInputWithoutRunningAnything(t *testing.T) {
	bad := []string{
		`{"name":"Web","image":"nginx"}`, `{"name":"web;ls","image":"nginx"}`, `{"name":"-rm","image":"nginx"}`, `{"name":"w","image":"nginx"}`,
		`{"name":"web","image":"evil.example/x/y"}`, `{"name":"web","image":"ghcr.io/acme/app:1.2.3"}`, `{"name":"web","image":"localhost/x"}`, `{"name":"web","image":"evil.example/x@sha256:` + strings.Repeat("a", 64) + `"}`, `{"name":"web","image":"--privileged"}`, `{"name":"web","image":"nginx --privileged"}`, `{"name":"web","image":"UPPER/case"}`,
		`{"name":"web","image":"nginx","host_port":80,"container_port":80}`, `{"name":"web","image":"nginx","host_port":8080}`,
		`{"name":"web","image":"nginx","container_port":80}`, `{"name":"web","image":"nginx","host_port":8080,"container_port":70000}`,
		`{"name":"web","image":"nginx","memory_mb":8}`, `{"name":"web","image":"nginx","memory_mb":999999}`,
		`{"name":"web","image":"nginx","env":{"A B":"x"}}`, `{"name":"web","image":"nginx","env":{"A":"x\nB=y"}}`, `{"name":"web","image":"nginx","env":{"1A":"x"}}`,
		`{"name":"web","image":"nginx","op":"start"}`, `{"name":"web","image":"nginx","volumes":["/:/host"]}`, `{"name":"web","image":"nginx","privileged":true}`,
		`{"name":"web","image":"` + strings.Repeat("a", 300) + `"}`,
	}
	for _, b := range bad {
		e, r := dockerEnv(true, "")
		if _, err := run(DockerRun, e, b); err == nil {
			t.Errorf("accepted %s", b)
		}
		for _, c := range r.calls {
			if strings.Contains(c, " run ") {
				t.Errorf("%s started a container", b)
			}
		}
	}
	good := []string{`{"name":"web","image":"nginx"}`, `{"name":"web","image":"acme/app:1.2.3"}`, `{"name":"web","image":"docker.io/library/nginx"}`, `{"name":"web","image":"redis@sha256:` + strings.Repeat("a", 64) + `"}`}
	for _, g := range good {
		e, _ := dockerEnv(true, "")
		if _, err := run(DockerRun, e, g); err != nil {
			t.Errorf("refused %s: %v", g, err)
		}
	}
}

func TestDockerOnlyTouchesContainersThePanelCreated(t *testing.T) {
	e, r := dockerEnv(true, psOne)
	if _, err := run(DockerOp, e, `{"name":"database","op":"remove"}`); err == nil {
		t.Fatal("removed a container the panel did not create")
	}
	if _, err := run(DockerLogs, e, `{"name":"database"}`); err == nil {
		t.Fatal("read the log of a foreign container")
	}
	if _, err := run(DockerRun, e, `{"name":"web","image":"nginx"}`); err == nil {
		t.Fatal("duplicate name accepted")
	}
	for _, c := range r.calls {
		if strings.Contains(c, " rm ") || strings.Contains(c, " logs ") || strings.Contains(c, " run ") {
			t.Fatalf("ran %s", c)
		}
	}
	// The list asks docker for labelled containers only.
	if !strings.Contains(strings.Join(r.calls, "\n"), "--filter label=josjis=1") {
		t.Fatal("the list is not filtered by label")
	}
	for _, op := range []string{"start", "stop", "restart", "remove"} {
		if _, err := run(DockerOp, e, `{"name":"web","op":"`+op+`"}`); err != nil {
			t.Errorf("%s: %v", op, err)
		}
	}
	for _, b := range []string{`{"name":"web","op":"exec"}`, `{"name":"web","op":"kill"}`, `{"name":"web"}`, `{"name":"web","op":"stop","image":"x"}`, `{"name":"../web","op":"stop"}`} {
		if _, err := run(DockerOp, e, b); err == nil {
			t.Errorf("accepted %s", b)
		}
	}
	res, err := run(DockerLogs, e, `{"name":"web","lines":50}`)
	if err != nil || res.(map[string]string)["name"] != "web" {
		t.Fatalf("%v %v", res, err)
	}
	if _, err := run(DockerLogs, e, `{"name":"web","lines":100000}`); err == nil {
		t.Fatal("unbounded log request")
	}
}

func TestDockerFailedStartIsCleanedUp(t *testing.T) {
	e, r := dockerEnv(true, "")
	r.failRun = true
	if _, err := run(DockerRun, e, `{"name":"web","image":"nginx"}`); err == nil {
		t.Fatal("expected failure")
	}
	if !strings.Contains(strings.Join(r.calls, "\n"), "rm -f -- web") {
		t.Fatalf("no cleanup: %v", r.calls)
	}
}

func TestDockerRolesAndComponent(t *testing.T) {
	for _, d := range []*Def{DockerList, DockerRun, DockerOp, DockerLogs} {
		if d.MinRole != RoleAdmin {
			t.Errorf("%s is for administrators", d.Name)
		}
	}
	if !DockerRun.Sensitive || !DockerOp.Sensitive {
		t.Error("changes need a fresh second factor")
	}
	if c, ok := FindComponent("docker"); !ok || c.Packages[0] != "docker.io" {
		t.Fatal("docker component missing")
	}
}

// Debian 13's docker.io has no `docker` command; it lives in docker-cli. Found
// on a real server, where every Docker call failed after a successful install.
func TestDockerInstallAlsoTriesTheSeparateCommandLinePackage(t *testing.T) {
	c, _ := FindComponent("docker")
	if len(c.Optional) != 1 || c.Optional[0] != "docker-cli" {
		t.Fatalf("%v", c.Optional)
	}
	r := &fakeRunner{}
	e := env(r)
	if _, err := ComponentInstall.Run(context.Background(), e, []byte(`{"id":"docker"}`)); err != nil {
		t.Fatal(err)
	}
	var all []string
	for _, call := range r.calls {
		all = append(all, strings.Join(call, " "))
	}
	j := strings.Join(all, "\n")
	if !strings.Contains(j, "docker.io") || !strings.Contains(j, "docker-cli") {
		t.Fatalf("%s", j)
	}
	// A distribution without docker-cli must not fail the install.
	r2 := &fakeRunner{}
	e2 := env(r2)
	e2.Run = &failOnRunner{inner: r2, on: "docker-cli"}
	if _, err := ComponentInstall.Run(context.Background(), e2, []byte(`{"id":"docker"}`)); err != nil {
		t.Fatalf("a missing optional package failed the install: %v", err)
	}
}

type failOnRunner struct {
	inner *fakeRunner
	on    string
}

func (f *failOnRunner) Run(ctx context.Context, bin string, args ...string) ([]byte, error) {
	if strings.Contains(strings.Join(args, " "), f.on) {
		return nil, errors.New("E: Unable to locate package")
	}
	return f.inner.Run(ctx, bin, args...)
}

// Dropping every capability broke ordinary images such as nginx on a real server.
func TestContainersKeepOnlyTheCapabilitiesOrdinaryImagesNeed(t *testing.T) {
	for _, c := range dockerCaps {
		switch c {
		case "SYS_ADMIN", "NET_RAW", "NET_ADMIN", "SYS_PTRACE", "MKNOD", "SYS_CHROOT", "SETFCAP", "SYS_MODULE", "ALL":
			t.Errorf("%s must never be allowed", c)
		}
	}
}

type imgRunner struct {
	dockerRunner
	out string
}

func (i *imgRunner) Run(ctx context.Context, bin string, args ...string) ([]byte, error) {
	if bin == dpkgQuery {
		return i.dockerRunner.Run(ctx, bin, args...)
	}
	i.calls = append(i.calls, bin+" "+strings.Join(args, " "))
	return []byte(i.out), nil
}

func TestDockerImagesListsLocalAndSearchesHubSafely(t *testing.T) {
	r := &imgRunner{dockerRunner: dockerRunner{installed: true}}
	e := env(&fakeRunner{})
	e.Run, e.Files = r, newMemFS()

	r.out = `{"Repository":"redis","Tag":"7","Size":"117MB"}` + "\n" + `{"Repository":"<none>","Tag":"<none>","Size":"1MB"}` + "\n" +
		`{"Repository":"Bad Repo","Tag":"x","Size":"1MB"}` + "\n"
	res, err := run(DockerImages, e, `{}`)
	if err != nil {
		t.Fatal(err)
	}
	hits := res.(map[string]any)["images"].([]ImageHit)
	if len(hits) != 1 || hits[0].Name != "redis:7" || !hits[0].Local {
		t.Fatalf("hits %+v", hits)
	}

	r.calls = nil
	r.out = `{"Name":"redis","Description":"In-memory store","StarCount":13000,"IsOfficial":true}` + "\n" + `{"Name":"evil name; rm","Description":"x","StarCount":1,"IsOfficial":false}` + "\n"
	res, err = run(DockerImages, e, `{"query":"redis"}`)
	if err != nil {
		t.Fatal(err)
	}
	hits = res.(map[string]any)["images"].([]ImageHit)
	if len(hits) != 1 || hits[0].Name != "redis" || !hits[0].Official || hits[0].Local {
		t.Fatalf("hits %+v", hits)
	}
	if len(r.calls) != 1 || !strings.Contains(r.calls[0], " search --limit 12 ") || !strings.HasSuffix(r.calls[0], " -- redis") {
		t.Fatalf("calls %v", r.calls)
	}

	r.calls = nil
	for _, b := range []string{`{"query":"a b"}`, `{"query":"-x"}`, `{"query":"x;y"}`, `{"query":"$(id)"}`, `{"query":"` + strings.Repeat("a", 62) + `"}`, `{"query":"x","extra":1}`} {
		if _, err := run(DockerImages, e, b); err == nil {
			t.Errorf("accepted %s", b)
		}
	}
	if len(r.calls) != 0 {
		t.Fatalf("docker was called for a refused search: %v", r.calls)
	}
	if DockerImages.MinRole != RoleAdmin || DockerImages.Sensitive {
		t.Error("role")
	}
}
