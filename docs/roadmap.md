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
- [x] Initial access through an SSH tunnel (panel on `127.0.0.1`)
- [x] Footprint budget: the idle memory of the panel and agent is measured in CI (`TestIdleMemoryBudget`) ([performance.md](performance.md))
- [x] RAM, CPU, and disk detection to choose a tuning profile
- [x] Install script and signed releases
- [x] First-run wizard
- [ ] Shared service layer for UI and API, with audit log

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
- [x] `/api/v1` API: scoped tokens, jobs and SSE, pending requests for sensitive actions, OpenAPI specification (partly)
- [x] CrowdSec (optional, from the distribution repositories)
- [x] Encrypted backups and cron jobs

## Phase 3: Broaden the options

- [x] Nginx driver
- [x] Node.js driver
- [x] MySQL or MariaDB driver
- [x] Low-RAM servers: a memory check before every install refuses what would not fit (CrowdSec and ClamAV included) unless forced
- [x] Artifact mode for deploys (build in CI): a per-site upload key that can only offer a build, activation by an administrator with a fresh second factor ([artifact-deploy-design.md](artifact-deploy-design.md); run on a real server for a static site; apps are unit-tested only)
- [x] Outgoing webhook alerts
- [x] A command-line client (`josjis status`, `josjis api ...`) and an MCP server
- [x] GitHub and GitLab webhooks
- [x] Log viewer and dashboard charts

## Phase 4: Extras

- [x] PHP-FPM
- [x] Several PHP versions side by side, with a version chosen per site, from the Sury repository as an explicit step with a pinned signing key ([decisions.md](decisions.md)). Not yet: choosing the version when a site is created, and the memory estimate per version
- [x] Backups: a daily schedule on the Backups page and copies to S3-compatible storage (not built: SFTP, and keeping only the newest copies remotely)
- [x] Aliases and redirect names per site, scheduled tasks per PHP site, request statistics and per-site logs, and Adminer for one database at a time
- [x] Redis
- [x] Redis watchdog: `busy-reply-threshold`, `maxmemory` with `allkeys-lru`, and `redis.unstick` (SCRIPT KILL when Redis is BUSY) every minute with `redis.stuck`/`redis.unstuck` alerts
- [x] Per-site Redis instances (opt-in: a sandboxed service per site on its own unix socket, with its own memory cap and ACL, so a runaway Lua script blocks only that site; the watchdog restarts a blocked instance). Checked on a real server (Redis 8: switch on, WordPress caching through the socket, a stuck script killed, switch off); no card on the System page shows the watchdog yet
- [x] Apache
- [x] MongoDB 9.0 from MongoDB's own repository as an explicit step with a pinned signing key, on Debian 12/13 amd64 and Ubuntu 24.04 amd64/arm64: install, locked-down configuration and sandbox, databases with their own users, encrypted backups and restores, tuning and the memory check ([mongodb-design.md](mongodb-design.md)). Unit-tested only, **not tested on a real system yet**
- [ ] OpenLiteSpeed: not planned (decided 2026-12-03: not important enough for users; a design is kept in [openlitespeed-design.md](openlitespeed-design.md))
- [x] File manager (PHP sites)
- [x] Docker (containers the panel creates, with fixed limits)
- [x] Per-branch preview: a staging-style copy per branch on its own address, protected, removed when the branch is deleted or after a set time, with a memory-aware limit; Caddy only ([artifact-deploy-design.md](artifact-deploy-design.md); unit-tested, not yet run on a real server)
- [x] Full security checklist and permission review (the Hardening and Agent permissions pages)
- [x] Dark UI version
- [x] Light theme: Dark (default), Light or Follow the system, chosen per browser under Settings → Account → Appearance; the public status page follows the system setting

## Phase 5: Multiple servers

- [x] Connect two or more servers under one panel (a relay per server; mutual TLS with pinned fingerprints)
- [x] Load balancing for an app: round robin, least busy or failover across servers, with health checks, and weights on Nginx and Apache
- [x] Failover between backends: traffic moves to a healthy server when one stops answering ; the entry server itself can share a floating address with a second server (Keepalived)
- [x] Environment variables and webhooks kept per server; copy a site (and its WordPress database) to another server
- [x] Keeping data in sync between servers, and a database that is not a single point of failure: one-way site file sync to a managed server (scheduled or manual, versioned, read-only, verified by hashes; see [multi-server.md](multi-server.md)), and PostgreSQL primary and replica with assisted failover (detection from three places, an alert, a fenced promote; see [replication.md](replication.md)). Automatic failover is not built, on purpose (see [replication.md](replication.md#why-there-is-no-automatic-mode)); MariaDB primary and replica with GTIDs and an assisted, fenced promote is built too (planned switch with the old primary made read-only first, or a promote with unknown lag behind two confirmations; see [replication.md](replication.md#mariadb-replication)). Only tested against fake agents and fake runners, not two real servers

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
- [x] One-click Joomla and Nextcloud from pinned releases (Nextcloud with its own closed web server preset, its data outside the web root and a memory check), and n8n from its Docker image pinned by digest behind a reverse-proxy site (unit-tested only). Laravel is deliberately not a one-click app (no release with its dependencies, and Composer would run unpinned code on the server): build-elsewhere guidance in apps-and-processes.md instead. Not built: Drupal and Ghost (dropped from scope).
- [x] Python (WSGI, through Gunicorn) apps next to Go and Node.js.
- [x] A process manager for workers and queues: named processes with a fixed start command per app, run like the app services.
- [x] Staging in one click with a push back to live. WordPress (`wp.clone` staging and `wp.push`, docs/staging-design.md) and static, PHP and app sites (`site.stage`, `site.push`, docs/staging-generic-design.md: files, chosen environment variables and a database push that either replaces everything or, with schema only, adds the new tables, columns, indexes and constraints and keeps the live rows, with a pre-push backup and an undo). The schema-only push is unit-tested only; it has not run on a real server. Run on a real server for static sites, and for PHP with MariaDB and Python-style apps with PostgreSQL through the database loader (copy, push, undo); Go/Node/Python app sites are unit-tested only.
- [x] Malware scan on a schedule, with an alert.
- [x] A request filter (a small, fixed set of rule groups in front of the site, on Nginx, Apache and Caddy): docs/waf-design.md. ModSecurity with the Core Rule Set is not planned (decided 2026-12-03); a design is kept in [modsecurity-design.md](modsecurity-design.md).

### F. Team and automation
- [x] Users with access to chosen sites only.
- [x] Per-site API tokens.
- [x] An activity page per site from the audit log.
- [x] `josjis export` and `josjis apply`: sites and settings as a JSON file, dry run by default, never deletes without `--prune` and a `managed` list, nothing a token cannot do ([iac.md](iac.md)). Not covered because the API has no routes for them yet: SFTP accounts and WAF filter groups.

### G. Uptime and a public status page
- [x] Monitors of this server's sites or of a public host name: HTTP(S) (status code, optional text), TCP or ping (ICMP echo through an unprivileged ICMP datagram socket, 3 requests, failed when all are lost; needs `net.ipv4.ping_group_range` to include the panel's group, the systemd default; only unit-tested and pinged to loopback, not run on a real server), every 1 to 60 minutes, 90 days of daily results and the last 100 checks, `monitor.down` and `monitor.up` alerts ([uptime.md](uptime.md)).
- [x] An optional public status page (`/status`, off by default) with component groups, 90-day bars and manual incident notes. Not built: checks from outside this server, maintenance windows, subscribers by e-mail.

### To build
Decided to build, in no fixed order. Each one still needs a short design first.
- [x] MongoDB, from the vendor's repository: built, not tested on a real system yet.
- [x] Schema-only push for staging (step 5 of [staging-generic-design.md](staging-generic-design.md)): built and run on a real server for MariaDB 11.8 and PostgreSQL 17.
- [x] More one-click apps: Nextcloud and n8n built (unit-tested only); Laravel is guidance only, because Composer cannot be pinned; Drupal and Ghost were dropped.
- [x] MariaDB replication with an assisted promote: built, not tested on two real servers.
- [x] ICMP ping in uptime monitors: built with an unprivileged socket and run on a real server.
- [x] Light theme: built, checked in a browser on the main pages only.
- [ ] PHP sites in Deploy from Git and in artifact mode (Laravel, Symfony, WordPress custom): the build runs in CI, including `vendor/`; nothing from the repository runs on the server. Design: [php-deploy-design.md](php-deploy-design.md). **Phase 1 built, unit-tested only** (2026-12-03): release mode for new or empty PHP sites (Laravel, front controller, plain PHP), artifact activation and Git deploy into it, `data/` linked in, the HTTP check after a switch with put-back, rollback, processes and tasks on `current/`, backups and restore; see [deploy-git.md](deploy-git.md#php-sites-release-mode). Not built: release commands and migrations (phase 2), converting existing sites, the WordPress theme or plugin folder deploy, staging, previews and sync of release-mode sites (phase 3). Must run on a real server first ([todo.md](todo.md)).
- [ ] Python apps in Deploy from Git and in artifact mode that really work: define what a release holds (the code and a virtual environment that matches the server's Python and architecture, or wheels), check it, and run it on a real server. Today it is unit-tested only.
- [ ] Run Node.js and Python deploys from Git on a real server, to see that what the docs list as supported works.

- [ ] A Josjis mobile app that carries its own tunnel, so a phone can reach a panel that listens only on a private address without a separate VPN app. Planned shape: an SSH tunnel inside the app (a local forward to the panel's loopback port, no operating-system VPN permission), with the key kept in the Keychain or Keystore. On the server side a "mobile access key" feature: a dedicated account with no shell and a key restricted in `authorized_keys` (`restrict`, `permitopen` to the panel's address only); sign-in to the panel stays password plus second factor or passkey. A first version can be a thin app that loads the existing web UI (tested at 375 px) through the tunnel; a native app comes later. WireGuard inside the app is the alternative for many servers or users. Needs a design first, starting with the server-side key feature. The mobile app will use the panel's terminal (previous item) through the same tunnel. Alerts to a closed phone still go through outgoing webhooks to a push service such as ntfy.

- [ ] A terminal in the panel (and so in the mobile app, always through its tunnel). Decided 2026-12-03 after weighing the risk: a panel that listens only on a private address can only be reached from the private network or a tunnel, so a bug that bypasses sign-in is exposed only to someone already inside it. Conditions: off by default; administrators only; a fresh second factor every time a terminal is opened; the session ends after 5 minutes without input and after a maximum total time; opening, closing and the source address go to the audit log (not the keystrokes, unless recording is turned on); it runs as an unprivileged user without sudo by default, and root only through a separate step with a fresh second factor; and **it refuses to open whenever the panel is reachable from the public internet** (for example a reverse proxy or `--allow-host` that points at the panel's sign-in or API). Needs a design first (a pty owned by the agent, a closed action to start it, a WebSocket from the panel, limits on sessions and output, a kill switch).

### Pro: a hosted dashboard (after 1.0 and a security audit)
Free stays self-hosted, as it is today. A paid Pro plan would let people open their panel from a dashboard on the project's own domain, without an SSH tunnel or VPN, the way RunCloud works. Nothing is decided or built; what is known:
- **Shape:** the server runs an outbound-only tunnel client to the hosted side, which forwards requests to the server's panel (the existing web UI is reused). Nothing on the server listens on a public address.
- **Hosted side:** accounts and organisations, enrolling a server with a one-time key, billing, support, and keeping customers apart. This part is new code and can be commercial; the panel and agent stay AGPL-3.0 (the author holds the copyright).
- **Baseline (enough to launch, as other hosted panels do):** the stored data is encrypted in the database with authenticated encryption (for example AES-GCM) and the key is kept outside the database and outside its backups (a file readable only by the application's user), so a database dump or a stolen backup cannot be read; encrypted backups; no secrets in logs; 2FA for administrators; hardened, patched servers.
- **Heavier layers, considered later if customers need them:** sign-in, second factor and session cookies pass through the hosted side, so a compromise of the application itself would reach customers' servers. Sensitive actions signed on the user's own device (a passkey) and checked by the agent, and keys in a key management service, would limit that. They are not a condition for launching.
- **Passkeys are bound to a domain:** every server behind one dashboard domain needs a plan for that.
- **Conflict with the terminal rule:** the terminal refuses to open when the panel is reachable from the public internet; in Pro mode it is reachable through the hosted side, so Pro needs its own rule for the terminal, or does not offer it.
- **First step when it is time:** the design of the outbound tunnel, before any hosted service.

### Postponed
- A built-in mail server: the work that matters is operational (IP reputation, SPF, DKIM, DMARC, spam, blacklists), not code. A smaller option may come first: sending mail through an external SMTP relay.

### Not planned
A shell in the browser and free-text web server configuration: each one gives a stolen session too much. Also not planned: PHP settings that weaken the sandbox, and fail2ban (CrowdSec already does that job). Decided not to build on 2026-12-03, because they are not important enough for users (designs are kept): OpenLiteSpeed ([openlitespeed-design.md](openlitespeed-design.md)), ModSecurity with the Core Rule Set ([modsecurity-design.md](modsecurity-design.md)), automatic database failover ([failover-auto-design.md](failover-auto-design.md)), and previews made by a push without a person ([preview-auto-design.md](preview-auto-design.md)).

The list of known gaps, untested areas and small jobs that follow 0.35.1 is in [todo.md](todo.md).
