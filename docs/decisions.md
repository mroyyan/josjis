# Decisions

## Decided

| Decision | Rationale |
|---|---|
| Open source, personal project, not for sale | Focus on its own goals; open code builds trust |
| Self-hosted, the panel is installed on the user's server | Data and credentials never pass through third parties |
| Panel is empty on install, the user chooses components | Clean server, small attack surface |
| Security takes priority over features | The panel has root access, so it is a target |
| Panel access through a private network | The panel port is not visible from the internet. **WireGuard and Tailscale are both built** ([private-access.md](private-access.md)), next to the SSH tunnel, in the installer and with `josjis access`. Changing the way is done on the server only. Neither has been run on a real server yet |
| Josjis does not install Tailscale or add its repository | A third-party repository needs a built-in signing key whose fingerprint is verified from two independent official sources; for Tailscale only the package server itself serves the key, so there is none. Josjis prints Tailscale's own install instructions and waits (2026-12-04). It can be revisited when Tailscale publishes a fingerprint on a second channel |
| WireGuard: the first device's key is made on the server | A beginner needs no tools: the key is shown once as a QR code and text, never stored, and only the public key and a preshared key stay on the server |
| CrowdSec for IP protection | Community blocklists, agent and bouncer architecture |
| Driver architecture per category | Add components without changing the core |
| Go, one binary with two modes (panel and agent) | Static binary, lightweight, easy to audit |
| Static pages built from the designs, small vanilla JS on the JSON API, embedded | No framework or third-party script, one API for UI and tokens, strict CSP without inline code, no Node on the server |
| Pure-Go SQLite for panel data | No database server, binary stays static |
| First access through an SSH tunnel, panel on `127.0.0.1` | No extra software, not visible from the internet. This is the default; the installer offers the other ways |
| A fresh install picks a random panel port (20000 to 31999, kept in `/etc/josjis/panel.env`); installs from before keep 8888 | A fixed well-known port is the first thing scanned and a collision with another service is common; an update must not move a port people already use (2026-12-04) |
| The panel stays private by default; public access is an explicit opt-in at the server's public IP address (`josjis public enable`, [public-mode.md](public-mode.md)); a domain comes later, from Settings | A new user is not left wondering why it cannot be opened, and an owner who wants it gets a safe, reversible setup: an address Josjis confirms with the owner, Let's Encrypt certificates made by Josjis itself (certbot cannot do IP certificates on current Debian), the panel's own port, an administrator with two-factor required first |
| Public mode uses Josjis' own ACME client, not certbot | Let's Encrypt issues certificates for IP addresses (short-lived, about 6 days) and certbot supports them only from 5.3, newer than Debian 13's package. One less dependency, a renewal timer of its own, a self-signed fallback with a fingerprint to compare (2026-12-04) |
| Builds from CI are the main deployment path; Git deploy and the deploy key are secondary | Building on the server costs memory and runs repository code on the host. CI builds and uploads a finished archive; the server only unpacks it |
| Automatic go-live of a CI build is an opt-in, per site, for one branch, off by default, with a brake after 3 failures in a row | It removes the person from the loop, so it must be a deliberate choice with a fresh code and the typed domain; a leaked key can then change that site's code, and the docs say so |
| Artifact keys are pinned to a branch and to allowed source addresses, and live at most 30 days when used for auto-activation | A key that can only upload for one branch from known addresses limits what a leak is worth (2026-12-04) |
| No default components: everything is chosen by the user | Matches the empty-panel concept |
| Components come from the distribution's own repositories; a third-party repository only as an explicit, confirmed step with a built-in key | Signed and patched by the distribution. The exceptions are Sury (extra PHP versions, decision 9) and MongoDB's own repository (decision 10). OpenLiteSpeed is not planned (a design is kept in [openlitespeed-design.md](openlitespeed-design.md)) |
| An install that would not fit in memory is refused unless forced | A kernel out-of-memory kill takes the database down; a refusal costs nothing. Measured on 256 and 512 MB servers |
| Installed services are tuned to the server's RAM | The panel must never feel heavy |
| JSON REST API in the same binary and listener | No new process or port, no added footprint |
| UI and API share the same service layer and agent action list | The API has no more privileges than the UI |
| Tokens cannot run sensitive actions at all (an approval workflow was designed, not built) | Tokens cannot do 2FA |
| No shell command endpoint and no GraphQL | Reduces the attack surface |

## Undecided

### 1. How apps run: native or container

Not a panel decision, but a per-app user choice. What remains to be decided is whether the first runtime driver (Go) supports both from the start or native first. Native is lighter, containers are better isolated.

### 3. Tuning profile thresholds

The RAM limits for the Tiny, Small, Medium, and Large profiles in [performance.md](performance.md) are preliminary and need adjusting based on measurements.

## Decided in detail

These were open in the first design. They are decided; the table above has the short version.

### 2. Optional private network

Decided and built: WireGuard and Tailscale (Tailscale as guidance only, see the table). Headscale works through the Tailscale mode but is not set up by Josjis.

### 4. How components are installed

From the distribution's own package repositories, with the signatures apt checks. A third-party repository is used only as an explicit, confirmed step with a signing key built into the program: Sury for extra PHP versions (decision 9) and MongoDB's own repository (decision 10). Supported systems: Debian 12 and 13 and Ubuntu 24.04, on amd64 and arm64 (MongoDB only where the vendor builds it).

### 5. PHP support

A PHP site gets its own PHP-FPM pool and system user, a PHP version per site, and limits from a safe list. PHP has no build step, so the deploy models are: files uploaded by the file manager or SFTP; a build from CI offered with an artifact key (the main way); a Git deploy of a branch that already holds the finished files, including `vendor/`; and **release mode** for Laravel and Symfony (read-only releases, a persistent `data/` folder, prepared releases, a fixed list of release commands run as the site, rollback). Nothing runs `composer install` or a build on the server: see [php-deploy-design.md](php-deploy-design.md) and [deploy-git.md](deploy-git.md).

### 6. Panel data storage

Local SQLite (pure Go, no server), under the service user's data folder with mode 0700. Secrets the panel must read again (TOTP seeds, webhook secrets, stored credentials) are sealed with XChaCha20-Poly1305 under `master.key`, which lives beside the database. Backups of the panel's data and of sites and databases are encrypted, with a key that can be used offline (`josjis backup-decrypt`). The audit log is hash-chained. What a compromised panel can read is described in [threat-model.md](threat-model.md).

### 7. License

GNU AGPL-3.0. It is OSI-approved open source, allows commercial hosting of apps on the panel, and requires modified versions that are distributed or run as a network service to publish their source.

### 8. Name

The project name is decided: **Josjis** (Josjis Server Panel). The SSH vault app on page 1 of the design is named Josjis Vault.

### 9. Several PHP versions

Decided: yes, through the Sury repository (packages.sury.org), as an explicit step. The distribution packages one PHP version (8.2 on Debian 12, 8.4 on Debian 13, 8.3 on Ubuntu 24.04), and Sury serves 8.1 to 8.5 for all three releases from one repository with one signing key.

Why it is acceptable: Josjis never adds it by itself. An administrator asks for it in Components, is told that it is a third party (run by Ondřej Surý, a PHP maintainer of Debian), and confirms with a fresh code. The signing key (fingerprint 1505 8500 A023 5D97 F5D1 0063 B188 E2B6 95BD 4743) is built into the program and trusted for that one source only. The repository has a low priority, so it is used only for packages the distribution does not have. One exception, which the dialog states: the shared `php-common` package must come from Sury, and with it the distribution's PHP packages of the same version can be replaced by Sury's builds when apt upgrades them. Installations that never add the repository are unchanged, and it can be removed again from the same page.

How it works: each PHP version is a component ("PHP 8.2"), each PHP site has a version (default: the distribution's), pools, private services, WP-CLI and the WP-Cron timer follow the site's version, and a version that a site uses cannot be removed.

### 10. MongoDB

Decided: yes, from MongoDB's own repository (repo.mongodb.org), as an explicit step like Sury ([mongodb-design.md](mongodb-design.md)). Neither Debian nor Ubuntu packages MongoDB, so there is no other signed source.

Only the current series (9.0) and only where the vendor builds the server: Debian 12 and 13 on amd64, Ubuntu 24.04 on amd64 and arm64. Debian on arm64 is refused with a plain message (the vendor's Debian repository has no arm64 server), and so is any other release: Josjis never writes a repository line for a system the vendor does not build for. The signing key (fingerprint B3B4 2B6C 39E5 CDDE C0A2 7E3C F366 D55B 602E 502D) is built into the program and checked against that fingerprint before it is installed. MongoDB is heavy (about 450 MB on a small server), so the usual memory check refuses it on small servers unless forced, and auto-heal does not restart it. Server-side JavaScript is off.
