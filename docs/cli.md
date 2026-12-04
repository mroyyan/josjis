# Command line

`josjis` is also a client for a running panel. The same binary that runs the panel and the agent talks to it over the HTTP API, with exactly the power of a browser: it signs in with your password and authenticator code, or uses an API token, and asks for a fresh code when the panel wants one.

```sh
josjis login                      # password and authenticator code, typed at the terminal
josjis status                     # host, uptime, load, memory, panel version
josjis sites                      # websites
josjis services nginx             # state of a service
josjis services restart nginx     # restart it
josjis components                 # what can be installed, and what is
josjis components install nginx   # asks for a code, follows the task to the end
josjis components install --force clamav   # even if the memory check says it will not fit
josjis backups | databases | firewall | hardening | audit -n 10 | users
josjis backups create             # a backup of all sites now (a database backup: josjis api POST /api/v1/backups ...)
josjis update check | update apply   # apply asks for a code and installs the latest version
josjis servers | servers select db2   # other servers; later commands act on the selected one
josjis replication ...            # PostgreSQL replication, see replication.md
josjis replication failover       # the primary seen from several places; "failover set", "failover promote --confirm-primary-off"
josjis replication mariadb        # MariaDB replication: "mariadb setup", "mariadb failover", "mariadb promote [--confirm-primary-off --accept-lag NAME]", "mariadb disable --yes", "mariadb abandon --yes --confirm HOST-NAME" (a replica that can be neither promoted nor disabled: turns replication off, keeps its data)
josjis sync SITE                  # one-way copy of a site on another server; "sync set|run|drop", see multi-server.md
josjis artifacts example.com      # builds from CI waiting for a site
josjis artifacts upload example.com build.tar.gz --branch main   # CI: an artifact key from JOSJIS_ARTIFACT_KEY or --key-file, no sign-in
josjis artifacts activate example.com SHA256   # asks for a code, follows the task; "discard", "keys", "key-new --name N [--days D]", "key-revoke ID" too
josjis artifacts auto example.com   # whether a build tagged with one branch goes live by itself, and the failure count
josjis artifacts auto example.com --on --branch main --yes   # opt in (a code is asked for; --yes or --confirm example.com says you read the warning); "--off" turns it off
josjis releases shop.example.com  # release mode of a PHP site and its releases
josjis releases on shop.example.com --preset laravel --link public/uploads --health-path /up   # a new or empty site; asks for a code
josjis releases rollback shop.example.com 20261201-103002   # a code, no database rollback; "releases off SITE" before the first release
josjis releases prepare shop.example.com --artifact SHA256   # or --repo URL --ref BRANCH: checked and linked, not live (phase 2, run on a real server with Nginx on 2026-12-04, see todo.md)
josjis releases run shop.example.com migrate --release 20261201-110000 --backup-db mariadb:shop   # one id of the preset's list; the database is backed up first; prints the output
josjis releases run shop.example.com optimize --live   # on the live release; "config-cache", "route-cache", ... (see releases SITE --json, commands)
josjis releases switch shop.example.com 20261201-110000   # the FastCGI check, the switch, the HTTP check; "releases discard SITE ID" drops a prepared one
josjis artifacts activate example.com SHA256 --prepare   # the same as releases prepare --artifact
josjis previews example.com       # per-branch previews (Caddy only): settings and this site's previews
josjis previews config --preview-domain preview.example.com --max 3 --days 7   # once; "config --off" turns them off
josjis previews create example.com feature/login [--artifact SHA256]   # a code; prints the preview's password once
josjis export                     # sites and settings as josjis.json, no secrets (see iac.md)
josjis apply                      # dry run of that file against the server; --dry-run=false applies
josjis api GET /api/v1/system     # any API call, printed as JSON
josjis api POST /api/v1/sites '{"domain":"example.com","kind":"static"}'   # JSON may be - to read stdin
sudo josjis ssh-keys allow --minutes 10   # on the server, as root: lets the panel add or remove ONE SSH key within 10 minutes (the panel cannot do this itself)
```

Add `--json` to print the raw answer for scripts. The panel address is `--url`, `JOSJIS_URL`, the one you last signed in to, or the panel on this server (its port is read from `/etc/josjis/panel.env`; `http://127.0.0.1:8888` when there is none). On the server itself in [public mode](public-mode.md) the address is the public one (`https://DOMAIN:PORT`, read from `/etc/josjis/panel.env`). Reach a remote panel through an SSH tunnel (`ssh -L PORT:127.0.0.1:PORT you@server`), a private network or the public address; the panel only accepts the Host names it was started with (`--allow-host`).

## Command reference (client commands)

These talk to a panel. Every one takes the global flags below; flags may come before or after the words (`josjis audit -n 5`, `josjis sites --json`). Flag names work with one or two dashes. "Code" means the command needs a fresh authenticator code (the route needs a fresh second factor, see [api.md](api.md)): it asks at the terminal, once, and repeats the call. A token can never supply one.

### Global flags

| Flag | Default | Meaning |
|---|---|---|
| `--url ADDRESS` | `$JOSJIS_URL`, the address of the last sign-in, else the panel on this server | the panel |
| `--token-file FILE` | | file holding an API token (or `JOSJIS_TOKEN`) |
| `--json` | off | print the raw JSON answer |
| `--insecure` | off | allow plain `http` to a public address (not recommended) |
| `--yes` | off | confirm a step that cannot be undone (the commands below say which) |
| `--force` | off | `components install`: install even when the memory check says the server is too small |
| `-n N` | 20 | `audit`: how many entries (the panel sends its newest 100, so more than 100 shows 100) |

### Commands

| Command | What it does | Needs |
|---|---|---|
| `login [--user NAME]` | sign in with the password and an authenticator code, typed at the terminal; `--user` defaults to `owner` | a terminal |
| `logout` | forget the saved session on this computer | |
| `status` | host, uptime, load, memory, panel version (the version needs a session; with a token the other lines still show) | token `system:read` |
| `sites` | websites: domain, kind, port, tls | token `sites:read` |
| `services NAME`, `services restart NAME` | state of a managed service; restart it | token `services:read`; `services:write` |
| `components`, `components install [--force] ID`, `components remove ID` | list, install or remove (a task, followed to the end) | token `components:read`; install and remove: administrator, code |
| `databases` | databases the panel made | token `databases:read` |
| `backups`, `backups create [sites]` | list backups; make a backup of the sites now (only `sites`; for a database use `josjis api POST /api/v1/backups`) | token `backups:read`; create: operator session |
| `firewall` | firewall state and rules | token `firewall:read` |
| `hardening` | the read-only hardening checklist | token `security:read` |
| `update check`, `update apply` | compare with the latest release; install it (a task) | token `update:read`; apply: administrator, code |
| `audit [-n N]` | latest audit entries | administrator session |
| `users` | the panel's accounts: username, role, mfa, disabled | administrator session |
| `servers`, `servers select NAME` | other servers the panel manages; act on one (`local` is this one). The choice is kept in the session file | session only (a token always acts on the panel's own server) |
| `replication`, `replication setup`, `replication promote`, `replication disable` | PostgreSQL replication. `setup` needs `--replica NAME --primary-addr IP --replica-addr IP` (`--primary` defaults to `local`); `promote` and `disable` need `--yes`; they act on the selected server | operator to read; administrator, code, to change |
| `replication failover`, `failover set`, `failover promote` | assisted failover: the primary seen from several places; `set --replica NAME --primary-addr IP [--primary local] [--off]` watches it; `promote --confirm-primary-off` promotes the replica after the checks | operator to read; administrator, code, for `set` and `promote` |
| `replication mariadb`, `mariadb setup`, `mariadb failover`, `mariadb promote`, `mariadb disable`, `mariadb abandon` | MariaDB replication. `setup` takes the same four flags as PostgreSQL; `promote` alone is the planned switch (a running primary is made read-only first); with the primary gone: `promote --confirm-primary-off --accept-lag REPLICA-NAME`; `disable --yes` (on a primary); `abandon --yes --confirm HOST-NAME` (on a replica that can be neither promoted nor disabled) | operator to read; administrator, code, to change |
| `sync SITE`, `sync set SITE`, `sync run SITE`, `sync drop SITE` | one-way copy of a site to another server. `set --to SERVER [--every 1\|6\|12\|24] [--uploads] [--off]` (`--every` defaults to 24); `drop --yes` deletes the other server's copy | token `sites:read` to read; administrator, code, to change |
| `artifacts SITE` | builds waiting for a site, and whether auto-activation is on | token `deployments:read` |
| `artifacts upload SITE FILE.tar.gz [--branch NAME] [--key-file FILE]` | offer a build (CI). The artifact key (`jja_...`) comes from `JOSJIS_ARTIFACT_KEY` or `--key-file`; no sign-in | an artifact key, nothing else |
| `artifacts activate SITE SHA256 [--prepare]`, `artifacts discard SITE SHA256` | put a waiting build live (`--prepare`: stop before the switch, PHP release mode); drop one | administrator; `activate`: code |
| `artifacts keys SITE`, `artifacts key-new SITE --name NAME [--days N] [--branch NAME]`, `artifacts key-revoke SITE ID` | artifact keys. `--days` defaults to 90 (at most 365; a key with `--branch` at most 30) | administrator session; `key-new`: code |
| `artifacts auto SITE [--on --branch NAME (--yes \| --confirm SITE) \| --off]` | show, turn on or turn off auto-activation of builds tagged with one branch | operator to show; administrator, code, for `--on` and `--off` |
| `releases SITE` | release mode of a PHP site and its releases | token `deployments:read` |
| `releases on SITE [--preset plain\|laravel\|front-controller] [--web-dir public\|root] [--link PATH]... [--health-path /PATH]`, `releases off SITE` | turn release mode on for a new or empty site (up to five `--link`), or off before the first release | administrator, code |
| `releases rollback SITE ID`, `releases prepare SITE (--artifact SHA256 \| --repo URL --ref BRANCH)`, `releases run SITE COMMAND (--release ID \| --live) [--backup-db ENGINE:NAME]`, `releases switch SITE ID`, `releases discard SITE ID` | roll back (code only, the database is not rolled back); prepare a release without switching; run one command of the preset's list (a migration needs `--backup-db mariadb:NAME` or `postgresql:NAME`); switch to a prepared release; drop one | administrator, code |
| `previews SITE` | per-branch previews (Caddy only) | token `deployments:read` |
| `previews create SITE BRANCH [--artifact SHA256]`, `previews remove SITE PREVIEW` | make or refresh a preview (its password is printed once); remove one | administrator, code |
| `previews config --preview-domain NAME [--max N] [--days N]`, `previews config --off` | set up previews once (`--max` 1 to 10, default 3; `--days` 1 to 30, default 7), or turn them off | administrator, code |
| `api METHOD PATH [JSON \| -]` | any API call; `METHOD` is GET, POST, PUT or DELETE; `PATH` starts with `/api/v1/` | whatever the route needs |
| `export [--out FILE] [--overwrite]` | the sites and settings as a file, no secrets; default `josjis.json`, `-` prints; refuses to replace a file without `--overwrite` ([iac.md](iac.md)) | |
| `apply [--file FILE] [--dry-run=false] [--prune --yes]` | compare the file (default `josjis.json`, `-` reads stdin) with the server; `--dry-run=false` makes the changes; `--prune` also deletes what the file's `managed` list owns | the codes of the routes it calls |
| `mcp [--allow-write]` | an MCP server on standard input and output ([mcp.md](mcp.md)) | an API token |


## Two ways to sign in

* **A session** (`josjis login`): you type the password and a code, and a private file (`~/.config/josjis/session.json`, mode 0600) keeps the session cookie. It ends after 30 minutes idle or 12 hours, like a browser session. Commands that need a fresh second factor ask for a code at the terminal, once, and repeat the call.
* **An API token** (`JOSJIS_TOKEN`, or `--token-file`): for scripts. Create it in Settings > API tokens. A token is never more than an operator and can never run anything that needs an authenticator code, so the install, firewall and deploy commands do not work with one. It is read from the environment or a file, never from the command line, where `ps` would show it.

The password and the code are never read from arguments, files or pipes: `josjis login` refuses to run without a terminal.

`josjis artifacts upload` is the one command that needs neither a session nor a token: it sends the **artifact key** (`jja_...`, from `JOSJIS_ARTIFACT_KEY` or `--key-file`, never from an argument) to the one route that accepts it, and the same rules about plain `http` apply. It prints the hash CI should compare. See [deploy-git.md](deploy-git.md#deploying-a-build-from-ci-artifact-mode).

## Safety rules the client keeps

* Credentials go over plain `http` only to loopback or private addresses; anything else needs `https` (or `--insecure`, which you should not use).
* Redirects are never followed, so a credential cannot be sent to another host.
* A session file that other users can read is ignored.
* Answers larger than 4 MB are refused.
* `josjis api` accepts only paths under `/api/v1/` and refuses `..`.

## Token scopes for scripts

`system:read`, `services:read`, `services:write`, `components:read`, `sites:read`, `deployments:read`, `databases:read`, `backups:read`, `firewall:read`, `security:read` and `update:read` (`metrics:read` exists too, for Prometheus scrapers only; the CLI does not use it). Read scopes are enough for `status`, `sites`, `components`, `databases`, `backups`, `firewall`, `hardening` and `update check`; `services restart` needs `services:write`. `audit`, `users` and `servers` need a session (administrators for `audit` and `users`).


## On the server: how the panel is reached

These commands run as root on the server and do not talk to the panel. See [private-access.md](private-access.md).

```
sudo josjis access status [--json]
sudo josjis access ssh enable
sudo josjis access wireguard enable [--client NAME] [--endpoint ADDRESS] [--subnet 10.88.0.0/24]
sudo josjis access wireguard add-client NAME [--endpoint ADDRESS]
sudo josjis access wireguard remove-client NAME
sudo josjis access wireguard list | status | disable
sudo josjis access tailscale enable | status | disable
```

`TS_AUTHKEY` in the environment (`sudo TS_AUTHKEY=... josjis access tailscale enable`) signs a server in to Tailscale without a link. `josjis setup` takes `--access public|wireguard|tailscale` (and `--client NAME`; for public also `--ip` and `--email`; `--public` still works as an alias of `--access public`). The installer takes `--access ssh|wireguard|tailscale|public` and, for WireGuard, `--client NAME` (the first device). Only one way is on at a time; `enable` switches cleanly.

## On the server: public mode

```
sudo josjis public enable [--ip ADDR | --domain NAME] [--email ADDRESS] [--skip-dns-check] [--allow-ip-lookup] [--self-signed] [--fallback-self-signed] [--allow-stop-webserver]
sudo josjis public status [--json] [--check-name NAME]
sudo josjis public renew [--force]
sudo josjis public disable
```

The opt-in public address of the panel (HTTPS, Let's Encrypt). All options and what each step does are in [public-mode.md](public-mode.md). A domain name can also be set later in Settings, Panel address.

## On the server: unlock an account

`sudo -u josjis josjis unlock-user --user NAME [--data /var/lib/josjis]` clears every failure count and lock of the account (all source addresses and the account-wide total) and writes an `account.unlock` row to the audit log. It works on the database directly and is the way back in for a locked-out owner; run it as root or as the user that owns the data directory (the same as `init-admin`). It does not reset the password or the second factor.

## On the server: the other commands

These run on the server and do not talk to the panel.

| Command | Needs root | What it does |
|---|---|---|
| `josjis panel [--listen ADDR] [--data DIR] [--agent-socket PATH] [--allow-host HOST:PORT]... [--tls-cert FILE --tls-key FILE]` | no (refuses root without `--allow-root`) | the web panel and API. Also `--allow-public` (dangerous; refused without HTTPS), `--backup-daily HH:MM`, `--allow-root`, `--trusted-proxy ADDR\|CIDR` (repeatable), `--trusted-proxy-hops N` (1 to 10, default 1), `--artifact-max-mb N` (1 to 2048, default 256), `--public-origin URL`. Defaults: listen `127.0.0.1:8888`, data `/var/lib/josjis`, socket `/run/josjis/agent.sock` |
| `josjis agent [--socket PATH] [--group NAME] [--panel-user NAME] [--audit FILE]` | yes (`--allow-non-root` is for development) | the privileged agent. Defaults: `/run/josjis/agent.sock`, group and panel user `josjis`, audit `/var/lib/josjis-agent/audit.log` |
| `sudo josjis setup [--access public\|wireguard\|tailscale] [--client NAME] [--ip ADDR]... [--email ADDRESS] [--refresh-units]` | yes | install the binary and the systemd units. `--public` is an alias of `--access public`; with `--access public` it also takes `--allow-ip-lookup`, `--self-signed`, `--fallback-self-signed`, `--allow-stop-webserver` and `--public-ip` (same as `--ip`); `--client` belongs to wireguard; `--refresh-units` only rewrites the unit files (used by updates) |
| `sudo josjis rollback` | yes | go back to the previous program after an update and restart the services |
| `sudo josjis uninstall [--keep-data \| --purge-data]` | yes | take Josjis off the server: services, units, access mode (WireGuard, public), program and `/etc/josjis`. Keeps the panel data and everything made for sites; `--purge-data` also deletes the panel data and the `josjis` user after you type the host name. See [uninstall.md](uninstall.md) |
| `sudo -u josjis josjis init-admin [--data DIR] [--user NAME] [--no-qr]` | root or the `josjis` user | create the first administrator (`--user` defaults to `owner`); needs a terminal. It shows the two-factor key as a QR code to scan (black on white, readable on dark and light terminals) above the text key and the recovery codes. `--no-qr` prints only the text; no QR is drawn either when the output is not a terminal, when `NO_COLOR` is set, or when the terminal is too narrow (49 columns for the usual key; a plain message says so). The secret is only printed, never logged or written elsewhere |
| `sudo -u josjis josjis unlock-user --user NAME [--data DIR]` | root or the `josjis` user | see "unlock an account" |
| `sudo josjis ssh-keys allow [--minutes N]` | yes | let the panel add or remove ONE SSH key; `--minutes` 1 to 60, default 10 |
| `josjis backup-decrypt --key FILE --in FILE [--out FILE]` | no | decrypt a `.jjbk` backup; `--out` defaults to standard output |
| `josjis audit-verify (--db FILE \| --file FILE)` | whoever can read the file | check the hash chain of the panel's audit table or of the agent's log |
| `sudo josjis relay --listen ADDR [--data DIR] [--agent-socket PATH] [--allow-public]` | yes | let another server's panel manage this one (off by default; `--listen` is required and must be a private address, `--allow-public` is dangerous); see [multi-server.md](multi-server.md) |
| `sudo josjis relay-info [--data DIR]`, `sudo josjis relay-authorize [--data DIR]` | yes | show this server's fingerprint for pinning; allow one panel to connect |
| `josjis version` | no | print the version (also `--version`, `-v`) |
| `josjis help` | no | the usage text (also `--help`, `-h`) |

The program also has commands that other programs run, not people: `remote-put` and `remote-test` (the agent's backup copy to remote storage), `probe-tcp ADDR:PORT` (a one-connection probe for replication checks), `count-users` (used by `public enable`) and `public set-name` (the agent changing the panel's name). They are not in `josjis help` and are not meant to be typed.

## Other options worth knowing

`josjis artifacts key-new SITE --name NAME [--days N] [--branch NAME]` pins the key to the one branch it may auto-activate (such a key lives at most 30 days).

`josjis panel` also takes `--trusted-proxy ADDR|CIDR` (repeatable): reverse proxies, besides loopback, whose `X-Forwarded-For` is believed.
