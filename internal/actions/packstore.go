package actions

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"sort"
	"strings"
	"time"

	"josjis/internal/validate"
)

// The two pack stores (site sync: /var/backups/josjis/sitesync, transfers:
// /var/backups/josjis/transfer) hold packs on their way between two agents. A
// pack that is never received or discarded (the panel stopped, the other
// server went away) would stay for ever, and a caller that keeps writing new
// ones could fill the disk. So:
//
//   - at most packMaxWaiting packs wait in a store at once; a new one is refused
//     until one is received, discarded or swept;
//   - a pack nobody touched for packMaxAge is swept whenever a new one starts;
//   - every write keeps packFreeReserve free on the disk, and a pack being made
//     stops at maxPackBytes instead of after it.

const (
	packMaxWaiting  = 6
	packMaxAge      = 24 * time.Hour
	packFreeReserve = int64(1) << 30
)

// packModTime reports when a pack's part was last written; tests replace it.
var packModTime = func(path string) (time.Time, error) {
	st, err := os.Stat(path)
	if err != nil {
		return time.Time{}, err
	}
	return st.ModTime(), nil
}

// packParts lists the waiting packs of a store: id -> its files.
func packParts(env *Env, dir string) map[string][]string {
	names, _ := env.Files.ReadDir(dir)
	out := map[string][]string{}
	for _, n := range names {
		id, _, ok := strings.Cut(n, ".")
		if ok && transferIDRe.MatchString(id) {
			out[id] = append(out[id], dir+"/"+n)
		}
	}
	return out
}

// sweepPacks removes the packs of a store that nobody wrote for packMaxAge.
func sweepPacks(env *Env, dir string) int {
	now := syncNow(env)
	removed := 0
	for _, parts := range packParts(env, dir) {
		newest := time.Time{}
		for _, p := range parts {
			if t, err := packModTime(p); err == nil && t.After(newest) {
				newest = t
			}
		}
		if newest.IsZero() || now.Sub(newest) < packMaxAge {
			continue
		}
		for _, p := range parts {
			_ = env.Files.Remove(p)
		}
		removed++
	}
	return removed
}

// admitPack lets a new pack (id) into a store: old packs are swept first, and
// the store must have room for one more.
func admitPack(env *Env, dir, id string) error {
	sweepPacks(env, dir)
	parts := packParts(env, dir)
	if _, ok := parts[id]; ok {
		return nil
	}
	if len(parts) >= packMaxWaiting {
		return invalid("%d packs are already waiting on this server; let them finish or discard them (packs nobody touches for a day are removed)", len(parts))
	}
	return nil
}

// packRoom refuses a write of n bytes that would leave less than
// packFreeReserve free.
func packRoom(dir string, n int64) error {
	free, err := syncFree(dir)
	if err != nil {
		return nil // the write itself will fail if the disk is full
	}
	if int64(free) < n+packFreeReserve {
		return &Error{Code: CodeFailed, Message: "there is not enough free disk space for the pack (1 GiB is always kept free)"}
	}
	return nil
}

var errPackTooBig = errors.New("the pack is larger than 1 GiB")

// ---- which domains a sync target takes --------------------------------------

// syncAcceptPath lists the domains this server takes site copies of. An
// administrator adds a domain (sitesync.accept, fresh code) when a sync to this
// server is set up; sitesync.drop removes it. A domain that already has a copy
// here (made before the list existed) is still taken.
const syncAcceptPath = "/var/lib/josjis-agent/sitesync-accept.json"

const syncMaxAccepted = 200

func loadSyncAccepted(env *Env) map[string]bool {
	out := map[string]bool{}
	b, err := env.Files.ReadFile(syncAcceptPath)
	if err != nil {
		return out
	}
	var l []string
	if json.Unmarshal(b, &l) != nil {
		return out
	}
	for _, d := range l {
		if validate.Domain(d) == nil {
			out[d] = true
		}
	}
	return out
}

func saveSyncAccepted(env *Env, m map[string]bool) error {
	l := make([]string, 0, len(m))
	for d := range m {
		l = append(l, d)
	}
	sort.Strings(l)
	b, _ := json.Marshal(l)
	if err := env.Files.MkdirAll("/var/lib/josjis-agent", 0o700); err != nil {
		return err
	}
	return env.Files.WriteAtomic(syncAcceptPath, b, 0o600)
}

// syncAccepts says whether this server takes copies of domain.
func syncAccepts(env *Env, domain string) bool {
	if loadSyncAccepted(env)[domain] {
		return true
	}
	_, err := os.Lstat(syncDomainDir(domain) + "/current")
	return err == nil
}

// SiteSyncAccept tells this server to take copies of one site from another.
var SiteSyncAccept = &Def{
	Name: "sitesync.accept", MinRole: RoleAdmin, Sensitive: true, Timeout: 20 * time.Second, Target: syncTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p syncParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if validate.Domain(p.Domain) != nil || p.ID != "" || p.Part != "" || p.Data != "" || p.Offset != 0 || p.Length != 0 || p.Uploads {
			return nil, invalid("give only the site's domain")
		}
		syncMu.Lock()
		defer syncMu.Unlock()
		m := loadSyncAccepted(env)
		if !m[p.Domain] && len(m) >= syncMaxAccepted {
			return nil, invalid("this server already takes copies of %d sites", len(m))
		}
		m[p.Domain] = true
		if err := saveSyncAccepted(env, m); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the list of accepted sites could not be written"}
		}
		return map[string]string{"domain": p.Domain, "result": "accepted"}, nil
	},
}

func init() {
	RegisterDefs(SiteSyncAccept)
	permissionDocs["sitesync.accept"] = permissionInfo{EffectChange, "Lets this server take copies of one site from another server (site file sync). Copies of other sites are refused; deleting a site's copy takes it off the list again."}
}
