package actions

import (
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
)

// Swap file, time zone and host name. Each one is a fixed program with a
// validated value, run as root in a throwaway unit; files under /etc are
// replaced atomically through replaceFile.

func init() {
	RegisterDefs(SysStatus, SysSwapSet, SysTimezoneSet, SysHostnameSet)
	for k, v := range map[string]permissionInfo{
		"sys.status":       {EffectRead, "Reads the host name, the time zone and the names of the time zones this system knows, the swap in use, and the free space on /."},
		"sys.swap.set":     {EffectChange, "Makes, resizes or removes the swap file /swapfile-josjis (a size from a fixed list, only with enough free disk) and its marked line in /etc/fstab. Refuses when the server has swap Josjis did not make."},
		"sys.timezone.set": {EffectChange, "Sets the system time zone to one of the zones under /usr/share/zoneinfo, with timedatectl."},
		"sys.hostname.set": {EffectChange, "Sets the host name with hostnamectl and, when its layout is the usual one, the 127.0.1.1 line of /etc/hosts."},
	} {
		permissionDocs[k] = v
	}
}

const (
	swapPath     = "/swapfile-josjis"
	swapMarker   = "# Swap file made by Josjis (Server page). Remove it there, not here."
	swapLine     = swapPath + " none swap sw 0 0"
	fstabPath    = "/etc/fstab"
	hostnamePath = "/etc/hostname"
	hostsPath    = "/etc/hosts"
	zoneinfoDir  = "/usr/share/zoneinfo"
	fallocateBin = "/usr/bin/fallocate"
	chmodBin     = "/usr/bin/chmod"
	mkswapBin    = "/usr/sbin/mkswap"
	swaponBin    = "/usr/sbin/swapon"
	swapoffBin   = "/usr/sbin/swapoff"
	timedatectl  = "/usr/bin/timedatectl"
	hostnamectl  = "/usr/bin/hostnamectl"
	mib          = 1 << 20
	gib          = 1 << 30
)

// swapSizes are the only sizes, in MB, a swap file may have.
var swapSizes = []int{256, 512, 1024, 2048, 4096, 8192}

// The following reach the real system; tests replace them.
var (
	// rootSpace reports the bytes free for root's use and the size of /.
	rootSpace = func() (avail, total uint64, err error) {
		var st syscall.Statfs_t
		if err := syscall.Statfs("/", &st); err != nil {
			return 0, 0, err
		}
		return st.Bfree * uint64(st.Bsize), st.Blocks * uint64(st.Bsize), nil
	}
	// swapFileSize is the size of /swapfile-josjis, or -1 when there is none.
	swapFileSize = func() int64 {
		st, err := os.Lstat(swapPath)
		if err != nil || !st.Mode().IsRegular() {
			return -1
		}
		return st.Size()
	}
	listZones = func() ([]string, error) {
		var out []string
		err := filepath.WalkDir(zoneinfoDir, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			rel := strings.TrimPrefix(p, zoneinfoDir+"/")
			if d.IsDir() {
				if p != zoneinfoDir && !zoneAreas[strings.SplitN(rel, "/", 2)[0]] {
					return filepath.SkipDir
				}
				return nil
			}
			if zoneRe.MatchString(rel) && len(out) < 2000 {
				out = append(out, rel)
			}
			return nil
		})
		sort.Strings(out)
		return out, err
	}
	// zoneIsTZif checks that a zone file is a compiled time zone.
	zoneIsTZif = func(name string) bool {
		f, err := os.OpenFile(filepath.Join(zoneinfoDir, name), os.O_RDONLY|syscall.O_NONBLOCK, 0)
		if err != nil {
			return false
		}
		defer f.Close()
		if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
			return false
		}
		var b [4]byte
		_, err = f.Read(b[:])
		return err == nil && string(b[:]) == "TZif"
	}
	localtimeLink = func() (string, error) { return os.Readlink("/etc/localtime") }
)

// zoneAreas are the only folders a time zone name may start with; UTC is the
// one name allowed without a folder.
var zoneAreas = map[string]bool{"Africa": true, "America": true, "Antarctica": true, "Arctic": true, "Asia": true, "Atlantic": true, "Australia": true, "Europe": true, "Indian": true, "Pacific": true, "Etc": true}

var zoneRe = regexp.MustCompile(`^(?:UTC|(?:Africa|America|Antarctica|Arctic|Asia|Atlantic|Australia|Europe|Indian|Pacific|Etc)(?:/[A-Za-z0-9_+-]{1,30}){1,2})$`)

// ValidTimezone checks the shape of a zone name; whether it exists is checked separately.
func ValidTimezone(s string) bool { return len(s) <= 64 && zoneRe.MatchString(s) }

func currentTimezone() string {
	t, err := localtimeLink()
	if err != nil {
		return ""
	}
	if i := strings.LastIndex(t, "zoneinfo/"); i >= 0 {
		t = t[i+len("zoneinfo/"):]
	}
	if !ValidTimezone(t) {
		return ""
	}
	return t
}

var hostLabelRe = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)

// ValidHostname follows RFC 1123: labels of letters, digits and inner hyphens,
// lower case, at most 63 characters in all (the kernel's limit is 64), and not
// all digits, so it can never be read as an address.
func ValidHostname(s string) bool {
	if s == "" || len(s) > 63 || s == "localhost" {
		return false
	}
	digits := true
	for _, l := range strings.Split(s, ".") {
		if !hostLabelRe.MatchString(l) {
			return false
		}
		if strings.Trim(l, "0123456789") != "" {
			digits = false
		}
	}
	return !digits
}

func currentHostname(env *Env) string {
	if b, err := env.Proc.ReadFile(hostnamePath); err == nil {
		if h := bytesTrim(b); ValidHostname(h) {
			return h
		}
	}
	return ""
}

// ---- Swap ------------------------------------------------------------------

type swapEntry struct {
	Name   string `json:"name"`
	Type   string `json:"type"`
	SizeKB int64  `json:"size_kb"`
	UsedKB int64  `json:"used_kb"`
}

var safeNameRe = regexp.MustCompile(`^[A-Za-z0-9/._\\-]{1,200}$`)

func parseSwaps(b []byte) []swapEntry {
	var out []swapEntry
	for i, l := range strings.Split(string(b), "\n") {
		f := strings.Fields(l)
		if i == 0 || len(f) < 4 {
			continue
		}
		size, err1 := strconv.ParseInt(f[2], 10, 64)
		used, err2 := strconv.ParseInt(f[3], 10, 64)
		if err1 != nil || err2 != nil {
			continue
		}
		name := f[0]
		if !safeNameRe.MatchString(name) {
			name = "(unusual name)"
		}
		out = append(out, swapEntry{Name: name, Type: f[1], SizeKB: size, UsedKB: used})
		if len(out) >= 32 {
			break
		}
	}
	return out
}

// fstabSwaps reports whether fstab has our line and lists the other swap lines.
func fstabSwaps(fstab string) (ours bool, others []string) {
	for _, l := range strings.Split(fstab, "\n") {
		t := strings.TrimSpace(l)
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		f := strings.Fields(t)
		if len(f) >= 3 && f[2] == "swap" {
			if f[0] == swapPath {
				ours = true
			} else if safeNameRe.MatchString(f[0]) {
				others = append(others, f[0])
			} else {
				others = append(others, "(unusual name)")
			}
		}
	}
	return ours, others
}

// fstabWithSwap adds our marked line; the rest of the file is kept byte for byte.
func fstabWithSwap(fstab string) string {
	if ours, _ := fstabSwaps(fstab); ours {
		return fstab
	}
	if fstab != "" && !strings.HasSuffix(fstab, "\n") {
		fstab += "\n"
	}
	return fstab + swapMarker + "\n" + swapLine + "\n"
}

// fstabWithoutSwap removes our line and our marker, and nothing else.
func fstabWithoutSwap(fstab string) string {
	lines := strings.SplitAfter(fstab, "\n")
	var b strings.Builder
	for _, l := range lines {
		t := strings.TrimSpace(l)
		if t == swapMarker {
			continue
		}
		if f := strings.Fields(t); len(f) >= 3 && f[0] == swapPath && f[2] == "swap" {
			continue
		}
		b.WriteString(l)
	}
	return b.String()
}

// readFstab reads /etc/fstab; it must be read in full before it may be rewritten.
func readFstab(env *Env) (string, error) {
	b, err := env.Proc.ReadFile(fstabPath)
	if err != nil {
		return "", err
	}
	if !utf8.Valid(b) || strings.ContainsRune(string(b), 0) {
		return "", invalid("/etc/fstab has unexpected content; it was not changed")
	}
	return string(b), nil
}

type swapState struct {
	Entries []swapEntry
	Ours    *swapEntry
	Foreign []string
	OursMB  int
	InFstab bool
}

func readSwapState(env *Env, fstab string) (swapState, error) {
	b, err := env.Proc.ReadFile("/proc/swaps")
	if err != nil {
		return swapState{}, err
	}
	st := swapState{Entries: parseSwaps(b)}
	for i := range st.Entries {
		e := st.Entries[i]
		if e.Name == swapPath {
			st.Ours = &st.Entries[i]
			st.OursMB = int(e.SizeKB / 1024)
		} else {
			st.Foreign = append(st.Foreign, e.Name)
		}
	}
	inFstab, others := fstabSwaps(fstab)
	st.InFstab = inFstab
	for _, o := range others {
		dup := false
		for _, f := range st.Foreign {
			dup = dup || f == o
		}
		if !dup {
			st.Foreign = append(st.Foreign, o)
		}
	}
	return st, nil
}

func validSwapSize(mb int) bool {
	for _, s := range swapSizes {
		if s == mb {
			return true
		}
	}
	return false
}

// swapMargin is what must stay free on / after the swap file is made.
func swapMargin(total uint64) uint64 {
	if m := total / 10; m > gib {
		return m
	}
	return gib
}

type swapParams struct {
	SizeMB *int `json:"size_mb"`
}

func removeSwap(ctx context.Context, env *Env, active bool, fstab string) error {
	if active {
		if _, err := rootRun(ctx, env, 600, swapoffBin, "--", swapPath); err != nil {
			return &Error{Code: CodeFailed, Message: "the swap file could not be turned off; the memory it holds may not fit in RAM right now"}
		}
	}
	if next := fstabWithoutSwap(fstab); next != fstab {
		if err := replaceFile(ctx, env, "fstab", fstabPath, []byte(next), "0644"); err != nil {
			return &Error{Code: CodeFailed, Message: "/etc/fstab could not be updated"}
		}
	}
	if _, err := rootRun(ctx, env, 120, rmBin, "-f", "--", swapPath); err != nil {
		return &Error{Code: CodeFailed, Message: "the swap file could not be deleted"}
	}
	return nil
}

// SysSwapSet makes, resizes or removes the swap file. size_mb 0 removes it.
var SysSwapSet = &Def{
	Name: "sys.swap.set", MinRole: RoleAdmin, Sensitive: true, Timeout: 20 * time.Minute,
	Target: func(raw json.RawMessage) string {
		var p swapParams
		if json.Unmarshal(raw, &p) != nil || p.SizeMB == nil || (*p.SizeMB != 0 && !validSwapSize(*p.SizeMB)) {
			return "invalid"
		}
		return strconv.Itoa(*p.SizeMB) + " MB"
	},
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p swapParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if p.SizeMB == nil || (*p.SizeMB != 0 && !validSwapSize(*p.SizeMB)) {
			return nil, invalid("the size must be one of 256, 512, 1024, 2048, 4096 or 8192 MB, or 0 to remove the swap file")
		}
		size := *p.SizeMB
		fstab, err := readFstab(env)
		if err != nil {
			if ae, ok := err.(*Error); ok {
				return nil, ae
			}
			return nil, &Error{Code: CodeFailed, Message: "/etc/fstab could not be read; nothing was changed"}
		}
		st, err := readSwapState(env, fstab)
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the swap in use could not be read; nothing was changed"}
		}
		installMu.Lock()
		defer installMu.Unlock()
		fileBytes := swapFileSize()
		if size == 0 {
			if st.Ours == nil && !st.InFstab && fileBytes < 0 {
				return map[string]any{"size_mb": 0, "result": "unchanged"}, nil
			}
			if err := removeSwap(ctx, env, st.Ours != nil, fstab); err != nil {
				return nil, err
			}
			return map[string]any{"size_mb": 0, "result": "removed"}, nil
		}
		if len(st.Foreign) > 0 {
			return nil, invalid("this server already has swap that Josjis did not make (%s); change it outside the panel", strings.Join(st.Foreign, ", "))
		}
		// /proc/swaps counts the size less one page of header.
		if st.Ours != nil && st.InFstab && fileBytes == int64(size)*mib {
			return map[string]any{"size_mb": size, "result": "unchanged"}, nil
		}
		avail, total, err := rootSpace()
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the free disk space could not be read"}
		}
		if fileBytes > 0 {
			avail += uint64(fileBytes)
		}
		need := uint64(size)*mib + swapMargin(total)
		if avail < need {
			return nil, invalid("not enough free disk space: a %d MB swap file needs %d MB free, so that %d MB stay free afterwards, and %d MB are free", size, need/mib, swapMargin(total)/mib, avail/mib)
		}
		if st.Ours != nil || fileBytes >= 0 || st.InFstab {
			if err := removeSwap(ctx, env, st.Ours != nil, fstab); err != nil {
				return nil, err
			}
			fstab = fstabWithoutSwap(fstab)
		}
		undo := func(active bool) {
			if active {
				_, _ = rootRun(ctx, env, 600, swapoffBin, "--", swapPath)
			}
			_, _ = rootRun(ctx, env, 120, rmBin, "-f", "--", swapPath)
		}
		fail := func(active bool, msg string) (any, error) {
			undo(active)
			return nil, &Error{Code: CodeFailed, Message: msg}
		}
		if _, err := rootRun(ctx, env, 600, fallocateBin, "-l", strconv.FormatInt(int64(size)*mib, 10), "--", swapPath); err != nil {
			return fail(false, "the swap file could not be made (the file system may not support it)")
		}
		if _, err := rootRun(ctx, env, 60, chmodBin, "0600", "--", swapPath); err != nil {
			return fail(false, "the swap file could not be protected")
		}
		if _, err := rootRun(ctx, env, 120, mkswapBin, "--", swapPath); err != nil {
			return fail(false, "the swap file could not be prepared")
		}
		if _, err := rootRun(ctx, env, 120, swaponBin, "--", swapPath); err != nil {
			return fail(false, "the swap file could not be turned on")
		}
		if err := replaceFile(ctx, env, "fstab", fstabPath, []byte(fstabWithSwap(fstab)), "0644"); err != nil {
			return fail(true, "/etc/fstab could not be updated, so the swap file was removed again")
		}
		return map[string]any{"size_mb": size, "result": "set"}, nil
	},
}

// ---- Status --------------------------------------------------------------------

// SysStatus reads host name, time zone and swap.
var SysStatus = &Def{
	Name: "sys.status", MinRole: RoleOperator, Timeout: 15 * time.Second,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var none struct{}
		if err := Decode(raw, &none); err != nil {
			return nil, err
		}
		out := map[string]any{"hostname": currentHostname(env), "timezone": currentTimezone(), "swap_sizes": swapSizes}
		zones, _ := listZones()
		if zones == nil {
			zones = []string{}
		}
		out["timezones"] = zones
		fstab, ferr := readFstab(env)
		if st, err := readSwapState(env, fstab); err == nil {
			if st.Entries == nil {
				st.Entries = []swapEntry{}
			}
			if st.Foreign == nil {
				st.Foreign = []string{}
			}
			out["swap"] = map[string]any{"entries": st.Entries, "ours_mb": st.OursMB, "ours": st.Ours != nil, "in_fstab": st.InFstab, "foreign": st.Foreign, "fstab_readable": ferr == nil}
		}
		if avail, total, err := rootSpace(); err == nil {
			out["disk_free"], out["disk_total"] = avail, total
			out["swap_margin"] = swapMargin(total)
		}
		return out, nil
	},
}

// ---- Time zone -------------------------------------------------------------------

type timezoneParams struct {
	Timezone string `json:"timezone"`
}

// SysTimezoneSet sets the system time zone.
var SysTimezoneSet = &Def{
	Name: "sys.timezone.set", MinRole: RoleAdmin, Sensitive: true, Timeout: time.Minute,
	Target: func(raw json.RawMessage) string {
		var p timezoneParams
		if json.Unmarshal(raw, &p) != nil || !ValidTimezone(p.Timezone) {
			return "invalid"
		}
		return p.Timezone
	},
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p timezoneParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if !ValidTimezone(p.Timezone) {
			return nil, invalid("unknown time zone")
		}
		zones, err := listZones()
		if err != nil && len(zones) == 0 {
			return nil, &Error{Code: CodeFailed, Message: "the time zones of this system could not be read"}
		}
		i := sort.SearchStrings(zones, p.Timezone)
		if i >= len(zones) || zones[i] != p.Timezone || !zoneIsTZif(p.Timezone) {
			return nil, invalid("unknown time zone")
		}
		if _, err := rootRun(ctx, env, 30, timedatectl, "set-timezone", "--", p.Timezone); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the time zone could not be set"}
		}
		return map[string]any{"timezone": p.Timezone}, nil
	},
}

// ---- Host name -------------------------------------------------------------------

type hostnameParams struct {
	Hostname string `json:"hostname"`
}

// fixHosts renames the host on the 127.0.1.1 line of /etc/hosts, the way the
// Debian installer writes it ("127.0.1.1 name.domain name" or "127.0.1.1 name").
// It changes the file only when there is exactly one such line and every name
// on it is the old name or starts with it as its first label; otherwise it
// reports false and the file is left as it is. With no such line, one is added.
func fixHosts(hosts, old, name string) (string, bool) {
	if !ValidHostname(name) {
		return hosts, false
	}
	lines := strings.SplitAfter(hosts, "\n")
	idx := -1
	for i, l := range lines {
		f := strings.Fields(l)
		if len(f) > 0 && f[0] == "127.0.1.1" {
			if idx >= 0 {
				return hosts, false
			}
			idx = i
		}
	}
	if idx < 0 {
		if hosts != "" && !strings.HasSuffix(hosts, "\n") {
			hosts += "\n"
		}
		return hosts + "127.0.1.1\t" + name + "\n", true
	}
	if old == "" {
		return hosts, false
	}
	oldShort := strings.SplitN(old, ".", 2)[0]
	newShort := strings.SplitN(name, ".", 2)[0]
	body, comment, _ := strings.Cut(strings.TrimRight(lines[idx], "\n"), "#")
	f := strings.Fields(body)
	if len(f) < 2 {
		return hosts, false
	}
	out := []string{"127.0.1.1"}
	for _, n := range f[1:] {
		switch {
		case n == old:
			out = append(out, name)
		case n == oldShort:
			out = append(out, newShort)
		case strings.HasPrefix(n, oldShort+".") && ValidHostname(newShort+n[len(oldShort):]):
			out = append(out, newShort+n[len(oldShort):])
		default:
			return hosts, false
		}
	}
	// A full name given by the operator replaces whatever domain the line had.
	if strings.Contains(name, ".") {
		out = []string{"127.0.1.1", name}
		if newShort != name {
			out = append(out, newShort)
		}
	}
	line := out[0] + "\t" + strings.Join(out[1:], " ")
	if comment != "" {
		line += " #" + comment
	}
	if strings.HasSuffix(lines[idx], "\n") {
		line += "\n"
	}
	lines[idx] = line
	return strings.Join(lines, ""), true
}

// SysHostnameSet sets the host name.
var SysHostnameSet = &Def{
	Name: "sys.hostname.set", MinRole: RoleAdmin, Sensitive: true, Timeout: time.Minute,
	Target: func(raw json.RawMessage) string {
		var p hostnameParams
		if json.Unmarshal(raw, &p) != nil || !ValidHostname(p.Hostname) {
			return "invalid"
		}
		return p.Hostname
	},
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p hostnameParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if !ValidHostname(p.Hostname) {
			return nil, invalid("a host name is lower-case letters, digits and hyphens, in labels separated by dots, at most 63 characters")
		}
		old := currentHostname(env)
		if _, err := rootRun(ctx, env, 30, hostnamectl, "set-hostname", "--", p.Hostname); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the host name could not be set"}
		}
		res := map[string]any{"hostname": p.Hostname, "hosts_updated": false}
		b, err := env.Proc.ReadFile(hostsPath)
		if err != nil || !utf8.Valid(b) || strings.ContainsRune(string(b), 0) {
			res["hosts_note"] = "/etc/hosts could not be read and was not changed"
			return res, nil
		}
		next, ok := fixHosts(string(b), old, p.Hostname)
		if !ok {
			res["hosts_note"] = "/etc/hosts has an unusual 127.0.1.1 line and was not changed; check it by hand"
			return res, nil
		}
		if next != string(b) {
			if err := replaceFile(ctx, env, "hosts", hostsPath, []byte(next), "0644"); err != nil {
				res["hosts_note"] = "/etc/hosts could not be updated"
				return res, nil
			}
			res["hosts_updated"] = true
		}
		return res, nil
	},
}
