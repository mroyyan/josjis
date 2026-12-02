# Josjis

**The server panel that installs empty, stays tiny, and trusts nothing.**

Blazingly light. Relentlessly secure. One small Go binary, zero bloat, and not a single service running until *you* choose it. Pick your web server, runtime and database, and manage them all from one beautiful place, even on a 256 MB VPS.

> **Status: beta.** Everything listed under "What works today" is built and tested, and was tried on real Debian 13 servers. It has had no outside security review, and it has been run on Debian 12, Debian 13 and Ubuntu 24.04 (the same end-to-end scenario passes on all three). Back up before you rely on it, and read the [threat model](docs/threat-model.md).

<p align="center">
  <img src="docs/img/dashboard.png" alt="Josjis dashboard" width="49%">
  <img src="docs/img/dashboard-dark.png" alt="Josjis dashboard, dark mode" width="49%">
</p>
<p align="center">
  <img src="docs/img/setup.png" alt="First-run setup: pick your web server, runtime and database" width="60%">
</p>
<p align="center"><sub>Design previews from the original plan, with sample data. The running panel has been redesigned since (tiles, tables and dialogs); the colours, fonts and idea are the same.</sub></p>

## Principles

- **Empty by default.** Nothing is installed until you choose it.
- **Two processes.** The web panel runs unprivileged. A small root agent does the work and only accepts actions from a fixed list. There is no "run this command" action.
- **Private by default.** The panel refuses to listen on public addresses. Reach it over an SSH tunnel, WireGuard or Tailscale.
- **2FA required.** The first admin is created on the server with the CLI. There is no sign-up page.
- **Tamper-evident audit log.** Entries are hash-chained. The panel and the agent refuse to start if the chain is broken, and refuse to act if they cannot write to it.

## What works today

| | |
|---|---|
| Agent with a closed action list and strict, typed parameters | ✅ |
| Peer-credential check on the agent socket | ✅ |
| Login: argon2id, TOTP, single-use recovery codes | ✅ |
| Sessions, CSRF protection, rate limiting, account lockout | ✅ |
| Hash-chained audit log (panel and agent) | ✅ |
| Secrets encrypted at rest (XChaCha20-Poly1305) | ✅ |
| Sign-in, dashboard, logs and settings UI, self-hosted fonts, strict CSP | ✅ |
| Install web servers, runtimes and databases from distribution repositories (2FA-confirmed, audited) | ✅ |
| Websites: static, PHP (per-site pools) and Go or Node.js apps as sandboxed services | ✅ |
| WordPress in one step (site, database and admin account, no open setup wizard), then managed from its own tab: one-click login, plugins, themes, users, maintenance mode, clone or staging copy, a backup before updates. Done with one pinned WP-CLI release, run as the site's own user ([security](docs/security.md)) | ✅ |
| Static and app deploys from Git with rollback, databases, encrypted environment variables, scoped API tokens | ✅ |
| Tuning profiles by RAM and CPU, first-run setup page with a memory budget | ✅ |
| Your choice of web server: Caddy (automatic HTTPS), Nginx (lightest) or Apache; HTTPS for Nginx and Apache through certbot, which you install yourself | ✅ |
| Containment for hacked sites: closed folders, no shell functions, private PHP service, read-only code, network limits, file checks, scans, one-click isolation | ✅ |
| Encrypted backups (with an offline decrypt tool) and an nftables firewall that undoes itself unless confirmed | ✅ |
| Accounts: change password, recovery codes, own sessions; administrators add users, change roles and reset sign-in | ✅ |
| Security pages: every action the root agent can run, a read-only hardening checklist, and optional CrowdSec | ✅ |
| Self-update with checksum verification, a test start and one-step rollback (`josjis rollback`) | ✅ |
| Deploy on push from GitHub or GitLab; a confined file manager for PHP and static sites; Docker containers with fixed limits (image suggestions from the server and Docker Hub, publish on a domain) | ✅ |
| Manage several servers from one panel (pinned mutual TLS), balance a site across them (with weights), share a floating address for the entry server and copy a site to another server ([docs](docs/multi-server.md)) | ✅ |
| PostgreSQL primary and read-only replica on two servers, with a manual promote ([docs](docs/replication.md)) | ✅ |
| Command line (`josjis status`, `josjis sites`, `josjis api ...`) and an MCP server for AI assistants, both through the panel's API ([CLI](docs/cli.md), [MCP](docs/mcp.md)) | ✅ |
| WordPress cron from a systemd timer; webhook alerts for failed tasks and backups, isolation, lockouts and a full disk | ✅ |

Footprint, measured on a 2 GB Debian 13 VM: panel about 23 MB and agent about 17 MB at idle, nothing else running ([numbers](docs/performance.md)).

Not built: several PHP versions side by side (it needs a repository from outside the distribution, an open decision), OpenLiteSpeed (it is not in the distribution repositories), failover of databases, and a TUI. See the [roadmap](docs/roadmap.md).

## Quick start

### Install on a server

```sh
curl -fsSLO https://github.com/mroyyan/josjis/releases/latest/download/install.sh
less install.sh     # read it first
sudo sh install.sh
```

It verifies the checksum, installs the binary and systemd units, and starts nothing. Then create the administrator and enable the services as it prints. Releases are on the [releases page](https://github.com/mroyyan/josjis/releases); see [verifying releases](docs/verifying-releases.md). After the panel is running, updates come from Settings > Updates.

### Build from source

Requires Linux and Go. The right Go toolchain is downloaded automatically.

```sh
go build -o josjis ./cmd/josjis

./josjis init-admin --data ./.dev-data        # create the first admin (prompts for a password)
./josjis panel --data ./.dev-data             # listens on 127.0.0.1:8888
```

To try the agent without root (development only):

```sh
./josjis agent --allow-non-root --panel-user "$(whoami)" \
  --socket ./.dev-data/agent.sock --audit ./.dev-data/agent-audit.log
./josjis panel --data ./.dev-data --agent-socket ./.dev-data/agent.sock
```

Verify an audit log at any time:

```sh
./josjis audit-verify --db ./.dev-data/panel.db
./josjis audit-verify --file ./.dev-data/agent-audit.log
```

Tested end to end on Debian 13 in a 512 MB VM ([how](docs/testing.md)). Release binaries are built in CI for linux/amd64 and linux/arm64 with SHA-256 checksums and a signed build provenance attestation ([how to verify](docs/verifying-releases.md)).

Hardened systemd units are in [`deploy/systemd`](deploy/systemd).

## Development

```sh
make test     # go vet + go test -race
make vuln     # govulncheck
make ui       # regenerate the web UI from design/source (Node 20+)
make fuzz     # short fuzz run on the input validators
```

```
cmd/josjis/       the one binary: panel, agent, relay, setup, init-admin, audit-verify, rollback
internal/
  actions/        the agent's action list and parameter validation
  agent/          agent server, unix socket, peer credentials
  auth/           argon2id, TOTP, recovery codes
  audit/          hash-chained log
  web/            HTTP server and API
  relay/          mutual-TLS link between servers
  remote/         the panel's side of managing other servers
  notify/         webhook alerts
  ...
deploy/systemd/   sandboxed unit files
docs/             design notes and decisions
```

## Documentation

[Architecture](docs/architecture.md) · [Security model](docs/security.md) · [Threat model](docs/threat-model.md) · [Verifying releases](docs/verifying-releases.md) · [Command line](docs/cli.md) · [MCP](docs/mcp.md) · [Webhooks](docs/webhooks.md) · [Several servers](docs/multi-server.md) · [Replication](docs/replication.md) · [API](docs/api.md) · [Components](docs/components.md) · [Performance](docs/performance.md) · [Roadmap](docs/roadmap.md) · [Versioning](docs/versioning.md) · [Changelog](CHANGELOG.md) · [Decisions](docs/decisions.md)

## Security

Please report vulnerabilities privately. See [SECURITY.md](SECURITY.md).

## License

Copyright (c) 2026 mroyyan. Licensed under the [GNU Affero General Public License v3.0](LICENSE).
