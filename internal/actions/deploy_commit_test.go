package actions

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// The release list records the commit a Git deploy checked out: HEAD, read in
// the same sandboxed unit right after the clone, a full 40-hex id only.
func TestDeployRecordsTheCommitItCheckedOut(t *testing.T) {
	const sha = "fbcfd5957a0b9efa619e5f4ff0b57d8dccee4be2"
	const meta = "/var/www/example.com/releases/20261201-103002.json"
	deployWith := func(out string) (*Env, *memFS, []string, map[string]string) {
		t.Helper()
		e, fs, _ := deployEnv(t)
		var calls []string
		e.Run = runnerFunc(func(ctx context.Context, bin string, args ...string) ([]byte, error) {
			if bin == dpkgQuery {
				return []byte("git ii  1:2.47.3-0\n"), nil
			}
			calls = append(calls, bin+" "+strings.Join(args, " "))
			return []byte(out), nil
		})
		res, err := run(DeployRun, e, `{"domain":"example.com","repo":"https://github.com/acme/site.git","ref":"main"}`)
		if err != nil {
			t.Fatal(err)
		}
		return e, fs, calls, res.(map[string]string)
	}
	e, fs, calls, res := deployWith("Cloning into '/var/www/example.com/releases/20261201-103002'...\n" + headMarker + sha + "\n")
	if len(calls) != 1 {
		t.Fatalf("calls %q", calls)
	}
	// One unit: the fixed script, then the folder and the clone as positional arguments.
	if !strings.Contains(calls[0], " /bin/sh -c "+cloneScript+" sh /var/www/example.com/releases/20261201-103002 /usr/bin/git -c core.hooksPath=/dev/null") {
		t.Fatalf("argv %s", calls[0])
	}
	for _, v := range []string{"github.com", "main", "releases", "example.com"} {
		if strings.Contains(cloneScript, v) {
			t.Errorf("the script holds %q; variables must be arguments", v)
		}
	}
	if res["commit"] != sha {
		t.Fatalf("result %v", res)
	}
	if !strings.Contains(string(fs.files[meta]), `"commit":"`+sha+`"`) {
		t.Fatalf("meta %s", fs.files[meta])
	}
	list, _ := run(DeployList, e, `{"domain":"example.com"}`)
	if b, _ := json.Marshal(list); !strings.Contains(string(b), `"commit":"`+sha+`","live":true`) {
		t.Fatalf("list %s", b)
	}
	// Anything that is not a full commit id is not recorded; the deploy still goes live.
	for _, out := range []string{
		"", headMarker + "\n", headMarker + sha[:39] + "\n", headMarker + strings.ToUpper(sha) + "\n",
		headMarker + sha + "0\n", headMarker + sha + " x\n", headMarker + sha + sha[:24] + "\n", // a SHA-256 repository
		headMarker + `"><script>` + "\n", "remote: " + headMarker + sha + "\n", headMarker + "../../" + sha[:34] + "\n",
		headMarker + sha + "\n" + headMarker + "junk\n", // only the last line counts
	} {
		_, fs, _, res := deployWith(out)
		if res["commit"] != "" || res["result"] != "live" || strings.Contains(string(fs.files[meta]), "commit") {
			t.Errorf("%q: %v %s", out, res, fs.files[meta])
		}
	}
	// A carriage return at the end of the line is allowed.
	if _, _, _, res := deployWith(headMarker + sha + "\r\n"); res["commit"] != sha {
		t.Errorf("crlf: %v", res)
	}
	// A record changed on disk does not pass a bad commit on.
	e, fs, _ = deployEnv(t)
	fs.dirs["/var/www/example.com/releases/20261130-220400"] = true
	fs.files["/var/www/example.com/releases/20261130-220400.json"] = []byte(`{"ref":"main","commit":"<img src=x>"}`)
	l, err := run(DeployList, e, `{"domain":"example.com"}`)
	if b, _ := json.Marshal(l); err != nil || strings.Contains(string(b), "img") {
		t.Fatalf("list %s %v", b, err)
	}
}
