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
josjis update check | update apply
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
josjis releases rollback shop.example.com 20261201-103002   # code only; "releases off SITE" before the first release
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
josjis api POST /api/v1/sites '{"domain":"example.com","kind":"static","port":0}'
sudo josjis ssh-keys allow --minutes 10   # on the server, as root: lets the panel add or remove ONE SSH key within 10 minutes (the panel cannot do this itself)
```

Add `--json` to print the raw answer for scripts. The panel address is `--url`, `JOSJIS_URL`, the one you last signed in to, or the panel on this server (its port is read from `/etc/josjis/panel.env`; `http://127.0.0.1:8888` when there is none). On the server itself in [public mode](public-mode.md) the address is the public one (`https://DOMAIN:PORT`, read from `/etc/josjis/panel.env`). Reach a remote panel through an SSH tunnel (`ssh -L PORT:127.0.0.1:PORT you@server`), a private network or the public address; the panel only accepts the Host names it was started with (`--allow-host`).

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

`system:read`, `services:read`, `services:write`, `components:read`, `sites:read`, `deployments:read`, `databases:read`, `backups:read`, `firewall:read`, `security:read` and `update:read` (`metrics:read` exists too, for Prometheus scrapers only; the CLI does not use it). Read scopes are enough for `status`, `sites`, `components`, `databases`, `backups`, `firewall`, `hardening` and `update check`; `services restart` needs `services:write`. `audit` and `users` are for administrators with a session.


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
sudo josjis public enable [--ip ADDR | --domain NAME] [--email ADDRESS] [--skip-dns-check]
sudo josjis public status [--json]
sudo josjis public renew [--force]
sudo josjis public disable
```

The opt-in public address of the panel (HTTPS, Let's Encrypt). All options and what each step does are in [public-mode.md](public-mode.md). A domain name can also be set later in Settings, Panel address.

## On the server: unlock an account

`sudo -u josjis josjis unlock-user --user NAME [--data /var/lib/josjis]` clears every failure count and lock of the account (all source addresses and the account-wide total) and writes an `account.unlock` row to the audit log. It works on the database directly and is the way back in for a locked-out owner; run it as root or as the user that owns the data directory (the same as `init-admin`). It does not reset the password or the second factor.

## Other options worth knowing

`josjis artifacts key-new SITE --name NAME [--days N] [--branch NAME]` pins the key to the one branch it may auto-activate (such a key lives at most 30 days).

`josjis panel` also takes `--trusted-proxy ADDR|CIDR` (repeatable): reverse proxies, besides loopback, whose `X-Forwarded-For` is believed.
