package actions

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"io"
	"os"
	"sort"
	"strings"
	"syscall"
	"time"

	"josjis/internal/validate"
)

// Certificates: an overview of every site's certificate with its expiry, and
// certificates of one's own (uploaded with their private key) instead of Let's
// Encrypt's. Nothing here ever returns, logs or echoes a private key.

const (
	customCertDir = "/etc/josjis-certs"
	// caddyCertStore is where Caddy (the Debian package, HOME=/var/lib/caddy)
	// keeps the certificates it gets: <issuer>/<domain>/<domain>.crt.
	caddyCertStore = "/var/lib/caddy/.local/share/caddy/certificates"
	// Below this many days left a certificate is shown as expiring.
	certWarnDays = 21
)

func init() {
	RegisterDefs(CertList, CertUpload, CertUseLetsEncrypt)
	permissionDocs["cert.list"] = permissionInfo{EffectRead, "Reads every site's certificate (names, issuer, validity) to show when it expires. Private keys are never read."}
	permissionDocs["cert.upload"] = permissionInfo{EffectChange, "Installs a certificate and private key of your own for one site, after checking that they match, are valid now and cover all the site's names; the key is kept readable by root (and the web server) only."}
	permissionDocs["cert.use_letsencrypt"] = permissionInfo{EffectChange, "Switches a site from an uploaded certificate back to Let's Encrypt (or Caddy's own) and deletes the uploaded key."}
}

// certFileStore reads certificate files Caddy keeps under its own folder,
// which is outside the folders the agent writes to. Tests replace it.
type certFileStore interface {
	ReadDir(dir string) ([]string, error)
	ReadFile(path string) ([]byte, error)
}

var caddyStore certFileStore = osCertStore{}

type osCertStore struct{}

func (osCertStore) ReadDir(dir string) ([]string, error) {
	if !strings.HasPrefix(dir, caddyCertStore) {
		return nil, os.ErrPermission
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(ents))
	for _, e := range ents {
		if e.IsDir() && len(out) < 50 {
			out = append(out, e.Name())
		}
	}
	return out, nil
}

// ReadFile opens without following a final link and without blocking on a
// pipe, and reads a bounded amount: the folder belongs to the caddy user.
func (osCertStore) ReadFile(p string) ([]byte, error) {
	if !strings.HasPrefix(p, caddyCertStore+"/") || strings.Contains(p, "..") {
		return nil, os.ErrPermission
	}
	fd, err := syscall.Open(p, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), p)
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		return nil, os.ErrInvalid
	}
	return io.ReadAll(io.LimitReader(f, maxCertPEM+1))
}

// now is the agent's clock (tests set Env.Now).
func (e *Env) now() time.Time {
	if e.Now != nil {
		return e.Now()
	}
	return time.Now()
}

// readCertFile reads a certificate file of the agent's own folders, bounded.
func readCertFile(env *Env, p string) ([]byte, error) {
	f, err := env.Files.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, maxCertPEM+1))
}

// CertEntry is one row of the certificate overview.
type CertEntry struct {
	Domain string `json:"domain"`
	// Source is letsencrypt, custom or caddy; empty when the site has no HTTPS.
	Source string `json:"source"`
	// Status is ok, expiring, expired, missing (expected but not found),
	// unreadable, managed (Caddy's own, not found on disk) or none (no HTTPS).
	Status    string   `json:"status"`
	Names     []string `json:"names,omitempty"`
	Uncovered []string `json:"uncovered,omitempty"`
	Subject   string   `json:"subject,omitempty"`
	Issuer    string   `json:"issuer,omitempty"`
	KeyType   string   `json:"key_type,omitempty"`
	NotBefore int64    `json:"not_before,omitempty"`
	NotAfter  int64    `json:"not_after,omitempty"`
	DaysLeft  int      `json:"days_left"`
	Chain     int      `json:"chain,omitempty"`
	Wildcard  bool     `json:"wildcard,omitempty"`
}

func certStatus(notAfter, now time.Time) (string, int) {
	left := notAfter.Sub(now)
	days := int(left.Hours() / 24)
	if left < 0 {
		return "expired", days - 1
	}
	if days < certWarnDays {
		return "expiring", days
	}
	return "ok", days
}

func describeCert(e *CertEntry, s Site, chain []*x509.Certificate, now time.Time) {
	leaf := chain[0]
	e.Status, e.DaysLeft = certStatus(leaf.NotAfter, now)
	for _, n := range leaf.DNSNames {
		n = strings.ToLower(n)
		if certNameRe.MatchString(n) && len(e.Names) < maxCertNames {
			e.Names = append(e.Names, n)
			e.Wildcard = e.Wildcard || strings.HasPrefix(n, "*.")
		}
	}
	for _, h := range s.certHosts() {
		if leaf.VerifyHostname(h) != nil {
			e.Uncovered = append(e.Uncovered, h)
		}
	}
	e.Subject = clipText(leaf.Subject.CommonName, 100)
	e.Issuer = clipText(leaf.Issuer.CommonName, 100)
	if len(leaf.Issuer.Organization) > 0 {
		org := clipText(leaf.Issuer.Organization[0], 100)
		if e.Issuer == "" {
			e.Issuer = org
		} else if org != e.Issuer {
			e.Issuer = org + " (" + e.Issuer + ")"
		}
	}
	e.KeyType = keyDesc(leaf)
	e.NotBefore, e.NotAfter = leaf.NotBefore.Unix(), leaf.NotAfter.Unix()
	e.Chain = len(chain)
}

// clipText keeps printable characters only: issuer names come from the file.
func clipText(s string, n int) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
	if len(s) > n {
		s = s[:n]
	}
	return s
}

// caddyCert finds the newest certificate Caddy has for a domain, from any issuer.
func caddyCert(domain string) []*x509.Certificate {
	issuers, err := caddyStore.ReadDir(caddyCertStore)
	if err != nil {
		return nil
	}
	sort.Strings(issuers)
	var best []*x509.Certificate
	for _, iss := range issuers {
		if strings.ContainsAny(iss, "/\x00") || iss == ".." || iss == "." {
			continue
		}
		b, err := caddyStore.ReadFile(caddyCertStore + "/" + iss + "/" + domain + "/" + domain + ".crt")
		if err != nil {
			continue
		}
		chain, err := parseCertChain(b)
		if err != nil {
			continue
		}
		if best == nil || chain[0].NotAfter.After(best[0].NotAfter) {
			best = chain
		}
	}
	return best
}

func certEntryFor(env *Env, server string, s Site, now time.Time) CertEntry {
	e := CertEntry{Domain: s.Domain}
	var file string
	switch {
	case s.CertSource == "custom":
		e.Source = "custom"
		file, _ = customCertPaths(s.Domain)
	case server == "caddy":
		e.Source = "caddy"
		if chain := caddyCert(s.Domain); chain != nil {
			describeCert(&e, s, chain, now)
		} else {
			e.Status = "managed"
		}
		return e
	case s.TLS:
		e.Source = "letsencrypt"
		file, _ = certPaths(s.Domain)
	default:
		e.Status = "none"
		return e
	}
	b, err := readCertFile(env, file)
	if err != nil {
		e.Status = "missing"
		return e
	}
	chain, err := parseCertChain(b)
	if err != nil {
		e.Status = "unreadable"
		return e
	}
	describeCert(&e, s, chain, now)
	return e
}

// CertList shows every site's certificate and when it expires.
var CertList = &Def{
	Name: "cert.list", MinRole: RoleOperator, Timeout: 20 * time.Second,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var none struct{}
		if err := Decode(raw, &none); err != nil {
			return nil, err
		}
		server := ""
		if ws, err := activeServer(ctx, env); err == nil {
			server = ws.ID()
		}
		sitesMu.Lock()
		list, err := loadSites(env)
		sitesMu.Unlock()
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the site list could not be read"}
		}
		now := env.now()
		out := make([]CertEntry, 0, len(list))
		for _, s := range sortedSites(list) {
			out = append(out, certEntryFor(env, server, s, now))
		}
		_, plugin := installedPackages(ctx, env)[cfPackage]
		return map[string]any{"webserver": server, "certificates": out, "warn_days": certWarnDays,
			"cloudflare": map[string]bool{"configured": env.Files.Exists(cfCredPath), "plugin": plugin}}, nil
	},
}

type certUploadParams struct {
	Domain string `json:"domain"`
	Cert   string `json:"cert"`
	Key    string `json:"key"`
}

// certTarget names the site for the audit log; the certificate and key are never part of it.
func certTarget(raw json.RawMessage) string {
	var p struct {
		Domain string `json:"domain"`
	}
	if json.Unmarshal(raw, &p) != nil || validate.Domain(p.Domain) != nil {
		return "invalid"
	}
	return p.Domain
}

func findSite(list []Site, domain string) int {
	for i, s := range list {
		if s.Domain == domain {
			return i
		}
	}
	return -1
}

// certUploadLimit bounds the params of cert.upload: a chain, a key and JSON escaping.
const certUploadLimit = 2*(maxCertPEM+maxKeyPEM) + 1024

// CertUpload installs a certificate and key of one's own for a site.
var CertUpload = &Def{
	Name: "cert.upload", MinRole: RoleAdmin, Sensitive: true, Timeout: 90 * time.Second, Target: certTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p certUploadParams
		if err := DecodeLimit(raw, &p, certUploadLimit); err != nil {
			return nil, err
		}
		if validate.Domain(p.Domain) != nil {
			return nil, invalid("the domain is not valid")
		}
		chain, err := parseCertChain([]byte(p.Cert))
		if err != nil {
			return nil, err
		}
		key, err := parsePrivateKey([]byte(p.Key))
		p.Key = ""
		if err != nil {
			return nil, err
		}
		ws, err := activeServer(ctx, env)
		if err != nil {
			return nil, err
		}
		sitesMu.Lock()
		defer sitesMu.Unlock()
		list, err := loadSites(env)
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the site list could not be read"}
		}
		idx := findSite(list, p.Domain)
		if idx < 0 {
			return nil, invalid("no such site")
		}
		old := list[idx]
		if err := verifyCertKey(chain, key, old.certHosts(), env.now()); err != nil {
			return nil, err
		}
		keyPEM, err := encodeKey(key)
		if err != nil {
			return nil, invalid("the private key type is not supported")
		}
		// Caddy runs as its own user and must read the key; Nginx and Apache read it as root.
		gid := 0
		if ws.ID() == "caddy" {
			if _, g, err := lookupUser(env, "caddy"); err == nil {
				gid = g
			}
		}
		dir := customCertDir + "/" + p.Domain
		full, keyPath := customCertPaths(p.Domain)
		oldFull, fullErr := env.Files.ReadFile(full)
		oldKey, keyErr := env.Files.ReadFile(keyPath)
		restoreFiles := func() {
			if fullErr == nil {
				_ = env.Files.WriteAtomic(full, oldFull, 0o644)
			} else {
				_ = env.Files.Remove(full)
			}
			if keyErr == nil {
				_ = env.Files.WriteAtomic(keyPath, oldKey, 0o600)
				if gid != 0 {
					_ = env.Files.Chown(keyPath, 0, gid)
					_ = env.Files.Chmod(keyPath, 0o640)
				}
			} else {
				_ = env.Files.Remove(keyPath)
			}
		}
		fail := &Error{Code: CodeFailed, Message: "the certificate could not be saved"}
		if err := env.Files.MkdirAll(dir, 0o750); err != nil {
			return nil, fail
		}
		if err := env.Files.Chown(dir, 0, gid); err != nil {
			return nil, fail
		}
		if err := env.Files.Chmod(dir, 0o750); err != nil {
			return nil, fail
		}
		if err := env.Files.WriteAtomic(keyPath, keyPEM, 0o600); err != nil {
			restoreFiles()
			return nil, fail
		}
		if gid != 0 {
			if env.Files.Chown(keyPath, 0, gid) != nil || env.Files.Chmod(keyPath, 0o640) != nil {
				restoreFiles()
				return nil, fail
			}
		}
		if err := env.Files.WriteAtomic(full, encodeChain(chain), 0o644); err != nil {
			restoreFiles()
			return nil, fail
		}
		next := old
		next.CertSource = "custom"
		if ws.ID() != "caddy" {
			next.TLS = true
		}
		next.CertNames = certNamesFor(next, chain[0])
		list[idx] = next
		if err := ws.Apply(ctx, env, list); err != nil {
			restoreFiles()
			list[idx] = old
			_ = ws.Apply(ctx, env, list)
			return nil, err
		}
		if err := saveSites(env, list); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the site list could not be saved"}
		}
		e := CertEntry{Domain: p.Domain, Source: "custom"}
		describeCert(&e, next, chain, env.now())
		return e, nil
	},
}

// CertUseLetsEncrypt switches a site back from an uploaded certificate.
var CertUseLetsEncrypt = &Def{
	Name: "cert.use_letsencrypt", MinRole: RoleAdmin, Sensitive: true, Timeout: 60 * time.Second, Target: certTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p struct {
			Domain string `json:"domain"`
		}
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if validate.Domain(p.Domain) != nil {
			return nil, invalid("the domain is not valid")
		}
		ws, err := activeServer(ctx, env)
		if err != nil {
			return nil, err
		}
		sitesMu.Lock()
		defer sitesMu.Unlock()
		list, err := loadSites(env)
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the site list could not be read"}
		}
		idx := findSite(list, p.Domain)
		if idx < 0 {
			return nil, invalid("no such site")
		}
		old := list[idx]
		if old.CertSource != "custom" {
			return nil, invalid("the site does not use an uploaded certificate")
		}
		next := old
		next.CertSource = ""
		next.CertNames = nil
		if ws.ID() != "caddy" {
			full, _ := certPaths(p.Domain)
			b, err := readCertFile(env, full)
			if err != nil {
				return nil, invalid("there is no Let's Encrypt certificate for %s yet; use Turn on HTTPS on the site's page, which gets one and switches to it", p.Domain)
			}
			chain, err := parseCertChain(b)
			if err != nil {
				return nil, &Error{Code: CodeFailed, Message: "the Let's Encrypt certificate could not be read"}
			}
			next.CertNames = certNamesFor(next, chain[0])
		}
		list[idx] = next
		if err := ws.Apply(ctx, env, list); err != nil {
			list[idx] = old
			_ = ws.Apply(ctx, env, list)
			return nil, err
		}
		if err := saveSites(env, list); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the site list could not be saved"}
		}
		// The uploaded key is not needed any more.
		_ = env.Files.RemoveAll(customCertDir + "/" + p.Domain)
		return map[string]string{"domain": p.Domain, "result": "letsencrypt"}, nil
	},
}
