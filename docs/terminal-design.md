# A terminal in the panel (design)

Status: design only, nothing is built. Written 2026-12-03 against the code of 0.36.0 plus the fixes merged after it. The conditions come from [roadmap.md](roadmap.md) ("To build", the terminal item) and are not reopened here; where this design adds a rule on top of them, it says so and the rule is listed again under "Open questions".

The decided conditions, for reference: off by default; administrators only; a fresh second factor every time a terminal is opened; the session ends after 5 minutes without input and after a maximum total time; opening, closing and the source address go to the audit log (keystrokes only if recording is turned on); it runs as an unprivileged user without sudo by default, and root only through a separate step with a fresh second factor; and it refuses to open whenever the panel is reachable from the public internet.

## Contents

1. Threat model for this feature
2. Deciding that the panel is public, and refusing
3. Architecture (agent, pty, sandbox, protocol, browser transport, root step, limits, kill switch)
4. Audit and recording
5. The page and the terminal emulator
6. Tests and phases
7. Not included
8. What is hard, plainly
9. Docs and tests that change when this is built
10. Open questions (with the recommended answer)

---

## 1. Threat model for this feature

### What changes versus today

Today the strongest thing anyone who controls the panel can do is run the registry: a closed list of typed actions, none of which takes a command line, a program name or a free-form path ([threat-model.md](threat-model.md), "What an action may never do"; `TestRegistryInvariants` in `internal/actions/registry_audit_test.go:146` even refuses action names ending in `.exec`, `.shell`, `.command`, `.eval`, `.sh`). A shell is exactly what those rules exist to keep out. The terminal is therefore a deliberate, named exception to principle 5 of [security.md](security.md) ("No arbitrary command execution") and to the line "Not planned: A shell in the browser" in the roadmap. It must be visible as an exception everywhere (permissions page, threat model, the test that bans command runners), not slipped in.

Two different things are being added, and they have very different weight:

| | Unprivileged terminal | Root terminal |
|---|---|---|
| Runs as | a throwaway user made for this one terminal (systemd `DynamicUser`), no sudo, no setuid, no capabilities | root |
| Sees | a read-only system, its own empty home and `/tmp`, no site folders, no Josjis data, no agent socket | everything |
| New reach for someone who already runs code as the panel's user `josjis` | almost none (see below) | **root on the machine**, which today needs a way out of the closed registry |
| New reach for someone with a stolen session or a sign-in bypass | a sandboxed shell on the server (after the second factor, see below) | root (after the second factor) |

The unprivileged terminal adds little for an attacker who already controls the panel process: that attacker already runs arbitrary code as `josjis`, a user who can talk to the agent's socket, which is more than the terminal's user can. What it adds is reach for attackers who do **not** control the panel process (a bug, a stolen cookie). The root terminal is the real escalation: it turns "can call the registry" into "is root".

### Who can open a terminal

Only a person who, in one browser page:

1. has a full panel session (password and second factor at sign-in) for an account with the **admin** role, not limited to a list of sites (the database already refuses to limit an admin, [threat-model.md](threat-model.md), "Team access");
2. is on the local server, not a remote one picked in the server switcher (phase 1: the terminal is local only, and the relay refuses `terminal.*`, see 3.10);
3. reached the panel directly: the request did not come through a reverse proxy, a tunnel service or from a public address, and the panel has never seen such a request since the exposure latch was last cleared (section 2);
4. types a **new** second-factor code (or passkey) **for this open**: the code is sent with the open request and used once. An earlier confirmation still inside the usual 5-minute window (`actions.ReauthWindow`, `internal/actions/actions.go:42`) does not count;
5. on a server where root has allowed the terminal in a file the panel cannot write (`/etc/josjis/terminal`, 3.9), and where an administrator turned it on in the panel with a fresh code and a typed confirmation.

API tokens (`Authorization: Bearer`), artifact keys (`jja_`), webhook secrets, the MCP server and limited users can never open one. The routes use `authed` (session only), never `api` (`internal/web/tokens.go:85`), so a token gets the existing "this route does not accept API tokens" answer (`internal/web/middleware.go`, `authed`).

### What each attacker gets

| Attacker | Today | With the terminal (as designed) |
|---|---|---|
| Anyone on the internet, panel private as intended | Nothing: the panel is not reachable. | Nothing. If the panel *is* reachable (a proxy, a tunnel service), the terminal refuses to open and closes open ones (section 2). |
| Someone on the private network or tunnel, no credentials | The sign-in page. | The same, plus the terminal's routes, which refuse without a session. A sign-in bypass bug now leads to a shell **only if** it also yields a valid second factor at open time; the open step verifies a code itself. |
| A stolen session cookie (bound to the browser's user agent, `internal/session`) | Everything an admin does without a fresh code; fresh-code actions are refused. | Cannot open a terminal (needs a new code). Cannot type into a terminal the real admin has open: input and output need a per-terminal attach token that lives only in the opening page's memory (3.6). |
| A stolen password only | Nothing past the second factor. | Nothing. |
| A phished password and code | One session until the code's step is used. | One terminal, if used within the code's 30-second step before the real admin uses it (replay of a code is refused, `AdvanceTOTPStep` in `handleReauth`, `internal/web/auth_handlers.go:296`). Passkeys resist this. Root needs a second, agent-checked code (3.8). |
| An XSS in the panel | Everything the admin's page can do, and it can draw a fake "confirm with your code" dialog. | The same, plus: it can read an open terminal's attach token and type into it, and it can phish a code with a fake dialog and open a terminal. The CSP (`script-src 'self'`, no inline code, `internal/web/middleware.go:58`) is the defence against XSS itself. |
| A bug in the panel (a route that forgot a check) | The agent compares the stated role and second-factor time with the action's rules. | The agent also checks: admin role, a second-factor time no older than 60 s and **not used for an earlier terminal**, its own static exposure checks, the root-owned gate file, its own session caps and timers (3.5, 3.7). A panel bug cannot keep a terminal alive past the agent's limits or open more than the agent's caps. |
| A compromised panel process (code running as `josjis`) | "An administrator who has just entered a fresh code", limited to the registry. | **Unprivileged terminal:** whenever the gate file allows it, with no human code at all, because the second-factor time is the panel's word. This adds little (see above). **Root terminal:** only with a code that the **agent** verifies against a secret the panel never sees (3.8); a compromised panel has to wait until an administrator types such a code and then use it before the admin does, or instead of what the admin asked for. Without that agent-side code, a compromised panel would get root at will; that is why it is part of this design. |
| A compromised panel on another server (multi-server) | Controls this server through the registry ([multi-server.md](multi-server.md)). | Nothing more: the relay refuses `terminal.*` (3.10) and the relay's one-frame-at-a-time protocol cannot carry a stream anyway. |
| A site's own code (PHP, apps) | Its sandbox. | Can reach `127.0.0.1:8888` if the outgoing network policy allows loopback; at most it can send a request with a proxy header to set the exposure latch, which only turns the terminal off (fails closed; listed in "residual risks"). |
| A malicious or careless administrator | Trusted with the registry. | Trusted with a sandboxed shell, and with root after an extra agent code. Root can erase local traces (see below). |

### Residual risks, stated plainly

* **A compromised panel gets an unprivileged shell whenever the feature is allowed**, without anybody typing a code. The sandbox (3.3) is what limits it, and it is less than the panel process already has.
* **A compromised panel can get a root shell if it catches one agent-checked code** (it sees the code pass through it on the way to the agent). The code is one-time and short-lived, the open is audited by the agent before the shell starts, and an alert is sent to the administrator's webhook, but the shell will exist. Without the agent-checked code (if the user decides against it, open question 3), a compromised panel plus the gate file set to `root` is simply root at will. That must not be hidden in the UI either: the enable dialog for root says it.
* **Root can erase what root did.** The panel's audit chain (SQLite) and the agent's chain (`/var/lib/josjis-agent/audit.log`) are hash-chained, which detects edits by anyone who cannot recompute the chain; root can rewrite both from the start. The only record a root terminal cannot erase is one that has already left the machine: the open/close alert through the outgoing webhook (4.3). Recordings of a root terminal (if turned on) are root-owned files on the same machine and can be deleted by the root terminal itself.
* **"Not reachable from the internet" is decided from what the panel and agent can see.** A proxy that adds no header, on a machine the panel cannot inspect, looks exactly like an SSH tunnel. Section 2 lists what is detected and what is not; it is designed to fail closed where it can tell, and to say plainly where it cannot.
* **A private address is not a private network.** The panel accepts `10/8`, `172.16/12`, `192.168/16`, `100.64/10` (Tailscale, but also carrier-grade NAT) and `fc00::/7` (`internal/netpolicy/netpolicy.go`). On a cloud VPC or a shared LAN, other machines can reach a panel on such an address. Open question 6 asks whether the terminal should require loopback or an encrypted link.
* **The browser is part of the trusted path.** A malicious browser extension on the administrator's machine sees everything typed.
* **Passwords typed at prompts** inside the terminal (a database client, `passwd`) pass through the panel process in memory, and through a recording if input recording were ever turned on (it is not offered, 4.2).
* **The kernel.** The unprivileged shell is a normal Linux user in a systemd sandbox; a local kernel exploit turns it into root. This is the same class of risk as a hacked site, but now an administrator's session reaches it directly.

---

## 2. Deciding that the panel is public, and refusing

The rule is: the terminal opens only when every check below passes, and an open terminal closes as soon as one fails. When a check cannot be carried out (a name does not resolve, a file cannot be read, the agent does not answer), the answer is "refuse".

### 2.1 What the panel is started with (static, checked at start and every 30 s)

From the flags in `cmd/josjis/panel.go` (`runPanel`):

| Signal | Refuse when | Notes |
|---|---|---|
| `--allow-public` | set at all | It is the only way the panel listens on a public address (`netpolicy.CheckBind`). |
| `--listen` | not loopback and not one of the private ranges | Already refused at start unless `--allow-public`; checked again because this is the condition the terminal stands on. |
| `--public-origin` | its host is not loopback, not a private literal address, and not a name whose every A/AAAA answer is private | It exists so people can open the panel at that address, usually behind an https proxy ("Behind a reverse proxy" in [security.md](security.md)). A Tailscale name (`*.ts.net`) that resolves to `100.x` passes. |
| each `--allow-host` | same rule as `--public-origin` | The webhook guide ([webhooks.md](webhooks.md)) tells people to add `--allow-host deploy.example.com` and expose **only** `/hooks/` through Caddy. That host resolves to the server's public address, so it **fails** this check, even though the proxy may forward only `/hooks/`. See 2.4 for how such a server can still have a terminal. |

Name resolution is done by the panel (the agent has no network: `RestrictAddressFamilies=AF_UNIX` in `deploy/systemd/josjis-agent.service`). A name that does not resolve, or resolves to a mix, refuses. Every answer must be checked, not the first one.

### 2.2 What the panel sees on requests (dynamic: the exposure latch)

`visitorAddr` (`internal/web/server.go:407`) already distinguishes a direct loopback peer from a loopback peer that carries a proxy header (`proxyHeaders`, `internal/web/server.go:395`). A new step in the handler chain, next to `withVisitor`, sets an **exposure latch** when any request reaches a path other than `/hooks/…`, `/status`, `/status.json`, `/static/…` or `/healthz` and:

* comes from a peer that is not loopback and not in a private range (only possible with `--allow-public`), or
* carries any proxy or tunnel header: the five already listed (`X-Forwarded-For`, `Forwarded`, `X-Real-Ip`, `X-Forwarded-Proto`, `X-Forwarded-Host`) plus `Via`, `CF-Connecting-IP`, `CDN-Loop`, `True-Client-IP`, `Fastly-Client-IP`, `X-Client-IP`, `Tailscale-Funnel-Request` (set by Tailscale Funnel), or
* has a `Host` that is an `--allow-host` or `--public-origin` name that failed 2.1.

The latch is written to the panel's database with the time, the path, which signal fired and the visitor address, and to the audit log (`terminal.exposure`). While it is set:

* every open terminal is closed at once (the panel calls `terminal.close_all` with the reason `exposure`), and
* opening is refused with the reason, until an administrator clears it on the terminal page with a fresh code, after fixing the cause. Clearing it does not help if the cause is still there: the next such request sets it again.

The routes of the terminal itself also refuse any request that carries one of those headers or comes from such a peer, independently of the latch (belt and braces: the latch write could fail).

An attacker on the internet can only set the latch if the panel is in fact reachable, which is the point. A local process (a site's code) that can reach the panel's port can set it too; that is a way to turn the terminal off, never on.

### 2.3 What the agent sees on the machine (static, checked by the agent at open and every 30 s)

The agent does not trust the panel's view, because a panel bug could get it wrong. It checks on its own:

1. **The panel's own unit.** `systemctl show josjis-panel.service -p ExecStart` (drop-ins included, which is where [webhooks.md](webhooks.md) tells people to add `--allow-host`): refuse if `--allow-public` is present or `--listen` is not loopback/private. Refuse if the unit cannot be read or parsed.
2. **What the panel's user listens on.** `/proc/net/tcp` and `/proc/net/tcp6`: refuse if a listening socket owned by the panel's UID is bound to a public or unspecified address (`0.0.0.0`, `::`).
3. **Proxies on this machine that point at the panel.** A text scan of `/etc/caddy`, `/etc/nginx`, `/etc/apache2`, `/etc/haproxy`, `/etc/traefik` and `/etc/cloudflared` for the panel's listen address or `localhost`/`127.0.0.1`/`[::1]` with the panel's port. A match refuses, including a match in a comment (false positives are acceptable, the fix is one line). A folder that exists but cannot be read refuses. This is a heuristic: it finds the common cases (the Caddy block from webhooks.md, an nginx `proxy_pass`), not a proxy configured somewhere else.
4. **Tunnel programs.** A running `cloudflared`, `ngrok`, `frpc`, `bore` or `localtunnel` process refuses (by executable name from `/proc/<pid>/exe`). Also a heuristic, listed because these are the usual ways a private port ends up public without any proxy on the box. `tailscaled` is not on the list (it is the normal private way in); Tailscale Funnel is caught by its request header (2.2).

What neither side can see: a proxy on **another** machine of the private network that forwards to the panel without adding a header; an SSH remote forward (`ssh -R`) opened from the server to somewhere public; port forwarding on a router or cloud load balancer to a private address. These are stated on the page ("Josjis cannot see a proxy on another machine; if one forwards to this panel, turn the terminal off").

### 2.4 Servers that publish webhooks or the status page

As the code stands, a server that follows [webhooks.md](webhooks.md) (a proxy for `/hooks/` to the panel's port and `--allow-host deploy.example.com`) can never have a terminal under these rules: the panel cannot prove the proxy forwards only `/hooks/` (with nginx's defaults the forwarded request has no proxy header and `Host: 127.0.0.1:8888`, indistinguishable from a tunnel).

The fix that makes this provable is structural: a **second listener for public paths only**, `--hooks-listen 127.0.0.1:8889`, that serves `/hooks/`, `/status`, `/status.json` and the status page's static files, and nothing else (the sign-in, API and pages are simply not registered on it). The proxy then points at `8889`; any proxy that points at `8888` is exposure by rule 2.3.3. `--allow-host` for the hook name moves to that listener. This is phase 2; in phase 1 the page says why the terminal is refused and how to change the proxy.

### 2.5 Plain http over a network

Opening a terminal over plain http from a non-loopback peer sends every keystroke in clear text over that network. Recommended (open question 6): refuse unless the peer is loopback (an SSH tunnel), the panel serves TLS itself (`--tls-cert`), or the peer is in the Tailscale ranges (`100.64.0.0/10`, `fd7a:115c:a1e0::/48`, whose links WireGuard encrypts).

### 2.6 What the refusal looks like

The terminal page always shows a checklist, the same one the agent and the panel evaluate, with each line green or red and a fix for red lines:

> **The terminal is off because the panel can be reached from outside the private network.**
> ✗ A request reached `/login` through a reverse proxy at 14:02 today (header `X-Forwarded-For`, visitor 203.0.113.9). Make the proxy forward only `/hooks/`, then clear this with your code.
> ✗ `/etc/caddy/Caddyfile` sends requests to `127.0.0.1:8888`, the panel's address.
> ✓ The panel listens on 127.0.0.1:8888 only.
> ✓ Root has allowed the terminal on this server (`/etc/josjis/terminal`: unprivileged only).

The API answer is `409` with `{"error": "...", "code": "terminal_exposed", "reasons": [{"check": "proxy_header", "detail": "..."}]}`. The open route never says only "forbidden": the administrator has to know what to fix. Values that come from requests (the path, header names) are shown as text, cut to 120 characters.

### 2.7 Turning it on

Three switches, all of which must be on:

1. **Root's gate file**, `/etc/josjis/terminal` (root:root 0644), one line: `off`, `user` or `user+root`. Written by `sudo josjis terminal allow [--root]` and `sudo josjis terminal deny` over SSH. The agent reads it but no action writes it: `/etc/josjis` is not in the agent's `ReadWritePaths` (the agent runs with `ProtectSystem=strict`, so `/etc` is read-only to it). A missing or unreadable file means `off`. **This is added on top of the decided conditions** (open question 1): it is what keeps a compromised panel from turning the feature on, and the administrator already has SSH (the tunnel needs it).
2. **The panel setting** on the terminal page: "Allow the terminal" with a fresh code **and** a typed confirmation of the words `open a shell on <hostname>`. A second, separate setting "Allow the root step" with its own code and typed words `root shell on <hostname>`. Turning either off needs no code.
3. **The checks of 2.1 to 2.5** pass at that moment.

Enabling, disabling and every refusal are audited (`terminal.setting`, `terminal.denied` with the reason).

---

## 3. Architecture

```
 browser page ── POST input (CSRF + attach token) ──▶ panel (josjis) ── stream frames on one ──▶ agent (root, sandboxed)
              ◀─ GET output (fetch stream, token) ──                      unix-socket connection          │ holds the pty master
                                                                                                          │ systemd-run --unit josjis-term-<id>
                                                                                                          ▼
                                                                              /bin/bash -l in a transient unit:
                                                                              DynamicUser (or root for the root step),
                                                                              TTYPath=/dev/pts/N, limits, RuntimeMaxSec
```

### 3.1 Who owns the pty

The **agent** opens the pty (open `/dev/ptmx`, `TIOCSPTLCK` to unlock, `TIOCGPTN` for the number, with `golang.org/x/sys/unix`, already a dependency in `go.mod`) and keeps the master. The shell runs in a **transient systemd service** started with `systemd-run` (already on the runner's allow-list, `internal/actions/exec.go`), whose standard input, output and error are the pty's slave (`--property=TTYPath=/dev/pts/N`, `StandardInput=tty`, `StandardOutput=tty`, `StandardError=tty`, `TTYReset=yes`, `TTYVHangup=yes`). `systemd-run` is called without `--wait`; it returns once the unit has started. The agent never forks the shell itself:

* a child of the agent would live inside the agent's own sandbox and cgroup (`MemoryMax=64M`, `TasksMax=64`, `SystemCallFilter=~@privileged @resources`, `ProtectSystem=strict` in `deploy/systemd/josjis-agent.service`), which would cripple the shell and let a shell's fork bomb starve the agent;
* a transient unit gets its own cgroup, its own limits and its own sandbox, and `systemctl stop` kills every process in it, whatever they did with `setsid` or `nohup`.

`systemd-run --pty` was considered and not chosen: it puts a `systemd-run` forwarding process inside the agent's cgroup for every terminal, and the agent would read from that process instead of the pty.

Why not have the **panel** own the pty: the panel is the least trusted of the two, and it cannot start a unit as another user. Why not the unit owning its own pty (a small helper that speaks the stream protocol): it would need a socket the panel can reach, i.e. a second path to a shell that bypasses the agent's checks.

The master is set non-blocking and wrapped with `os.NewFile`, so reads go through Go's poller instead of holding an OS thread each (the agent has `TasksMax=64`, and Go threads count).

**To prove on a real server first** (phase 0): that the pty the agent opens inside its `PrivateDevices=yes` sandbox is the host's devpts (systemd bind-mounts `/dev/pts` into the private `/dev`, so `TTYPath=/dev/pts/N` should resolve to the same device for PID 1), that `TTYVHangup` and closing the master end the shell, and that nothing of the session lands in the journal (with `StandardOutput=tty` nothing should).

### 3.2 Which user: one throwaway user per terminal

Options weighed:

1. **One shared account** (`josjis-term`). Simple, but two administrators' shells under one UID can `ptrace`, signal and read `/proc/<pid>/environ` of each other's processes; a dotfile planted by one session is read by the next; it is an account that exists all the time, so it can get a crontab, SSH keys or lingering user services that outlive the terminal unless each of those is shut. Rejected.
2. **One account per administrator** (`jjt-<hash of the panel username>`, like the SFTP accounts). Separates administrators, but the account persists, so every persistence route (cron, at, `~/.ssh/authorized_keys`, `systemctl --user` with lingering) has to be closed one by one, and accounts have to be removed when the panel user is removed.
3. **A dynamic user per terminal** (`DynamicUser=yes`, as `adminer.go` already does for Adminer): systemd allocates a fresh UID for the unit and releases it when the unit stops. Two terminals never share a UID. There is no `/etc/passwd` entry, so cron and at cannot run anything for it; its shell in the NSS record is `nologin`, so it cannot log in over SSH; `DynamicUser` implies `ProtectSystem=strict`, `ProtectHome=read-only`, `PrivateTmp=yes`, `RemoveIPC=yes`, `NoNewPrivileges=yes` and `RestrictSUIDSGID=yes`, so nothing it writes outside `/tmp` survives, and `/tmp` goes with the unit. **Recommended.**

The cost of option 3: no history or dotfiles between sessions, and `ps` from elsewhere shows a number, not a name (the audit log ties the unit `josjis-term-<id>` to the administrator). Both are acceptable for a terminal meant for short checks.

### 3.3 The sandbox of the unprivileged terminal

Properties passed to `systemd-run` (fixed strings in the code, as `cloneArgv` does in `internal/actions/deploy.go`; nothing from the client except the validated terminal size):

* `DynamicUser=yes`, `NoNewPrivileges=yes`, `CapabilityBoundingSet=`, `AmbientCapabilities=`, `RestrictSUIDSGID=yes`: no sudo, no su, no setuid program works, even if `/etc/sudoers` would allow it.
* `ProtectSystem=strict`, `ProtectHome=yes`, `PrivateTmp=yes`, `PrivateDevices=yes`, `ProtectKernelTunables=yes`, `ProtectKernelModules=yes`, `ProtectKernelLogs=yes`, `ProtectControlGroups=yes`, `ProtectClock=yes`, `ProtectHostname=yes`, `RestrictNamespaces=yes`, `RestrictRealtime=yes`, `LockPersonality=yes`, `SystemCallArchitectures=native`.
* `InaccessiblePaths=` the Josjis data and secrets: `/var/lib/josjis`, `/var/lib/josjis-agent`, `/var/lib/josjis-relay`, `/var/lib/josjis-sftp`, `/run/josjis` (the agent socket), `/var/backups/josjis`, `/etc/josjis-certs`, `/etc/josjis-redis`, and `/var/www` (site files go through the file manager, which is audited per file; open question 5).
* `RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX AF_NETLINK` (so `ip`, `ss`, `curl`, `dig` work).
* Optional `SupplementaryGroups=adm systemd-journal` so logs can be read (open question 4).
* Limits: `MemoryMax=256M`, `MemorySwapMax=0`, `TasksMax=64`, `CPUQuota=50%`, `LimitCORE=0`, `RuntimeMaxSec=` the maximum lifetime plus 30 s (systemd ends the unit even if the agent's own timer failed).
* Environment: `HOME=/tmp`, `TERM=xterm-256color`, `LANG=C.UTF-8`, `PATH=/usr/local/bin:/usr/bin:/bin`, `PS1` with the hostname; nothing from the panel.
* `ExecStart=/bin/bash -l` (fixed; the shell is not a parameter).

`ProtectProc` stays at the default, so `ps` and `top` show the server's processes (a main use of the terminal). Command lines of other processes are then visible; Josjis never puts secrets on command lines (a rule already tested for the agent's own calls).

### 3.4 The agent's actions and the stream

Actions in the registry (each with a `permissionDocs` entry, shown on the Security > Agent permissions page):

| Action | Role | Sensitive | What it does |
|---|---|---|---|
| `terminal.status` | admin | no | Gate file mode, the agent's own checks of 2.3 with reasons, the open terminals (id, admin, mode, opened at, idle for, bytes). Never output. |
| `terminal.open` | admin | yes (60 s, one-time, 3.5) | Checks the gate, the checks of 2.3, the caps; allocates the pty; starts the unit; returns `{id, attach}` where `attach` is a 32-byte random value valid for 10 s and one use. |
| `terminal.root` | admin | yes, plus an agent-verified code (3.8) | The same with the root unit. A separate name so the gate file, the permissions page and the audit log tell them apart. |
| `terminal.attach` | admin | no (needs the one-time `attach` value) | Turns this socket connection into the terminal's stream (below). |
| `terminal.close` | admin | no | Ends one terminal by id. |
| `terminal.close_all` | admin | no | Ends every terminal (the kill switch from the panel, 3.9). |

`terminal.attach` cannot be an ordinary action: `Def.Run` returns one result and the connection goes back to request/response (`internal/agent/agent.go`, `handle` and `process`). Two changes to the agent are needed, and they are the most delicate part of the build:

1. **A stream handover.** `Def` gets an optional field `Stream func(ctx, env, caller, params, conn) error`. When `process` has done its usual checks and written the `started` audit entry, a def with `Stream` gets the connection for the rest of its life instead of `Run`; the connection leaves the general pool (its `MaxConns` slot is released and it is counted in the terminal pool instead), it never takes one of the `MaxConcurrency` action slots, and `IdleTimeout`/`MaxRequests` stop applying. `TestRegistryInvariants` gets a rule: only names in a fixed list (`terminal.attach`) may have `Stream`, and no other action may be named `terminal.*`. The `caller` argument carries the actor (user, role, IP) and the second-factor time, which `Run` does not receive today; the terminal manager needs the actor for its caps and audit entries.
2. **Stream frames.** The same length-prefixed framing as `internal/wire` (4-byte length, JSON, `DisallowUnknownFields`), with a new type:

```go
type StreamFrame struct {
	T    string `json:"t"`              // "in", "out", "resize", "ping", "close"
	D    []byte `json:"d,omitempty"`    // in/out: at most 32 KiB per frame
	Cols uint16 `json:"cols,omitempty"` // resize: 20..400
	Rows uint16 `json:"rows,omitempty"` // resize: 5..200
	Why  string `json:"why,omitempty"`  // close: one of a fixed list
}
```

Frames are validated in both directions (type from the list, sizes, `Why` from the list). Base64 in JSON costs a third more bytes; at the output cap (3.7) that does not matter, and it keeps one parser for everything on the socket. Whoever closes the connection ends the terminal: the agent stops the unit when the panel's connection drops for any reason.

### 3.5 "A fresh second factor every time"

The usual rule (`ReauthAt` within 5 minutes, checked by the panel per route and by the agent in `process` for `Sensitive` actions) is not enough: one code would open several terminals in five minutes. For the terminal:

* The open request carries the code (or a passkey assertion) in its body. The handler verifies it with the same code path as `handleReauth` (rate limits per address and per user, lockout, replay refused by `AdvanceTOTPStep`), sets the session's `ReauthAt` to now, and calls `terminal.open` with it.
* The agent refuses `terminal.open`/`terminal.root` when `ReauthAt` is more than 60 s old, and when it is not later than the `ReauthAt` of the last terminal that actor opened (kept in memory, and in a small root-only state file so a restart of the agent does not reset it). One confirmation, one terminal.

Against a panel bug this holds; against a compromised panel it does not, because `ReauthAt` is the panel's word (section 1). That is the reason for the agent-verified code on the root step.

### 3.6 From the panel to the browser

Constraints from the code:

* The CSP is `default-src 'none'; script-src 'self'; style-src 'self'; ...; connect-src 'self'` (`internal/web/middleware.go:58`): `fetch` to the panel itself is allowed. WebSocket to the same host is allowed by `connect-src 'self'` in current Chrome and Firefox (CSP level 3); older Safari did not match `ws:`/`wss:` with `'self'`, so a WebSocket would need an explicit `ws://host` source, to be checked.
* The standard library has no WebSocket server; `golang.org/x/net/websocket` would be a new module, and a hand-written RFC 6455 server is a few hundred lines of frame parsing on the attack surface.
* `authed` checks CSRF and same-origin only for methods other than GET (`internal/web/middleware.go`, `if r.Method != http.MethodGet ...`). A WebSocket upgrade **is** a GET, so it would pass `authed` without a CSRF or Origin check: cross-site WebSocket hijacking. Any WebSocket route must check `Origin` and a one-time ticket itself.
* `HTTPServer` sets `WriteTimeout: 60s` and `ReadTimeout: 10s` (`internal/web/server.go:150`); the job event stream (`handleJobEvents`, `internal/web/components.go:292`) already shows the pattern for a long response: `http.NewResponseController(w).SetWriteDeadline` before each write, `Flush` after.
* Every `authed` request takes one token from `apiLimit` (600 per minute per address, burst 120, `internal/web/server.go`). Typing through POSTs would use it up and lock the administrator out of the rest of the panel.

**Recommended for phase 1: no WebSocket.** Output and input as two plain HTTP routes, both under `authed(store.RoleAdmin, ...)`:

* `GET /api/v1/terminal/{id}/output`: a long response (`Content-Type: application/octet-stream`, chunks of raw bytes, the same deadline-per-write pattern as `handleJobEvents`), read in the page with `fetch` and `response.body.getReader()` rather than `EventSource`, because `fetch` can send the attach token in a header and `EventSource` cannot (the token must not go in the URL). Only one reader per terminal; a second is refused.
* `POST /api/v1/terminal/{id}/input`: JSON `{"d": "<base64>"}` (at most 4 KiB) or `{"cols": n, "rows": n}`, with the CSRF token and the attach token. The page batches keystrokes every 25 ms. These requests count against a **separate** limiter (60 per second per terminal, burst 120), not `apiLimit`.
* `X-Terminal-Token`: a second random value the panel gives the page in the open answer, kept only in the page's memory; compared in constant time on every input and output request. A stolen session cookie without it cannot read or type.

Each terminal in the panel holds: the agent connection, one goroutine reading frames into a bounded buffer (256 KiB; when full, the panel stops reading from the agent, which stops reading from the pty, so the shell blocks instead of memory growing), and the output route copying from that buffer. When the output request ends (tab closed, network gone, page left), the panel closes the agent connection and the terminal ends. **No reconnect**: a page reload is a new terminal with a new code (open question 8).

The session is checked again every 15 s on the open output stream and on every input: a session that was signed out, expired, revoked (password change, role change, account disabled) ends its terminals.

On HTTP/1.1 (the usual case: plain http through an SSH tunnel) a browser allows six connections per host; one long output request per terminal is fine with two terminals and the rest of the page.

A WebSocket would halve the requests and remove the 25 ms batching delay. It is phase 3 at the earliest and only if the latency through a tunnel is bad in practice.

### 3.7 Limits, all enforced by the agent

| Limit | Value | Enforced by |
|---|---|---|
| Terminals per administrator | 1 unprivileged + 1 root | agent (by actor name) and panel |
| Terminals on the server | 3 (small servers: 442 MB was the real test machine) | agent |
| Idle (no `in` frame) | 5 minutes, both kinds | agent timer; the panel shows a countdown after 4 minutes |
| Maximum lifetime | 60 minutes unprivileged, 15 minutes root (open question 2) | agent timer, and `RuntimeMaxSec` on the unit as a backstop |
| Output rate | 256 KiB/s per terminal, burst 1 MiB; above it the agent stops reading the master (back-pressure, nothing dropped) | agent |
| Input frame | 32 KiB from panel to agent, 4 KiB per browser POST | agent, panel |
| Window size | 20 to 400 columns, 5 to 200 rows; resize at most 10 per second | agent (`TIOCSWINSZ` on the master), panel |
| Scrollback | 5,000 lines, in the browser only; nothing is kept on the server unless recording is on | page |
| Attach value | 10 seconds, one use | agent |

Idle is measured on input only. A `tail -f` that nobody types into ends after 5 minutes; that is what "5 minutes without input" says.

The agent's memory limit is tight (`MemoryMax=64M`, `GOMEMLIMIT=32MiB`): per terminal it keeps a 64 KiB read buffer and nothing else.

### 3.8 The root step

* A separate action (`terminal.root`), a separate button ("Open a root terminal"), its own code, and a separate setting in the panel and in the gate file (`user+root`).
* The root unit: `User=root`, `NoNewPrivileges=yes` (root needs no setuid program), no filesystem sandbox (a root shell that cannot write `/etc` is not what anybody opens it for), `MemoryMax=512M`, `TasksMax=128`, `RuntimeMaxSec=` 15 minutes plus 30 s, `HOME=/root`, `ExecStart=/bin/bash -l`.
* It is a **new** terminal with its own pty, never `su` inside the unprivileged one. Keystrokes for root must not pass through a pty that a process of the unprivileged user could watch or feed (the unprivileged user's processes are gone when its unit stops, but they run while it is open).
* **An agent-verified code.** The second-factor time is the panel's statement, so on its own it does not stop a compromised panel from opening a root shell. Root enrols a separate authenticator secret for the agent over SSH (`sudo josjis terminal enrol-root`, which prints a QR code in the terminal and keeps the secret in `/var/lib/josjis-agent/terminal-root.key`, root 0600, never sent to the panel). The root terminal asks for **two** codes: the account's usual code (checked by the panel, as for every open) and the root code (passed through to the agent and checked there, with its own replay and attempt limits: 5 wrong codes lock the root step for 15 minutes and send an alert). A compromised panel then needs a human to type a root code. Open question 3.
* An alert through the outgoing webhooks (Settings > Notifications, `internal/notify`) on every root open and close, on by default, with no way to turn it off from the panel for the root step (the only record that leaves the machine before root can touch it).

### 3.9 The kill switch

From strongest to weakest:

1. **`sudo josjis terminal deny`** (or `rm /etc/josjis/terminal`) over SSH. The agent re-reads the gate file at every open and every 10 s and closes every terminal the file no longer allows. A compromised panel cannot undo this.
2. **`terminal.close_all`**, a button "Close all terminals" on the terminal page and on Security, no code needed. Also called by the panel on exposure, when the setting is turned off, and when any administrator's sessions are revoked.
3. **Turning the panel setting off** (no code needed).
4. `systemctl stop 'josjis-term-*'` as root, which also works if the agent is down.

### 3.10 Restarts, disconnects and other servers

* **Browser closes or the network drops**: the output request ends, the panel closes the agent connection, the agent stops the unit. No detached sessions, no `screen`-like resume.
* **Panel restarts**: its agent connections close, same result.
* **Agent restarts or crashes**: the master closes, the shell gets a hangup; on start the agent stops every unit named `josjis-term-*` it finds (it cannot have a master for them any more) and writes `terminal.close` with the reason `agent_restart`. `RuntimeMaxSec` ends anything left even without that sweep.
* **Server reboots**: transient units do not survive a reboot. Nothing starts a terminal at boot.
* **Relay and remote servers**: the relay (`internal/relay/relay.go`, `forward`) passes any request to the local agent, and it runs as the same `josjis` user as the panel (`deploy/systemd/josjis-relay.service`), so the agent cannot tell them apart by peer UID. The relay refuses every action whose name starts with `terminal.` (a fixed check in `forward`, tested). The terminal routes refuse when a remote server is selected (the server cookie, `internal/web/servers.go`). A terminal on a managed server means opening that server's own panel.

---

## 4. Audit and recording

### 4.1 What is always recorded

In the panel's audit log (SQLite, hash-chained, verified at start, [threat-model.md](threat-model.md)) **and** in the agent's (`/var/lib/josjis-agent/audit.log`, the same `internal/audit` format):

| Entry | Fields |
|---|---|
| `terminal.open` / `terminal.root` | actor, source address (the visitor address of `clientIP`), terminal id, unit name, user kind (`dynamic` or `root`), window size; result `started`/`ok`/`denied` with the reason |
| `terminal.close` | actor, terminal id, reason (`user`, `idle`, `max_time`, `exposure`, `kill`, `disconnect`, `session_ended`, `gate`, `agent_restart`, `failed`), duration in seconds, bytes in, bytes out, the SHA-256 of the recording if there was one |
| `terminal.denied` | actor, address, the check that failed |
| `terminal.exposure` | path, signal, visitor address (cut to 120 characters, control characters removed) |
| `terminal.setting`, `terminal.gate` | on/off, who |

Every field is a fixed word, a number, a validated name or an address. **No terminal data ever goes into an audit entry.** Strings that came from a request (a path, a header name) have control characters and escape sequences removed before they are written, so the audit page and `josjis audit-verify` output cannot be made to draw anything.

### 4.2 Optional recording

Off by default. A setting (fresh code) turns on recording of **output only**: what the terminal showed, as timestamped chunks (asciicast v2 layout), written by the agent to `/var/lib/josjis-agent/terminal/<id>.cast` (root 0600, in the agent's state folder, which neither the panel nor the terminal's user can read). Limits: 10 MiB per terminal (recording stops, with a marker, beyond that), 200 MiB in all, removed after 30 days. Its SHA-256 goes into the `terminal.close` entry, so a later change is visible in the audit chain (unless root rewrites the chain too).

What a recording contains, plainly: everything that was echoed. A password typed at a prompt that turns echo off (`sudo`, `passwd`, `mysql -p` asking for it) is not echoed and is not in an output recording; a password typed on a command line (`mysql -psecret`) or pasted into an editor **is**. Input recording would capture every password typed at a prompt, so it is not offered.

Recordings are read with a sensitive action (`terminal.recording.get`, admin, fresh code) and played in the same emulator as a live terminal (section 5), never as HTML.

### 4.3 The record that leaves the machine

Open and close of every terminal (unprivileged: optional; root: always) go to the outgoing webhooks as an event (`terminal.opened`, `terminal.closed`) with the administrator, the address, the kind and the duration, so an alert exists somewhere root on this server cannot reach.

---

## 5. The page and the terminal emulator

### 5.1 The page

`/terminal`, under Server in the side menu, shown to administrators only, built like every other page (a component in `design/source` rendered by `tools/uibuild.mjs`, a script `tools/src/terminal.js` copied to `internal/web/static/`, no inline code). It holds:

* the checklist of section 2.6 (always visible, also when the terminal is allowed);
* "Open terminal" (code dialog, `JJ.askCode` in `tools/src/util.js`) and, when allowed, "Open a root terminal" (two codes);
* the terminal, with a bar above it: kind (a red **ROOT** label for root), time left, idle countdown, "Close";
* the list of open terminals on the server (from `terminal.status`), with "Close all terminals";
* the settings (allow, allow root, recording) with their warnings.

### 5.2 The emulator: write a small one

The project's rule is "no framework or third-party script" ([decisions.md](decisions.md), [architecture.md](architecture.md)). Weighing:

| | xterm.js, pinned and self-hosted | A small emulator written for Josjis |
|---|---|---|
| Supply chain | First third-party script in the panel. A pinned copy with its SHA-256 checked at build time limits the risk to one reviewed version, but someone has to review roughly 300 KB of minified code on every update, and a compromised copy runs with the administrator's session and **types into a shell**. | None. |
| CSP | Needs checking: xterm.js creates `<style>` elements for its themes and character measurement, which `style-src 'self'` without `'unsafe-inline'` blocks. It may need a nonce or a CSP change for this page. | Written for the CSP: classes for the 16 colours, CSSOM (`el.style.color`, allowed under CSP) for 256 and true colours. |
| Correctness | Mature: mouse, alternate screen, Unicode widths, IME, screen readers. | Has to be built and tested: months of edge cases for full fidelity; a few weeks for "bash, less, nano, vim, top, htop, journalctl, mysql work". |
| Hostile output | Large surface, well-tested. | Small surface, written with hostile output in mind from the start. |

**Recommended: write a small one** (open question 7), in plain JavaScript like the rest of `tools/src`, with this scope for phase 1:

* UTF-8 decoding across chunk boundaries; East Asian wide characters and combining marks (a compact width table generated at build time); invalid bytes become U+FFFD.
* C0: BEL (ignored or a short flash), BS, HT, LF, VT, FF, CR. ESC 7/8, ESC M, ESC c, the DEC line-drawing set (`ESC ( 0`), which ncurses uses for boxes.
* CSI: cursor movement (CUU, CUD, CUF, CUB, CNL, CPL, CHA, CUP, HVP, VPA), ED, EL, ECH, ICH, DCH, IL, DL, SU, SD, DECSTBM, SGR (bold, dim, italic, underline, inverse, the 16/256/true colours), DECSET/DECRST 1 (cursor keys), 7 (wrap), 25 (cursor), 47/1047/1049 (alternate screen), 2004 (bracketed paste).
* Replies to the shell only for fixed queries: device attributes (DA) with a fixed answer and the cursor position report (DSR 6). **Never** reply with any text that came from the output: no title report (`CSI 21 t`), no `DECRQSS`, no OSC query answers. (An old class of terminal bugs turned a reported window title into typed input, i.e. command injection by `cat`ing a file.)
* OSC 0/2 (title): shown in the bar as text, at most 80 characters, control characters removed. Every other OSC (8 hyperlinks, 52 clipboard, 7 directory, 1337 images), DCS (sixel), APC, PM and SOS are parsed to their end and dropped, with a cap of 4 KiB per string so an unterminated one cannot eat the screen.
* Rendering: one `<div>` per row, spans per run of equal attributes, written with `textContent` only (never `innerHTML`), redrawn once per animation frame for the rows that changed. When output arrives faster than the page draws, every byte still goes through the parser, only drawing is skipped.
* Mouse reporting is not in phase 1 (`htop` works with the keyboard).
* `TERM=xterm-256color`, because programs know it; anything the emulator does not implement is ignored, not drawn.

### 5.3 Keyboard, paste, accessibility, phone width

* Input goes through a hidden `<textarea>` that has focus while the terminal does (this is what makes phone keyboards and IME composition work). Keys are translated to bytes in one table (arrows honour DECCKM, Alt sends ESC prefix, Ctrl-letter sends C0).
* The terminal keeps Tab and Escape while focused (shells and editors need them), which traps keyboard users. To leave it: **Shift+Tab twice within a second** releases focus, and a visible "Release keyboard" button does the same; both are written on the page next to the terminal, for screen-reader and keyboard users.
* Paste uses bracketed paste when the program asked for it; a paste with a newline while bracketed paste is off asks "Paste N lines into the shell?" first, because each line runs.
* A screen-reader mode: an `aria-live="polite"` region that receives the plain text of new lines (rate limited to a few updates a second), and the screen as an `aria-hidden` grid. The bar's countdowns use `aria-live` only at 60 and 10 seconds.
* At 375 px: the font shrinks to fit at least 40 columns (smaller is unreadable); the page scrolls the terminal sideways rather than wrapping when a program needs more columns. A row of extra keys under the terminal on touch devices: Esc, Tab, Ctrl (sticky), Alt (sticky), ←↑↓→, `|`, `~`, `/`, `-`. Checked at 375 px by script like the other pages, and on a real phone before calling it done ([todo.md](todo.md) already lists "look at a real phone").
* Light and dark themes use the panel's palette; the 16 ANSI colours are chosen for contrast in both, and the contrast script that checks the other pages checks them too.

---

## 6. Tests and phases

### 6.1 Tests to write

Agent (`internal/agent`, `internal/actions`), with a fake runner where systemd is needed:

* `TestRegistryInvariants` amended: `terminal.attach` is the only def with `Stream`; `terminal.open` and `terminal.root` are admin and `Sensitive`; nothing else is named `terminal.*`; the command-runner name check still refuses `.exec`, `.shell`, `.sh` and the terminal actions are the documented exception, by exact name.
* `TestTerminalUnitArgvIsFixed`: the `systemd-run` arguments for both kinds are exactly the expected list; the only client-derived values are the numbers of the window size; `DynamicUser=yes`, `NoNewPrivileges=yes`, `CapabilityBoundingSet=`, `RuntimeMaxSec` are present for the unprivileged kind; the `InaccessiblePaths` list covers every Josjis data folder (the list is compared with the `ReadWritePaths` of the agent's unit, so a new data folder there fails the test until it is hidden here).
* `TestTerminalRefusesWithoutGate`: missing, unreadable, empty, `off`, unknown words, a symlink, a file not owned by root or writable by others: all refuse. `user` refuses `terminal.root`.
* `TestNoActionWritesTheGateFile`: `/etc/josjis` is not under any `ReadWritePaths` of the agent's unit, and no action's code mentions the path except the reader.
* `TestTerminalOpenNeedsAOneTimeFreshCode`: `ReauthAt` older than 60 s, in the future, or equal to the last one used by that actor is refused; a restart of the agent keeps the last value.
* `TestTerminalCaps`: a second unprivileged terminal for the same admin, a fourth on the server, and a second root are refused; closing one frees its place.
* `TestTerminalIdleAndMaxTime` with a fake clock: no `in` frame for 5 minutes closes it with `idle`; `out` frames do not keep it alive; the maximum time closes it with `max_time`; both write `terminal.close`.
* `TestStreamFramesAreValidated`: unknown type, oversized data, sizes out of range, an unknown `Why`, a frame that does not parse: the stream ends and the unit is stopped.
* `TestOutputBackPressure`: a fake pty producing 50 MiB as fast as it can: the agent's memory stays under its buffer, the rate is at the cap, input still arrives (Ctrl-C is delivered while output is blocked).
* `TestAttachValueIsOneUseAndShortLived`.
* `TestAgentRestartSweepsTerminalUnits`.
* `TestTheRelayRefusesTerminalActions` (`internal/relay`).
* `TestExposureChecksOnTheMachine`: parsing of `ExecStart` with drop-ins, `--allow-public`, public `--listen`, a socket of the panel's UID on `0.0.0.0` in a fake `/proc/net/tcp`, proxy configs pointing at the panel (Caddy, nginx, Apache, with `localhost`, `127.0.0.1`, `[::1]`), a tunnel process; an unreadable file refuses.

Panel (`internal/web`):

* `TestEveryAPIRouteIsGuarded` and the role matrix pick the new routes up automatically; in addition `TestOnlyAdminsReachTheTerminal` (viewer, operator, limited operator: 403 and nothing reaches the agent).
* `TestAnAPITokenCanNeverOpenATerminal` (all scopes, an admin's token), `TestAnArtifactKeyCannotReachTheTerminal`, and webhook and status paths cannot reach it.
* `TestTerminalRoutesRefuseProxiedRequests`: each header of 2.2 and a non-private peer: refused, latch set, open terminals closed.
* `TestTheExposureLatchStaysUntilCleared` and is not set by `/hooks/`, `/status`, `/static/`.
* `TestAllowHostAndPublicOriginResolution` with a fake resolver: private only passes; public, mixed, failing and empty answers refuse; the 30 s re-check closes a terminal when an answer changes to public.
* `TestTheOpenNeedsItsOwnCode`: a session with a fresh `ReauthAt` but no code in the body is refused; a code is used once; wrong codes count towards the lockout.
* `TestAStolenCookieCannotUseAnOpenTerminal`: right cookie and CSRF token, no or wrong `X-Terminal-Token`: refused, in constant time.
* `TestTerminalInputHasItsOwnLimiter`: typing at 40 batches a second for a minute does not use `apiLimit`; flooding past the terminal limit gets 429 and does not close the terminal.
* `TestClosingTheOutputStreamEndsTheTerminal`, `TestSignOutEndsTerminals`, `TestRoleChangeEndsTerminals`.
* `TestRemoteServerSelectedRefusesTheTerminal`.
* `TestAuditEntriesCarryNoTerminalData`: output containing escape sequences, newlines and a marker string, and a request path containing escape sequences: no audit field contains the marker or a control character.

Page (`tools/*.test.mjs`, no dependencies, and `tools/e2e` against a local panel):

* Emulator fuzzing: random bytes and random escape sequences never throw, never create an element other than the row `div`s and `span`s, never set an attribute other than `class` and `style` colour properties, never produce a reply to the shell other than the fixed DA and DSR answers.
* Known hostile output: `<script>`, `<img onerror>`, OSC 8 links, OSC 52 clipboard writes, the title-report trick, an unterminated DCS/OSC of megabytes, a 1 MB line without a newline, 100,000 lines, a stream of wide characters at the right edge, invalid UTF-8.
* Golden screens for bash, `less`, `nano`, `vim`, `top`, `htop` from recorded sessions.
* e2e: open, type, resize, idle countdown, close, reload ends the terminal, closing the tab ends it (the agent's unit is gone), 375 px layout, contrast in both themes.

Real server (written into [todo.md](todo.md) when built): the phase 0 spike below; `sudo`, `su`, `crontab`, `at`, `ssh` to localhost as the dynamic user, `systemctl --user` all fail; the agent socket and every Josjis folder are unreachable; a fork bomb stays inside `TasksMax` and the panel stays usable; `yes` and `cat /dev/urandom` are throttled and Ctrl-C works; the Caddy hook proxy from webhooks.md is detected; a Tailscale Funnel request sets the latch.

### 6.2 Phases

* **Phase 0, a spike on a real server (no UI, no panel):** the agent opens a pty inside its sandbox and starts a `DynamicUser` unit on it with `TTYPath`; a test program reads and writes the master. Proves the assumptions of 3.1 (devpts under `PrivateDevices`, hangup on close, `RuntimeMaxSec`, nothing in the journal) before anything else is built. If `TTYPath` does not work from inside the agent's sandbox, the fallback is `systemd-run --pty` with its forwarding process (3.1), and this design changes there.
* **Phase 1, the smallest honest slice:** unprivileged terminal only; local server only; the gate file with `user`; the panel setting with code and typed words; every exposure check of 2.1 to 2.3 and the latch (servers with a webhook proxy on the panel's port are refused, with the reason); the one-time code at open; the agent's caps, idle and maximum time; output by a `fetch` stream, input by POST with the attach token and its own limiter; `terminal.close_all` and the gate file as kill switches; audit of open, close and refusals in both logs; the small emulator with the phase 1 scope; desktop and 375 px. No recording, no root, no WebSocket.
* **Phase 2:** the root step with the agent-verified code and the webhook alert; `--hooks-listen` so servers with webhooks or a public status page can have a terminal; the screen-reader mode and the touch key row if not done in phase 1.
* **Phase 3 (only if wanted):** output recording and its player; WebSocket if latency through a tunnel is bad; the mobile app's use of the page through its own tunnel (the page needs nothing special for that: the app's tunnel is a loopback peer).

---

## 7. Not included, on purpose

* **File transfer** (upload or download through the terminal, `zmodem`, OSC 52 clipboard to the browser): the file manager exists, is audited per file and has its own checks.
* **Shared or watched sessions**, and handing a terminal to another administrator.
* **Access by API token, MCP or the CLI.** The routes are session-only; the CLI has SSH for this.
* **Detached sessions**, `screen`/`tmux`-style resume after a disconnect, and **auto-start** of a terminal on boot or on sign-in.
* **Choosing the shell, the user, the working folder or the environment** from the client. They are fixed in the code.
* **A terminal as a site's user** (`p<hash>`), or one scoped to a site. Possible later as its own design; it would have to respect the site's sandbox and read-only code mode.
* **A terminal on another managed server** through the relay.
* **sudo for the unprivileged user**, under any setting.

---

## 8. What is hard, plainly

* **Proving a negative.** Section 2 detects the usual ways a panel becomes public; it cannot see a header-less proxy on another machine. The page says so; the design fails closed only where it can tell.
* **The agent's protocol has to grow a stream.** Today every connection is request/response with small caps (`MaxConns` 8, `MaxConcurrency` 4, `IdleTimeout` 20 s in `internal/agent/agent.go`). Handing a connection over to a long-lived stream without weakening those caps for every other action, and without a second code path that skips the audit and role checks, is the most sensitive change in the build.
* **`TTYPath` from inside the agent's sandbox** is an assumption until phase 0 runs.
* **The emulator.** A terminal that is good enough for `vim` and `htop` and safe against hostile output is real work, and the edge cases (wide characters at the margin, scroll regions, alternate screen) only show with real programs.
* **The compromised-panel story for root** depends on a second authenticator that root enrols over SSH. It is one more thing for an administrator to set up, and without it the honest statement is "a compromised panel is root when the root step is allowed".
* **Typing through HTTP requests** works but needs its own limiter, session re-checks and careful buffering; a WebSocket is simpler on the wire and harder on the server (no standard library support, the GET/CSRF gap).

## 9. Docs and tests that change when this is built

* [roadmap.md](roadmap.md): "Not planned: A shell in the browser" contradicts the terminal item; reword it to "a shell in the browser outside the conditions of the terminal item".
* [security.md](security.md): principle 5 and "There is no endpoint for running shell commands" get the terminal as the one named exception, with a link here; a new section like the other features.
* [threat-model.md](threat-model.md): the trust-boundary picture ("closed list of typed actions, no shell"), "What an action may never do" (run a shell: except the terminal actions, named), the attacker table rows of section 1, and "What is not defended against" (a compromised panel with the gate allowing it).
* [decisions.md](decisions.md): "No shell command endpoint" gets the dated exception and the reason.
* `TestRegistryInvariants`, the Security > Agent permissions page (from `permissionDocs`), [api.md](api.md) and `openapi.json` for the new routes, [screens.md](screens.md) for the page.

---

## 10. Open questions (with the recommended answer)

1. **A root-owned gate file in addition to the panel setting?** The decided conditions say the terminal is turned on in the panel. Without a file the panel cannot write, a compromised panel can turn the feature on itself. *Recommended: yes.* `sudo josjis terminal allow` once over SSH, then the panel setting with a code and typed words. Turning off works from either side.
2. **Maximum lifetime?** The conditions say "a maximum total time" without a number. *Recommended: 60 minutes unprivileged, 15 minutes root,* fixed in the code (not a setting), idle 5 minutes for both.
3. **Should the root step need a code that the agent verifies (a second authenticator enrolled by root over SSH)?** Without it, a compromised panel gets a root shell whenever the root step is allowed, because the second-factor time is the panel's word. *Recommended: yes, for the root step only.* The unprivileged step keeps the single code, since it gives a compromised panel little it does not already have.
4. **Can the unprivileged terminal read logs** (`adm` and `systemd-journal` groups)? Logs are one of the main reasons to open a terminal, and they can contain secrets that applications log. *Recommended: yes, both groups, nothing else.*
5. **Can the unprivileged terminal see `/var/www`?** Site folders are mostly 0750 to the site's user anyway, so little would be readable, but static sites and uploads may be. *Recommended: hidden in phase 1;* the file manager is the audited way to site files, and a terminal as a site's user would be its own design.
6. **Which network paths may carry a terminal?** A panel on a LAN address over plain http sends keystrokes in clear text, and `100.64.0.0/10` is not only Tailscale. *Recommended: loopback (SSH tunnel), TLS served by the panel itself, or the Tailscale ranges; anything else is refused with that reason.*
7. **Write a small emulator, or vendor xterm.js?** *Recommended: write a small one,* keeping the "no third-party script" rule; xterm.js would be the first third-party script in the panel, would need a CSP check for its `<style>` elements, and would run inside a page that types into a shell.
8. **Reconnect after a short network drop?** The conditions say the terminal dies with the browser. A phone on a flaky network will lose terminals. *Recommended: no reconnect in phase 1;* reconsider for the mobile app with a short (10 s) grace and the same attach token, never a resume after a reload.
9. **How many terminals?** *Recommended: one unprivileged and one root per administrator, three on the server.*
10. **Should the panel notify the outgoing webhooks on every open, also unprivileged?** *Recommended: always for root (cannot be turned off), optional for unprivileged, on by default.*
11. **Phase 1 on servers with a webhook proxy on the panel's port:** refused until `--hooks-listen` exists (phase 2). *Recommended: accept that,* rather than trusting the proxy's path rules, which the panel cannot see.
