package actions

import (
	"context"
	"os/user"
	"regexp"
	"strconv"
	"strings"

	"josjis/internal/validate"
)

// What a removed site leaves on the server, deleted only when the person asks
// for it (site.remove with delete_files): its folder in /var/www, the folders
// set aside for it there (quarantine copies of incident restores, the old and
// failed trees of pushes, an unfinished restore or staging copy), its system
// user and group, its web server logs and its Nginx page cache. Backups and
// databases are never deleted with a site.
//
// Every part is found from the validated domain alone, by exact name; nothing
// a site wrote decides what is deleted. The site's own folder is deleted by
// file descriptor (safetree.go): no link inside it is ever followed, and a
// link swapped in while the walk runs is removed as a link. A site folder that
// is itself a link is refused.

const (
	findBin     = "/usr/bin/find"
	groupdelBin = "/usr/sbin/groupdel"
	// minSiteUID: site users are system users (useradd --system); a lower ID
	// is never one of them.
	minSiteUID = 100
)

// logBase is where the web servers' log folders are; a variable for tests.
var logBase = "/var/log"

const stampRe = `[0-9]{8}-[0-9]{6}`

// leftoverRe matches the names of the folders in /var/www that were set aside
// for domain. Each form starts with its own fixed word and the time stamps
// have a fixed length, so no other domain's folder can match.
func leftoverRe(domain string) *regexp.Regexp {
	d := regexp.QuoteMeta(domain)
	return regexp.MustCompile(`^\.(?:quarantine-` + d + `-` + stampRe +
		`|push-(?:old|failed|undone)-` + d + `-` + stampRe +
		`|push-prev-` + d + `|restore-` + d + `|stage-` + d + `)$`)
}

// siteLogRe matches, as a whole path, the log files of domain written by
// Nginx, Apache (both rotated by logrotate: .1, .2.gz) and Caddy (rotated by
// Caddy itself: name-2006-01-02T15-04-05.000.log, maybe .gz). It is written
// for find's posix-extended syntax, which Go's regexp reads the same way, and
// holds no "$" or "%", which systemd-run would expand.
func siteLogRe(domain string) string {
	d := regexp.QuoteMeta(domain)
	rot := `\.(access|error|filter)\.log(\.[0-9]{1,3}(\.gz)?)?`
	return regexp.QuoteMeta(logBase) + `/(nginx/josjis-` + d + rot + `|apache2/josjis-` + d + rot +
		`|caddy/` + d + `\.access(-[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}-[0-9]{2}-[0-9]{2}\.[0-9]{3})?\.log(\.gz)?)`
}

func lookupGroup(env *Env, name string) (int, error) {
	if env.LookupGroup != nil {
		return env.LookupGroup(name)
	}
	g, err := user.LookupGroup(name)
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(g.Gid)
}

const (
	partDeleted = "deleted"
	partNone    = "nothing to delete"
)

func kept(reason string) string { return "kept: " + reason }

// purgeSite deletes what domain left behind, after site.remove took it out of
// the list and stopped everything it ran. remaining is the list without it.
// It never fails: each part says whether it was deleted or why it was kept.
func purgeSite(ctx context.Context, env *Env, domain string, remaining []Site) map[string]string {
	out := map[string]string{}
	parts := []string{"folder", "set_aside", "user", "logs", "page_cache"}
	name := siteUser(domain)
	for _, s := range remaining {
		if s.Domain == domain || siteUser(s.Domain) == name {
			for _, p := range parts {
				out[p] = kept("another site (" + s.Domain + ") still uses this folder or user")
			}
			return out
		}
	}
	// No program of the site may run while its files go: its services were
	// stopped by the removal; whatever is left (a shell an SFTP session
	// started, a stray child) is ended now.
	uid, _, uerr := lookupUser(env, name)
	userOK := uerr == nil && siteUserRe.MatchString(name) && uid >= minSiteUID
	if userOK {
		killUser(ctx, env, uid)
	}
	out["folder"], out["set_aside"] = purgeSiteFolders(env.Files, webRoot, domain)
	switch {
	case !siteUserRe.MatchString(name):
		out["user"] = kept("the user name is not one this program makes")
	case uerr != nil:
		out["user"] = purgeGroup(ctx, env, name, partNone)
	case uid < minSiteUID:
		out["user"] = kept("the user's ID is not a site user's")
	case !gone(out["folder"]) || !gone(out["set_aside"]):
		// Files without an owner would pass to the next user given this ID.
		out["user"] = kept("some of the site's files are still there")
	default:
		if err := sftpRun(ctx, env, userdelBin, "--", name); err != nil {
			out["user"] = kept("userdel failed; a program may still run as " + name)
			break
		}
		unmaskUserManager(env, uid)
		out["user"] = purgeGroup(ctx, env, name, partDeleted)
	}
	out["logs"] = purgeLogs(ctx, env, domain)
	out["page_cache"] = purgeDir(env.Files, cacheDir(domain))
	return out
}

func gone(s string) bool {
	return s == partDeleted || s == partNone || strings.HasPrefix(s, partDeleted)
}

// killUser ends every process that runs as uid, by real and by effective ID.
// pkill answers 1 when there was none, which is not an error here.
func killUser(ctx context.Context, env *Env, uid int) {
	id := strconv.Itoa(uid)
	_ = sftpRun(ctx, env, pkillBin, "--signal", "KILL", "--uid", id)
	_ = sftpRun(ctx, env, pkillBin, "--signal", "KILL", "--euid", id)
}

// purgeGroup removes the site's group when userdel left it (it does when
// USERGROUPS_ENAB is off or another user still lists it).
func purgeGroup(ctx context.Context, env *Env, name, userState string) string {
	if !siteUserRe.MatchString(name) {
		return kept("the group name is not one this program makes")
	}
	if _, err := lookupGroup(env, name); err != nil {
		return userState
	}
	if err := sftpRun(ctx, env, groupdelBin, "--", name); err != nil {
		if userState == partDeleted {
			return partDeleted + " (its group " + name + " was kept: groupdel failed)"
		}
		return kept("groupdel failed for the group " + name)
	}
	return partDeleted
}

// purgeSiteFolders deletes www/<domain> and the folders set aside for it in
// www. The domain must already be valid; it is checked again here because
// this is the step that deletes.
func purgeSiteFolders(fs FS, www, domain string) (folder, setAside string) {
	if !validDomainName(domain) {
		return kept("the domain is not valid"), kept("the domain is not valid")
	}
	folder = purgeDir(fs, www+"/"+domain)
	names, err := fs.ReadDir(www)
	if err != nil {
		return folder, kept("the list of folders could not be read")
	}
	re := leftoverRe(domain)
	n, failed := 0, 0
	for _, e := range names {
		if !re.MatchString(e) {
			continue
		}
		switch purgeDir(fs, www+"/"+e) {
		case partDeleted:
			n++
		case partNone: // gone meanwhile
		default:
			failed++
		}
	}
	switch {
	case failed > 0:
		setAside = kept(strconv.Itoa(failed) + " folder(s) could not be deleted")
	case n == 0:
		setAside = partNone
	default:
		setAside = partDeleted + " (" + strconv.Itoa(n) + " folder(s))"
	}
	return folder, setAside
}

// purgeDir deletes the folder p and everything in it, never following a
// link. A p that is itself a link is left alone: the link is not the site's
// folder, and what it points at is someone else's.
func purgeDir(fs FS, p string) string {
	if _, err := fs.Readlink(p); err == nil {
		return kept(p + " is a link, which is never followed; remove the link by hand if it should go")
	}
	if !fs.Exists(p) {
		return partNone
	}
	if err := fs.RemoveAll(p); err != nil {
		return kept("it could not be deleted completely")
	}
	if fs.Exists(p) {
		return kept("it could not be deleted completely")
	}
	return partDeleted
}

// purgeLogs deletes the site's log files of every web server. /var/log is
// read-only to the agent, so find runs in a throwaway unit; it looks only one
// level into each log folder, never follows a link (it deletes a link as a
// link), and deletes only names that match siteLogRe exactly.
func purgeLogs(ctx context.Context, env *Env, domain string) string {
	if !validDomainName(domain) {
		return kept("the domain is not valid")
	}
	err := sftpRun(ctx, env, findBin, logBase, "-mindepth", "2", "-maxdepth", "2",
		"-regextype", "posix-extended", "(", "-type", "f", "-o", "-type", "l", ")",
		"-regex", siteLogRe(domain), "-delete")
	if err != nil {
		return kept("find could not delete them all")
	}
	return partDeleted
}

// validDomainName is a last check before a domain becomes part of a path that
// is deleted: a valid domain, and only lower case letters, digits, dots and
// hyphens (no "/", no NUL, nothing a path or a regular expression reads).
func validDomainName(d string) bool {
	if validate.Domain(d) != nil || strings.Contains(d, "..") {
		return false
	}
	for _, c := range d {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '.' || c == '-') {
			return false
		}
	}
	return true
}
