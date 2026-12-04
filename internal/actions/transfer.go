package actions

import (
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"regexp"
	"strings"
	"time"

	"josjis/internal/validate"
)

// Moving a site to another server. The source packs the site (files, and for
// WordPress its database) into the transfer folder; the panel copies the
// parts in small pieces between the two agents; the target checks them and
// builds the site from them. Nothing here is a general file transfer: only the
// parts of a pack that this action made, named by a random id, can be read or
// written, and the target never overwrites a site that already exists.
const (
	transferDir   = "/var/backups/josjis/transfer"
	maxPackBytes  = 1 << 30 // 1 GiB per part
	maxChunkBytes = 192 * 1024
)

var transferIDRe = regexp.MustCompile(`^[0-9a-f]{32}$`)

type transferMeta struct {
	Domain  string `json:"domain"`
	Kind    string `json:"kind"`
	DB      string `json:"db,omitempty"`
	Files   int64  `json:"files_size"`
	FilesSH string `json:"files_sha256"`
	DBSize  int64  `json:"db_size,omitempty"`
	DBSH    string `json:"db_sha256,omitempty"`
}

type transferParams struct {
	Domain string `json:"domain"`
	ID     string `json:"id"`
	Part   string `json:"part"`
	Offset int64  `json:"offset"`
	Length int    `json:"length"`
	Data   string `json:"data"`
}

func transferPath(id, part string) (string, error) {
	if !transferIDRe.MatchString(id) {
		return "", invalid("the transfer id is not valid")
	}
	switch part {
	case "files":
		return transferDir + "/" + id + ".files.tar.gz", nil
	case "db":
		return transferDir + "/" + id + ".db.sql.gz", nil
	case "meta":
		return transferDir + "/" + id + ".json", nil
	}
	return "", invalid("the part must be files, db or meta")
}

func transferTarget(raw json.RawMessage) string {
	var p transferParams
	if json.Unmarshal(raw, &p) != nil {
		return "invalid"
	}
	if p.Domain != "" && validate.Domain(p.Domain) == nil {
		return p.Domain
	}
	if transferIDRe.MatchString(p.ID) {
		return p.ID[:8]
	}
	return "invalid"
}

func discardTransfer(env *Env, id string) {
	for _, part := range []string{"files", "db", "meta"} {
		if p, err := transferPath(id, part); err == nil {
			_ = env.Files.Remove(p)
		}
	}
}

// hashWriter hashes what passes through to a file. With a limit it refuses to
// grow the file past it, and with a dir it keeps packFreeReserve free there
// (checked every 16 MiB), so making a pack stops before it fills the disk.
type hashWriter struct {
	w       io.WriteCloser
	h       hash.Hash
	n       int64
	limit   int64
	dir     string
	checked int64
	err     *Error // why a write was refused
}

func (h *hashWriter) Write(p []byte) (int, error) {
	if h.limit > 0 && h.n+int64(len(p)) > h.limit {
		h.err = &Error{Code: CodeFailed, Message: "the pack would be larger than 1 GiB compressed; this site is too large to send this way"}
		return 0, errPackTooBig
	}
	if h.dir != "" && h.n+int64(len(p)) >= h.checked {
		if err := packRoom(h.dir, 16<<20); err != nil {
			h.err = err.(*Error)
			return 0, err
		}
		h.checked = h.n + 16<<20
	}
	n, err := h.w.Write(p)
	h.h.Write(p[:n])
	h.n += int64(n)
	return n, err
}
func (h *hashWriter) Close() error { return h.w.Close() }

// TransferPack packs one PHP or static site for moving.
var TransferPack = &Def{
	Name: "transfer.pack", MinRole: RoleAdmin, Sensitive: true, Timeout: 30 * time.Minute, Target: transferTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p transferParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if p.ID != "" || p.Part != "" || p.Offset != 0 || p.Length != 0 || p.Data != "" || validate.Domain(p.Domain) != nil {
			return nil, invalid("give only the site's domain")
		}
		sr, ok := env.Run.(StreamRunner)
		if !ok {
			return nil, &Error{Code: CodeFailed, Message: "packing is not available here"}
		}
		sitesMu.Lock()
		list, err := loadSites(env)
		sitesMu.Unlock()
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the site list could not be read"}
		}
		var site Site
		found := false
		for _, s := range list {
			if s.Domain == p.Domain && (s.Kind == "php" || s.Kind == "static") {
				site, found = s, true
			}
		}
		if !found {
			return nil, invalid("only PHP and static sites can be moved")
		}
		if err := releaseModeRefusal(site, "Moving a site to another server"); err != nil {
			return nil, err
		}
		var idb [16]byte
		if _, err := rand.Read(idb[:]); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "no id could be made"}
		}
		id := hex.EncodeToString(idb[:])
		backupMu.Lock()
		defer backupMu.Unlock()
		if err := env.Files.MkdirAll(transferDir, 0o700); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the transfer folder could not be created"}
		}
		if err := admitPack(env, transferDir, id); err != nil {
			return nil, err
		}
		if err := packRoom(transferDir, 0); err != nil {
			return nil, err
		}
		meta := transferMeta{Domain: site.Domain, Kind: site.Kind}
		fail := func(msg string) (any, error) {
			discardTransfer(env, id)
			return nil, &Error{Code: CodeFailed, Message: msg}
		}
		// Files: the whole site folder, as a backup of one site does.
		fp, _ := transferPath(id, "files")
		out, err := env.Files.Create(fp, 0o600)
		if err != nil {
			return fail("the pack could not be created")
		}
		hw := &hashWriter{w: out, h: sha256.New(), limit: maxPackBytes, dir: transferDir}
		gz := gzip.NewWriter(hw)
		dir := webRoot + "/" + site.Domain
		repairSiteTmp(env, site)
		if err := streamSiteTree(ctx, sr, site, gz, true); err != nil {
			_ = out.Close()
			if hw.err != nil {
				return fail(hw.err.Message)
			}
			var e *Error
			if errors.As(err, &e) {
				return fail(e.Message)
			}
			return fail("the site's files could not be packed")
		}
		if err := gz.Close(); err != nil {
			_ = out.Close()
			return fail("the site's files could not be packed")
		}
		if err := out.Close(); err != nil || hw.n > maxPackBytes {
			return fail("the site is too large to move this way (limit 1 GiB compressed)")
		}
		meta.Files, meta.FilesSH = hw.n, hex.EncodeToString(hw.h.Sum(nil))
		// WordPress: its database.
		b, cfgErr := readBounded(env, dir+"/public/wp-config.php", smallSiteFile)
		if errors.Is(cfgErr, ErrTooBig) {
			return fail("wp-config.php is not in the form JosJis writes; move this site by hand")
		}
		if cfgErr == nil {
			m := regexp.MustCompile(`define\(\s*'DB_NAME'\s*,\s*'([^']*)'`).FindSubmatch(b)
			if m == nil {
				return fail("wp-config.php is not in the form JosJis writes; move this site by hand")
			}
			name := string(m[1])
			if name != wpDBName(site.Domain) {
				return fail("this WordPress site uses a database JosJis did not create; move it by hand")
			}
			if _, ok := installedPackages(ctx, env)["mariadb-server"]; !ok {
				return fail("install MariaDB first: this WordPress site has a database")
			}
			dp, _ := transferPath(id, "db")
			dout, err := env.Files.Create(dp, 0o600)
			if err != nil {
				return fail("the pack could not be created")
			}
			dh := &hashWriter{w: dout, h: sha256.New(), limit: maxPackBytes, dir: transferDir}
			dgz := gzip.NewWriter(dh)
			if err := sr.RunStream(ctx, mariadbDump, dgz, "--single-transaction", "--quick", "--routines", "--databases", name); err != nil {
				_ = dout.Close()
				return fail("the database could not be dumped")
			}
			if err := dgz.Close(); err != nil {
				_ = dout.Close()
				return fail("the database could not be dumped")
			}
			if err := dout.Close(); err != nil || dh.n > maxPackBytes {
				return fail("the database is too large to move this way")
			}
			meta.DB, meta.DBSize, meta.DBSH = name, dh.n, hex.EncodeToString(dh.h.Sum(nil))
		}
		mb, _ := json.Marshal(meta)
		mp, _ := transferPath(id, "meta")
		if err := env.Files.WriteAtomic(mp, mb, 0o600); err != nil {
			return fail("the pack could not be finished")
		}
		return map[string]any{"id": id, "meta": meta}, nil
	},
}

// TransferRead returns a piece of a part of a pack this server made.
var TransferRead = &Def{
	Name: "transfer.read", MinRole: RoleAdmin, Timeout: 30 * time.Second, Target: transferTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p transferParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if p.Domain != "" || p.Data != "" || p.Offset < 0 || p.Length < 1 || p.Length > maxChunkBytes {
			return nil, invalid("the request is not valid")
		}
		path, err := transferPath(p.ID, p.Part)
		if err != nil {
			return nil, err
		}
		b, err := env.Files.ReadChunk(path, p.Offset, p.Length)
		if err != nil {
			return nil, invalid("no such part")
		}
		return map[string]any{"data": base64.StdEncoding.EncodeToString(b), "eof": len(b) < p.Length}, nil
	},
}

// TransferWrite appends a piece to a part, strictly in order.
var TransferWrite = &Def{
	Name: "transfer.write", MinRole: RoleAdmin, Timeout: 30 * time.Second, Target: transferTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p transferParams
		if err := DecodeLimit(raw, &p, fileParamsLimit); err != nil {
			return nil, err
		}
		if p.Domain != "" || p.Length != 0 || p.Offset < 0 || p.Offset+maxChunkBytes > maxPackBytes+maxChunkBytes {
			return nil, invalid("the request is not valid")
		}
		path, err := transferPath(p.ID, p.Part)
		if err != nil {
			return nil, err
		}
		data, derr := base64.StdEncoding.DecodeString(p.Data)
		if derr != nil || len(data) > maxChunkBytes {
			return nil, invalid("the piece is damaged or too large")
		}
		if p.Offset == 0 {
			if err := env.Files.MkdirAll(transferDir, 0o700); err != nil {
				return nil, &Error{Code: CodeFailed, Message: "the transfer folder could not be created"}
			}
			if err := admitPack(env, transferDir, p.ID); err != nil {
				return nil, err
			}
			_ = env.Files.Remove(path)
		}
		if err := packRoom(transferDir, int64(len(data))); err != nil {
			return nil, err
		}
		if err := env.Files.Append(path, data, p.Offset); err != nil {
			return nil, invalid("pieces must arrive in order")
		}
		return map[string]any{"size": p.Offset + int64(len(data))}, nil
	},
}

// TransferDiscard removes a pack.
var TransferDiscard = &Def{
	Name: "transfer.discard", MinRole: RoleAdmin, Timeout: 30 * time.Second, Target: transferTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p transferParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if !transferIDRe.MatchString(p.ID) || p.Domain != "" || p.Part != "" || p.Data != "" || p.Offset != 0 || p.Length != 0 {
			return nil, invalid("give only the transfer id")
		}
		discardTransfer(env, p.ID)
		return map[string]string{"result": "discarded"}, nil
	},
}

func sha256File(env *Env, path string) (string, int64, error) {
	r, err := env.Files.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer r.Close()
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(r, maxPackBytes+1))
	return hex.EncodeToString(h.Sum(nil)), n, err
}

// TransferImport builds a site from a received pack.
var TransferImport = &Def{
	Name: "transfer.import", MinRole: RoleAdmin, Sensitive: true, Timeout: 40 * time.Minute, Target: transferTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p transferParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if !transferIDRe.MatchString(p.ID) || validate.Domain(p.Domain) != nil || p.Part != "" || p.Data != "" || p.Offset != 0 || p.Length != 0 {
			return nil, invalid("give the transfer id and the site's domain")
		}
		defer discardTransfer(env, p.ID)
		pr, ok := env.Run.(PipeRunner)
		if !ok {
			return nil, &Error{Code: CodeFailed, Message: "importing is not available here"}
		}
		mp, _ := transferPath(p.ID, "meta")
		mb, err := readBounded(env, mp, 1<<20)
		if err != nil {
			return nil, invalid("that transfer has not arrived")
		}
		var meta transferMeta
		if json.Unmarshal(mb, &meta) != nil || meta.Domain != p.Domain || validate.Domain(meta.Domain) != nil || (meta.Kind != "php" && meta.Kind != "static") {
			return nil, invalid("the transfer does not match this site")
		}
		// What arrived must be exactly what was packed.
		fp, _ := transferPath(p.ID, "files")
		if sum, n, err := sha256File(env, fp); err != nil || sum != meta.FilesSH || n != meta.Files {
			return nil, &Error{Code: CodeFailed, Message: "the files did not arrive intact; nothing was changed"}
		}
		dp, _ := transferPath(p.ID, "db")
		if meta.DB != "" {
			if sum, n, err := sha256File(env, dp); err != nil || sum != meta.DBSH || n != meta.DBSize {
				return nil, &Error{Code: CodeFailed, Message: "the database did not arrive intact; nothing was changed"}
			}
			if meta.DB != wpDBName(meta.Domain) {
				return nil, invalid("the transfer names a database this site does not use")
			}
			if _, ok := installedPackages(ctx, env)["mariadb-server"]; !ok {
				return nil, invalid("install MariaDB first")
			}
		}
		// The site must not exist here: a transfer never overwrites.
		sitesMu.Lock()
		cur, _ := loadSites(env)
		sitesMu.Unlock()
		for _, s := range cur {
			if s.Domain == meta.Domain {
				return nil, invalid("a site with that name already exists on this server")
			}
		}
		backupMu.Lock()
		defer backupMu.Unlock()
		add, _ := json.Marshal(map[string]any{"domain": meta.Domain, "kind": meta.Kind})
		if _, err := SiteAdd.Run(ctx, env, add); err != nil {
			return nil, err
		}
		undo := func() {
			rm, _ := json.Marshal(map[string]string{"domain": meta.Domain})
			_, _ = SiteRemove.Run(ctx, env, rm)
		}
		site, err := siteByDomain(env, meta.Domain)
		if err != nil {
			undo()
			return nil, err
		}
		in, err := env.Files.Open(fp)
		if err != nil {
			undo()
			return nil, &Error{Code: CodeFailed, Message: "the files could not be read"}
		}
		gz, err := gzip.NewReader(in)
		if err != nil {
			in.Close()
			undo()
			return nil, &Error{Code: CodeFailed, Message: "the files are damaged"}
		}
		_, err = restoreSiteTree(ctx, env, pr, site, gz, false)
		in.Close()
		if err != nil {
			undo()
			return nil, err
		}
		result := map[string]any{"domain": meta.Domain, "kind": meta.Kind}
		if meta.DB != "" {
			pass, err := createDatabase(ctx, env, "mariadb", meta.DB)
			if err != nil {
				undo()
				return nil, err
			}
			din, err := env.Files.Open(dp)
			if err != nil {
				undo()
				return nil, &Error{Code: CodeFailed, Message: "the database could not be read"}
			}
			dgz, err := gzip.NewReader(din)
			if err != nil {
				din.Close()
				undo()
				return nil, &Error{Code: CodeFailed, Message: "the database is damaged"}
			}
			// The dump comes from the other server, so it is loaded as the new
			// database's own user, which can reach nothing else (dbimport.go).
			err = importDump(ctx, env, pr, "mariadb", meta.DB, dgz, pass)
			din.Close()
			if err != nil {
				undo()
				return nil, dumpError(err, "the database could not be imported; the new site was removed")
			}
			// The database here has its own password; the copied wp-config.php must use it.
			cfgPath := webRoot + "/" + meta.Domain + "/public/wp-config.php"
			cfg, err := readBounded(env, cfgPath, smallSiteFile)
			if err != nil {
				undo()
				return nil, &Error{Code: CodeFailed, Message: "wp-config.php could not be read"}
			}
			re := wpDefineRe("DB_PASSWORD")
			if !re.Match(cfg) {
				undo()
				return nil, invalid("wp-config.php is not in the form JosJis writes")
			}
			fixed := re.ReplaceAllString(string(cfg), "${1}"+pass+"${2}")
			if err := env.Files.WriteAtomic(cfgPath, []byte(fixed), 0o640); err != nil {
				undo()
				return nil, &Error{Code: CodeFailed, Message: "wp-config.php could not be updated"}
			}
			if err := applyCodeMode(ctx, env, site, site.ReadOnlyCode); err != nil {
				return nil, err
			}
			result["database"] = meta.DB
		}
		return result, nil
	},
}

func siteByDomain(env *Env, domain string) (Site, error) {
	sitesMu.Lock()
	defer sitesMu.Unlock()
	list, err := loadSites(env)
	if err != nil {
		return Site{}, &Error{Code: CodeFailed, Message: "the site list could not be read"}
	}
	for _, s := range list {
		if s.Domain == domain {
			return s, nil
		}
	}
	return Site{}, errors.New(fmt.Sprint("no such site ", strings.TrimSpace(domain)))
}
