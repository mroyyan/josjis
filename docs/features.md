# Feature list

> This is the original feature plan; the phase markers are from that plan. For what is built, see "What works today" in the [README](../README.md) and the [changelog](../CHANGELOG.md). Several "Later" items now exist: Nginx and Apache, Node.js, PHP-FPM, MariaDB, a file manager (PHP sites), basic Docker, outgoing webhook alerts, user invitations, API tokens and deploy on push. Not built: multiple PHP versions, a request chart, MongoDB, redirect and header rules, the log filter and top IPs, the raw config editor, and the `panelctl` CLI.

Markers: **MVP** = in the first version. **Later** = after the foundation is stable.

## 1. Installation and initial setup

| Feature | Phase |
|---|---|
| One install script, signed release, verified checksum | MVP |
| Panel installed empty: no web server, runtime, or database until the user chooses | MVP |
| First-run wizard: choose web server, runtime, database | MVP |
| Wizard shows the estimated RAM cost of each component and a total budget bar | MVP |
| Four-step wizard: access and 2FA, components, tuning, installation | MVP |
| Access step: choose how to access (SSH tunnel or private network), then mandatory 2FA setup with backup codes | MVP |
| Empty dashboard for a new panel, with a prompt to start setup | MVP |
| First access through an SSH tunnel, panel listens only on `127.0.0.1` on a random port (an opt-in public mode exists, see [public-mode.md](public-mode.md)) | MVP |
| Install or swap components after installation | MVP |
| Basic server hardening (SSH, automatic updates, default-deny firewall), optional and recommended by the wizard | MVP |
| Non-interactive installation via a configuration file | Later |

## 2. Dashboard

| Feature | Phase |
|---|---|
| CPU, RAM, disk, network | MVP |
| Service list and status | MVP |
| 24-hour request chart | Later |
| Last backup info | MVP |

## 3. Websites

| Feature | Phase |
|---|---|
| Two-step add website: domain, code source (Git, file upload, proxy to a port, static), an installed runtime, then SSL, database, and daily backup options | MVP |
| Runtimes that are not installed are flagged and cannot be selected | MVP |
| Free SSL (Let's Encrypt) with automatic renewal | MVP |
| Force HTTPS | MVP |
| Reverse proxy to Go or Node.js apps | MVP |
| PHP-FPM with multiple versions | Later |
| Redirects and header rules | Later |

## 4. Deploy from Git

| Feature | Phase |
|---|---|
| Connect a repo via a read-only deploy key | MVP |
| Automatic project detection (`go.mod`, `package.json`, `composer.json`) | MVP |
| Build and run, with a live build log | MVP |
| Separate release per deploy, one-click rollback | MVP |
| GitHub and GitLab webhooks | MVP |
| Encrypted environment variables per app | MVP |
| Per-branch preview | Later |

Flow details are in [deploy-git.md](deploy-git.md).

## 5. Databases

| Feature | Phase |
|---|---|
| PostgreSQL: create database and user, backup, restore | MVP |
| MySQL or MariaDB: same | Later |
| MongoDB: same | Later |
| Redis | Later |
| Remote access off by default | MVP |

## 6. File manager

| Feature | Phase |
|---|---|
| Browse, upload, change permissions, compress | Later |
| Restricted to the user's own website directories | Later |

## 7. Docker

| Feature | Phase |
|---|---|
| Container list, CPU and RAM, start, stop, restart, logs | Later |
| Images and volumes | Later |

## 8. Scheduled tasks and backups

| Feature | Phase |
|---|---|
| Cron jobs with history and status | MVP |
| Encrypted backups (AES-256) to S3 or SFTP | MVP |
| Retention (keep the last N backups) and restore | MVP |

## 9. Security

| Feature | Phase |
|---|---|
| Firewall: port rules, default deny (optional component, recommended by the wizard) | MVP |
| CrowdSec: detect and block attacker IPs on web traffic (optional component) | MVP |
| Lightweight protection mode for low RAM: nftables rate limiting and a small log watcher | Later |
| Mandatory 2FA for all users | MVP |
| Login throttling and IP blocking after repeated failures | MVP |
| Security checklist (server hardening score) | MVP |
| Permission review: list of actions the agent may perform | MVP |
| Audit log that panel users cannot modify | MVP |

## 10. Logs

| Feature | Phase |
|---|---|
| Live log viewer: Nginx or Caddy, auth, system | Later |
| Level filter, top IPs | Later |

## 11. Users and access

| Feature | Phase |
|---|---|
| Roles: Admin, Operator, Viewer | MVP |
| Invite users, API tokens for CI | Later |
| IP allowlist | MVP |

## 12. Component app store

| Feature | Phase |
|---|---|
| Catalog of installable components (one click) | Later |
| Official repos only, with signature verification | MVP |

## 12b. Component versions and settings

Each component has its own settings page. Per-component details are in [components.md](components.md).

| Feature | Phase |
|---|---|
| Choose a version at install time (for example PHP 8.4 and 8.3 side by side, Node 22 or 20) | MVP for the first components |
| Multiple versions active at once, with a default version and a per-website choice | MVP for PHP and Node.js |
| Version support labels (latest, stable, security fixes only, EOL) | MVP |
| Warning when choosing an EOL version | MVP |
| Per-component settings page with safe values and a short explanation of each option | MVP for the first components |
| Pending changes shown as a diff, then applied with a reload or restart | MVP |
| Install and remove extensions (PHP: built, from a closed list; PostgreSQL: later) | Later |
| Raw configuration file editor with validation before applying | Later |
| Options that are too dangerous are locked (for example external database access) and require a special step | MVP |

## 13. API

Details in [api.md](api.md).

| Feature | Phase |
|---|---|
| JSON REST API `/api/v1` in the same binary and listener, with an embedded OpenAPI specification | MVP |
| API tokens with scopes, expiry, and IP restriction; secret shown once | MVP |
| Sensitive actions through the API become pending requests approved by an Admin in the UI with 2FA | MVP |
| Jobs for long-running operations, with log streaming via SSE | MVP |
| Rate limiting, strict schema validation, and an audit log entry for every call | MVP |
| Incoming Git webhooks with HMAC signatures | MVP |
| Outgoing webhooks for events (deploy, backup, security alerts) | Later |
| `panelctl` CLI from the same binary | Later |

## 14. Automatic tuning

Details and numbers are in [performance.md](performance.md).

| Feature | Phase |
|---|---|
| Detect RAM, CPU, and disk, then choose a profile (Tiny, Small, Medium, Large) | MVP |
| Drivers generate lean configuration from templates according to the profile | MVP |
| Show a configuration diff before applying, keep a backup, allow restoring | MVP |
| Change profile or override values manually | MVP |
| Swap or zram suggestions, journal and log limits (with user approval) | Later |
| Warnings for heavy features on small servers (Git builds, MongoDB) | Later |

## 15. Watching the server and its sites

| Feature | Phase |
|---|---|
| Monitoring page: CPU, memory, disk and network every minute for 14 days, with alerts | Done |
| Uptime checks of your sites (HTTP or TCP) with `monitor.down` and `monitor.up` alerts, and an optional public status page ([uptime.md](uptime.md)) | Done |
| Read-only Prometheus endpoint with its own token scope ([prometheus.md](prometheus.md)) | Done |
| Auto-heal: restart a stopped service, off by default, three tries in fifteen minutes ([autoheal.md](autoheal.md)) | Done |
| System page: operating system updates, swap, host name, time zone, SSH keys | Done |

## 16. Sign-in and teams

| Feature | Phase |
|---|---|
| Password and authenticator code for everyone; recovery codes | Done |
| Passkeys: replace the code after the password, or sign in with the passkey alone ([passkeys.md](passkeys.md)) | Done |
| Roles, narrow API tokens, and users limited to some sites | Done |

## 17. Sites as a file

| Feature | Phase |
|---|---|
| `josjis export` writes the sites and their settings (no secrets) to `josjis.json`; `josjis apply` shows a plan first and changes only what the file says ([iac.md](iac.md)) | Done |

## 18. Per-site access and delivery

| Feature | Phase |
|---|---|
| SFTP-only accounts for one site, with SSH keys, locked in the site's folder | Done |
| Request filter: refuse path traversal, scanner paths and other attack patterns from a fixed, tested list ([waf-design.md](waf-design.md)) | Done |
| Staging copy of a WordPress site and push to live, with a backup first and a rollback | Done |
| Redis object cache with a login of its own per site | Done |
