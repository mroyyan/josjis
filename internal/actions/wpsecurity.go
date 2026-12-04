package actions

import (
	"bytes"
	"context"
	"crypto/md5" //nolint:gosec // WordPress publishes MD5 checksums of its files
	"encoding/hex"
	"encoding/json"
	"io"
	"regexp"
	"sort"
	"strings"
	"time"

	"josjis/internal/validate"
)

const (
	readOnlyMarker = ".josjis-readonly"
	maxFindings    = 200
)

var (
	wpVersionRe = regexp.MustCompile(`\$wp_version\s*=\s*'([0-9]+(?:\.[0-9]+){1,3})'`)
	wpLocaleRe  = regexp.MustCompile(`\$wp_local_package\s*=\s*'([a-z]{2,3}(?:_[A-Z]{2})?)'`)
	slugRe      = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,79}$`)
)

type wpParams struct {
	Domain string `json:"domain"`
	Mode   string `json:"mode"`
	Engine string `json:"engine"`
}

func wpTarget(raw json.RawMessage) string {
	var p wpParams
	if json.Unmarshal(raw, &p) != nil || validate.Domain(p.Domain) != nil {
		return "invalid"
	}
	return p.Domain
}

// wordPressSite finds a PHP site that has WordPress in it.
func wordPressSite(env *Env, domain string) (Site, error) {
	sitesMu.Lock()
	list, err := loadSites(env)
	sitesMu.Unlock()
	if err != nil {
		return Site{}, &Error{Code: CodeFailed, Message: "the site list could not be read"}
	}
	for _, s := range list {
		if s.Domain == domain && s.Kind == "php" {
			if err := releaseModeRefusal(s, "WordPress"); err != nil {
				return Site{}, err
			}
			if !env.Files.Exists(webRoot + "/" + domain + "/public/wp-config.php") {
				return Site{}, invalid("there is no WordPress in this site")
			}
			return s, nil
		}
	}
	return Site{}, invalid("no such PHP site")
}

func saveSite(env *Env, s Site) error {
	sitesMu.Lock()
	defer sitesMu.Unlock()
	list, err := loadSites(env)
	if err != nil {
		return err
	}
	for i := range list {
		if list[i].Domain == s.Domain {
			list[i] = s
		}
	}
	return saveSites(env, list)
}

func decodeWP(raw json.RawMessage, wantMode, wantEngine bool) (wpParams, error) {
	var p wpParams
	if err := Decode(raw, &p); err != nil {
		return p, err
	}
	if validate.Domain(p.Domain) != nil {
		return p, invalid("the domain is not valid")
	}
	if !wantMode && p.Mode != "" || !wantEngine && p.Engine != "" {
		return p, invalid("unexpected field")
	}
	return p, nil
}

// applyCodeMode sets who may change a WordPress site's code. Read-only: the
// code belongs to root and the site's user can only write uploads and caches,
// so a hacked plugin cannot rewrite the code or plant a webshell next to it.
// Writable: the site's user owns everything, as WordPress expects.
func applyCodeMode(ctx context.Context, env *Env, s Site, readOnly bool) error {
	ws, err := activeServer(ctx, env)
	if err != nil {
		return err
	}
	uid, sgid, err := lookupUser(env, siteUser(s.Domain))
	if err != nil {
		return invalid("the site has no user yet")
	}
	_, webGID, err := lookupUser(env, ws.User())
	if err != nil {
		return &Error{Code: CodeFailed, Message: "the web server's account could not be found"}
	}
	pub := webRoot + "/" + s.Domain + "/public"
	fail := &Error{Code: CodeFailed, Message: "the file permissions could not be changed"}
	if !readOnly {
		if err := env.Files.ChownTreeMode(pub, uid, webGID, 0o750, 0o640); err != nil {
			return fail
		}
		_ = env.Files.Remove(pub + "/" + readOnlyMarker)
		return nil
	}
	if err := env.Files.ChownTreeMode(pub, 0, 0, 0o755, 0o644); err != nil {
		return fail
	}
	// The one file with secrets is readable by the site's own group only.
	if err := env.Files.Chown(pub+"/wp-config.php", 0, sgid); err != nil {
		return fail
	}
	if err := env.Files.Chmod(pub+"/wp-config.php", 0o640); err != nil {
		return fail
	}
	for _, d := range []string{"wp-content/uploads", "wp-content/cache", "wp-content/upgrade"} {
		dir := pub + "/" + d
		if err := env.Files.MkdirAll(dir, 0o750); err != nil {
			return fail
		}
		if err := env.Files.ChownTreeMode(dir, uid, webGID, 0o750, 0o640); err != nil {
			return fail
		}
	}
	if err := env.Files.WriteAtomic(pub+"/"+readOnlyMarker, []byte("1\n"), 0o644); err != nil {
		return fail
	}
	return nil
}

// SiteCodeMode switches a WordPress site between writable and read-only code.
var SiteCodeMode = &Def{
	Name: "site.codemode", MinRole: RoleAdmin, Sensitive: true, Timeout: 5 * time.Minute, Target: wpTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		p, err := decodeWP(raw, true, false)
		if err != nil {
			return nil, err
		}
		if p.Mode != "readonly" && p.Mode != "writable" {
			return nil, invalid("the mode must be readonly or writable")
		}
		s, err := wordPressSite(env, p.Domain)
		if err != nil {
			return nil, err
		}
		if err := applyCodeMode(ctx, env, s, p.Mode == "readonly"); err != nil {
			return nil, err
		}
		s.ReadOnlyCode = p.Mode == "readonly"
		if err := saveSite(env, s); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the site list could not be saved"}
		}
		return map[string]string{"domain": p.Domain, "mode": p.Mode}, nil
	},
}

// WordPressUpdate replaces WordPress's own code with the current release,
// checked against its published checksum, and keeps wp-content and wp-config.
// It works on a read-only site too.
var WordPressUpdate = &Def{
	Name: "wordpress.update", MinRole: RoleAdmin, Sensitive: true, Timeout: 10 * time.Minute, Target: wpTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		p, err := decodeWP(raw, false, false)
		if err != nil {
			return nil, err
		}
		s, err := wordPressSite(env, p.Domain)
		if err != nil {
			return nil, err
		}
		if err := wpFetchAndUnpack(ctx, env, webRoot+"/"+p.Domain, true); err != nil {
			return nil, err
		}
		if err := applyCodeMode(ctx, env, s, s.ReadOnlyCode); err != nil {
			return nil, err
		}
		return map[string]string{"domain": p.Domain, "note": "Open the admin area once so WordPress can finish updating its database."}, nil
	},
}

// ------------------------------------------------------------ verify

type fileFinding struct {
	Path string `json:"path"`
	Why  string `json:"why"`
}

func capFindings(f []fileFinding) []fileFinding {
	if f == nil {
		return []fileFinding{} // an empty list, not null, so pages can always loop over it
	}
	sort.Slice(f, func(i, j int) bool { return f[i].Path < f[j].Path })
	if len(f) > maxFindings {
		return f[:maxFindings]
	}
	return f
}

func md5File(env *Env, path string) (string, error) {
	in, err := env.Files.Open(path)
	if err != nil {
		return "", err
	}
	defer in.Close()
	h := md5.New() //nolint:gosec
	if _, err := io.Copy(h, io.LimitReader(in, 64<<20)); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

var rootAllowed = map[string]bool{"wp-config.php": true, ".josjis-readonly": true, ".htaccess": true, "robots.txt": true, "favicon.ico": true, ".user.ini": true, "php.ini": true, "ads.txt": true, "sitemap.xml": true}

// WordPressVerify compares WordPress's own files with the checksums
// wordpress.org publishes for that exact version, and looks for PHP where none
// should be. It does not need anything installed.
var WordPressVerify = &Def{
	Name: "wordpress.verify", MinRole: RoleOperator, Timeout: 5 * time.Minute, Target: wpTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		p, err := decodeWP(raw, false, false)
		if err != nil {
			return nil, err
		}
		if _, err := wordPressSite(env, p.Domain); err != nil {
			return nil, err
		}
		pub := webRoot + "/" + p.Domain + "/public"
		vf, err := readBounded(env, pub+"/wp-includes/version.php", 64<<10)
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "WordPress's version file could not be read"}
		}
		m := wpVersionRe.FindSubmatch(vf)
		if m == nil {
			return nil, &Error{Code: CodeFailed, Message: "the WordPress version could not be read"}
		}
		version, locale := string(m[1]), "en_US"
		if l := wpLocaleRe.FindSubmatch(vf); l != nil {
			locale = string(l[1])
		}
		url := "https://api.wordpress.org/core/checksums/1.0/?version=" + version + "&locale=" + locale
		out, err := runBig(ctx, env, systemdRun, sandboxArgv("", true, curlBin, "--fail", "--silent", "--show-error", "--location", "--proto", "=https", "--tlsv1.2", "--max-filesize", "5000000", url)...)
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the published checksums could not be downloaded"}
		}
		var doc struct {
			Checksums map[string]string `json:"checksums"`
		}
		if json.Unmarshal(out, &doc) != nil || len(doc.Checksums) == 0 {
			return nil, &Error{Code: CodeFailed, Message: "wordpress.org has no checksums for this version and language"}
		}
		files, truncated, err := env.Files.ListFiles(pub, 100000)
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the site's files could not be listed"}
		}
		onDisk := map[string]bool{}
		for _, f := range files {
			onDisk[f] = true
		}
		var modified, missing, unknown, inUploads []fileFinding
		for path, sum := range doc.Checksums {
			if strings.HasPrefix(path, "wp-content/") {
				continue // plugins and themes are the site's own business
			}
			if !onDisk[path] {
				missing = append(missing, fileFinding{path, "missing"})
				continue
			}
			if got, err := md5File(env, pub+"/"+path); err == nil && got != sum {
				modified = append(modified, fileFinding{path, "changed from the official file"})
			}
		}
		for _, f := range files {
			switch {
			case strings.HasPrefix(f, "wp-content/uploads/") && isPHPName(f):
				inUploads = append(inUploads, fileFinding{f, "PHP in uploads"})
			case strings.HasPrefix(f, "wp-content/"):
			case !strings.Contains(f, "/") && rootAllowed[f]:
			case doc.Checksums[f] == "" && (strings.HasPrefix(f, "wp-admin/") || strings.HasPrefix(f, "wp-includes/") || (!strings.Contains(f, "/") && isPHPName(f))):
				unknown = append(unknown, fileFinding{f, "not part of this WordPress version"})
			}
		}
		return map[string]any{
			"version": version, "locale": locale, "truncated": truncated,
			"modified": capFindings(modified), "missing": capFindings(missing), "unknown": capFindings(unknown), "php_in_uploads": capFindings(inUploads),
			"clean": len(modified) == 0 && len(missing) == 0 && len(unknown) == 0 && len(inUploads) == 0,
		}, nil
	},
}

// runBig runs a command whose answer may be larger than the runner's normal
// output limit (WordPress's checksum list is a few hundred kilobytes). The
// answer is still bounded, at 8 MB.
func runBig(ctx context.Context, env *Env, bin string, args ...string) ([]byte, error) {
	if sr, ok := env.Run.(StreamRunner); ok {
		var buf bytes.Buffer
		err := sr.RunStream(ctx, bin, &limitWriter{w: &buf, left: 8 << 20}, args...)
		return buf.Bytes(), err
	}
	return env.Run.Run(ctx, bin, args...)
}

// limitWriter stops accepting data after left bytes, without failing the writer.
type limitWriter struct {
	w    io.Writer
	left int
}

func (l *limitWriter) Write(p []byte) (int, error) {
	n := len(p)
	if len(p) > l.left {
		p = p[:l.left]
	}
	l.left -= len(p)
	if _, err := l.w.Write(p); err != nil {
		return 0, err
	}
	return n, nil
}

func isPHPName(p string) bool {
	l := strings.ToLower(p)
	for _, e := range []string{".php", ".phtml", ".phar", ".php5", ".php7", ".phps", ".inc"} {
		if strings.HasSuffix(l, e) {
			return true
		}
	}
	return false
}

// ------------------------------------------------------------ plugins

type pluginInfo struct {
	Slug    string `json:"slug"`
	Version string `json:"version"`
	Latest  string `json:"latest"`
	Status  string `json:"status"` // current, outdated, unlisted
}

var pluginVersionRe = regexp.MustCompile(`(?mi)^[ \t/*#@]*Version:\s*([0-9][0-9A-Za-z.\-+]{0,30})`)

// WordPressPlugins lists the plugins of a site and whether wordpress.org knows
// a newer version. A plugin wordpress.org does not list at all is flagged: it
// may be abandoned, removed for a security reason, or not from the directory.
var WordPressPlugins = &Def{
	Name: "wordpress.plugins", MinRole: RoleOperator, Timeout: 5 * time.Minute, Target: wpTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		p, err := decodeWP(raw, false, false)
		if err != nil {
			return nil, err
		}
		if _, err := wordPressSite(env, p.Domain); err != nil {
			return nil, err
		}
		dir := webRoot + "/" + p.Domain + "/public/wp-content/plugins"
		names, _ := env.Files.ReadDir(dir)
		sort.Strings(names)
		out := []pluginInfo{}
		for _, n := range names {
			if !slugRe.MatchString(n) || len(out) >= 40 {
				continue
			}
			head, err := readHead(env, dir+"/"+n+"/"+n+".php", pluginHeadBytes)
			if err != nil {
				continue // not a plugin with the usual layout
			}
			if len(head) > 8192 {
				head = head[:8192]
			}
			ver := ""
			if m := pluginVersionRe.FindSubmatch(head); m != nil {
				ver = string(m[1])
			}
			info := pluginInfo{Slug: n, Version: ver, Status: "unlisted"}
			res, err := runBig(ctx, env, systemdRun, sandboxArgv("", true, curlBin, "--fail", "--silent", "--location", "--proto", "=https", "--tlsv1.2", "--max-filesize", "2000000",
				"https://api.wordpress.org/plugins/info/1.0/"+n+".json")...)
			if err == nil {
				var doc struct {
					Version string `json:"version"`
				}
				if json.Unmarshal(res, &doc) == nil && doc.Version != "" {
					info.Latest = doc.Version
					info.Status = "current"
					if ver != "" && ver != doc.Version {
						info.Status = "outdated"
					}
				}
			}
			out = append(out, info)
		}
		return map[string]any{"plugins": out}, nil
	},
}
