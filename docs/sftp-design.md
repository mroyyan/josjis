# SFTP-only accounts per site

Status: implemented (`internal/actions/sftp.go`, `internal/web/sftp.go`, the site tab `/sites/{domain}/sftp`). Needs a test on a real server before it is called finished; the steps are at the end.

This note started as a design written before the code. Where the code differs from that first design, the reason is given below ("Changes from the first design").

## What the user gets

On a PHP site's **SFTP** tab: up to 10 accounts per site (50 on the server). Each has a name (`^[a-z][a-z0-9-]{1,23}$`), one to five public keys (the same rules as the Server page: Ed25519, ECDSA, RSA of 3072 bits or more, one line, no options) and **no password**. The account signs in with SFTP only, lands in the site's `public` folder and can reach the rest of the site's folder (one level up), nothing else. Files it writes belong to the site.

Every change (create, add or remove a key, delete) is an administrator action that needs a fresh second factor (`sftp.save`, `sftp.delete`: Admin + Sensitive). Operators can list accounts (`sftp.list`): names, login names, key fingerprints and when they changed. Key lines are not returned (they are public anyway, but there is no need).

## Why there are no passwords

- A password can be guessed, and an SFTP login is reachable from the whole internet on port 22: every SFTP account with a password would be one more target for the brute-force traffic every server sees. A key cannot be guessed.
- A password has to travel to the panel, be stored or hashed somewhere and be typed into a form; a public key is not a secret at all, so nothing secret ever passes through Josjis.
- `PasswordAuthentication no`, `KbdInteractiveAuthentication no` and `AuthenticationMethods publickey` are set for these users, and their system password is `*` (matches nothing). So even an sshd configured elsewhere to accept passwords cannot let these accounts in with one.

## Ownership: the decision

The files of a PHP site belong to `p<hash>:<web server group>`, folders 0750 and files 0640 (`ChownTreeMode(pub, uid, webGID, 0o750, 0o640)`). PHP runs as the site user; the web server reads through the group. Whatever SFTP writes has to end up the same way, or the site breaks (PHP cannot read an upload, or the web server cannot serve an image).

Options weighed:

1. **SSH in as the site user itself** (`Match User p<hash>`). No new user, but then the PHP identity and the SFTP identity are the same name: any key planted in the site's folder (by a hacked plugin) would be a login. Rejected.
2. **A separate user with POSIX ACLs** (`setfacl` on the site tree, default ACLs for new files). Works on paper, but: `setfacl` is not installed everywhere; every existing feature that runs `ChownTreeMode`/`chmod` (code mode, WordPress updates, restores, one-click installs) rewrites the ACL mask and silently takes write access away; files written by SFTP would belong to a user PHP cannot `chmod`; and deleting the account leaves files owned by a dead UID. Too fragile.
3. **Adding a new user to the site's group or the web server's group** outside a chroot. Weakens isolation. Rejected.
4. **Chosen: a second login name for the site's own user ID.** `useradd --system --non-unique --uid <site uid> --gid <web server gid> --groups <site gid> --home-dir / --shell /usr/sbin/nologin --password '*' -- sf<hash>`. The login name is new (`sf` + 10 hex digits of SHA-256 over the domain and the account name, never chosen by a client), but the numeric owner of every file it writes is the site's. With `internal-sftp -u 0027`, new files are 0640 and new folders 0750, group the web server's: exactly what Josjis's own tools produce. Consequences:
   - The account can do to the site's files exactly what the site's PHP can, and nothing more: the read-only code mode (`Site.ReadOnlyCode`, code owned by root) is respected by the kernel without any extra rule; only `wp-content/uploads`, `cache` and `upgrade` stay writable.
   - The site's group is a supplementary group (as the PHP service has), so `wp-config.php` in read-only mode (root:<site group> 0640) stays readable.
   - The web server group is the primary group. Inside the chroot it reaches nothing but this site's folder. This is also why the bind mount source is the site's root folder and not `public` (see "Chroot").
   - PHP and SFTP sessions share a UID, so PHP could signal an SFTP session (harmless). More importantly a login normally starts a **systemd user manager** (`user@<uid>.service`) for that UID, which PHP could then ask over D-Bus to run programs outside PHP's sandbox and `disable_functions`. Josjis therefore **masks `user@<site uid>.service`** (a link to /dev/null in /etc/systemd/system) while the site has SFTP accounts, and removes the mask with the last account. logind logs that it could not start the user manager and the login continues (verify on a real server: step 6 below).
   - Ending one account's sessions cannot kill by UID (that would hit PHP too): `pkill --euid <site uid> --full '^sshd(-session)?: sf<hash>([@ ]|$)'` matches only sshd's processes for that login name.

## Chroot

sshd requires every component of `ChrootDirectory` to be owned by root and not writable by group or others. The layout:

```
/var/lib/josjis-sftp/                  0755 root:root   (created by setup, writable by the agent)
/var/lib/josjis-sftp/chroot/sf<hash>/  0755 root:root   ChrootDirectory
/var/lib/josjis-sftp/chroot/sf<hash>/site   bind mount of /var/www/<domain>
/var/lib/josjis-sftp/keys/sf<hash>     0644 root:root   AuthorizedKeysFile (outside the chroot)
```

The mount is a systemd unit `var-lib-josjis\x2dsftp-chroot-sf<hash>-site.mount` (the name escaped in Go, tested against `systemd-escape --path` rules):

```
[Mount]
What=/var/www/<domain>
Where=/var/lib/josjis-sftp/chroot/sf<hash>/site
Type=none
Options=bind,nosuid,nodev,noexec
LazyUnmount=yes
```

The source is the site's **root** folder, not `public`, on purpose: `/var/www` belongs to root, so the site user cannot replace `/var/www/<domain>` with a link; it *can* replace `public` (it owns `/var/www/<domain>`), and a bind mount follows a link in its source. With `public` as the source, a hacked site could point the next mount at another site's folder, readable by the web server group the account has. Binding the root also keeps working when Josjis itself swaps `public` (one-click installs, staging pushes). A restore of a site's files swaps the root folder itself (`/var/www/<domain>` is renamed aside and the restored folder renamed in), and a bind mount follows the old folder; so after such a swap Josjis restarts the mount units of the site's accounts (suspended accounts have no mount to restart). The account starts in `/site/public` (`internal-sftp -d /site/public`). Before the mount unit is written, Josjis refuses a site folder that is a link.

Removal never deletes recursively: the mount is stopped, then the two folders are removed with `rmdir` semantics. If the folder is still mounted the removal fails and is reported, and the site's files are never touched.

## sshd configuration

One drop-in, `/etc/ssh/sshd_config.d/josjis-sftp.conf`, generated whole from the agent's list (`/var/lib/josjis-agent/sftp.json`), never edited in place. `/etc/ssh/sshd_config` itself is never touched. It contains only `Match User` blocks for users Josjis made: for each site with accounts, one block that shuts the site user itself out (its folder is now reachable over SFTP, so a key planted there must not become a login or a tunnel), then one block per account:

```
Match User p0123456789
	AuthenticationMethods publickey
	AuthorizedKeysFile none
	AuthorizedKeysCommand none
	PasswordAuthentication no
	KbdInteractiveAuthentication no
	DisableForwarding yes
	PermitTTY no

Match User sf0123456789
	ChrootDirectory /var/lib/josjis-sftp/chroot/sf0123456789
	ForceCommand internal-sftp -u 0027 -d /site/public -P symlink,hardlink
	AuthenticationMethods publickey
	PubkeyAuthentication yes
	AuthorizedKeysFile /var/lib/josjis-sftp/keys/sf0123456789
	AuthorizedKeysCommand none
	PasswordAuthentication no
	KbdInteractiveAuthentication no
	DisableForwarding yes
	AllowTcpForwarding no
	AllowStreamLocalForwarding no
	AllowAgentForwarding no
	X11Forwarding no
	PermitTunnel no
	PermitTTY no
	PermitUserRC no
	GatewayPorts no
```

Every word in it is a constant or a name matching `^sf[0-9a-f]{10}$` / `^p[0-9a-f]{10}$`; the stored list is checked again before rendering (a changed state file with `root`, a comma, a newline or a key with options is refused, not written). Keys are written from the parsed key, re-encoded, with a comment reduced to safe characters.

Josjis refuses to start when `/etc/ssh/sshd_config` does not have `Include /etc/ssh/sshd_config.d/*.conf` (or `sshd_config.d/*.conf`) before its first `Match` line (Debian 12/13 and Ubuntu 24.04 have it at the top).

### Applying a change, safely

1. The candidate is written to the agent's own folder and checked by `sshd -t -f <test>` in a throwaway root unit, where `<test>` includes the whole current configuration followed by the candidate. If sshd refuses it, nothing has changed.
2. The candidate is copied next to the target and renamed over it (`install` + `mv -T`, in a root unit; the agent's sandbox cannot write /etc/ssh). `sshd -t -f /etc/ssh/sshd_config` runs again on the real files.
3. For every account and site user, `sshd -T -C user=…,host=localhost,addr=127.0.0.1` must show the chroot, the forced command, the key file, `publickey` only, no password, no TTY, no forwarding. This catches another drop-in (an earlier `Match all`, a global `ForceCommand`) that would win over ours. If `AllowUsers`/`AllowGroups` are set, the change goes through with a warning that the login names must be added there.
4. `systemctl try-reload-or-restart ssh.service` (reload keeps every open session, the operator's included).

On any failure in steps 2 to 4 the previous file is put back byte for byte (or removed if there was none), and after a failed reload sshd is reloaded again with it. Because sshd checks the full configuration before Josjis replaces anything, and checks again before reloading, a broken file never reaches a running sshd, and the operator's own login is never affected.

## Symlinks

A client could otherwise create a symlink inside the site with any target. Inside the chroot the link only resolves within the chroot, but the web server and PHP see the same file outside it, where `public/x -> /etc/passwd` would point at the real file. PHP itself cannot make links (`symlink` and `link` are in `disable_functions`), backups and deployments strip them (`StripSymlinks`), and the file manager has no way to make one. SFTP is made consistent: `internal-sftp -P symlink,hardlink` refuses both requests. Links already in the site (made by an app that may run commands) are followed by SFTP inside the chroot only.

Uploads can still set modes with `chmod` (SFTP `setstat`), as PHP can; blocking `setstat` would break the timestamp preservation most clients do after an upload.

## Lifecycle

- **Create** (`sftp.save` with `add` and a new name): system user, key file, mask of the user manager (first account of the site), chroot folders, mount unit (enabled, started), then the sshd change above, then the state. Each step is undone if a later one fails (`userdel`, key file, mount and unit, mask).
- **Add / remove a key** (`sftp.save` with `add` or `remove`): the key file is replaced atomically; sshd reads it at every login, so no reload. The last key cannot be removed (delete the account instead).
- **Delete** (`sftp.delete`): key file removed first (no new logins), the account's sessions killed, sshd block removed (sshd check and reload as above; if refused, the key file is put back and nothing else changes), mount stopped and unit removed, folders removed with `rmdir`, `userdel` (no `--force`: the sessions are already killed; no `--remove`: the home is `/`), mask removed with the last account of the site.
- **Site isolated** (`site.isolate`): key files removed first, so no login is possible even if sshd could not be reloaded; sessions killed; mounts disabled and stopped; the sshd blocks stay (with `AuthorizedKeysFile none`). New accounts and keys are refused while isolated. **Brought back** (`site.unisolate`): mounts started, sshd blocks and key files restored.
- **Site removed** (`site.remove`): every account deleted as above. If sshd refuses the smaller file, the key file and the mount are still removed and the account's entry is dropped from the state anyway, so a site created again with the same domain does not inherit accounts that can no longer sign in; the next successful change rewrites sshd's file from the shorter list.

## Changes from the first design

- **Primary group.** The first design gave the account the site's group as its primary group "so files it writes are the site's". That was a flaw: a site's files are `<site user>:<web server group>`, so an upload would have been `<new user>:<site group>`, unreadable by the web server and owned by a user PHP cannot change. Sharing the site's UID with the web server's group fixes both.
- **Mount source.** The site's root folder instead of `public` (a link-swap race, and `public` is replaced by installs and pushes; a restore replaces the root folder, so the mounts are restarted after it).
- **Key files** live in `/var/lib/josjis-sftp/keys` (root-owned, outside every chroot) instead of `/etc/ssh/josjis-sftp-keys`: the agent may write there directly, and a key change needs no sshd reload.
- **Login names** are `sf<hash>` (12 characters) instead of `sftp-<site>-<label>`: no client text in a system name at all.
- Added: the site-user block, `-P symlink,hardlink`, the `sshd -T` check per user, the user-manager mask, and a check of the candidate before it replaces anything (the first design only tested after replacing).

## Known limits

- **PHP sites only.** A static site has no user of its own: its files belong to root and change through deployments (new releases). Giving it SFTP would mean changing its ownership model; refused with that reason.
- The mask of `user@<uid>.service` and `--non-unique` users are well-known techniques but must be checked on a real server (logins still work, no user manager starts).
- `-P symlink,hardlink` names the request handlers of OpenSSH's sftp-server (9.x); check that a symlink request is refused (step 5 below).
- `AllowUsers`/`AllowGroups` in the operator's own configuration are not changed; a warning says so.
- Disk quotas per account are not set (the site has none either).
- Separately from this feature: a PHP site user has a home folder (`/var/www/<domain>`) it can write, and sshd's defaults allow TCP forwarding; on a site without SFTP accounts a hacked site could add `~/.ssh/authorized_keys` and open a tunnel as the site user (no shell: its shell is nologin). Sites with SFTP accounts are covered by the site-user block above; doing the same for every site belongs to a hardening change of its own.

## Testing on a real server

1. Debian 13 or 12, or Ubuntu 24.04, with a PHP site `blog.example.com`. In the panel, SFTP tab, add account `ann` with your Ed25519 public key. Check: `cat /etc/ssh/sshd_config.d/josjis-sftp.conf`; `getent passwd <user>` shows the site's UID, `/` and nologin; `findmnt /var/lib/josjis-sftp/chroot/<user>/site`; `ls -l /etc/systemd/system/user@<uid>.service` → /dev/null; `sshd -t` is silent.
2. `sftp <user>@server`: lands in `/site/public`; `ls ..` shows the site folder; `cd /` shows only `site`; `put a.php` → on the server `ls -l` shows `p<hash> <web group> 0640`; `mkdir d` → 0750; the site serves the uploaded file.
3. `ssh <user>@server` → "This service allows sftp connections only."; `ssh -N -L 3306:127.0.0.1:3306 <user>@server` → forwarding refused; a password login is refused.
4. Read-only code mode on (WordPress): `put x.php` into `/site/public` is refused; into `wp-content/uploads` works; `get wp-config.php` works.
5. `ln -s /etc/passwd x` in sftp → refused; `rename`, `chmod` work.
6. `systemctl status user@<uid>.service` while connected → masked, inactive; `journalctl -u systemd-logind` shows it was not started; the login still works.
7. Add a second key, remove the first; delete the account while a session is open: the session ends, the user, mount, unit and folders are gone, the drop-in no longer names it, the mask is gone after the last account.
8. Break it on purpose: add `Match all\n ForceCommand /bin/false` to a file `/etc/ssh/sshd_config.d/10-test.conf`, then add an account: refused, `josjis-sftp.conf` unchanged (`sha256sum` before and after), your own SSH session unaffected. Remove the test file. Remove the `Include` line from a copy of the main config to see the refusal message (restore it afterwards).
9. Isolate the site: the session ends, the key file is gone, `findmnt` shows no mount, login fails. Bring it back: login works again. Remove the site: everything of the account is gone, `/var/www/blog.example.com` is still there.
10. Reboot: the mount comes back (`systemctl is-enabled <mount unit>`), login works.
