package actions

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"josjis/internal/tuning"
)

// mongoRunner plays mongod's part: it answers mongosh scripts by what they
// ask, and records every command line, stream and pipe.
type mongoRunner struct {
	calls     []string
	evals     []string
	piped     []string
	streamed  []string
	admin     bool // the admin user exists
	refuseNew bool // the database already has users (no localhost exception)
	open      bool // answers clients that do not log in
	fail      string
	dumpData  string
	files     *memFS
	seenFiles map[string]string // secret files that existed while a command ran
}

func (m *mongoRunner) note(argv []string) {
	if m.seenFiles == nil {
		m.seenFiles = map[string]string{}
	}
	for _, a := range argv {
		for _, pre := range []string{"--property=EnvironmentFile=", "--property=LoadCredential=mongo:"} {
			if p, ok := strings.CutPrefix(a, pre); ok {
				m.seenFiles[p] = string(m.files.files[p])
			}
		}
	}
}

func (m *mongoRunner) Run(ctx context.Context, bin string, args ...string) ([]byte, error) {
	line := bin + " " + strings.Join(args, " ")
	m.calls = append(m.calls, line)
	m.note(args)
	if m.fail != "" && strings.Contains(line, m.fail) {
		return nil, errors.New("boom")
	}
	if bin != systemdRun || len(args) < 2 || args[len(args)-2] != "--eval" {
		return nil, nil
	}
	script := args[len(args)-1]
	m.evals = append(m.evals, script)
	auth := strings.Contains(script, "JJ_MONGO_PASS) +")
	switch {
	case strings.Contains(script, "ping: 1"):
		return []byte("1\n"), nil
	case strings.Contains(script, "connectionStatus"):
		if auth && m.admin {
			return []byte(mongoAdminUser + "\n"), nil
		}
		return nil, errors.New("auth failed")
	case strings.Contains(script, `createUser({user: "`+mongoAdminUser+`"`):
		if m.refuseNew || m.admin {
			return nil, errors.New("not authorized")
		}
		m.admin = true
		return []byte("ok\n"), nil
	case strings.Contains(script, "listDatabases") && !auth:
		if m.open {
			return []byte("open\n"), nil
		}
		return []byte("locked\n"), nil
	case strings.Contains(script, "listDatabases"):
		return []byte(`[["admin",40960],["shop",8192],["local",4096]]` + "\n"), nil
	}
	return []byte("ok\n"), nil
}

func (m *mongoRunner) RunInput(ctx context.Context, bin string, in []byte, args ...string) ([]byte, error) {
	m.calls = append(m.calls, bin+" "+strings.Join(args, " "))
	return nil, nil
}

func (m *mongoRunner) RunStream(ctx context.Context, bin string, w io.Writer, args ...string) error {
	m.note(args)
	m.streamed = append(m.streamed, bin+" "+strings.Join(args, " "))
	_, err := w.Write([]byte(m.dumpData))
	return err
}

func (m *mongoRunner) RunPipe(ctx context.Context, bin string, r io.Reader, args ...string) error {
	m.note(args)
	b, _ := io.ReadAll(r)
	m.piped = append(m.piped, bin+" "+strings.Join(args, " ")+": "+string(b))
	return nil
}

func mongoEnv(codename, arch string) (*Env, *memFS, *mongoRunner) {
	fs := newMemFS()
	r := &mongoRunner{files: fs, dumpData: "mongodump archive bytes"}
	e := env(&fakeRunner{})
	e.Run, e.Files = r, fs
	e.Now = func() time.Time { return time.Date(2026, 12, 1, 3, 0, 0, 0, time.UTC) }
	withOS(e, codename)
	hostArch = arch
	mongoRetryDelay = 0
	return e, fs, r
}

func restoreArch(t *testing.T) {
	old := hostArch
	t.Cleanup(func() { hostArch = old })
}

func TestTheBuiltInMongoKeyIsTheOneWithTheCompiledInFingerprint(t *testing.T) {
	sum := sha256.Sum256(mongoKey)
	if hex.EncodeToString(sum[:]) != "8930ec715acb4ad06d5340da370ca0652e8a0d35204f67483c94c03b8ed52701" {
		t.Fatal("the built-in MongoDB key changed; check its fingerprint (B3B4 2B6C 39E5 CDDE C0A2 7E3C F366 D55B 602E 502D) before updating this test")
	}
	fps, err := pgpPrimaryFingerprints(mongoKey)
	if err != nil || len(fps) != 1 || fps[0] != mongoKeyFingerprint {
		t.Fatalf("fingerprints %v %v", fps, err)
	}
	if !pgpKeyIs(mongoKey, "B3B4 2B6C 39E5 CDDE C0A2  7E3C F366 D55B 602E 502D") {
		t.Error("the spaced form of the fingerprint is not accepted")
	}
	// The parser agrees with the fingerprint Debian's documentation gives for Sury's key.
	if fps, _ := pgpPrimaryFingerprints(suryKey); len(fps) != 1 || fps[0] != "15058500A0235D97F5D10063B188E2B695BD4743" {
		t.Fatalf("sury %v", fps)
	}
	// A second key in the file, a truncated file, garbage: all refused.
	two := append(append([]byte{}, mongoKey...), suryKey...)
	for name, b := range map[string][]byte{"two keys": two, "truncated": mongoKey[:len(mongoKey)/2], "garbage": []byte("-----BEGIN PGP"), "empty": nil, "other key": suryKey} {
		if pgpKeyIs(b, mongoKeyFingerprint) {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestMongoRepositoryIsAddedOnlyWhereTheVendorBuildsTheServer(t *testing.T) {
	restoreArch(t)
	e, fs, r := mongoEnv("trixie", "amd64")
	if _, err := RepoMongoEnable.Run(context.Background(), e, []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	if string(fs.files[mongoStage+"/key.gpg"]) != string(mongoKey) {
		t.Error("the key that is installed is not the built-in one")
	}
	if l := string(fs.files[mongoStage+"/mongodb.list"]); l != "deb [arch=amd64 signed-by=/usr/share/keyrings/josjis-mongodb-9.gpg] https://repo.mongodb.org/apt/debian trixie/mongodb-org/9.0 main\n" {
		t.Errorf("source line %q", l)
	}
	if p := string(fs.files[mongoStage+"/mongodb.pref"]); !strings.Contains(p, "Package: *\nPin: origin repo.mongodb.org\nPin-Priority: 100") {
		t.Errorf("priority %q", p)
	}
	calls := strings.Join(r.calls, "\n")
	for _, want := range []string{"/usr/bin/install -m 0644 -- " + mongoStage + "/key.gpg " + mongoKeyring, mongoList, mongoPrefs, "apt-get update"} {
		if !strings.Contains(calls, want) {
			t.Errorf("missing %q", want)
		}
	}
	for _, c := range r.calls {
		if strings.Contains(c, "curl") || strings.Contains(c, "wget") || strings.Contains(c, "pgp.mongodb.com") || strings.HasPrefix(c, "/usr/bin/gpg") {
			t.Errorf("a key must never be fetched at run time: %s", c)
		}
	}

	e2, fs2, _ := mongoEnv("noble", "arm64")
	if _, err := RepoMongoEnable.Run(context.Background(), e2, []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	if l := string(fs2.files[mongoStage+"/mongodb.list"]); !strings.HasPrefix(l, "deb [arch=arm64 ") || !strings.Contains(l, "/apt/ubuntu noble/mongodb-org/9.0 multiverse") {
		t.Errorf("noble line %q", l)
	}

	for _, c := range []struct{ code, arch, want string }{
		{"trixie", "arm64", "only on amd64"}, {"bookworm", "arm64", "only on amd64"},
		{"bullseye", "amd64", "does not serve this release"}, {"jammy", "amd64", "does not serve"}, {"", "amd64", "unknown"},
		{"noble", "riscv64", "not on riscv64"},
	} {
		e3, fs3, r3 := mongoEnv(c.code, c.arch)
		_, err := RepoMongoEnable.Run(context.Background(), e3, []byte(`{}`))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s/%s: %v", c.code, c.arch, err)
		}
		if len(r3.calls) != 0 || len(fs3.files) != 0 {
			t.Errorf("%s/%s: side effects", c.code, c.arch)
		}
	}
	if _, err := RepoMongoEnable.Run(context.Background(), e, []byte(`{"url":"http://evil","key":"x"}`)); err == nil {
		t.Error("accepted a parameter")
	}
	if !RepoMongoEnable.Sensitive || !RepoMongoDisable.Sensitive || RepoMongoEnable.MinRole != RoleAdmin || RepoMongoDisable.MinRole != RoleAdmin {
		t.Error("role or second factor")
	}
	if _, err := RepoMongoDisable.Run(context.Background(), e, []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(r.calls, "\n"), "/usr/bin/rm -f -- "+mongoList+" "+mongoPrefs+" "+mongoKeyring) {
		t.Error("disable did not remove the source, the preferences and the key")
	}
}

func TestMongoInstallNeedsTheRepositoryASupportedSystemAndEnoughMemory(t *testing.T) {
	restoreArch(t)
	ctx := context.Background()
	e, _, r := mongoEnv("trixie", "amd64")
	if _, err := ComponentInstall.Run(ctx, e, []byte(`{"id":"mongodb"}`)); err == nil || !strings.Contains(err.Error(), "MongoDB repository first") {
		t.Fatalf("without the repository: %v", err)
	}
	e.Proc.(fakeProc).files[mongoList] = "deb x\n"
	// withOS gives the server 512 MB: MongoDB does not fit.
	if _, err := ComponentInstall.Run(ctx, e, []byte(`{"id":"mongodb"}`)); err == nil || !strings.Contains(err.Error(), "not enough memory") {
		t.Fatalf("on 512 MB: %v", err)
	}
	if strings.Contains(strings.Join(r.calls, "\n"), "apt-get") {
		t.Fatal("apt ran before the refusals")
	}
	// Forced, it installs and sets MongoDB up.
	if _, err := ComponentInstall.Run(ctx, e, []byte(`{"id":"mongodb","force":true}`)); err != nil {
		t.Fatalf("forced: %v", err)
	}
	if !strings.Contains(strings.Join(r.calls, "\n"), "install -y --no-install-recommends -o Dpkg::Options::=--force-confold -- mongodb-org-server mongodb-mongosh mongodb-database-tools") {
		t.Error("packages")
	}
	// A release the vendor does not build the server for is refused even with
	// a repository line in place.
	e2, _, _ := mongoEnv("trixie", "arm64")
	e2.Proc.(fakeProc).files[mongoList] = "deb x\n"
	if _, err := ComponentInstall.Run(ctx, e2, []byte(`{"id":"mongodb","force":true}`)); err == nil || !strings.Contains(err.Error(), "amd64") {
		t.Fatalf("arm64 Debian: %v", err)
	}
}

// On a real server the install answered "Add the MongoDB repository first"
// right after the repository was added: the list is in /etc/apt, which the
// agent's file system (DefaultFS) cannot see. It is read through OSProc now.
func TestTheRepositoryListsAreLookedUpWhereTheAgentCanSeeThem(t *testing.T) {
	for _, p := range []string{mongoList, suryList} {
		if DefaultFS().Exists(p) {
			t.Fatalf("%s is visible to DefaultFS; this test assumes it is not", p)
		}
		if _, err := (OSProc{}).ReadFile(p); err != nil && strings.Contains(err.Error(), "is not readable") {
			t.Errorf("OSProc refuses %s", p)
		}
	}
	e, fs, _ := mongoEnv("trixie", "amd64")
	fs.files[mongoList] = []byte("deb x\n") // where the old code looked
	if mongoRepoEnabled(e) {
		t.Error("the repository counts as added without its list")
	}
	e.Proc.(fakeProc).files[mongoList] = "deb x\n"
	if !mongoRepoEnabled(e) {
		t.Error("the added repository is not seen")
	}
}

// On a real server mongod kept running after the component was removed (the
// vendor's package does not stop it). It is stopped and disabled first now.
func TestRemovingMongoDBStopsMongodFirstAndKeepsItsData(t *testing.T) {
	restoreArch(t)
	e, fs, r := mongoEnv("trixie", "amd64")
	fs.files[mongodDropIn] = []byte("x")
	fs.files[mongoAdminEnv] = []byte("JJ_MONGO_PASS=x\n")
	if _, err := ComponentRemove.Run(context.Background(), e, []byte(`{"id":"mongodb"}`)); err != nil {
		t.Fatal(err)
	}
	all := strings.Join(r.calls, "\n")
	stop := strings.Index(all, "disable --now -- mongod.service")
	rm := strings.Index(all, "apt-get remove -y -- mongodb-org-server mongodb-mongosh mongodb-database-tools")
	if stop < 0 || rm < 0 || stop > rm {
		t.Fatalf("mongod must be stopped before the packages go:\n%s", all)
	}
	if fs.Exists(mongodDropIn) || !fs.Exists(mongoAdminEnv) {
		t.Error("the drop-in must go and the admin password stay")
	}
}

func TestMongoEstimateIsHeavyAndTheCacheIsSizedToTheServer(t *testing.T) {
	for _, ram := range []int{512, 1024, 2048, 4096, 16384, 65536} {
		s := tuning.Server{RAMMB: ram, CPUs: 2}
		c := tuning.MongoDBCacheMB(s)
		if c < tuning.MongoDBMinCacheMB || c > ram/2 && ram > 1024 {
			t.Errorf("%d MB: cache %d", ram, c)
		}
		text, kv := tuning.MongoDB(s)
		for _, want := range []string{"bindIp: 127.0.0.1\n", "authorization: enabled\n", "javascriptEnabled: false\n", "pathPrefix: /run/mongodb\n", "filePermissions: 0700\n", "commitIntervalMs: 100\n", "ipv6: false\n"} {
			if !strings.Contains(text, want) {
				t.Errorf("%d MB: missing %q", ram, want)
			}
		}
		for _, bad := range []string{"0.0.0.0", "bindIpAll", "::", "journal:\n    enabled", "enableLocalhostAuthBypass: true"} {
			if strings.Contains(text, bad) {
				t.Errorf("%d MB: %q in the configuration", ram, bad)
			}
		}
		if kv[0].Value < "0.26" && len(kv[0].Value) == 4 {
			t.Errorf("%d MB: cache %s is below MongoDB's minimum", ram, kv[0].Value)
		}
	}
	if tuning.Estimate("mongodb", tuning.Server{RAMMB: 512}) <= 512-systemReserveMB {
		t.Error("MongoDB must not fit a 512 MB server without force")
	}
}

func TestMongoSetupClosesTheNetworkWhileTheFirstUserIsMade(t *testing.T) {
	restoreArch(t)
	e, fs, r := mongoEnv("trixie", "amd64")
	if err := mongoSetup(context.Background(), e); err != nil {
		t.Fatal(err)
	}
	all := strings.Join(r.calls, "\n")
	if !strings.Contains(all, "/usr/bin/install -D -m 0644 -- "+mongoStage+"/mongod.conf "+mongodConf) {
		t.Error("the configuration was not put in place")
	}
	conf := string(fs.files[mongoStage+"/mongod.conf"])
	if !strings.HasPrefix(conf, tuneHeader) || !strings.Contains(conf, "bindIp: 127.0.0.1\n") {
		t.Errorf("conf %q", conf)
	}
	drop := string(fs.files[mongodDropIn])
	for _, want := range []string{"ExecStart=\nExecStart=/usr/bin/mongod --config " + mongodConf, "IPAddressDeny=any\nIPAddressAllow=localhost\n", "NoNewPrivileges=yes", "ProtectSystem=strict", "CapabilityBoundingSet=\n", "RuntimeDirectory=mongodb"} {
		if !strings.Contains(drop, want) {
			t.Errorf("drop-in lacks %q", want)
		}
	}
	// The admin user was made over the socket, as the mongodb user, while the
	// loopback address was closed, and before the loopback was opened.
	created, opened := -1, -1
	for i, c := range r.calls {
		if strings.Contains(c, `createUser({user: "`+mongoAdminUser+`"`) {
			created = i
			if !strings.Contains(c, "--property=User=mongodb") || !strings.Contains(c, "RestrictAddressFamilies=AF_UNIX ") || strings.Contains(c, "IPAddressAllow") || !strings.Contains(c, "mongodb-27017.sock") {
				t.Errorf("bootstrap unit %s", c)
			}
		}
		if strings.HasSuffix(c, "restart -- mongod.service") && created >= 0 && opened < 0 {
			opened = i
		}
	}
	if created < 0 || opened < created {
		t.Fatalf("order: created %d opened %d", created, opened)
	}
	pass, err := mongoAdminSecret(e, false)
	if err != nil || len(pass) != 24 {
		t.Fatalf("admin password %v", err)
	}
	if fs.modes[mongoAdminEnv] != 0o600 && fs.modes[mongoAdminEnv] != 0 {
		t.Errorf("admin file mode %v", fs.modes[mongoAdminEnv])
	}
	if strings.Contains(all, pass) {
		t.Fatal("the admin password is on a command line")
	}
	// Running it again keeps the admin user and its password.
	if err := mongoSetup(context.Background(), e); err != nil {
		t.Fatal(err)
	}
	if p2, _ := mongoAdminSecret(e, false); p2 != pass {
		t.Error("a second setup replaced a working admin password")
	}
}

func TestMongoSetupStopsWhenItCannotBeLockedDown(t *testing.T) {
	restoreArch(t)
	e, fs, r := mongoEnv("trixie", "amd64")
	r.refuseNew = true
	err := mongoSetup(context.Background(), e)
	if err == nil || !strings.Contains(err.Error(), "earlier installation") {
		t.Fatalf("existing users: %v", err)
	}
	if strings.Contains(string(fs.files[mongodDropIn]), "IPAddressAllow") {
		t.Error("the loopback address was opened although the admin user could not be made")
	}

	e2, _, r2 := mongoEnv("trixie", "amd64")
	r2.open = true
	if err := mongoSetup(context.Background(), e2); err == nil || !strings.Contains(err.Error(), "stopped") {
		t.Fatalf("open server: %v", err)
	}
	if !strings.Contains(strings.Join(r2.calls, "\n"), "stop -- mongod.service") {
		t.Error("an open MongoDB was left running")
	}

	e3, fs3, _ := mongoEnv("trixie", "amd64")
	fs3.files[mongodConf] = []byte("net:\n  bindIp: 0.0.0.0\n")
	e3.Proc = fakeProc{files: map[string]string{"/proc/meminfo": "MemTotal: 524288 kB\n", "/etc/os-release": "VERSION_CODENAME=trixie\n", mongodConf: "net:\n  bindIp: 0.0.0.0\n"}}
	if err := mongoSetup(context.Background(), e3); err == nil || !strings.Contains(err.Error(), "did not write") {
		t.Fatalf("foreign configuration: %v", err)
	}
}

func TestMongoDatabasesHaveTheirOwnUserAndPasswordsNeverTravelInArguments(t *testing.T) {
	restoreArch(t)
	e, fs, r := mongoEnv("trixie", "amd64")
	if _, err := mongoAdminSecret(e, true); err != nil {
		t.Fatal(err)
	}
	r.admin = true
	res, err := dbCall(DBCreate, e, `{"engine":"mongodb","name":"shop"}`)
	if err != nil {
		t.Fatal(err)
	}
	pass := res.(map[string]string)["password"]
	if len(pass) != 24 {
		t.Fatalf("password %q", pass)
	}
	if strings.Contains(strings.Join(r.calls, "\n"), pass) {
		t.Fatal("the password is on a command line")
	}
	found := false
	for f, content := range r.seenFiles {
		if strings.Contains(content, "JJ_NEW_PASS="+pass) {
			found = true
			if _, still := fs.files[f]; still {
				t.Error("the one-off password file was left behind")
			}
		}
	}
	if !found {
		t.Fatal("the password never reached mongosh")
	}
	ev := strings.Join(r.evals, "\n")
	if !strings.Contains(ev, `db0.getSiblingDB("shop").createUser({user: "shop", pwd: process.env.JJ_NEW_PASS, roles: [{role: "readWrite", db: "shop"}, {role: "dbAdmin", db: "shop"}]})`) {
		t.Errorf("create script: %s", ev)
	}
	for _, c := range r.calls {
		if strings.Contains(c, "--eval") && (!strings.Contains(c, "--property=DynamicUser=yes") || !strings.Contains(c, "IPAddressAllow=localhost") || !strings.Contains(c, "InaccessiblePaths=-/var/www -/var/lib/josjis-agent")) {
			t.Errorf("client unit %s", c)
		}
	}
	// It is listed with its size.
	out, err := dbCall(DBList, e, `{}`)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(out)
	if !strings.Contains(string(b), `"engine":"mongodb","name":"shop","user":"shop"`) || !strings.Contains(string(b), `"size":8192`) {
		t.Errorf("list %s", b)
	}
	// A new password, the same way.
	res2, err := dbCall(DBPassword, e, `{"engine":"mongodb","name":"shop"}`)
	if err != nil {
		t.Fatal(err)
	}
	if p2 := res2.(map[string]string)["password"]; p2 == pass || strings.Contains(strings.Join(r.calls, "\n"), p2) {
		t.Error("password change")
	}
	if !strings.Contains(strings.Join(r.evals, "\n"), `changeUserPassword("shop", process.env.JJ_NEW_PASS)`) {
		t.Error("no password change script")
	}
	// Dropping removes its users and its data.
	if _, err := dbCall(DBDrop, e, `{"engine":"mongodb","name":"shop","confirm":"shop"}`); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(r.evals, "\n"), `const d = db0.getSiblingDB("shop"); d.dropAllUsers(); d.dropDatabase();`) {
		t.Error("drop script")
	}
	if strings.Contains(string(fs.files[databasesJSON]), "shop") {
		t.Error("still recorded")
	}
}

func TestMongoDatabaseCannotReachSQLOrAdminerOrStaging(t *testing.T) {
	restoreArch(t)
	e, fs, r := mongoEnv("trixie", "amd64")
	fs.files[databasesJSON] = []byte(`[{"engine":"mongodb","name":"shop","user":"shop"}]`)
	if _, err := DBAdminerStart.Run(context.Background(), e, []byte(`{"engine":"mongodb","name":"shop"}`)); err == nil {
		t.Error("Adminer accepted a MongoDB database")
	}
	if (stageDBRef{"mongodb", "shop"}).validate() == nil {
		t.Error("staging accepted a MongoDB database")
	}
	if err := importDump(context.Background(), e, r, "mongodb", "shop", strings.NewReader("DROP TABLE x;"), ""); err == nil {
		t.Error("the SQL loader accepted MongoDB")
	}
	if len(r.calls)+len(r.piped) != 0 {
		t.Errorf("ran: %v %v", r.calls, r.piped)
	}
}

func TestMongoBackupIsAnEncryptedArchiveAndRestoresAsAThrowawayUserOfThatDatabase(t *testing.T) {
	restoreArch(t)
	e, fs, r := mongoEnv("trixie", "amd64")
	pass, _ := mongoAdminSecret(e, true)
	r.admin = true
	fs.files[databasesJSON] = []byte(`[{"engine":"mongodb","name":"shop","user":"shop"}]`)
	out, err := bcall(BackupCreate, e, `{"scope":"database","engine":"mongodb","name":"shop"}`)
	if err != nil {
		t.Fatal(err)
	}
	file := out.(map[string]any)["file"].(string)
	if file != "db-mongodb-shop-20261201-030000.archive.gz.jjbk" {
		t.Fatalf("file %q", file)
	}
	if got := decrypt(t, e, fs, file); got != r.dumpData {
		t.Fatalf("content %q", got)
	}
	if len(r.streamed) != 1 {
		t.Fatalf("streams %v", r.streamed)
	}
	dump := r.streamed[0]
	for _, want := range []string{"--property=DynamicUser=yes", "--property=LoadCredential=mongo:" + mongoStage + "/dump-", mongodumpBin, "--db=shop", "--archive", "--username=" + mongoAdminUser, "--config=/run/credentials/josjis-mongodump-"} {
		if !strings.Contains(dump, want) {
			t.Errorf("dump lacks %q: %s", want, dump)
		}
	}
	if strings.Contains(dump, pass) {
		t.Fatal("the admin password is on the dump's command line")
	}
	for f := range r.seenFiles {
		if _, still := fs.files[f]; still && strings.HasPrefix(f, mongoStage+"/dump-") {
			t.Error("the dump's credential file was left behind")
		}
	}

	if _, err := secCall(BackupRestore, e, `{"file":"`+file+`"}`); err != nil {
		t.Fatal(err)
	}
	if len(r.piped) != 1 {
		t.Fatalf("pipes %v", r.piped)
	}
	rest := r.piped[0]
	for _, want := range []string{mongorestoreBin, "--nsInclude=shop.*", "--authenticationDatabase=shop", "--username=jjimp_", "--archive", "--drop", "--property=DynamicUser=yes", ": " + r.dumpData} {
		if !strings.Contains(rest, want) {
			t.Errorf("restore lacks %q: %s", want, rest)
		}
	}
	if strings.Contains(rest, "--username="+mongoAdminUser) || strings.Contains(rest, pass) {
		t.Error("the restore signs in as the admin")
	}
	ev := strings.Join(r.evals, "\n")
	if !strings.Contains(ev, `roles: [{role: "readWrite", db: "shop"}, {role: "dbAdmin", db: "shop"}]`) || !strings.Contains(ev, `db0.getSiblingDB("shop").dropUser("jjimp_`) {
		t.Errorf("throwaway user scripts: %s", ev)
	}

	// An archive under a SQL engine's name, or SQL under MongoDB's, is refused.
	fs.files[databasesJSON] = []byte(`[{"engine":"mongodb","name":"shop","user":"shop"},{"engine":"mariadb","name":"shop","user":"shop"}]`)
	for _, f := range []string{"db-mongodb-shop-20261201-040000.sql.gz.jjbk", "db-mariadb-shop-20261201-040000.archive.gz.jjbk"} {
		fs.files[backupDir+"/"+f] = fs.files[backupDir+"/"+file]
		if _, err := secCall(BackupRestore, e, `{"file":"`+f+`"}`); err == nil || !strings.Contains(err.Error(), "engine") {
			t.Errorf("%s: %v", f, err)
		}
	}
	if len(r.piped) != 1 {
		t.Error("a mismatched backup was loaded")
	}
}

func TestMongoRestoreRefusesReservedNames(t *testing.T) {
	restoreArch(t)
	e, _, r := mongoEnv("trixie", "amd64")
	for _, n := range []string{"admin", "local", "config", "a.b", "x$y", "Shop", "../x"} {
		if err := mongoRestore(context.Background(), e, r, n, strings.NewReader("x")); err == nil {
			t.Errorf("%q accepted", n)
		}
	}
	if len(r.calls)+len(r.piped) != 0 {
		t.Error("ran something")
	}
}

func TestMongoTuningIsOfferedAndAppliedThroughTheSandboxCopy(t *testing.T) {
	restoreArch(t)
	e, fs, r := mongoEnv("trixie", "amd64")
	r.admin = true
	_, _ = mongoAdminSecret(e, true)
	// Installed: dpkg-query answers for the server package.
	e.Run = &dpkgMongo{mongoRunner: r}
	out, err := TunePlan.Run(context.Background(), e, []byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(out)
	if !strings.Contains(string(b), `"component":"mongodb","path":"`+mongodConf+`"`) || !strings.Contains(string(b), `"mongodb":`) {
		t.Fatalf("plan %s", b)
	}
	if _, err := TuneApply.Run(context.Background(), e, []byte(`{"component":"mongodb"}`)); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(fs.files[mongoStage+"/mongod.conf"]), tuneHeader) || !strings.Contains(strings.Join(r.calls, "\n"), "restart -- mongod.service") {
		t.Error("tuning was not applied")
	}
	if tuneTargetName([]byte(`{"component":"mongodb"}`)) != "mongodb" || tuneTargetName([]byte(`{"component":"mongod"}`)) != "invalid" {
		t.Error("target names")
	}
}

type dpkgMongo struct{ *mongoRunner }

func (d *dpkgMongo) Run(ctx context.Context, bin string, args ...string) ([]byte, error) {
	if bin == dpkgQuery {
		return []byte("mongodb-org-server ii 9.0.1\nmongodb-mongosh ii 2.14.3\nmongodb-database-tools ii 100.19.1\n"), nil
	}
	return d.mongoRunner.Run(ctx, bin, args...)
}
