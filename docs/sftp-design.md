# SFTP-only accounts per site (design, not implemented)

Status: design only. The SSH key part of the Server page shipped; SFTP accounts did not, because doing them safely touches sshd's configuration, the chroot rules of every site folder and user management at once, and each of those needs a test on a real server before it can be trusted. This note is what the implementation should follow.

## What the user gets

On a site's Access tab: "SFTP accounts", up to five per site. Each has a name (`sftp-<site>-<label>`), one or more public keys (same rules as the Server page: Ed25519, ECDSA, RSA ≥ 3072, no options) and no password. The account lands in the site's public folder and can read and write only there.

## Pieces

1. **System user** per account: `useradd --system --no-create-home --home-dir / --shell /usr/sbin/nologin --gid <site group> --` with a name from `^sftp-[a-z0-9-]{1,20}-[a-z0-9]{1,12}$` (at most 32 characters). Its primary group is the site's group, so files it writes are the site's, and the site's umask decides their mode. Never `--uid` from a client value.
2. **Chroot.** sshd requires every component of `ChrootDirectory` to be owned by root and not writable by anyone else. Site folders under `/var/www/<domain>` belong to the site user, so the chroot is a separate root-owned skeleton: `/var/lib/josjis-sftp/<account>` (0755 root:root) with one folder `site` inside, which is a **bind mount** of the site's public folder (a `.mount` unit `var-lib-josjis\x2dsftp-<account>-site.mount`, `Options=bind,nosuid,nodev,noexec`, written to `/etc/systemd/system` from a fixed template). The user starts in `/site` (`ForceCommand internal-sftp -d /site`). A symlink cannot be used: inside a chroot it would point nowhere, and following one out of the chroot is exactly what must not happen.
3. **sshd configuration.** One drop-in, `/etc/ssh/sshd_config.d/josjis-sftp.conf`, generated whole from the list in the agent's state (never edited in place):

   ```
   # Written by Josjis. Replaced whenever an SFTP account changes.
   Match User sftp-shop-ann,sftp-shop-bob
       ChrootDirectory /var/lib/josjis-sftp/%u
       ForceCommand internal-sftp -d /site
       AuthorizedKeysFile /etc/ssh/josjis-sftp-keys/%u
       PasswordAuthentication no
       KbdInteractiveAuthentication no
       AllowTcpForwarding no
       AllowStreamLocalForwarding no
       AllowAgentForwarding no
       X11Forwarding no
       PermitTunnel no
       PermitTTY no
       PermitUserRC no
   ```

   Keys live in `/etc/ssh/josjis-sftp-keys/<account>` (root-owned, 0644, folder 0755), outside the chroot and out of the user's reach, so the account cannot add keys for itself.
   Check first that `/etc/ssh/sshd_config` includes `sshd_config.d/*.conf` *before* any `Match` block of its own (Debian 12+ and Ubuntu 22.04+ ship that `Include` at the top); refuse otherwise.
4. **Apply safely.** Write the new drop-in and key files staged, run `sshd -t -f /etc/ssh/sshd_config` in a throwaway unit; only when it passes, rename them into place and `systemctl reload ssh` (the unit is `ssh.service` on Debian and Ubuntu). If the test fails, restore the previous files (kept as `.josjis-prev`) and report. A reload never drops existing sessions.
5. **Removal** deletes the account from the drop-in (reload), stops and removes the mount unit, removes the skeleton (`rmdir` of the empty `site` folder only, never a recursive delete through a mount), the key file and finally the user (`userdel --` without `--remove`). Removing a site removes its SFTP accounts first.

## Tests the implementation needs

- Name, label and key validation with hostile input (newlines, `%`, `*`, `,` and spaces must never reach the `Match User` line; a name with `,` would add a user to the match).
- The generated drop-in for 0, 1 and 5 accounts against golden files; a `Match` block is always last.
- Command argv for useradd/userdel, the mount unit text (escaping of the unit name with `systemd-escape` rules done in Go), `sshd -t` failure leading to a restore and no reload.
- The site's public folder resolved without following links (`O_NOFOLLOW` on every component), refused when it is a link.
- On a real server: chroot permissions accepted by sshd, writes land as the site's user, `cd ..` stops at the chroot, port forwarding and shells refused, reload keeps the admin's own session.
