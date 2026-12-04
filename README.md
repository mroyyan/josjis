# Josjis

**A self-hosted server panel that installs empty, stays small, and trusts nothing.**

Josjis runs websites, WordPress, databases and containers on your own Debian or Ubuntu server from one clean web page, even on a 256 MB VPS. It is one Go program with a web panel that never runs commands and a small privileged helper that can only perform a fixed list of named actions.

> **Status: pre-1.0, no outside security review.** Josjis follows [Semantic Versioning](docs/versioning.md); the last release is **v0.38.0**. Parts of it ran on real servers and parts are only unit-tested: every feature below says which, and [docs/todo.md](docs/todo.md) keeps the long account. Back up before you rely on it and read the [threat model](docs/threat-model.md).

<p align="center">
  <img src="docs/img/dashboard.png" alt="Dashboard: load, memory, disk and network tiles, services and requests" width="49%">
  <img src="docs/img/sites.png" alt="Websites: the list with a logo for each kind of site" width="49%">
</p>
<p align="center">
  <img src="docs/img/add-site-type.png" alt="The Add website wizard on its type step: static, PHP, WordPress, Laravel and Symfony, each with its logo" width="49%">
  <img src="docs/img/deployments.png" alt="A Laravel site's Deployments page: live release, builds from CI, releases and previews" width="49%">
</p>
<p align="center">
  <img src="docs/img/wordpress.png" alt="A WordPress site: login, plugins, themes and settings" width="49%">
  <img src="docs/img/settings.png" alt="Settings: the Panel address card, with the panel private by default" width="49%">
</p>
<p align="center"><sub>Screenshots of the running panel, with sample data. Retake them with <code>node tools/e2e/readme-shots.mjs</code> (set <code>PANEL_URL</code>, <code>JJ_USER</code>, <code>JJ_PASSWORD</code> and <code>JJ_TOTP_SECRET</code>; see <a href="tools/e2e/README.md">tools/e2e</a>) against a panel that has sample sites.</sub></p>

## Who it is for

One person or a small team who runs a few sites and apps on a VPS they own, wants a panel instead of hand-edited config files, and does not want a panel that is itself the weakest part of the server. It is not a hosting-company product: there is no billing, no reseller layer and no built-in mail server.

## Principles

| Principle | What it means |
|---|---|
| **Private by default** | A new panel listens on `127.0.0.1` only, on a random port. You choose how to reach it: an SSH tunnel, WireGuard, Tailscale, or an explicit opt-in public address. There is no sign-up page and every account needs an authenticator code. |
| **A closed action registry** | The root helper (the agent) accepts only named actions with typed, validated parameters, each with a minimum role, written to a hash-chained audit log before it runs. There is no "run this command" and no free-text web server configuration. |
| **One binary** | `josjis` is the panel, the agent, the installer, the command line client and the MCP server. Static, no runtime, a few dozen MB of memory at idle ([measurements](docs/performance.md)). |
| **No default components** | Nothing but Josjis is installed. You pick the web server (Caddy, Nginx or Apache), PHP, Node.js, database and the rest, and the panel tells you what each costs in memory. An install that would not fit is refused. |

Free software under the AGPL-3.0, self-hosted, no account with anyone.

## What you can do with it

Status markers: **real** means it was run on at least one real server; **unit** means unit tests and fakes only. The accounts of what ran where are in [docs/todo.md](docs/todo.md) ("Verified on a real server") and the [changelog](CHANGELOG.md).

| Area | What it does | Status |
|---|---|---|
| **Websites** | Static, PHP (version per site, own limits, extra extensions), Go, Node.js and Python apps, each as its own system user in a sandbox, with automatic HTTPS from Let's Encrypt. An **Add website** wizard (category, type, details, account) with the official logos; products are chosen when a site is created. | real |
| **Builds from CI** | The main way to deploy: CI builds and uploads a finished `.tar.gz` with an **artifact key**; a person activates it, or (opt-in, one branch) it goes live by itself. See [Deploying](#deploying-a-site). | key and upload real; auto-activation real end to end |
| **Git deploy** | Secondary path: the panel downloads a branch into a release (deploy key, webhooks on push, rollback). Nothing is built on the server. | static, Go, Node.js, Python real; SSH deploy keys and webhooks unit |
| **PHP release mode** | Laravel and Symfony presets, prepared releases, a fixed list of release commands (migrations after a mandatory backup), a check before the switch, rollback. | Nginx real with small fake apps; real Laravel and Symfony, Apache, Caddy not run |
| **WordPress, Joomla, Nextcloud, n8n** | One-click, checked downloads, backups before updates; WordPress staging and push. | WordPress and Nextcloud real; Joomla unit; n8n partly by hand |
| **Databases** | MariaDB, PostgreSQL, Redis (shared or one sandboxed instance per site) and MongoDB, password reset, encrypted backups, Adminer for one database at a time. | MariaDB, PostgreSQL, Redis, MongoDB real |
| **Replication** | MariaDB primary/replica with a planned or assisted, fenced promote; PostgreSQL replica with watched, assisted (not automatic) failover and an alert. | real on two servers |
| **Several servers** | One panel manages others through a relay with pinned certificate fingerprints; one-way site file sync; copy a site; load balancing and a floating address. | relay and file sync real; balancing and floating address unit |
| **Backups** | Encrypted, daily schedule, copy to S3-compatible storage, restore, decrypt offline. | local real; S3 through the panel unit |
| **Per-site control** | Password protection, allow/deny addresses, rate limits, a fixed request filter, security headers, SFTP-only accounts, php.ini from a safe list, page cache, queue workers, scheduled tasks, staging copies and branch previews. | staging (static, PHP) and SFTP real; the rest mixed, see todo |
| **The server** | Monitoring with history and alerts, uptime checks (HTTP, TCP, ICMP) and an optional public status page, OS updates, firewall that undoes itself unless confirmed, hardening checklist, CrowdSec, Docker with fixed limits, file manager, Prometheus endpoint. | most real; see todo |
| **Automation** | Scoped API tokens, a CLI, an MCP server for AI assistants, `josjis export` and `josjis apply` for sites as a file. | real (API, CLI); MCP unit |
| **Reaching the panel** | SSH tunnel, WireGuard, Tailscale (guidance only: Josjis does not install it) or opt-in public mode by IP address with a Let's Encrypt certificate Josjis obtains itself. | tunnel and public mode real; WireGuard and Tailscale not run |

Not built: a browser terminal (only [designed](docs/terminal-design.md)), a mobile app, a mail server, OpenLiteSpeed, ModSecurity, automatic database failover. See the [roadmap](docs/roadmap.md), including its "Not planned" list.

## What you need

- A Linux server with root access over SSH: Debian 12 or 13, or Ubuntu 24.04, on amd64 or arm64.
- 256 MB of memory is enough for the panel and a small static or app site; WordPress wants 512 MB or more ([numbers](docs/performance.md)).

## Quick start

On the server, download the installer, read it, run it:

```sh
curl -fsSLO https://github.com/mroyyan/josjis/releases/latest/download/install.sh
less install.sh          # read it first
sudo sh install.sh
```

It checks the download against its published checksum, installs the program and the systemd units, and starts nothing. On a terminal it first asks how you want to reach the panel (the exact screens are in [what the installer shows](docs/installer-screens.md)); the same choices are flags: `--access ssh|wireguard|tailscale|public`. A fresh install picks a **random panel port** between 20000 and 31999 and keeps it in `/etc/josjis/panel.env` (installs from before keep 8888). The end of the install prints your real port and commands. Two steps are the same whatever you chose:

```sh
sudo -u josjis josjis init-admin --data /var/lib/josjis      # create the first administrator
sudo systemctl enable --now josjis-agent josjis-panel         # start the panel
```

`init-admin` asks for a password, then shows a QR code: scan it with your authenticator app (Google Authenticator, Authy, 1Password, Aegis...), or type the key printed under it (`--no-qr` prints the key only). It then shows ten recovery codes once: save them. Sign in with the administrator and the app's code. The dashboard starts empty; its "Choose what to install" link opens the page where you pick a web server, runtime and database.

### 1. SSH tunnel (the default, nothing to install)

On your own computer, with the port the installer printed (`PORT` below):

```sh
ssh -L PORT:127.0.0.1:PORT you@your-server
```

Leave it running and open `http://127.0.0.1:PORT`. Close the window and the panel is unreachable again.

### 2. WireGuard (a private network, you get a QR code)

```sh
sudo sh install.sh --access wireguard --client phone          # new server
sudo josjis access wireguard enable --client phone            # server already installed
```

The device key is shown once as a QR code and as text; scan it with the free WireGuard app. Open **only the printed UDP port** in your cloud firewall, switch the tunnel on, and open `http://10.88.0.1:PORT`. More devices: `sudo josjis access wireguard add-client NAME`. Not yet run on a real server.

### 3. Tailscale (a private network run by Tailscale)

```sh
sudo sh install.sh --access tailscale
sudo josjis access tailscale enable                           # server already installed
```

Josjis does **not** install Tailscale or add its repository (it could not verify the repository key from two official sources, see [decisions](docs/decisions.md)). It prints Tailscale's own install command, waits until the program exists, then shows a login link to approve. Install Tailscale on your device with the same account and open `http://100.x.y.z:PORT`. Not yet run on a real server.

### 4. Public address (opt-in, HTTPS on the panel's own port)

Only if you really want the sign-in page on the internet. Read [public mode](docs/public-mode.md) first.

```sh
sudo sh install.sh --access public --ip YOUR.PUBLIC.IP --email you@example.com   # new server
sudo josjis public enable --ip YOUR.PUBLIC.IP --email you@example.com            # after init-admin
```

Josjis gets a Let's Encrypt certificate for the IP address with its own ACME client (short-lived, about 6 days, renewed daily by `josjis-cert-renew.timer`) and serves `https://YOUR.PUBLIC.IP:PORT`. Port 80 is used for a few seconds at each issuance; next to a running nginx, Apache or Caddy it uses a temporary block in that server and does not stop it. Open tcp 80 and the panel port in your cloud firewall. If Let's Encrypt cannot be used it offers a self-signed certificate with a fingerprint to compare. Later you can switch to a domain name in **Settings, Panel address**. `josjis public status`, `renew [--force]` and `disable` (back to the tunnel) manage it. Run on a real server (AWS Lightsail, by IP); the Apache and Caddy variants, and a domain name set from Settings, were not.

Cannot reach the panel? On the server run `sudo josjis access status`; `sudo josjis access ssh enable` always goes back to the tunnel. Updates come from **Settings, Updates** (checked, test-started, kept for rollback; `sudo josjis rollback` also works). Releases and how to verify them: [verifying releases](docs/verifying-releases.md).

## Deploying a site

Create it with **Sites, Add website**: pick a category, a type (static, PHP, Laravel, Symfony, WordPress, Nextcloud, Go, Node.js, Python and so on), fill in the details and the account. Choosing a product happens here; an existing site has no install button.

**From CI (recommended).** Build in CI, so the server does no building and no repository code runs on it.

1. On the site's **Deployments** tab, make an **artifact key** (a fresh authenticator code; it is shown once). Optionally pin it to one branch and to source addresses.
2. The tab offers a generated GitHub Actions workflow. In essence it packs the build and uploads it with `curl`:

   ```sh
   sha=$(sha256sum build.tar.gz | cut -d' ' -f1)
   curl --fail-with-body -X PUT --data-binary @build.tar.gz \
     -H "Authorization: Bearer $JOSJIS_ARTIFACT_KEY" -H "Content-Type: application/gzip" \
     "$JOSJIS_URL/api/v1/sites/example.com/artifacts/$sha?branch=$GITHUB_REF_NAME"
   ```

3. The build waits as **inert** until an administrator activates it with a fresh code (Deployments page, or `josjis artifacts activate SITE SHA256`). The previous release is kept for rollback, and an app that does not start is put back.
4. **Optional automatic go-live** (off by default): an administrator turns it on for one branch, and a build uploaded for that branch goes live by itself. Three failures in a row switch it off. Whoever holds the key can then change what the site serves, so protect the branch and never give the key to pull requests from forks.

The CI runner must be able to reach the panel: use the [public mode](docs/public-mode.md), or put the runner on the same private network. A panel reachable only through your own SSH tunnel cannot receive CI uploads.

**From Git (secondary).** Add a repository and a deploy key and the panel downloads a branch or tag into a new release; webhooks redeploy on push. Nothing is built on the server, so commit finished files. Details, PHP release mode and per-branch previews: [deploying](docs/deploy-git.md).

## Security in short

- The panel (non-root) never runs commands; the agent (root) runs only registered actions, each logged first in an append-only, hash-chained audit log. Sensitive actions need a fresh authenticator code. API tokens cannot do those at all.
- Every account needs a password and an authenticator code, or a passkey. Sign-in failures are locked per account and source address; `sudo -u josjis josjis unlock-user --user NAME` clears a lock.
- Each site is its own system user in a systemd sandbox, and a hacked site is contained.
- Secrets and backups are encrypted at rest. Keep a copy of the backup recovery key elsewhere.

**Honest limits.** A compromised panel process is an administrator with a fresh code: it can run every action in the registry (and nothing else), and it can reach the other servers it manages. The agent's sandbox is not a root boundary. Anyone who gets root on the server owns everything. No outside party has reviewed the code.

**If you turn on public mode** you take on the exposure of a sign-in page that controls the server: use a long unique password and a passkey where possible, keep Josjis updated, keep tcp 80 and the panel port as the only openings, watch `account.lock` alerts, keep a second administrator, and prefer a private network when you can. The details are in [security](docs/security.md#public-exposure-of-the-panel-review-of-2026-12-04) and the [threat model](docs/threat-model.md#public-exposure).

## Documentation

Everything is indexed in **[docs/README.md](docs/README.md)**: getting started, access, deploying, databases and replication, several servers, security, API and CLI, design documents and status. Good first stops: [private access](docs/private-access.md), [removing Josjis](docs/uninstall.md), [public mode](docs/public-mode.md), [deploying](docs/deploy-git.md), [security](docs/security.md), [CLI](docs/cli.md), [API](docs/api.md), [changelog](CHANGELOG.md).

## Project

- **Report a vulnerability** privately, not in a public issue: see [SECURITY.md](SECURITY.md) (GitHub private vulnerability reporting: the repository's Security tab, Report a vulnerability).
- **Contribute or build it:** [development](docs/development.md) (build, layout, checks) and [testing](docs/testing.md) (`make test`, fuzzing, end-to-end tests, trying a change on a real server).
- **Versions:** SemVer, one `VERSION` file and a changelog entry for every change; the last release is v0.38.0 and the work since is listed under "Unreleased" in the [changelog](CHANGELOG.md).

## License

Copyright (c) 2026 mroyyan. Licensed under the [GNU Affero General Public License v3.0](LICENSE).
