# Roadmap

Principle: ship a thin slice safely and cleanly first, then add options through the driver system. A loose foundation is hard to fix later.

## Phase 0: Design and decisions

- [x] UI design: 40 panel screens (light and dark) and the SSH vault app
- [x] Feature, architecture, and security documents
- [x] Additional screens (first-run, deploy, env, security checklist, permission review, component settings)
- [x] Screens: mobile layout, loading and error states, website details, component settings (change password is on the Account page)
- [ ] Settle the items in [decisions.md](decisions.md)

## Phase 1: Foundation

Goal: an empty, secure panel that can be installed and reached.

- [x] Privileged agent with a fixed action list and audit log
- [x] Non-root web UI and API, login with 2FA, roles
- [x] Passkeys (WebAuthn): up to five per user, as the second step or (optional, per user) passwordless sign-in; see [passkeys.md](passkeys.md). Not built: a panel-wide policy that requires them, attestation, RS256
- [x] Initial access through an SSH tunnel (panel on `127.0.0.1`), on a random port for a fresh install (20000 to 31999; older installs keep 8888)
- [x] The installer asks how to reach the panel: SSH tunnel, WireGuard, Tailscale (guidance only) or an opt-in public address; `josjis access ...` changes it later ([private-access.md](private-access.md)). Unit-tested with fakes; WireGuard and Tailscale not run on a real server
- [x] Opt-in public mode by IP address: a Let's Encrypt certificate for the address from Josjis' own ACME client, a daily renewal timer, port 80 next to a running nginx, Apache or Caddy through a temporary block, a self-signed fallback, a domain later from Settings ([public-mode.md](public-mode.md)). Run on a real server by IP with nginx; Apache, Caddy and the domain from Settings not run
- [x] Hardening for a publicly reachable panel: locks per account and source address (`josjis unlock-user`), TLS required for `--allow-public` with certificate reload, `--trusted-proxy`, a cap on concurrent password checks and on connections, a webhook body cap, the Adminer link bound to its opener, SSH key changes approved on the server (`josjis ssh-keys allow`), a verified copy for `update.apply`, Docker Hub images only, link-local addresses denied in sandboxes. Mostly run on real servers (see [todo.md](todo.md))
- [x] Footprint budget: the idle memory of the panel and agent is measured in CI (`TestIdleMemoryBudget`) ([performance.md](performance.md))
- [x] RAM, CPU, and disk detection to choose a tuning profile
- [x] Install script, release checksums and a build provenance attestation (a separate release-signing key is not built)
- [x] First-run wizard
- [x] One path for UI and API, with audit log. Checked in the code (2026-12-04): the browser pages are static files (`internal/web/static/*.js`) that call only `/api/v1/...` routes, and every one of those routes is registered once in `internal/web/server.go` or an `extraRoutes` `init()` behind `authed` (browser session), `api` (session or token, `internal/web/tokens.go`), `public` (sign-in steps) or `artifactKey`; there is no second, UI-only route for an action (`TestEveryAPIRouteIsGuarded` in `internal/web/routes_audit_test.go`; the CLI and the MCP server use the same routes). A route calls the agent through `callAgent` with the caller's actor and the session's last second-factor time, and the agent's closed action list (`internal/actions`, `Default()`) decides role and fresh-code rules again, so a token or a session of the same role gets the same answer, except that a token is capped at operator, has no fresh code and reaches only the `api` routes. Two exceptions that are not a second path to an action: `GET /metrics/prometheus` answers tokens only, and `/adminer/{token}/...` is a page opened with the address that an administrator's session asked for. There is no separate service layer package: the "layer" is the route handlers plus the agent's action list

## Phase 2: First useful slice

Goal: deploy a Go application from Git, safely.

- [x] Caddy driver, with tuning profile
- [x] Go runtime driver, with tuning profile
- [x] PostgreSQL driver, with tuning profile
- [x] Firewall driver (optional) and private network (optional)
- [x] Wizard shows estimated RAM cost per component
- [x] Component settings (database tuning) in the Components page. Version selection at install is not built: each supported distribution packages one version of PHP, Go and Node.js. Several PHP versions are on the roadmap below, and need a decision about repositories from outside the distribution ([decisions.md](decisions.md))
- [x] Testing on 256 MB and 512 MB VMs (512 MB runs WordPress; 256 MB does not, see [performance.md](performance.md))
- [x] Add website, automatic SSL
- [x] Deploy from Git: deploy key, build log, releases, rollback
- [x] Encrypted environment variables
- [x] `/api/v1` API: scoped tokens, jobs and SSE (`GET /jobs/{id}/events`), OpenAPI specification (routes, roles and scopes only, generated from the route table). Not built, although earlier versions of this line said so: pending requests for sensitive actions (a token simply has no route for an action that needs a fresh second factor; see [api.md](api.md) and [security.md](security.md))
- [x] CrowdSec (optional, from the distribution repositories)
- [x] Encrypted backups and cron jobs

## Phase 3: Broaden the options

- [x] Nginx driver
- [x] Node.js driver
- [x] MySQL or MariaDB driver
- [x] Low-RAM servers: a memory check before every install refuses what would not fit (CrowdSec and ClamAV included) unless forced
- [x] Artifact mode for deploys (build in CI): a per-site upload key that can only offer a build, activation by an administrator with a fresh second factor ([artifact-deploy-design.md](artifact-deploy-design.md); run on a real server for a static site; apps are unit-tested only)
- [x] Opt-in auto-activation of a build from CI (`git push` -> GitHub Actions -> upload -> live with no one in the loop): off by default per site, pinned to one branch, enabled only with a fresh second factor and the typed domain, rechecked in the agent, put-back on failure, switched off after three failures in a row, audited; artifact keys can be pinned to a branch and to source addresses. Builds from CI is the main deployment path, Git deploy is secondary ([artifact-deploy-design.md](artifact-deploy-design.md#as-built-auto-activation), [deploy-git.md](deploy-git.md)). Run end to end on real servers on 2026-12-04 with uploads by `curl`; a real GitHub Actions run not yet
- [x] Outgoing webhook alerts
- [x] A command-line client (`josjis status`, `josjis api ...`) and an MCP server
- [x] GitHub and GitLab webhooks
- [x] Log viewer and dashboard charts

## Phase 4: Extras

- [x] PHP-FPM
- [x] Several PHP versions side by side, with a version chosen per site, from the Sury repository as an explicit step with a pinned signing key ([decisions.md](decisions.md)). The Add website wizard and `POST /sites` (`php_version`) choose the version when a site is created. Not yet: the memory estimate per version
- [x] Backups: a daily schedule on the Backups page and copies to S3-compatible storage (not built: SFTP, and keeping only the newest copies remotely)
- [x] Aliases and redirect names per site, scheduled tasks per PHP site, request statistics and per-site logs, and Adminer for one database at a time
- [x] Redis
- [x] Redis watchdog: `busy-reply-threshold`, `maxmemory` with `allkeys-lru`, and `redis.unstick` (SCRIPT KILL when Redis is BUSY) every minute with `redis.stuck`/`redis.unstuck` alerts
- [x] Per-site Redis instances (opt-in: a sandboxed service per site on its own unix socket, with its own memory cap and ACL, so a runaway Lua script blocks only that site; the watchdog restarts a blocked instance). Checked on a real server (Redis 8: switch on, WordPress caching through the socket, a stuck script killed, switch off); no card on the System page shows the watchdog yet
- [x] Apache
- [x] MongoDB 9.0 from MongoDB's own repository as an explicit step with a pinned signing key, on Debian 12/13 amd64 and Ubuntu 24.04 amd64/arm64: install, locked-down configuration and sandbox, databases with their own users, encrypted backups and restores, tuning and the memory check ([mongodb-design.md](mongodb-design.md)). Checked on a real Debian 13 amd64 server (2026-12-03); Ubuntu, Debian 12 and arm64 not yet
- [ ] OpenLiteSpeed: not planned (decided 2026-12-03: not important enough for users; a design is kept in [openlitespeed-design.md](openlitespeed-design.md))
- [x] File manager (PHP sites)
- [x] Docker (containers the panel creates, with fixed limits)
- [x] Per-branch preview: a staging-style copy per branch on its own address, protected, removed when the branch is deleted or after a set time, with a memory-aware limit; Caddy only ([artifact-deploy-design.md](artifact-deploy-design.md); unit-tested, not yet run on a real server)
- [x] Full security checklist and permission review (the Hardening and Agent permissions pages)
- [x] Dark UI version
- [x] The Add website wizard (category, type, details, account) with the official logos of WordPress, Laravel, Symfony, Nextcloud, Joomla, n8n, Go, Node.js, Python, PHP and HTML5; products are chosen when a site is created; site tabs always shown; the Deployments page as a bento with a terminal-style output in a dialog; Settings has a Panel address card; the sign-in page shows how the panel was opened. Syntax- and build-checked; not looked at in a real browser
- [x] Light theme: Dark (default), Light or Follow the system, chosen per browser under Settings → Account → Appearance; the public status page follows the system setting

## Phase 5: Multiple servers

- [x] Connect two or more servers under one panel (a relay per server; mutual TLS with pinned fingerprints)
- [x] Load balancing for an app: round robin, least busy or failover across servers, with health checks, and weights on Nginx and Apache
- [x] Failover between backends: traffic moves to a healthy server when one stops answering ; the entry server itself can share a floating address with a second server (Keepalived)
- [x] Environment variables and webhooks kept per server; copy a site (and its WordPress database) to another server
- [x] Keeping data in sync between servers, and a database that is not a single point of failure: one-way site file sync to a managed server (scheduled or manual, versioned, read-only, verified by hashes; see [multi-server.md](multi-server.md)), and PostgreSQL primary and replica with assisted failover (detection from three places, an alert, a fenced promote; see [replication.md](replication.md)). Automatic failover is not built, on purpose (see [replication.md](replication.md#why-there-is-no-automatic-mode)); MariaDB primary and replica with GTIDs and an assisted, fenced promote is built too (planned switch with the old primary made read-only first, or a promote with unknown lag behind two confirmations; see [replication.md](replication.md#mariadb-replication)). File sync, MariaDB replication and PostgreSQL assisted failover ran on two real servers on 2026-12-03 and 2026-12-04 (see [todo.md](todo.md)); load balancing and the floating address are unit-tested only

## Before the first public release

- [x] Self-audit of the agent action list and parameter validation
- [x] Malicious-input tests for every action
- [x] `SECURITY.md` and a disclosure policy
- [x] Signed releases and a verification guide (provenance needs a public repository)
- [x] License chosen

## Next: what other panels have that Josjis does not yet

Ordered by how often people need it and how well it fits Josjis's rule of a closed list of actions (no free text that reaches a config file or a shell). Each item says what it is made of.

### A. Per-site access control and hardening (small, closed choices) — built in 0.32.0 except where noted
- [x] Password protection of a whole site or one path (basic auth): users with hashed passwords, a path from a fixed form.
- [x] Allow or deny by IP or range, per site or path.
- [x] Rate limit per site (requests per second per address, with a fixed burst) and a block list of user agents from a small built-in list.
- [x] Security headers as choices (HSTS, X-Frame-Options, Referrer-Policy, a basic Content-Security-Policy preset) and forced HTTPS or www.
- [x] Hotlink protection for images.

### B. PHP and caching
- [x] php.ini settings from a closed list: OPcache on and sizes, `max_input_vars`, `display_errors`, `session` lifetime, `date.timezone`.
- [x] Page cache for Nginx (FastCGI cache) with a purge button, and the Redis object cache for WordPress.
- [x] Preset rewrite rules for common apps (Laravel, single-page apps, front controller) instead of free Nginx snippets.

### C. Certificates
- [x] Upload a certificate and key of your own.
- [x] Wildcard certificates and DNS validation through a few providers (Cloudflare first), with the provider's token kept like the backup secret.
- [x] Certificate expiry list and alerts.

### D. Server health and operations
- [x] History of CPU, memory, disk and network for days, kept small in the panel's own database, with alerts over a threshold (the webhooks already exist).
- [x] Operating system updates from the panel: list, apply, unattended-upgrades on or off, reboot reminder.
- [x] Swap, time zone and host name from the panel.
- [x] SSH keys of the server's login user (list, add, remove). SFTP accounts per site are built (docs/sftp-design.md; checked on the public sshd of a real server).
- [x] Prometheus endpoint with a dedicated read-only `metrics:read` token, off by default ([prometheus.md](prometheus.md)).
- [x] Auto-heal: restart a stopped managed service, per-service opt-in, at most 3 attempts in 15 minutes, then alert ([autoheal.md](autoheal.md)). Not built: fail2ban (CrowdSec already does that job) and healing on other servers.

### E. Apps
- [x] One-click Joomla and Nextcloud from pinned releases (Nextcloud with its own closed web server preset, its data outside the web root and a memory check), and n8n from its Docker image pinned by digest behind a reverse-proxy site (Nextcloud checked on a real server with Nginx; n8n partly, by hand, because the panel refuses it on 1 GB beside MariaDB). Laravel is deliberately not a one-click app (no release with its dependencies, and Composer would run unpinned code on the server): build-elsewhere guidance in apps-and-processes.md instead. Not built: Drupal and Ghost (dropped from scope).
- [x] Python (WSGI, through Gunicorn) apps next to Go and Node.js.
- [x] A process manager for workers and queues: named processes with a fixed start command per app, run like the app services.
- [x] Staging in one click with a push back to live. WordPress (`wp.clone` staging and `wp.push`, docs/staging-design.md) and static, PHP and app sites (`site.stage`, `site.push`, docs/staging-generic-design.md: files, chosen environment variables and a database push that either replaces everything or, with schema only, adds the new tables, columns, indexes and constraints and keeps the live rows, with a pre-push backup and an undo). Run on a real server for static sites, PHP with MariaDB, PostgreSQL through the database loader (copy, push, undo) and the schema-only push on MariaDB 11.8 and PostgreSQL 17; Go, Node.js and Python app sites are unit-tested only.
- [x] Malware scan on a schedule, with an alert.
- [x] A request filter (a small, fixed set of rule groups in front of the site, on Nginx, Apache and Caddy): docs/waf-design.md. ModSecurity with the Core Rule Set is not planned (decided 2026-12-03); a design is kept in [modsecurity-design.md](modsecurity-design.md).

### F. Team and automation
- [x] Users with access to chosen sites only.
- [x] Per-site API tokens.
- [x] An activity page per site from the audit log.
- [x] `josjis export` and `josjis apply`: sites and settings as a JSON file, dry run by default, never deletes without `--prune` and a `managed` list, nothing a token cannot do ([iac.md](iac.md)). Not covered because the API has no routes for them yet: SFTP accounts and WAF filter groups.

### G. Uptime and a public status page
- [x] Monitors of this server's sites or of a public host name: HTTP(S) (status code, optional text), TCP or ping (ICMP echo through an unprivileged ICMP datagram socket, 3 requests, failed when all are lost; needs `net.ipv4.ping_group_range` to include the panel's group, the systemd default; run on a real Debian 13 server over IPv4 and IPv6), every 1 to 60 minutes, 90 days of daily results and the last 100 checks, `monitor.down` and `monitor.up` alerts ([uptime.md](uptime.md)).
- [x] An optional public status page (`/status`, off by default) with component groups, 90-day bars and manual incident notes. Not built: checks from outside this server, maintenance windows, subscribers by e-mail.

### To build
Decided to build, in no fixed order. Each one still needs a short design first.
- [x] MongoDB, from the vendor's repository: built, checked on Debian 13 amd64 (2026-12-03); Ubuntu and arm64 not yet.
- [x] Schema-only push for staging (step 5 of [staging-generic-design.md](staging-generic-design.md)): built and run on a real server for MariaDB 11.8 and PostgreSQL 17.
- [x] More one-click apps: Nextcloud (checked on a real server with Nginx) and n8n (checked partly by hand; the panel refuses it on 1 GB beside MariaDB) built; Laravel is guidance only, because Composer cannot be pinned; Drupal and Ghost were dropped.
- [x] MariaDB replication with an assisted promote: built and run on two real servers (2026-12-03 and 2026-12-04).
- [x] ICMP ping in uptime monitors: built with an unprivileged socket and run on a real server.
- [x] Light theme: built, checked in a browser on the main pages only.
- [x] Delete a site's files, system user and logs with the site (`site.remove` with `delete_files`): built and run on a real server.
- [x] Site file sync, relay between servers, MariaDB replication and PostgreSQL assisted failover: built and run on two real servers.
- [ ] PHP sites in Deploy from Git and in artifact mode (Laravel, Symfony, WordPress custom; open only for what is listed as not built below): the build runs in CI, including `vendor/`; nothing from the repository runs on the server. Design: [php-deploy-design.md](php-deploy-design.md). **Phase 1 built, run on a real server with Nginx** (2026-12-03; Apache, Caddy and a real Laravel or Symfony app not yet): release mode for new or empty PHP sites (Laravel, front controller, plain PHP), artifact activation and Git deploy into it, `data/` linked in, the HTTP check after a switch with put-back, rollback, processes and tasks on `current/`, backups and restore; see [deploy-git.md](deploy-git.md#php-sites-release-mode). **Phase 2 built, run on a real server with Nginx and small fake apps** (2026-12-04): prepared releases (a deploy or a build stops before the switch), `release.run` (one framework command of a fixed list, run as the site in the processes' sandbox by an administrator with a fresh code; a migration only after a backup of the database the site uses), `release.switch` with a FastCGI check of the new release before the switch, `release.discard`; never from a webhook ([deploy-git.md](deploy-git.md#release-commands-phase-2-run-on-a-real-server-with-nginx-2026-12-04)). Not built: the chained "activate with commands" dialog, converting existing sites, the WordPress theme or plugin folder deploy, staging, previews and sync of release-mode sites (phase 3). The rest must run on a real server first ([todo.md](todo.md)).
- [ ] Python apps in Deploy from Git and in artifact mode that really work: define what a release holds (the code and a virtual environment that matches the server's Python and architecture, or wheels), check it, and run it on a real server. Today it is unit-tested only.
- [ ] Run Node.js and Python deploys from Git on a real server, to see that what the docs list as supported works.

- [ ] A Josjis mobile app that carries its own tunnel, so a phone can reach a panel that listens only on a private address without a separate VPN app. Planned shape: an SSH tunnel inside the app (a local forward to the panel's loopback port, no operating-system VPN permission), with the key kept in the Keychain or Keystore. On the server side a "mobile access key" feature: a dedicated account with no shell and a key restricted in `authorized_keys` (`restrict`, `permitopen` to the panel's address only); sign-in to the panel stays password plus second factor or passkey. A first version can be a thin app that loads the existing web UI (tested at 375 px) through the tunnel; a native app comes later. WireGuard inside the app is the alternative for many servers or users. Needs a design first, starting with the server-side key feature. The mobile app will use the panel's terminal (previous item) through the same tunnel. Alerts to a closed phone still go through outgoing webhooks to a push service such as ntfy.

- [ ] A terminal in the panel (and so in the mobile app, always through its tunnel). Decided 2026-12-03 after weighing the risk: a panel that listens only on a private address can only be reached from the private network or a tunnel, so a bug that bypasses sign-in is exposed only to someone already inside it. Conditions: off by default; administrators only; a fresh second factor every time a terminal is opened; the session ends after 5 minutes without input and after a maximum total time; opening, closing and the source address go to the audit log (not the keystrokes, unless recording is turned on); it runs as an unprivileged user without sudo by default, and root only through a separate step with a fresh second factor; and **it refuses to open whenever the panel is reachable from the public internet** (for example a reverse proxy or `--allow-host` that points at the panel's sign-in or API). Needs a design first (a pty owned by the agent, a closed action to start it, a WebSocket from the panel, limits on sessions and output, a kill switch). Design written 2026-12-03, not built: [terminal-design.md](terminal-design.md) (threat model, how "public" is detected, the agent's pty and sandbox, the root step, audit, the page, tests, phases and open questions).

### Postponed
- A built-in mail server: the work that matters is operational (IP reputation, SPF, DKIM, DMARC, spam, blacklists), not code. A smaller option may come first: sending mail through an external SMTP relay.

### Not planned
A shell in the browser and free-text web server configuration: each one gives a stolen session too much. Also not planned: PHP settings that weaken the sandbox, and fail2ban (CrowdSec already does that job). Decided not to build on 2026-12-03, because they are not important enough for users (designs are kept): OpenLiteSpeed ([openlitespeed-design.md](openlitespeed-design.md)), ModSecurity with the Core Rule Set ([modsecurity-design.md](modsecurity-design.md)), automatic database failover ([failover-auto-design.md](failover-auto-design.md)), and previews made by a push without a person ([preview-auto-design.md](preview-auto-design.md)).

The list of known gaps, untested areas and small jobs after 0.37.1 is in [todo.md](todo.md).
