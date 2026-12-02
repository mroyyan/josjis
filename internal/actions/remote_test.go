package actions

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func remoteEnv() (*Env, *memFS, *phpRunner) {
	e, fs, r := phpEnv(true)
	return e, fs, r
}

const remoteGood = `{"endpoint":"https://s3.eu-central-1.amazonaws.com","region":"eu-central-1","bucket":"my-backups","prefix":"web1","access_key":"AKIAEXAMPLE1234","secret_key":"s3cr3t-s3cr3t-key","path_style":false,"enabled":true}`

func TestRemoteSettingsKeepTheSecretAndNeverShowIt(t *testing.T) {
	e, fs, _ := remoteEnv()
	ctx := context.Background()
	if _, err := RemoteSet.Run(ctx, e, []byte(remoteGood)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(fs.files[remotePath]), "s3cr3t-s3cr3t-key") || fs.modes[remotePath] != 0 && fs.modes[remotePath] != 0o600 {
		t.Error("the secret must be stored for the agent only")
	}
	res, err := RemoteGet.Run(ctx, e, []byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(res)
	if strings.Contains(string(b), "s3cr3t") || !strings.Contains(string(b), `"configured":true`) {
		t.Fatalf("view: %s", b)
	}
	// Saving again without a secret keeps the stored one.
	upd := strings.Replace(remoteGood, `"secret_key":"s3cr3t-s3cr3t-key"`, `"secret_key":""`, 1)
	upd = strings.Replace(upd, "web1", "web2", 1)
	if _, err := RemoteSet.Run(ctx, e, []byte(upd)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(fs.files[remotePath]), "s3cr3t-s3cr3t-key") || !strings.Contains(string(fs.files[remotePath]), "web2") {
		t.Error("the secret was lost or the change not saved")
	}
	if !RemoteSet.Sensitive || RemoteSet.MinRole != RoleAdmin || !RemoteClear.Sensitive {
		t.Error("role or second factor")
	}
	if _, err := RemoteClear.Run(ctx, e, []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	if _, ok := fs.files[remotePath]; ok {
		t.Error("the settings were not removed")
	}
}

func TestRemoteSettingsRefuseHostileValues(t *testing.T) {
	e, _, _ := remoteEnv()
	for _, mut := range [][2]string{
		{`"https://s3.eu-central-1.amazonaws.com"`, `"http://s3.example.com"`},
		{`"https://s3.eu-central-1.amazonaws.com"`, `"https://s3.example.com/../x"`},
		{`"https://s3.eu-central-1.amazonaws.com"`, `"https://127.0.0.1@evil.example"`},
		{`"my-backups"`, `"../etc"`},
		{`"web1"`, `"../../x"`},
		{`"web1"`, `"a b"`},
		{`"AKIAEXAMPLE1234"`, `"a;b"`},
		{`"s3cr3t-s3cr3t-key"`, `"short"`},
	} {
		body := strings.Replace(remoteGood, mut[0], mut[1], 1)
		if _, err := RemoteSet.Run(context.Background(), e, []byte(body)); err == nil {
			t.Errorf("accepted %s", mut[1])
		}
	}
	if _, err := RemoteSet.Run(context.Background(), e, []byte(strings.Replace(remoteGood, "}", `,"x":1}`, 1))); err == nil {
		t.Error("accepted an unknown field")
	}
}

func TestPushRunsInASandboxWithoutTheSecretOnTheCommandLine(t *testing.T) {
	e, fs, r := remoteEnv()
	ctx := context.Background()
	if _, err := RemoteSet.Run(ctx, e, []byte(remoteGood)); err != nil {
		t.Fatal(err)
	}
	name := "sites-20261202-030000.tar.gz.jjbk"
	fs.files[backupDir+"/"+name] = []byte("x")
	if _, err := RemotePush.Run(ctx, e, []byte(`{"file":"`+name+`"}`)); err != nil {
		t.Fatal(err)
	}
	call := r.calls[len(r.calls)-1]
	for _, want := range []string{"--property=DynamicUser=yes", "--property=NoNewPrivileges=yes", "--property=CapabilityBoundingSet=", "--property=ProtectSystem=strict",
		"--property=RestrictAddressFamilies=AF_INET AF_INET6 ", "--property=IPAddressDeny=169.254.0.0/16 fe80::/10 224.0.0.0/4 ff00::/8", "--property=SystemCallFilter=@system-service",
		"--property=LoadCredential=cfg:" + remotePath, "--property=StandardInput=file:" + backupDir + "/" + name,
		binPath + " remote-put --credential cfg --stdin --size 1 --name " + name} {
		if !strings.Contains(call, want) {
			t.Errorf("missing %q in\n%s", want, call)
		}
	}
	if strings.Contains(call, "s3cr3t") || strings.Contains(call, "AKIA") {
		t.Fatal("credentials on the command line")
	}
	if strings.Contains(call, "AF_UNIX") || strings.Contains(call, "BindReadOnlyPaths") || strings.Contains(call, "User=root") {
		t.Errorf("the uploader must not be root or see the backup folder:\n%s", call)
	}
	if !loadSent(e)[name] {
		t.Error("the upload was not recorded")
	}
	list, _ := BackupList.Run(ctx, e, []byte(`{}`))
	b, _ := json.Marshal(list)
	if !strings.Contains(string(b), `"remote":true`) {
		t.Errorf("the list does not show it: %s", b)
	}
	for _, bad := range []string{`{"file":"../etc/passwd"}`, `{"file":"sites-20261202-030000.tar.gz.jjbk; rm"}`, `{"file":"x.jjbk"}`, `{"file":"` + name + `","x":1}`, `{}`} {
		if _, err := RemotePush.Run(ctx, e, []byte(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	// A failing unit reports its last line, without the "error:" prefix.
	e2, fs2, _ := remoteEnv()
	_, _ = RemoteSet.Run(ctx, e2, []byte(remoteGood))
	fs2.files[backupDir+"/"+name] = []byte("x")
	e2.Run = runnerFunc(func(ctx context.Context, bin string, args ...string) ([]byte, error) {
		if bin == "/usr/bin/journalctl" {
			return []byte("Starting unit\nerror: the storage answered 403 (AccessDenied)\nFailed with result exit-code\n"), nil
		}
		return nil, errors.New("exit 1")
	})
	_, err := RemotePush.Run(ctx, e2, []byte(`{"file":"`+name+`"}`))
	if err == nil || !strings.Contains(err.Error(), "the storage answered 403 (AccessDenied)") || strings.Contains(err.Error(), "error:") {
		t.Fatalf("%v", err)
	}
	if loadSent(e2)[name] {
		t.Error("a failed upload was recorded as done")
	}
}

func TestPushNeedsSettingsAndTestNeedsThemToo(t *testing.T) {
	e, fs, _ := remoteEnv()
	name := "sites-20261202-030000.tar.gz.jjbk"
	fs.files[backupDir+"/"+name] = []byte("x")
	if _, err := RemotePush.Run(context.Background(), e, []byte(`{"file":"`+name+`"}`)); err == nil {
		t.Error("pushed without settings")
	}
	if _, err := RemoteTest.Run(context.Background(), e, []byte(`{}`)); err == nil {
		t.Error("tested without settings")
	}
}
