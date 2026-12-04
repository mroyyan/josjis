# Architecture

## Overview

```
 Browser (tunnel, private network or opt-in public HTTPS)
        │  password + 2FA
        ▼
 ┌───────────────┐        ┌──────────────────────┐
 │  Web UI / API │  unix  │  Agent (root)         │
 │  non-root     │ socket │  fixed action list    │
 └───────────────┘ ─────► │  ┌────────────────┐   │
                          │  │ drivers        │   │
                          │  │ web server     │   │
                          │  │ runtime        │   │
                          │  │ database       │   │
                          │  │ security       │   │
                          │  └────────────────┘   │
                          └──────────┬───────────┘
                                     ▼
                      Server: systemd, nftables, Docker
```

## Three layers

### 1. Web UI and API (non-root)

- Runs as a regular user. It listens on `127.0.0.1` (or a private network address) unless the owner opts in to the [public mode](public-mode.md), and the panel refuses a public address without HTTPS.
- Handles login, 2FA, sessions, roles, and presentation.
- **Never runs commands on the server.** It only asks the agent to perform actions.

The REST API ([api.md](api.md)) lives in this layer, on the same listener as the UI. The UI and the API call the same service layer, so both are subject to the same role, audit, and agent action list rules.

### 2. Agent (privileged)

- A small process that runs as root.
- Connects only through a local unix socket and opens no network ports.
- Accepts only **named actions with typed parameters** from a fixed list, for example `vhost.create`, `service.restart`, `db.create`. There is no "run this command" action.
- Every parameter is validated (domain, path, user name, port) before use.
- Every action is recorded in the audit log before it runs.

### 3. Drivers

A driver wraps one component and implements its category's interface.

| Category | Required actions |
|---|---|
| Web server | `install`, `vhost.create`, `vhost.delete`, `proxy.set`, `ssl.issue`, `reload`, `check` |
| Runtime | `install`, `detect`, `build`, `start`, `stop`, `restart`, `health` |
| Database | `install`, `db.create`, `db.delete`, `user.create`, `backup`, `restore`, `size` |
| Security | `firewall.rule.add`, `firewall.rule.remove`, `ban.list`, `ban.add`, `ban.remove` |

Configuration is generated from **templates** with validated values. User-supplied strings are never concatenated directly into shell commands or configuration files.

## Application isolation

- One Linux user per website, with its own directory.
- Apps run as sandboxed systemd services: `NoNewPrivileges`, `ProtectSystem=strict`, `PrivateTmp`, resource limits.
- How an app runs (native systemd or container) is chosen by the user per app. Runtime drivers support both when the component is installed.
- The panel does not force Docker. Docker is used only if the user chooses to install it.

## Panel data storage

- Panel data (users, roles, configuration, deploy history) is stored in local SQLite.
- Secrets (env vars, database passwords, tokens) are encrypted with a key derived from a secret held by the agent, not stored in a regular configuration file.
- Panel backups are encrypted as well.

## Network access

The panel is installed empty, so first access must not depend on additional software.

- By default the panel listens only on `127.0.0.1`, on a **random port** chosen at install (20000 to 31999, kept in `/etc/josjis/panel.env`; installs from before keep 8888).
- The default way in is an **SSH tunnel** (`ssh -L`). No extra software and no extra RAM.
- The installer (or `sudo josjis access ...` later) can instead set up a private network: **WireGuard** (Josjis makes the interface, keys and QR code) or **Tailscale** (Josjis only guides: it does not install it). The panel then listens on that private address. See [private-access.md](private-access.md).
- **Public mode** is an explicit opt-in: the panel listens on the server's public address with HTTPS (a Let's Encrypt certificate for the IP address, obtained by Josjis' own ACME client, or a domain name set later). Off by default; `josjis public disable` goes back. See [public-mode.md](public-mode.md).
- Only one of these is on at a time, and changing it is done on the server only, never from the panel.
- Ports 80 and 443 are opened only if the user installs a web server and adds a website (public mode uses port 80 for a few seconds at each certificate issuance).
- The panel is designed not to be locked to a single provider: the contract is "an address the panel listens on".

## Tech stack

Only the panel and the agent are installed on the server. Every other component is installed by the user through the wizard. For that reason the stack is chosen to be as small as possible. Target numbers are in [performance.md](performance.md).

| Part | Choice | Rationale |
|---|---|---|
| Language | Go | Static binary with no runtime, easy cross-compilation to amd64 and arm64 |
| Process | One binary, two modes: `panel` (non-root) and `agent` (root) | Process separation is kept, but only one file is installed |
| UI | Static HTML and CSS built from the designs (`make ui`), plain JavaScript calling the JSON API, embedded via `go:embed` | No framework or third-party script, no Node on the server, strict CSP without inline code |
| Data | SQLite in WAL mode, pure-Go driver (`modernc.org/sqlite`) | No database server, no CGO, binary stays static |
| Realtime | Server-Sent Events | Lighter than WebSocket, active only while a page is open |
| Metrics | Read from `/proc`, small ring buffer | No metrics agent; an optional token-only Prometheus endpoint ([prometheus.md](prometheus.md)) |
| Auth | Argon2id, TOTP, sessions in SQLite | Covered by the Go standard library and `x/crypto` |
| Installation | One script: download the binary, verify the signature, create systemd units | No extra packages |
| Fonts and assets | Self-hosted, woff2 subsets, inline SVG | No CDN, works without internet |

First supported operating systems: Ubuntu LTS and Debian (amd64 and arm64).

## Several servers

The agent never listens on the network. To let one panel manage another server, a small unprivileged **relay** on that server accepts mutual-TLS connections from authorized panels and passes each request to the local agent over its normal unix socket, so every check still runs where the work happens. Trust is by pinned certificate fingerprints. See [multi-server.md](multi-server.md).
