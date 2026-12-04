# Josjis

**The server panel that installs empty, stays tiny, and trusts nothing.**

Run websites, WordPress, databases and containers on your own server from one clean place, even on a 256 MB VPS. One small program, nothing running until you choose it, and a panel that is private and protected by two-factor sign-in from the first minute.

> **Status: beta.** Everything below works and was tried on real Debian and Ubuntu servers, but it has had no outside security review. Back up before you rely on it, and read the [threat model](docs/threat-model.md).

<p align="center">
  <img src="docs/img/dashboard.png" alt="Dashboard: load, memory, disk, network, services and requests" width="49%">
  <img src="docs/img/sites.png" alt="Websites" width="49%">
</p>
<p align="center">
  <img src="docs/img/wordpress.png" alt="A WordPress site: login, plugins, themes, settings" width="49%">
  <img src="docs/img/monitoring.png" alt="Monitoring: CPU, memory, disk and network history" width="49%">
</p>
<p align="center">
  <img src="docs/img/hardening.png" alt="Hardening checklist with a score" width="49%">
  <img src="docs/img/backups.png" alt="Encrypted backups" width="49%">
</p>
<p align="center"><sub>Screenshots of the running panel, with sample data.</sub></p>

## Why people use it

- **Light.** The panel and its helper use a few dozen megabytes at idle, so a small server stays for your sites ([measurements](docs/performance.md)).
- **Empty until you choose.** Pick your web server (Caddy, Nginx or Apache), runtime and database. Nothing else is installed or running.
- **Private and protected.** The panel is reachable only through an SSH tunnel or a private network, there is no sign-up page, and everyone signs in with an authenticator app.
- **Hard to abuse.** The part that works as root can only run a fixed list of actions, each checked and written to a log that cannot be edited quietly. There is no "run this command".
- **Yours.** Free software (AGPL), self-hosted, no account with anyone.

## What you can do with it

**Host websites.** Static sites, PHP sites (each on the PHP version you choose, with its own memory, upload and time limits and a list of extra extensions) and Go or Node.js apps, each in its own sandbox, with automatic HTTPS. Deploy from GitHub or GitLab (also on every push), roll back with one click, and keep secrets in encrypted environment variables.

**Run WordPress.** Create a site, its database and the admin account in one step, then manage it from its own tab (traffic and logs, scheduled tasks, domain names and redirects, protection): log in with one click, update plugins and themes, reset passwords, switch maintenance mode, make a staging copy on another domain and push it to the live site (a backup first, and the live site is put back if anything fails). A backup is taken before every update. A hacked site is contained: it cannot read other sites, run shell commands, or send spam, and you can take it offline in one click.

**Run the server.** Monitoring with two weeks of history and alerts, uptime checks of your sites with an optional public status page, operating system updates and automatic security updates, swap, time zone, host name and SSH keys, automatic restart of a service that stopped (off until you turn it on), a read-only Prometheus endpoint for your own monitoring, every certificate with its expiry (upload your own or get a wildcard through Cloudflare), and Python apps and one-click Joomla next to WordPress, Go and Node.js.

**Keep data.** Databases (MariaDB and PostgreSQL, with Redis as a component) with password reset, backup and a browser for their data (Adminer, one database at a time), encrypted backups that run every day and can be copied to S3-compatible storage, a file manager with permissions, zip and download, and Docker containers with fixed limits.

**Control and tune each site.** Password-protect a site or folder, allow or block addresses, rate-limit visitors, refuse requests that look like attacks (a fixed, tested set of rules), give a developer SFTP access to one site with an SSH key, set security headers, pick www or bare, change php.ini settings from a safe list, turn on a page cache or a Redis object cache, keep queue workers running, run scheduled scripts, and see each site's traffic, logs and activity. Give teammates access to just their sites.

**Stay safe.** Sign-in with a password and an authenticator code, or with a passkey; a Redis that refuses anonymous clients and gives each site a login of its own; a firewall that undoes itself unless you confirm it still works, a hardening checklist with a score, an optional CrowdSec, and alerts to your chat when a task or backup fails.

**Grow later.** Manage several servers from one panel, balance a site across them, share a floating address so the entry server stays reachable, copy a site to another server, or run a PostgreSQL replica.

**Automate.** API tokens with narrow scopes, a command line, and a server for AI assistants, all through the same API the pages use ([CLI](docs/cli.md), [MCP](docs/mcp.md), [API](docs/api.md)). Describe your sites in one file with `josjis export` and `josjis apply` ([sites as a file](docs/iac.md)).

Not built yet: OpenLiteSpeed and automatic failover of databases. See the [roadmap](docs/roadmap.md).

## What you need

- A Linux server with root access over SSH: Debian 12 or 13, or Ubuntu 24.04, on amd64 or arm64.
- 256 MB of memory is enough for the panel and a small static or app site; WordPress wants 512 MB or more ([numbers](docs/performance.md)).

## Install

On the server:

```sh
curl -fsSLO https://github.com/mroyyan/josjis/releases/latest/download/install.sh
less install.sh     # read it first
sudo sh install.sh
```

It checks the download against its published checksum, installs the program, and starts nothing. On a terminal it asks how you want to reach the panel (SSH tunnel, or the public address); `--access ssh|public` answers that up front. Then follow the two lines it prints:

```sh
sudo -u josjis josjis init-admin --data /var/lib/josjis     # create the first administrator
sudo systemctl enable --now josjis-agent josjis-panel
```

The panel is **private**: it listens on `127.0.0.1` only, on a random port that is printed at the end of the install (with your server's address and the exact commands; it is also in `/etc/josjis/panel.env`). From your own computer, open a tunnel and visit `http://127.0.0.1:PORT`:

```sh
ssh -L PORT:127.0.0.1:PORT you@your-server
```

Do not want to type the tunnel command each time? Choose a **private network** instead, still closed to the internet: **WireGuard** (a QR code for your phone and laptop) or **Tailscale**. Answer in the install menu, run `sudo sh install.sh --access wireguard` or `--access tailscale`, or `sudo josjis access wireguard enable` on an existing install. Plain-words guide: [private access](docs/private-access.md); the exact installer screens: [what the installer shows](docs/installer-screens.md).

Cannot reach it? Use the tunnel above, a private network, or the opt-in **public mode** (HTTPS with a Let's Encrypt certificate for the server's public IP address, on the panel's own port; off by default, one command to turn it off): answer "public address" in the install menu, run `sudo sh install.sh --access public`, or `sudo josjis public enable` on an existing install. A domain name can be set later in Settings. Read [public mode](docs/public-mode.md) first.

Sign in with the administrator you made and your authenticator app. The dashboard starts empty: its "Choose what to install" link opens a setup page where you pick the web server, runtime and database you want, with what each will cost in memory. Then, for WordPress, use **Sites → Add website → WordPress**.

Updates come from **Settings → Updates**: the download is checked, test-started, and kept so you can roll back in one step (`sudo josjis rollback` on the server also works). Releases and how to verify them are on the [releases page](https://github.com/mroyyan/josjis/releases) and in [verifying releases](docs/verifying-releases.md).

## Good to know

- **Access.** An SSH tunnel is the simplest way in. A private network (WireGuard or Tailscale, set up by the installer or `josjis access`) also works, see [private access](docs/private-access.md). The panel refuses to listen on a public address unless you opt in to the [public mode](docs/public-mode.md).
- **Lost authenticator.** Each account has single-use recovery codes. Keep them somewhere safe.
- **Backups.** They are encrypted on the server. Keep a copy of the recovery key somewhere else: without it, backups cannot be read if the server is lost.
- **What is installed.** Packages come from your distribution's own repositories, checked by apt. The one exception is optional: if you want several PHP versions side by side, you can add the third-party Sury repository from Components (explained there, with its signing key built into Josjis). MongoDB, which no distribution packages, comes the same way from MongoDB's own repository, only on Debian 12/13 amd64 and Ubuntu 24.04 (not yet tested on a real system). WordPress comes from wordpress.org and WP-CLI from its official release, both verified before use.

## Help and more

[Components](docs/components.md) · [Several servers](docs/multi-server.md) · [Replication](docs/replication.md) · [Webhooks](docs/webhooks.md) · [Private access (WireGuard, Tailscale)](docs/private-access.md) · [Public mode](docs/public-mode.md) · [Security model](docs/security.md) · [Passkeys](docs/passkeys.md) · [Uptime and status page](docs/uptime.md) · [Prometheus](docs/prometheus.md) · [Auto-heal](docs/autoheal.md) · [Request filter](docs/waf-design.md) · [Sites as a file](docs/iac.md) · [Threat model](docs/threat-model.md) · [Performance](docs/performance.md) · [Changelog](CHANGELOG.md)

Found a vulnerability? Please report it privately: see [SECURITY.md](SECURITY.md).

Want to build it or change it? See [development](docs/development.md).

## License

Copyright (c) 2026 mroyyan. Licensed under the [GNU Affero General Public License v3.0](LICENSE).
