package actions

import (
	"context"
	_ "embed"
	"encoding/json"
	"runtime"
	"strings"
)

// MongoDB is not packaged by Debian or Ubuntu, so it comes from MongoDB's own
// repository (repo.mongodb.org), a third party that is never added unless an
// administrator asks for it in Components (see docs/mongodb-design.md).
//
// The signing key of the MongoDB 9.x packages is built into this program
// (keys/mongodb-server-9.gpg, "MongoDB 9 Release Signing Key
// <packaging@mongodb.com>", fingerprint mongoKeyFingerprint). It was taken
// from https://pgp.mongodb.com/server-9.asc, compared with the copy on
// keyserver.ubuntu.com, and checked against the signatures of the trixie,
// bookworm and noble InRelease files. Before it is installed the agent checks
// again that the file holds exactly that one key; nothing is fetched and
// trusted at run time. apt is told to trust the key for this one source only.
//
//go:embed keys/mongodb-server-9.gpg
var mongoKey []byte

const (
	// mongoKeyFingerprint is the compiled-in fingerprint of mongoKey.
	mongoKeyFingerprint = "B3B42B6C39E5CDDEC0A27E3CF366D55B602E502D"
	// mongoSeries is the major release series the repository line names. A
	// new series has a new signing key, so moving to it is a code change.
	mongoSeries = "9.0"

	mongoKeyring = "/usr/share/keyrings/josjis-mongodb-9.gpg"
	mongoList    = "/etc/apt/sources.list.d/josjis-mongodb.list"
	mongoPrefs   = "/etc/apt/preferences.d/josjis-mongodb"
	mongoStage   = "/var/lib/josjis-agent/mongodb"
)

// mongoRelease is what the vendor publishes for one distribution release.
type mongoRelease struct {
	distro    string // path under repo.mongodb.org/apt
	component string
	arches    []string // architectures the server package is built for
}

// mongoReleases are the releases Josjis supports that the vendor serves the
// 9.0 server for (https://www.mongodb.com/docs/community-platform-support/,
// checked against the repository's package lists): Debian only on amd64
// (the arm64 lists of the Debian repository hold the shell and tools, not the
// server), Ubuntu 24.04 on amd64 and arm64.
var mongoReleases = map[string]mongoRelease{
	"bookworm": {"debian", "main", []string{"amd64"}},
	"trixie":   {"debian", "main", []string{"amd64"}},
	"noble":    {"ubuntu", "multiverse", []string{"amd64", "arm64"}},
}

// hostArch is the Debian name of this machine's architecture. The agent is a
// native static binary, so Go's own name is the machine's.
var hostArch = runtime.GOARCH

// mongoSupported says whether the vendor serves this system, and if not, why
// not in words an administrator can act on.
func mongoSupported(env *Env) (string, mongoRelease, string) {
	code := osCodename(env)
	rel, ok := mongoReleases[code]
	if !ok {
		name := code
		if name == "" {
			name = "unknown"
		}
		return "", mongoRelease{}, "MongoDB's repository does not serve this release (" + name + ") for MongoDB " + mongoSeries + ". Supported: Debian 12 and 13 on amd64, Ubuntu 24.04 on amd64 and arm64"
	}
	for _, a := range rel.arches {
		if a == hostArch {
			return code, rel, ""
		}
	}
	return "", mongoRelease{}, "MongoDB publishes its " + mongoSeries + " server for this release only on " + strings.Join(rel.arches, " and ") + ", not on " + hostArch + ". Ubuntu 24.04 has it for arm64"
}

// mongoRepoEnabled looks the list up through the read-only system reader:
// /etc/apt is not one of the folders the agent's file system may touch, so
// env.Files.Exists always said no and the install was refused on a real
// server right after the repository was added (2026-12-03).
func mongoRepoEnabled(env *Env) bool { return systemFileExists(env, mongoList) }

// mongoRepoFiles are the apt source line and preferences for one release.
func mongoRepoFiles(code string, rel mongoRelease, arch string) (list, prefs string) {
	list = "deb [arch=" + arch + " signed-by=" + mongoKeyring + "] https://repo.mongodb.org/apt/" + rel.distro + " " + code + "/mongodb-org/" + mongoSeries + " " + rel.component + "\n"
	prefs = "# Added by Josjis. Packages from this source have a low priority: they are\n# installed only when asked for, and never replace a package of the system's own.\nPackage: *\nPin: origin repo.mongodb.org\nPin-Priority: 100\n"
	return
}

// RepoMongoEnable adds MongoDB's repository.
var RepoMongoEnable = &Def{
	Name: "repo.mongodb.enable", MinRole: RoleAdmin, Sensitive: true, Timeout: pkgTimeout,
	Target: func(json.RawMessage) string { return "mongodb" },
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var none struct{}
		if err := Decode(raw, &none); err != nil {
			return nil, err
		}
		code, rel, why := mongoSupported(env)
		if why != "" {
			return nil, invalid("%s", why)
		}
		if !pgpKeyIs(mongoKey, mongoKeyFingerprint) {
			// A build whose key file does not match the compiled-in fingerprint
			// never installs it.
			return nil, &Error{Code: CodeFailed, Message: "the built-in MongoDB signing key does not match its fingerprint; nothing was changed"}
		}
		installMu.Lock()
		defer installMu.Unlock()
		list, prefs := mongoRepoFiles(code, rel, hostArch)
		if err := env.Files.MkdirAll(mongoStage, 0o700); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the repository could not be prepared"}
		}
		for name, data := range map[string][]byte{"key.gpg": mongoKey, "mongodb.list": []byte(list), "mongodb.pref": []byte(prefs)} {
			if err := env.Files.WriteAtomic(mongoStage+"/"+name, data, 0o644); err != nil {
				return nil, &Error{Code: CodeFailed, Message: "the repository could not be prepared"}
			}
		}
		fail := &Error{Code: CodeFailed, Message: "the repository could not be added"}
		for _, f := range [][2]string{{"key.gpg", mongoKeyring}, {"mongodb.pref", mongoPrefs}, {"mongodb.list", mongoList}} {
			if err := asRoot(ctx, env, installBin, "-m", "0644", "--", mongoStage+"/"+f[0], f[1]); err != nil {
				_ = removeMongoRepo(ctx, env)
				return nil, fail
			}
		}
		if err := aptRun(ctx, env, "update", "-qq"); err != nil {
			_ = removeMongoRepo(ctx, env)
			return nil, &Error{Code: CodeFailed, Message: "the repository was added but its package list could not be read or verified; it was removed again"}
		}
		return map[string]string{"repo": "mongodb", "result": "enabled"}, nil
	},
}

func removeMongoRepo(ctx context.Context, env *Env) error {
	return asRoot(ctx, env, rmBin, "-f", "--", mongoList, mongoPrefs, mongoKeyring)
}

// RepoMongoDisable removes the repository. MongoDB stays installed if it is,
// but gets no more updates.
var RepoMongoDisable = &Def{
	Name: "repo.mongodb.disable", MinRole: RoleAdmin, Sensitive: true, Timeout: pkgTimeout,
	Target: func(json.RawMessage) string { return "mongodb" },
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var none struct{}
		if err := Decode(raw, &none); err != nil {
			return nil, err
		}
		installMu.Lock()
		defer installMu.Unlock()
		if err := removeMongoRepo(ctx, env); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the repository could not be removed"}
		}
		_ = aptRun(ctx, env, "update", "-qq")
		return map[string]string{"repo": "mongodb", "result": "disabled"}, nil
	},
}

func init() { RegisterDefs(RepoMongoEnable, RepoMongoDisable) }
