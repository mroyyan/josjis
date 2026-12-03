# Security

Security is a design requirement. This document lists the rules that must not be broken and the threat model.

## Principles that must not be broken

1. **Separate the processes.** The UI runs without root. A small privileged agent accepts only actions from a fixed list.
2. **The panel is not exposed to the internet.** By default it listens only on `127.0.0.1` (access through an SSH tunnel). A private network or an IP allowlist applies only if the user configures it.
3. **2FA is mandatory** for all users, with a login attempt limit. The second factor is an authenticator code or, optionally, a passkey ([passkeys.md](passkeys.md)).
4. **One Linux user per website**, and apps run sandboxed.
5. **No arbitrary command execution.** All actions go through templates and validated parameters. No string is ever concatenated into a shell.
6. **Append-only audit log**, which panel users cannot modify or delete.
7. **Secrets are encrypted at rest.** They never appear in logs or API responses.
8. **Components are installed from official repos** with signature verification. No `curl | bash` from third-party servers.
9. **Open source code, signed releases**, with reproducible builds where possible.
10. **Safe defaults**: databases listen only on localhost, the firewall defaults to deny, remote access is off.

## Threat model

### Defended against

| Threat | Defense |
|---|---|
| Brute force against panel login and SSH | Not publicly exposed, 2FA, attempt limits |
| Scanners and bots hitting websites | CrowdSec, default-deny firewall |
| Web UI vulnerabilities (XSS, CSRF, injection) | Non-root UI, strict validation, security headers, CSRF tokens |
| Command injection through user input | Named actions with typed parameters, no shell |
| A compromised app reading other apps | One user per website, systemd sandbox |
| Leaked git credentials or tokens | Read-only deploy keys, encrypted secrets |
| Session theft | Secure cookies, short sessions, 2FA re-confirmation for sensitive actions |
| Phished password and code | Optional passkeys: bound to the panel's origin, verified with PIN or biometrics, single-use short-lived challenges, sign counter check |
| History tampering after a compromise | Append-only audit log |
| Fake component packages | Official repos and signature verification |

### Not defended against

- An attacker who already has root access to the server.
- A VPS provider that accesses the virtual machine's disk.
- A deliberately malicious panel Admin (an Admin has full power over the server).
- Attacks on applications deployed by users (app code is its owner's responsibility).

## Agent allowlist

The agent may only perform registered actions. Each action has: a name, typed parameters, a minimum role, and whether re-confirmation is required.

The complete list lives in `internal/actions` and is shown in the panel under Security > Agent permissions (administrators only), with each action's role, whether it needs a fresh second factor, and a plain description. A test fails when an action has no description, and another when a destructive action is not admin-only with re-confirmation.

The Hardening tab next to it is a read-only checklist: it reports and explains, it never changes the server.

## API security

Full details in [api.md](api.md). The main rules:

- The API and the UI use the same service layer and agent action list. The API has no extra privileges.
- Tokens have narrow scopes, an expiry, and an optional IP restriction. The secret is shown only once and stored as a hash.
- Tokens cannot do 2FA, so sensitive actions become pending requests that an Admin must approve in the UI with 2FA.
- There is no endpoint for running shell commands, and no reading secrets through the API.
- Every call is recorded in the audit log with the actor and IP address.
- Rate limiting and temporary IP blocking for repeated invalid tokens.

## Network access security

- **SSH tunnel** is the initial access. The panel listens on `127.0.0.1`, so no extra software is needed.
- A private network is an optional component chosen by the user in the wizard:
  - **Plain WireGuard**: lightest and minimal, runs in the kernel.
  - **Tailscale**: easiest. The client is open source, but the coordination server is closed. Traffic is still end-to-end encrypted.
  - **Headscale**: an open source implementation of the coordination server, self-hostable, compatible with Tailscale clients.
- The panel depends only on "a private network interface exists", so the provider can be swapped.
- **HTTPS for the panel**: over an SSH tunnel to `127.0.0.1`, plain HTTP is acceptable because the tunnel already encrypts it. Over a private network or a domain, the panel uses HTTPS with automatic certificates, and the remaining certificate validity is shown in Settings.

## CrowdSec (optional component)

Installed only if you choose it, from the distribution's own repositories (`crowdsec` and `crowdsec-firewall-bouncer`; the versions are the distribution's, 1.4.x on Debian 12 and 13 and Ubuntu 24.04). The agent reads logs (SSH and, as configured, the web server) and decides who is malicious; the firewall bouncer blocks those addresses through nftables, and community blocklists are pulled in. It uses about 100 MB. The Hardening checklist says whether both parts run, and `GET /api/v1/security/crowdsec` shows the number of active bans. Tried on Ubuntu 24.04: both services start, a manual ban is counted, and the bouncer loads the community blocklist into an nftables set with a drop rule. Not verified: that a specific manually added ban reaches the set within seconds, and the web server log acquisition (CrowdSec configures itself from what it detects; check `cscli metrics`).

## Vulnerability disclosure

Provide a `SECURITY.md` in the repo with a reporting contact and a disclosure policy before the first public release.

## When one site is hacked

The aim is to limit what a hacked site can reach, so that one compromised WordPress does not take its neighbours with it. Nothing below is installed for you; options that need a package say so, and you click install.

| What a hacked site tries | What stops it |
|---|---|
| Reading another site's files or its database password | Each site runs as its own system user; its folder is closed to every other site (`0750`) and `wp-config.php` is readable only by its own account. With the private PHP service, other sites' folders do not exist for it at all. |
| Running shell commands from PHP | `exec`, `system`, `shell_exec`, `proc_open`, `popen` and similar are blocked unless you allow them for that site. |
| Using the shared temp folder or another site's sessions | Each site has its own temp and session folder, and PHP may only touch its own folder. |
| Running a webshell from uploads | PHP never executes from uploads, caches or temp folders, on Caddy, Nginx and Apache alike. |
| Changing WordPress's own code to stay | Read-only mode: the code belongs to root and the site can only write uploads and caches. |
| Sending spam or attacking other hosts | Outgoing mail is blocked by default for the user the site runs as; a stricter mode allows only web and DNS. Needs nftables. |
| Staying hidden | Core files are compared with the official checksums, a built-in scanner looks for common webshells, and plugins are compared with wordpress.org. |

**Database browser (Adminer).** It exists only while a session lasts (half an hour). A session is opened by an administrator with a fresh code, for one database. The agent makes a temporary database user that can reach only that database (on PostgreSQL it acts as the database's own role, so it owns nothing), runs the pinned Adminer release (SHA-512 in the program) in its own service with no privileges, a dynamic user, no way to reach any address but the local one, a random loopback port and a secret key that the service reads from a credential nobody else can see, so another local user that finds the port gets "forbidden". The panel signs in for you and keeps Adminer's cookies, so the temporary password never reaches the browser. The page is served from an unguessable address with a Content-Security-Policy `sandbox` that gives it no origin, and without the right to open windows or navigate the tab: it cannot read the panel's pages, send its requests with your session or reach its API. Adminer keeps its own Content-Security-Policy (scripts only with its nonce) and ours is added on top. The address is tied to the panel session that opened it: signing out, revoking the session or removing the user ends it at once. Closing, expiry, a crash and an agent restart all end with the service stopped and the temporary user dropped.

**Reading a site's files for a backup, a copy or a move.** A site's own code can swap a folder for a link while a reader walks the tree, so a reader running as root could pull another site's files, or the panel's own, into the archive. For sites that run code (PHP sites and apps) every archive of a site's folder is therefore made by `tar --create` run as that site's own user in a throwaway sandboxed unit: `NoNewPrivileges`, an empty capability set, `ProtectSystem=strict`, no network, `/var/www` replaced by an empty read-only folder with only that site's folder bound read-only, the panel's state and backup folders inaccessible, and no path it can write. The archive reaches root over standard output and root only unpacks, encrypts or hands it over (into a root-only folder, with links stripped afterwards). This covers site backups (one site, and the all-sites scope, where each site is read on its own and re-packed under `./<domain>/`, so quarantine and staging folders are no longer in it), the files of `wp.clone` and `wp.snapshot`, `transfer.pack` and the two trees of `wp.push`. Restoring a backup and setting the old files aside (a rename) never read a site's tree as root. A won race can now only make the archive hold what the site could already read; the cost is that a file or folder the site's user cannot read fails the backup, with the message "the site's files could not be read as the site's own user" (the agent's log names the file). Static and proxy sites run no code and only the panel writes there, so root still reads them. Not covered: the built-in malware scanner and ClamAV still read the tree by path as root (they only report file names and rule names, never content), and `wp-config.php` in `wp.clone`, `wp.snapshot` and `transfer.pack` is still read by path to find the database name, which is then compared with the name JosJis made, so nothing read there is kept.

**Copies of backups outside the server.** The upload runs in a sandbox that is not root (a dynamic user with no privileges and no filesystem of its own to speak of). Its settings arrive as a systemd credential only it can read and the backup arrives on its standard input, opened by systemd, so it never sees the backup folder. It is allowed to reach the network and nothing else; it refuses loopback and link-local addresses, also in the unit itself. The backup is already encrypted when it leaves. The secret key is readable by root only, is never shown, logged or put on a command line, and is removed from error messages.

**Scheduled tasks.** A task is a PHP script path inside the site (letters, digits and . _ - / only, because the path becomes a word of a unit file) or one of six fixed WordPress tasks, with plain-word arguments and a schedule made from numbers, run by a systemd timer as the site's own user in the same sandbox as WordPress cron. There is no command line to inject into.

**Several PHP versions.** Extra PHP versions come from the Sury repository, a third party, so Josjis adds it only when an administrator asks, with a fresh code. Its signing key is built into the program and trusted for that one source only; the repository has a low priority, except that `php-common` must match, which can replace the distribution's PHP packages of the same version with Sury's builds. Nothing from it is installed unless you install a PHP version. It can be removed from the same page.

**Managing WordPress from the panel.** The panel manages a site's plugins, themes, users and settings with WP-CLI. It is one pinned release (the SHA-512 is in the program, so a changed file is never run), downloaded over HTTPS in a sandbox without privileges. It runs as the site's own system user, sees only that site's folder under `/var/www`, has no network unless a task downloads from wordpress.org, and is never given a command line from the browser: each operation is one of a fixed list with a validated name. A password reaches it on standard input, and WP-CLI's echo of it is removed from every answer. A one-click login is a hash stored in the site's own database for two minutes, used once, by a small file that belongs to root.

After a hack, the order is: back up the site, take it offline (its code stops, its network is cut, nothing is deleted), restore a clean backup or update, change the database password and keys, change the WordPress administrator passwords, and bring it back.

Limits. A flaw in the kernel can break out of every one of these walls; for very valuable sites use a separate server. The built-in scanner knows common signs only. Whether a plugin is known to be vulnerable is not checked, because that needs a paid vulnerability feed; only whether it is outdated or missing from wordpress.org.

## Team access (sites per user and per token)

An administrator can limit a viewer or an operator to some sites; an API token can be limited to some sites when it is made, and that list never changes. A limited user or token reaches only the routes of its sites (its role still applies there), a filtered site list, the background tasks of its sites and its own account; every server-wide page and action is refused and the attempt is written to the audit log. An administrator is never limited. Details and the paths considered are in [threat-model.md](threat-model.md#team-access-and-per-site-activity-feature-f).
## Certificates (added by the certificates feature)

**Certificates of your own.** A certificate and its private key are pasted (or chosen from files) in the browser, sent once over the panel's session to the agent, and never stored by the panel, written to either audit log (the target is the domain alone), returned or repeated in an error. The agent accepts PEM text only, nothing before, between or after the blocks, up to five certificates of 32 KB and one unencrypted key of 16 KB. It checks that the key belongs to the first certificate, that the first certificate is not a CA certificate and is for web servers, that each certificate is signed by the next one, that all are valid now, and that the certificate covers the domain and every alias and redirect name (by its subject alternative names, wildcards one label deep). It then writes the certificates and the key again from what it parsed, so nothing else reaches the disk: `/etc/josjis-certs/<domain>/fullchain.pem` (0644) and `privkey.pem` (0600 root; on Caddy 0640 root:caddy, because Caddy runs as its own user). If the web server refuses the new configuration, the previous files and configuration are put back. Certbot never writes there, so a renewal cannot replace an uploaded certificate. Switching back to Let's Encrypt, getting a Let's Encrypt certificate, or removing the site deletes the uploaded key. Adding a name that an uploaded certificate does not cover is refused.

**Wildcard certificates through Cloudflare.** The Cloudflare API token is checked against a fixed shape (20 to 80 letters, digits, `-` and `_`), so it cannot add a line to the file, and stored in certbot's credentials format in `/var/lib/josjis-agent/cloudflare.ini`, 0600 root, in the agent's 0700 folder. It is never shown, returned, logged, audited or put on a command line: certbot is given the path. Certbot reads that same file at every automatic renewal, so it has to stay as long as wildcard certificates are renewed; deleting the token says which sites it affects. Give the token the least it needs: Zone, DNS, Edit, for the zones you use. A token that leaks lets its holder change those DNS records, which is also enough to get certificates for your names.

**Expiry alerts.** The panel asks the agent for the certificates a few minutes after it starts and then once a day, as the `monitor` operator. A certificate with less than 14 days left sends `cert.expiring` once when it crosses 14, 7 and 3 days and once when it has expired; a renewed certificate starts over. What was sent is kept in memory, so a restart of the panel can repeat an alert once. Caddy's own certificates are read from `/var/lib/caddy/.local/share/caddy/certificates` without following a final link or blocking on a pipe; if they are elsewhere the page says "managed by Caddy".
## Access control per site

<!-- Section added by the access feature; details in access.md. -->

The Access tab of a site writes password protection, address rules, a rate limit, a scanner block, security headers, a canonical host and hotlink protection into the web server's configuration. No value is free text: paths are limited to `/` plus letters, digits and `. _ ~ - /` (no `..`, no part starting with a dot, no `//`), user names to `a-z 0-9 . _ -`, addresses are parsed with `net/netip` and written in canonical form, and everything else is chosen from fixed lists (the CSP is one of three presets). Passwords are hashed with bcrypt by the agent; only hashes are stored, they never leave the agent (the site list and the Access read show user names only), and the password files of Nginx and Apache are readable by root and the web server's group only. A password is never in an error, a log line, the audit target or a command line. The certificate challenge path is exempt from every rule. Where a password and an address rule both apply, both are required. A configuration the web server rejects is undone, password files included.

The request filter on the same tab is chosen as rule groups by id; every pattern written to a configuration file is a constant in the agent (`internal/actions/filter.go`), in the common subset of PCRE and RE2 and free of nested quantifiers that could backtrack badly (both checked by tests, which also run every pattern through PCRE and RE2 against attack and legitimate corpora). It answers before the password and the page cache on Nginx and Apache; on Apache with mod_rewrite's `[F]`, which a later `<Location>` cannot undo. Details and limits in [waf-design.md](waf-design.md).
## Performance tab of a site (php.ini, page cache, object cache, presets)

Details in [site-performance.md](site-performance.md). The security points:

- **php.ini settings are a closed list** (`display_errors`, `error_reporting`, `max_input_vars`, `max_input_time`, `session.gc_maxlifetime`, `date.timezone`, `opcache.enable`), each an enum, a number in a range or one of a built-in list of time zones, checked when saved and again when the pool is written. Nothing that weakens the sandbox can be set: `disable_functions`, `open_basedir`, `auto_prepend_file`, `allow_url_include` and the temp and session folders stay as Josjis writes them. They are `php_admin_*` values, so the site's code cannot change them back.
- **Page cache (Nginx)**: logged-in WordPress users, commenters, carts, admin and login pages, non-GET requests and every request with an `Authorization` header bypass the cache, and pages that set a cookie are never stored, so one visitor's private page is not served to another. Each site has its own zone and folder (`/var/cache/nginx/josjis/<domain>`, owned by the web server's user, 0700). Emptying it goes through a handle that cannot leave the folder and never follows a link; a cache folder that is a link is refused. The agent's unit gains `CacheDirectory=nginx/josjis`, the only new writable place.
- **Object cache (Redis)**: the plugin comes from wordpress.org and is installed by WP-CLI as the site's own user, the same way as other plugins; the drop-in is copied by the agent through a handle that stays inside the site's folder, and another plugin's drop-in is never replaced. Redis stays bound to localhost and is locked down with an ACL file only the agent writes: the default user is off, so a connection without a login can do nothing, and each site with the object cache on has its own Redis user, limited to keys with its own prefix and to the data commands the plugin needs (no administrative or dangerous commands: no `CONFIG`, `FLUSHDB`/`FLUSHALL`, `KEYS`, `INFO`, `ACL`, `DEBUG`, `MODULE`, `SHUTDOWN`), with a random password that is only in that site's `wp-config.php` (the ACL file and the agent's state hold its SHA-256). So one site cannot read or write another's cache, which WordPress would unserialize (PHP object injection). The agent's own Redis password is in a root-only file that systemd reads for the sandboxed `redis-cli` units; no password is ever on a command line. `EVAL` stays allowed (the plugin's selective flush needs it), so an endless Lua script could block Redis for every site. Redis therefore starts with `busy-reply-threshold 2000` (after 2 s of one script it answers BUSY and accepts `SCRIPT KILL`), and with `maxmemory` (an eighth of the RAM, at least 64 MB) and `allkeys-lru` unless the admin set `maxmemory` in `redis.conf`. A watchdog in the panel calls the agent's `redis.unstick` once a minute as the `scheduler` operator: the action logs in as the agent's Redis admin, sends `PING`, and only if the answer is BUSY sends `SCRIPT KILL` (3 tries, 1 s apart); it runs no other command. A kill or a failure is written to the audit log and sent as the `redis.stuck` alert (`redis.unstuck` when Redis answers again). Remaining limits: a script that has already written data cannot be killed by `SCRIPT KILL`; Redis then stays blocked until an admin restarts it, and the alert says so. Up to 2 s of blocking per script, and a site that starts a new script right away, are not prevented. The sites share Redis's memory and CPU, and a site can see other sites' key names (not values) with `SCAN`. Applications on a site get no Redis login at all; the Redis component serves the WordPress object cache only. A Redis installed before this version stays open until the first site turns the cache on or an admin runs **Lock Redis down** (`redis.secure`). Details in [site-performance.md](site-performance.md#how-redis-is-locked-down).
- **Presets** are a closed list. Laravel's web root moves to `public/public`, so the app and its `.env` are outside what the web server serves, and only `/index.php` runs (also for the front-controller preset), which shrinks what an uploaded `.php` file could do. Certificate challenges and the dotfile and no-exec rules are kept for every preset.
## Processes, Python apps, one-click apps and scheduled scans (feature E)

**Processes.** A process is a script of the site (or the Go app itself) with plain-word arguments, never a command line: the interpreter comes from the site, the script path is limited to letters, digits and `. _ - /` (it becomes a word of a unit file, where a space, `;`, `+`, `%` or `$` would change the command), and the arguments use the characters of scheduled tasks. It runs as the site's own user with the sandbox of the site's tasks or app service, a memory limit, a task limit, restart on failure with a cap, and `SocketBindDeny=any`, so it cannot listen on any address. It stops when the site is isolated and goes when the site goes. Its log is for administrators, like app logs.

**Python apps.** The entry is `module:callable`, identifier characters and dots only, and Gunicorn binds 127.0.0.1 on the site's port. No virtualenv and no `pip`: nothing is downloaded from PyPI.

**One-click apps.** Joomla 6.2.2 only, from one pinned URL (https, also on redirects) whose SHA-512 is in the program; it was checked against the SHA-256 Joomla publishes for the release. It is downloaded by an unprivileged sandbox, hashed while being read back (it is never trusted for its size or name), unpacked with no network and with links removed, and installed in a folder the web server does not serve, by Joomla's own command-line installer as the site's user, with the passwords on standard input. The web installer is removed before the files are made public, so no visitor can ever reach it. Nextcloud and Drupal are not offered yet (see [apps-and-processes.md](apps-and-processes.md)).

**Scheduled scans.** The panel calls the existing `site.scan` as the `scheduler` operator, one site at a time, so ClamAV keeps its sandbox (no network, 2 GB cap) and its memory check. Results keep at most twenty file names. The `scan.found` alert quotes up to five file names, which an attacker can choose; they are text in a JSON field of the webhook message, nothing else.
## Server health and operations

**Monitoring.** The panel asks the agent for `system.info` once a minute (as the fixed read-only actor `monitor`, viewer role, no second factor) and stores seven small numbers per minute in its own database for 14 days. Nothing else is collected. Alerts go only to the webhook already set under Notifications.

**Operating system updates.** `apt-get` runs in a throwaway systemd unit, like component installs, never inside the agent. The list comes from `apt-get -s upgrade --with-new-pkgs` (a simulation that needs no lock); package names and versions are checked against Debian's rules before they are shown or passed on, and "security only" installs exactly the names apt itself reported from a `-security` origin, after `--`. Changed configuration files are kept (`--force-confdef --force-confold`). The panel never reboots; it shows `/var/run/reboot-required`. Automatic updates write one fixed file, `/etc/apt/apt.conf.d/20auto-upgrades`; what gets installed is decided by the distribution's own `50unattended-upgrades` (security updates by default).

**Swap, time zone, host name.** Each is a fixed program with a validated value, run as root in a throwaway unit. The swap file is always `/swapfile-josjis`, a size from a fixed list, made only when at least 1 GB or a tenth of the disk stays free, and refused when the server already has swap Josjis did not make (a partition, zram, another file). `/etc/fstab` and `/etc/hosts` are read in full, changed only in the marked line (or the 127.0.1.1 line when it has the usual layout), staged in the agent's folder and renamed into place, so a crash leaves the old file or the new one. A time zone must match a strict pattern, be listed under `/usr/share/zoneinfo` and start with the `TZif` signature. A host name follows RFC 1123, lower case, at most 63 characters, never all digits. Limits: cloud-init may set the host name or `/etc/hosts` back at the next boot if it manages them; the agent and the panel keep showing the old host name until they restart (they run in their own UTS namespace).

**SSH keys.** Josjis's installer makes no login account, so the keys managed are those of the user with UID 1000 (the account a Debian or Ubuntu installer or cloud image creates); a server without one, or where its name, group or home folder look unusual, is refused. The agent never opens the user's folder as root: every read and write runs as that user in a throwaway unit (`systemd-run --uid`), so a link planted there leads only to files the user could change anyway. Only public keys that `golang.org/x/crypto/ssh` parses, of type Ed25519, ECDSA or RSA of 3072 bits or more, without options, are accepted; the line written is re-encoded from the parsed key with a comment reduced to safe characters, never the pasted text. Other lines (keys with options, comments) are kept byte for byte. At most 20 keys; the file is replaced atomically with mode 0600 in a 0700 folder; the last key can only be removed with an explicit confirmation.

**SFTP-only accounts per site** ([sftp-design.md](sftp-design.md)). A PHP site can have SFTP accounts that sign in with a public key only (no passwords at all: a key cannot be guessed and nothing secret passes through the panel), have no shell, no TTY and no forwarding, and are chrooted into a root-owned folder holding a bind mount of the site's own folder. Each is a second login name (derived from a hash, never chosen by a client) for the site's user ID, so what it writes belongs to the site and the read-only code mode applies as for PHP; symlinks and hard links are refused. The drop-in `/etc/ssh/sshd_config.d/josjis-sftp.conf` holds only `Match User` blocks for users Josjis made; it is checked by `sshd -t` together with the whole configuration before it replaces the old file, checked again in place, verified per user with `sshd -T`, and restored byte for byte on any failure; `/etc/ssh/sshd_config` is never changed. The systemd user manager of the site's user ID is masked while the site has accounts, so PHP cannot use an SFTP login to run programs outside its sandbox. Isolating a site removes the accounts' keys, ends their sessions and stops their mounts; removing a site deletes them.

## Prometheus endpoint and auto-heal

**Prometheus.** `GET /api/v1/metrics/prometheus` is off until an administrator turns it on. It is served only to an API token with the `metrics:read` scope, which exists for this route alone: the scope cannot be combined with another scope or a site limit, no other route accepts it, and the route itself refuses a browser session (the `api` wrapper's session fallback is closed by a check that the request came in with a token). The token goes through the normal token path: SHA-256 of the presented token looked up in the database, expiry, revocation and owner checks, per-address rate limit, failed guesses drawn from the sign-in budget. The data comes from actions that already exist (`system.info`, `site.list`, `cert.list`, `component.list`, `service.status`) called as the fixed `monitor` actor, cached for 15 seconds. No new agent action was added. Site domains appear as a label; nothing else that an administrator could not already read. See [prometheus.md](prometheus.md).

**Auto-heal.** Off by default, per service. The panel calls only `service.status` and the existing `service.restart` as the `scheduler` operator, for services on a fixed list derived from the component catalog, which the agent again checks against its own `serviceUnits` map. At most 3 attempts in 15 minutes with a growing pause, then it stops and alerts. It edits no configuration and runs nothing of its own; each attempt and the final give-up are in the audit log. Switching rules is administrator-only and session-only (no token). See [autoheal.md](autoheal.md).

## Uptime monitoring and the public status page

Full description in [uptime.md](uptime.md). The panel makes requests to addresses an administrator typed, so each one is treated as hostile.

- **Targets.** Only one of this server's own sites (or an alias, checked against the agent's site list when saved and at every run) or a public DNS name the administrator entered. IP addresses, ports in the name, `localhost` and names ending in `.local`, `.internal` and the like are refused when saved. A site that is gone is skipped, not reported down.
- **SSRF.** A check resolves the name itself and refuses it when any answer is loopback, private, link-local (the cloud metadata address included), carrier-grade NAT, multicast, unspecified or reserved (the same list the webhook uses). It then connects to one of those addresses, and the dialer checks the address again when the socket opens, so a name that changes its answer cannot slip in between. Redirects are followed at most three times, only to http or https, without credentials in the address, and each target goes through the same checks. There is no proxy, no cookie and no authorization header. Only GET is used; the response body is read only when a keyword is set, at most 64 KB; response headers are limited to 16 KB; the whole check has a 10 second limit; at most four checks run at once.
- **Nothing from the target is repeated.** A failed check records one of a fixed set of phrases and the status code, never any part of the response.
- **The public page** is off by default and answers `404` while off. It shows only the monitors marked public, by the display name and group the administrator chose, a state, 90-day bars and the incident notes. It never shows a host name, address, port, path, keyword, error text or the history of checks. It is rendered by the server from a fixed template with all text escaped, has no script and no inline style attribute (the single style sheet is allowed by hash), and sends `Content-Security-Policy: default-src 'none'; style-src 'sha256-...'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'`, `Cache-Control: no-store`, `nosniff` and no referrer. It is rate limited per address and rendered at most once every five seconds. The panel keeps checking the `Host` header for it like for everything else, so it is reached only through a reverse proxy that you set up and a host name you add with `--allow-host`.
- **Writes** need the admin role and are written to the audit log (`uptime.monitor.add`, `.change`, `.delete`, `.check`, `uptime.page`, `uptime.incident.*`).
