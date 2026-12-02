# Security

Security is a design requirement. This document lists the rules that must not be broken and the threat model.

## Principles that must not be broken

1. **Separate the processes.** The UI runs without root. A small privileged agent accepts only actions from a fixed list.
2. **The panel is not exposed to the internet.** By default it listens only on `127.0.0.1` (access through an SSH tunnel). A private network or an IP allowlist applies only if the user configures it.
3. **2FA is mandatory** for all users, with a login attempt limit.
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

**Copies of backups outside the server.** The upload runs in a sandbox that is not root (a dynamic user with no privileges and no filesystem of its own to speak of). Its settings arrive as a systemd credential only it can read and the backup arrives on its standard input, opened by systemd, so it never sees the backup folder. It is allowed to reach the network and nothing else; it refuses loopback and link-local addresses, also in the unit itself. The backup is already encrypted when it leaves. The secret key is readable by root only, is never shown, logged or put on a command line, and is removed from error messages.

**Scheduled tasks.** A task is a PHP script path inside the site (letters, digits and . _ - / only, because the path becomes a word of a unit file) or one of six fixed WordPress tasks, with plain-word arguments and a schedule made from numbers, run by a systemd timer as the site's own user in the same sandbox as WordPress cron. There is no command line to inject into.

**Several PHP versions.** Extra PHP versions come from the Sury repository, a third party, so Josjis adds it only when an administrator asks, with a fresh code. Its signing key is built into the program and trusted for that one source only; the repository has a low priority, except that `php-common` must match, which can replace the distribution's PHP packages of the same version with Sury's builds. Nothing from it is installed unless you install a PHP version. It can be removed from the same page.

**Managing WordPress from the panel.** The panel manages a site's plugins, themes, users and settings with WP-CLI. It is one pinned release (the SHA-512 is in the program, so a changed file is never run), downloaded over HTTPS in a sandbox without privileges. It runs as the site's own system user, sees only that site's folder under `/var/www`, has no network unless a task downloads from wordpress.org, and is never given a command line from the browser: each operation is one of a fixed list with a validated name. A password reaches it on standard input, and WP-CLI's echo of it is removed from every answer. A one-click login is a hash stored in the site's own database for two minutes, used once, by a small file that belongs to root.

After a hack, the order is: back up the site, take it offline (its code stops, its network is cut, nothing is deleted), restore a clean backup or update, change the database password and keys, change the WordPress administrator passwords, and bring it back.

Limits. A flaw in the kernel can break out of every one of these walls; for very valuable sites use a separate server. The built-in scanner knows common signs only. Whether a plugin is known to be vulnerable is not checked, because that needs a paid vulnerability feed; only whether it is outdated or missing from wordpress.org.

## Performance tab of a site (php.ini, page cache, object cache, presets)

Details in [site-performance.md](site-performance.md). The security points:

- **php.ini settings are a closed list** (`display_errors`, `error_reporting`, `max_input_vars`, `max_input_time`, `session.gc_maxlifetime`, `date.timezone`, `opcache.enable`), each an enum, a number in a range or one of a built-in list of time zones, checked when saved and again when the pool is written. Nothing that weakens the sandbox can be set: `disable_functions`, `open_basedir`, `auto_prepend_file`, `allow_url_include` and the temp and session folders stay as Josjis writes them. They are `php_admin_*` values, so the site's code cannot change them back.
- **Page cache (Nginx)**: logged-in WordPress users, commenters, carts, admin and login pages, non-GET requests and every request with an `Authorization` header bypass the cache, and pages that set a cookie are never stored, so one visitor's private page is not served to another. Each site has its own zone and folder (`/var/cache/nginx/josjis/<domain>`, owned by the web server's user, 0700). Emptying it goes through a handle that cannot leave the folder and never follows a link; a cache folder that is a link is refused. The agent's unit gains `CacheDirectory=nginx/josjis`, the only new writable place.
- **Object cache (Redis)**: the plugin comes from wordpress.org and is installed by WP-CLI as the site's own user, the same way as other plugins; the drop-in is copied by the agent through a handle that stays inside the site's folder, and another plugin's drop-in is never replaced. Redis stays bound to localhost. Sites share it with separate key prefixes and database numbers, which keep keys apart but are not a security boundary: without per-site Redis credentials, one site's code could read another's cache.
- **Presets** are a closed list. Laravel's web root moves to `public/public`, so the app and its `.env` are outside what the web server serves, and only `/index.php` runs (also for the front-controller preset), which shrinks what an uploaded `.php` file could do. Certificate challenges and the dotfile and no-exec rules are kept for every preset.
