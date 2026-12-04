# Changelog

All notable changes, newest first. Versions follow [SemVer](docs/versioning.md).

## [Unreleased]

## [0.39.0] - 2026-12-04

Found by running the installer from the published 0.38.0 release on a clean virtual machine, end to end, including a real WireGuard handshake. **If you chose WireGuard or Tailscale in 0.38.0, update and run the access command again** (see Upgrade notes): the panel was reachable by other machines on the same network segment without a key.

### Upgrade notes
- WireGuard: `sudo josjis access wireguard enable` again (it is idempotent: it keeps your devices and rewrites the panel's environment with the new limit), then restart the panel. Tailscale: `sudo josjis access tailscale enable` again. The tunnel (SSH) and the public mode are not affected.
- A panel in WireGuard or Tailscale mode now answers only requests from the tunnel's own address range (and from the server itself): anything else is closed at once.

### Security
- WireGuard: the panel now closes every connection that does not come from the tunnel's range (or from this server itself). Listening on the WireGuard address was not enough: a machine on the same network segment as the server could send packets for `10.88.0.1` through the network card and reach the sign-in page without any key. Found by running the real installer in a test VM with a client network namespace. `josjis access wireguard enable` now writes `--only-from SUBNET` into the panel's extra flags; the new panel flag `--only-from ADDRESS|CIDR` (repeatable, loopback always allowed) does it. A server already in WireGuard mode gets it by running `sudo josjis access wireguard enable` again.
- Tailscale: the same limit as WireGuard. The panel listens on the 100.x address, which is local to the whole machine, so a neighbour on the same network segment could have reached the sign-in page without Tailscale. `josjis access tailscale enable` now writes `--only-from 100.64.0.0/10` (Tailscale's address range) into the panel's extra flags; switching to another mode removes it. A server already on Tailscale gets it by running `sudo josjis access tailscale enable` again.

### Added
- `josjis init-admin` shows the two-factor key as a QR code in the terminal (scan it with an authenticator app), above the text key and URI, which stay. It is drawn black on white so it works on dark and light themes. No QR (text only) with the new `--no-qr` flag, when the output is not a terminal, when `NO_COLOR` is set, or when the terminal is too narrow (a plain message says so). The recovery codes stay last on the screen, followed by a reminder to save them. The secret is only printed, never logged or written elsewhere.
- `internal/qr`: a small QR code encoder (byte mode, level M, versions 1 to 10) written for Josjis with no new dependency and no copied code (see [third-party notices](docs/third-party.md)), and a terminal renderer. It is checked against the specification's tables and, when `qrencode` is installed, against `qrencode` itself.
- `sudo josjis uninstall [--keep-data | --purge-data]` removes Josjis from a server (services, units, WireGuard or public access, program, `/etc/josjis`) and keeps your sites, their configuration, databases and certificates and, by default, the panel's own data; `--purge-data` deletes that too after you type the host name. It prints what it removed and what it left. Documented, with the same steps by hand, in [docs/uninstall.md](docs/uninstall.md).

### Fixed
- The installer says in a sentence what failed when a download fails (for example a version that does not exist) instead of ending with only curl's error and its exit code 22.
- A flaky test of the public status page (it looked for the bare digits 503, which times and random values can contain) now looks for the result code written as a code; what it protects is unchanged.
- Installer: a wrong menu answer is asked again (up to 3 times, "Please type 1, 2, 3 or 4") before it stops; waiting for Tailscale says that Ctrl-C changes nothing and the panel stays private meanwhile; the failed lookup of the latest release and the private-address refusal are worded plainly; the checksum tool's own warning no longer comes before the installer's sentence; running the installer again on a server that has an administrator no longer repeats the first-time steps, it says Josjis is installed, nothing of yours changed, and how to see the access mode.

## [0.38.0] - 2026-12-04

Reaching the panel (a random port, a choice of private ways or an opt-in public address), hardening for a panel that may face the internet, and CI as the main way to deploy. What ran on a real server and what only ran against fakes is marked in each entry and listed in [docs/todo.md](docs/todo.md); read it before relying on a new feature.

**Run on real servers (2026-12-04):** the hardening items (per-address lockout, argon2 cap, connection cap, TLS reload, trusted proxy, Adminer binding), automatic go-live of a CI build end to end, the agent memory fixes (WordPress install at a 64 MiB limit, a 50 MB site file), the SSH key approval, public mode by IP address on a real AWS Lightsail server (a Let's Encrypt certificate for the address, secure headers and cookies, sign-in with a second factor, a forced renewal, the certificate reloaded without a restart, and the temporary block next to a running nginx).
**Not run on a real server:** WireGuard and Tailscale access, setting a domain name from Settings, `curl | sudo sh` end to end, the Apache and Caddy variants of the port 80 block, Docker Hub images, the 256-connection total cap, and the browser view of the public Settings card.

### Upgrade notes
- An install from before keeps port 8888 and its tunnel: nothing changes until you choose. New unit files (limits, `IPAddressDeny`, the renewal timer) apply with `sudo josjis setup --refresh-units` or an update; the panel signs everyone out once (two database migrations).
- Artifact keys made with the old 90-day default no longer go live by themselves: make a new key of 30 days or less.
- Adding or removing an SSH key from the panel now needs `sudo josjis ssh-keys allow` on the server first.
- Releases are still not signed: checksums and a build provenance attestation only.

### Added
- `sudo josjis public renew --force` orders a new certificate although the current one is not due, to test the renewal on a real server. Let's Encrypt allows only a few duplicate orders per week; the unattended timer never uses it.
- **WireGuard access**, one of the three private ways to reach the panel: `sudo josjis access wireguard enable [--client NAME] [--endpoint ADDRESS] [--subnet CIDR] | add-client NAME | remove-client NAME | list | status | disable` and `sudo sh install.sh --access wireguard [--client NAME]` (also `josjis setup --access wireguard`). It installs `wireguard-tools` and `qrencode` from the distribution if missing (apt update and those packages only; refuses first, changing nothing, if the kernel has no WireGuard), makes the interface `wg-josjis` on a /24 chosen not to overlap any address or route of the server (default `10.88.0.0/24`, then the next free `10.x`), a random free UDP port (never 51820), keys with Go's X25519, a per-device preshared key, and prints the first device's config and QR code once with a plain-words warning (the device key is never stored, never in a command line or log). The panel listens on `10.88.0.1:PORT` through a systemd drop-in that starts it after `wg-quick@wg-josjis`. Only the UDP port is opened in the host firewall when the project's firewall is on (new `actions.FirewallWireGuardPort`, rule "JosJis WireGuard"); the cloud firewall reminder says UDP only. `remove-client` revokes at once; `disable` removes the interface, keys, rule and drop-in.
- **Tailscale access**: `sudo josjis access tailscale enable|status|disable`, `sudo sh install.sh --access tailscale`. Josjis does not install Tailscale or add its repository (the signing key fingerprint could not be verified from two independent official sources, so no key is built in); it prints Tailscale's install instructions and waits for the program, runs `tailscale up`, shows the login link prominently, waits for the address, and listens on it. `TS_AUTHKEY` from the environment is passed through a root-only file, never in arguments or logs. No firewall port is needed. `disable` restores loopback and leaves Tailscale installed.
- **`sudo josjis access status [--json]`**, the agent action `panel.access.status` (operator) and `GET /api/v1/panel/access` (session, or token with `security:read`): the active way (`ssh`, `public`, `wireguard`, `tailscale`) with its details; WireGuard device names with last handshakes. Read-only: the way is changed on the server only. `sudo josjis access ssh enable` goes back to the tunnel.
- **Switching is clean.** Public, WireGuard, Tailscale and the tunnel are exclusive; enabling one removes the previous one's drop-in, environment, firewall rule and key files first (`josjis public enable` does the same for a private network), and a switch that fails leaves the old way alone. Tested for every order with fakes.
- **Installer menu** in plain words with the four choices (SSH tunnel, WireGuard, Tailscale, public address); the wireguard and tailscale stubs are gone; `--client NAME` is checked before anything is downloaded. The exact screens are in [docs/installer-screens.md](docs/installer-screens.md), generated by a test so they cannot drift. Guide: [docs/private-access.md](docs/private-access.md). The end message of a tunnel install now points at the private networks.
- **Opt-in public mode for the panel**, the official way to open it to the internet. The panel stays private (loopback, random port) by default. **The installer's public choice is the server's public IP address only**; a domain comes later. `sudo josjis public enable [--ip A.B.C.D] [--email ADDRESS] [--allow-ip-lookup] [--self-signed | --fallback-self-signed]`, `sudo josjis public enable --domain NAME [--skip-dns-check]` (operators), `sudo josjis public disable`, `josjis public status [--json] [--check-name NAME]`, `sudo josjis public renew`, `josjis setup --public [--ip A] [--email E]`, and `sudo sh install.sh --access public [--ip A] [--email E]`. It refuses unless an administrator exists (there is no web page that creates the first account; during `setup --public` the services are not running yet, so it goes on and says to run `init-admin` before the first start).
- **ACME inside Josjis, no certbot** (`internal/pubcert`, `golang.org/x/crypto/acme` v0.59, already in `go.mod`): Let's Encrypt has issued certificates for IP addresses since 2026-01-15 (short-lived profile, about 6 days) and certbot supports them only from 5.3, newer than Debian 13's package. Josjis orders the `shortlived` profile for an IP identifier (the normal profile for a name), proves control with http-01 through a tiny temporary listener on port 80 that answers only `/.well-known/acme-challenge/<token>` and closes right after, and writes `fullchain.pem` and `privkey.pem` to `/etc/josjis/tls/` (folder `root:josjis` 0750, key 0640); the ACME account key `acme-account.key` there is 0600 root only. The panel loads the pair by itself (`internal/tlsreload`). Port 80 must be free (the command says what listens there and touches no other service) and, with the host firewall on, open.
- **The public IP address is detected and confirmed, never guessed.** Order: `--ip`; the cloud metadata service (169.254.169.254, IMDSv2 token flow, 2 s timeout; AWS EC2 and Lightsail); an address on a network interface; only after an explicit yes (or `--allow-ip-lookup`), one HTTPS request to `checkip.amazonaws.com`. The value found is shown and can be corrected; with nobody to ask, a detected address is not used unless given with `--ip`. Private and reserved addresses are refused. `--public-origin` and `--allow-host` follow the address.
- **Renewal** by `josjis-cert-renew.timer` (daily, with a delay of up to 30 minutes, `Persistent`) running `josjis public renew` (`josjis-cert-renew.service`, root, hardened, only `/etc/josjis` writable): an IP certificate is renewed when less than 2 days remain, a name certificate when less than 30; up to three tries per run; if all fail the old certificate stays in use until it expires, the failure is recorded in `/etc/josjis/public.json` and `public status` says so (and says when it has expired).
- **Self-signed fallback.** When Let's Encrypt cannot be used (port 80 busy or closed, no outbound access, a rate limit) the command says why and offers a self-signed certificate for the address, prints its SHA-256 fingerprint and explains in plain words what the browser warning means (`--self-signed`, `--fallback-self-signed`, or a question on a terminal).
- **The domain is set later.** Agent actions `panel.public.status` (operator) and `panel.public.set_name` (administrator, fresh second factor, the new name typed twice or `ip` to go back; audited) and the panel routes `GET /api/v1/panel/address` and `PUT /api/v1/panel/address` (sessions only, never tokens; see docs/api.md). They change only the NAME of a panel that is already public, refuse a private panel, refuse a name that does not resolve to this server (with the reason), get the certificate first and change nothing if that fails, switch `panel.env` in one write, and restart the panel service from a timer 4 seconds after the answer is sent. The work runs as `josjis public set-name` in a throwaway root unit, because the agent has no network and cannot bind port 80. The Settings page is not built yet.
- **Menu in `install.sh`.** `--access public|ssh|wireguard|tailscale` (`--public` is an alias for `--access public`; a domain is refused: it is set after the install); on a terminal without `--access` a short menu asks (read from `/dev/tty`, so it works piped from curl); `ssh` is the default and prints the tunnel instructions; `wireguard` and `tailscale` say "not available yet in this version" and exit non-zero. One function per mode. New unit tests run that part of the script.
- The firewall: only the panel port is opened (rule "JosJis panel", only if the project's firewall is already on; new `actions.FirewallPanelPort`); the owner is reminded of the cloud firewall (tcp 80 and the panel port). `public disable` restores loopback, removes the flags and the rule, stops the timer, and keeps the certificate files.
- **The panel unit passes `$JOSJIS_EXTRA`** to the panel (unbraced, so it is dropped when the variable is not set; installs without it start as before). `josjis public enable` refreshes an older unit first. `panel.env` in public mode: `JOSJIS_LISTEN=0.0.0.0:PORT` and `JOSJIS_EXTRA=--allow-public --tls-cert ... --tls-key ... --public-origin https://ADDRESS:PORT --allow-host ADDRESS:PORT`. In public mode `josjis` on the server uses the public origin as its default address. New hidden command `josjis count-users` (checks for an administrator as the service user). See [docs/public-mode.md](docs/public-mode.md).
- **The end of `josjis setup` (and so of `install.sh`) shows copy-paste instructions with the real values**: the random port, `ssh -L PORT:127.0.0.1:PORT USER@SERVER-IP` with this server's public IPv4 address (a private-only server says so and keeps the placeholder `SERVER-IP`; so does a server where the address is ambiguous), the next steps, and "Cannot reach it?" with the tunnel, Tailscale and the public mode.
- **Opt-in auto-activation of a build from CI** (unit-tested only): `git push` -> GitHub Actions test and build -> upload -> live, with no person, for sites that opt in (static, app, PHP in release mode). **Off by default.** An administrator turns it on for **one branch** with a fresh second factor and the site's domain typed again (`artifact.auto.set`, `PUT /api/v1/sites/{domain}/artifacts/auto`, `josjis artifacts auto SITE --on --branch main --yes`, `--off`); no artifact key, API token or other caller can set it. A build uploaded with `?branch=` equal to that branch is activated by the server as soon as it is stored; any other build waits as before. The agent checks it again (`artifact.activate.auto`: the setting, the branch on the call and on the staged record, the build) and runs the same routine as an administrator's activation, so a build that fails its health check puts the previous release back. Three failed activations in a row switch it off by themselves and say why. A busy server leaves the build waiting with a notice. A PHP site is only switched: no migration or command runs. Every attempt is audited as `artifact key NAME` with the hash and branch; new notifications `artifact.auto_activated`, `artifact.auto_waiting`, `artifact.auto_off`. `GET /sites/{domain}/artifacts` returns `auto: {enabled, branch, failures, reason}`. What a leaked key can now do on such a site, and the mitigations, are in [docs/artifact-deploy-design.md](docs/artifact-deploy-design.md#as-built-auto-activation) and [docs/threat-model.md](docs/threat-model.md); a GitHub Actions example is in [docs/deploy-git.md](docs/deploy-git.md).
- **Abandon a MariaDB replica** (`mdbrepl.abandon`, `POST /replication/mariadb/abandon`, `josjis replication mariadb abandon --yes --confirm HOST-NAME`, an "Abandon this replica…" button in the MariaDB card). The way out of a replica that can be neither promoted nor disabled (for example after `root` wrote on it and `gtid_strict_mode` stopped its SQL thread): it stops and forgets replication, removes the settings and TLS files, makes the server writable and restarts MariaDB. The server stays a standalone with the data it has and is no longer a copy; the primary is never touched. Administrator only, fresh second factor, destructive for the replica's role, the server's own host name typed. Refused on a primary. The MariaDB status now includes `hostname`. Not yet run on a real server.
- **`product` in the site record** (`GET /sites`): the application a site runs, for the panel's logos. One of `wordpress`, `laravel`, `symfony`, `nextcloud`, `joomla`, `n8n`, or absent. It is set only by the code, never from a request: by `wordpress.install` and `wp.clone` (a copy and a staging copy are WordPress too), by a one-click app install (`joomla`, `nextcloud`, `n8n`; a failed install leaves it unset), and by release mode with the `laravel` preset (turned off again with release mode). The generic `front-controller` and `plain` presets leave it empty. A value this build does not know, in an old file, is kept as it is.
- **Sites created before `product` existed get it once, when the agent starts.** For each PHP site with no product: preset `nextcloud` gives `nextcloud`, a regular `wp-config.php` in the site's `public` folder gives `wordpress`, a regular `configuration.php` plus an `administrator` folder gives `joomla`. It is set only when exactly one rule matches and never over an existing value. Checks are single, descriptor-based file tests that never follow a link (a planted link does not count), no walk; only the site record is written (no web server change). A site that cannot be checked is logged and skipped; the agent and the other sites go on. A second start changes nothing.

### Changed
- **A fresh install chooses a random port for the panel** (20000 to 31999, one nothing listens on) instead of 8888. It is printed at the end of `josjis setup` and kept in `/etc/josjis/panel.env`; the panel unit reads it (`${JOSJIS_LISTEN}`), so updates that rewrite the unit keep it. An install from before has no such file and stays on 8888. `josjis` on the server reads the port from that file when no address is given. The port is not a secret and the panel is still reached only through a tunnel or a private network; it only stops the default port from being the first one scanned.
- **The New artifact key dialog asks for the branch and the allowed addresses.** These two fields of the API (`branch`, `allowed_sources`) had no place in the dialog, so a key made there could never be pinned or limited and a key made while automatic activation is on could not be told its 30-day limit. Both are optional fields with hints (the branch is prefilled when automatic activation is on); the key list shows them.

### Security
- **Threat model updated** ([docs/threat-model.md](docs/threat-model.md)): a compromised panel holds `master.key` and its relay identity and can forge a fresh second factor (so it reaches every server it manages); the agent's sandbox is not a root boundary (it writes `/usr/local/bin` and `/etc/systemd/system` and starts unsandboxed units); the actor and address in the agent's audit log are the panel's word; SSH keys; auto-activation and a compromised panel; and a row for each fix below.
- **Sandboxes with network access can no longer reach link-local addresses** (`IPAddressDeny=169.254.0.0/16 fe80::/10`, where cloud providers keep the instance metadata service and its credentials): the downloads and the git clone (`sandboxArgv`, `cloneArgv`), WP-CLI with network and release commands. The panel unit gets the same rule. Loopback and private ranges are not affected, so database access works as before. `LimitNOFILE` is set on both units (panel 8192, agent 4096). Run `sudo josjis setup` (or an update, which refreshes the units) to apply the unit changes.
- **`docker.run` accepts Docker Hub images only.** A name with a registry host (`evil.example/x/y`, `ghcr.io/...`, `localhost/...`) is refused; `docker.io/...` is the same as no host. n8n's digest-pinned image does not go through this action and is unchanged. Documented that a container has outbound network access. Note: this narrows the source, not the risk (anyone can publish on Docker Hub).
- **`update.apply` no longer runs a file the downloader still owns.** The binary was hashed in a folder owned by `nobody` and then made executable, test-run and run as root (`setup --refresh-units`) from there, so a swap in between ran as root. The file is now hashed and copied in one pass (opened with `O_NOFOLLOW`) into `/var/www/.josjis-verified`, which only root can write, and only that copy is test-run, run as root and installed. The folder is 0755, not 0700, because the sandboxed test start runs as the unprivileged user. Release signing is documented as a future step (not implemented) in `docs/verifying-releases.md`.
- **`cron.run`, `cron.log` and `cron.delete` take an optional `domain` and require the task to belong to it.** A task id from one site could be used through another site's URL. The agent now refuses (as "no such task") when the domain is given and does not match; without it they work as before. The panel should pass the site's domain from the route (`taskCall` in `internal/web/webserver.go`); that edit is left to the panel side.
- **Removing a site clears what the agent keeps under its name.** A new site given the same name no longer inherits the old one's auto-deploy setting (a webhook could redeploy from the old repository), its deploy key, its saved push environment and journal, or its scheduled tasks (for every kind of site; PHP sites already dropped theirs). Databases, backups and, without `delete_files`, the site's folder stay, as before. The panel-side hook secret and uptime monitors are cleared by the panel.
- **Adding or removing an SSH key needs an approval made on the server.** The login account has sudo, so a key added by a compromised panel was a way to root. `ssh.keys.add` and `ssh.keys.remove` now refuse unless an administrator ran `sudo josjis ssh-keys allow --minutes 10` (default 10, at most 60), which writes a root-only file (`/var/lib/josjis-agent/ssh-keys-allowed`, mode 0600) that the agent checks (owner, mode, not a link, folder root's, expiry) and uses up on the first change. Listing keys is unchanged. The feature is kept; the owner may still remove it.
- **The agent no longer reads untrusted sizes into its 64 MiB of memory** (a real server saw the agent unit killed during a WordPress install). The WordPress download (up to 100 MB, SHA-1 is all WordPress publishes), WP-CLI (20 MB) and Adminer (2 MB) are hashed and copied in pieces; the copy is kept only if it matches. A read of a file a site can write (`ReadFile` under `/var/www`) is capped at 4 MiB instead of 64 MiB, `wp-config.php` and `version.php` reads at 256 KiB and 64 KiB, a plugin header read at 8 KiB, transfer metadata at 1 MiB. A dump statement the guard has to buffer is capped at 1 MiB (4 MiB for a CREATE or a PostgreSQL INSERT); MariaDB INSERT rows and PostgreSQL COPY data still stream without a limit. The staging schema dump is capped at 8 MiB (was 32).
New sections "Public exposure" in [docs/threat-model.md](docs/threat-model.md) and [docs/security.md](docs/security.md) say what is done and what the owner must still do (HTTPS, trusted proxies, the proxy must not log `/adminer/` paths, strong passwords and passkeys).
- **A stranger can no longer lock the owner out.** Sign-in failures are counted per account and source address (an IPv6 address by its /64): 5 failures lock the account for that address only, with the same doubling lock (1 to 60 minutes). The account-wide total (20 failures from all addresses) locks the account for addresses that never signed in as that user; an address with an earlier successful sign-in is not subject to it, but still needs the password and the second factor. Counts decay after 24 hours without a failure. The per-account rate limit is now per source too. The "account locked" notification and audit row fire on every lock, from every step (password, code, recovery code, passkey, reauthentication). A failure that cannot be recorded is a denial. Per-address rows are capped (2000 per account). New migration 13.
- **Denial-of-service hardening of the listener.** Password checks (19 MiB each) run at most two at once; a request that finds both slots taken for 3 seconds gets `503` with `Retry-After` and is never counted as a failed attempt, so the gate cannot be used to lock anyone out. The listener takes at most 256 connections at once and 16 per address (an IPv6 client by its /64; loopback and `--trusted-proxy` peers are exempt from the second), and the unit has `LimitNOFILE=4096`. `/hooks/{domain}` reads at most 1 MiB (was 10), checks the cheap things first (a GitHub signature header of the right shape; a GitLab token is compared before any body is read) and allows 4 deliveries in flight at once (`503`, `Retry-After`). Failed anonymous sign-ins (wrong password, unknown user, locked account) write at most one audit row a minute per source, with the count of those left out; locks and successes keep their own rows. A waiting artifact build older than 7 days is removed when an upload finds the five slots of its site full.
- **The Adminer address is no longer a bearer secret on its own.** It works only from the address bucket and with the browser string (User-Agent) it was opened from (the pages run in a sandbox without an origin, so the panel's session cookie is not sent with their requests and cannot be asked for); a request from elsewhere is answered like an ended session and leaves the real one alone. An address nobody has opened lives 3 minutes (was the session's 30), one in use ends after 10 minutes idle and never outlives the session. The route is behind the API rate limiter, and the panic log no longer carries the path of `/adminer/{token}/...`.
- **Artifact keys: a branch and source addresses fixed when the key is made, a 30-day cap with auto-activation, one upload per site.** `POST /sites/{domain}/artifact-keys` takes two new optional fields: `branch` (the one branch the key may auto-activate; an upload for another branch is refused with 403, one without a branch is that branch's) and `allowed_sources` (addresses or CIDR ranges the key may be used from, up to 16; a request from elsewhere is refused with 403 before it spends the key's rate limit). A key that may put a build live by itself (pinned to a branch, or made on a site with auto-activation on) defaults to 30 days and cannot be asked for more; and **any key that lives longer than 30 days no longer auto-activates** (the build is stored and waits, `artifact.auto.skipped` is audited): keys made before this version with the old 90-day default must be replaced to keep auto-activation. The key list shows `branch` and `allowed_sources`. Only one upload per site runs at a time (429 with `Retry-After`), so two slow uploads to one site cannot hold both of the panel's upload slots and block every other site. The OpenAPI text that said an artifact key cannot deploy now says it can where auto-activation is on. `josjis artifacts key-new SITE --name N --branch B` pins the branch. Migration 14.
- **Smaller panel items.** The webhook secret (`hook:<domain>`, or `hook:<server>/<domain>`) is deleted when its site is removed, so a new site with the same name cannot be deployed with the old secret. `/static/` folders (paths ending in `/`, or naming a directory) are a 404 instead of a listing. The breadth of the `sites:read` token scope (logs, activity, task logs, SFTP account names, process arguments) is documented; moving them to a stricter scope would break existing tokens and was not done.
- **A password change counts wrong current passwords** like the other password confirmations (rate limit, failure counts towards the lock, too many end the session) and **revokes the user's API tokens**; so does an administrator's reset, and the account-wide lock (many addresses guessing) revokes the account's tokens too (audit row `token.revoke.all`).
- **`--trusted-proxy ADDR|CIDR` (repeatable)** names the reverse proxies, besides loopback, whose `X-Forwarded-For` is believed; from any other peer the header is ignored, so a stranger cannot pick the address the limits and the audit log see. A request through a trusted proxy with no usable `X-Forwarded-For` is limited under `proxied-unknown:<proxy address>` (one bucket per proxy, not one for all) and a warning is logged at most once a minute. Every per-address limiter (sign-in, API, webhooks, status page, artifact uploads) now counts an IPv6 client by its /64. The rate limiter's eviction was O(n squared) when its table was full of distinct keys; it is now n log n once per halving (tested with 300000 distinct keys).
- **`--allow-public` refuses to start without HTTPS.** A listen address that is not loopback or private now needs `--tls-cert`/`--tls-key` or an `https://` `--public-origin` (a proxy that ends TLS), because otherwise passwords and session cookies would cross the internet in clear text.
- **The TLS certificate is reloaded without a restart.** The certificate and key files are looked at (at most once a minute, on a handshake) and a changed, valid pair is served from then on; a pair that does not load keeps the old certificate and logs a warning.
- **`josjis unlock-user --user NAME [--data DIR]`** clears the lock and the failure counts of an account on the server (root or the owner of the data directory), writes an `account.unlock` audit row.

### Fixed
- **`josjis releases ...` did not work at all**: the word was missing from the list of client commands, so the program printed the usage and exited before reaching the command (the tests called the command directly and never saw it). It is in the list now, with a test that every client command is known to the main program; the short usage line lists every client command.
- **Next to nginx the first check could fail right after the reload**: a reload is asynchronous, so for a moment the old workers (without the temporary block) still answered 404 and Josjis gave up the block (found on a real server: attempt 1 failed, attempt 2 passed 30 s later). Josjis now asks again, up to 8 times 0.5 s apart, before it decides that the block does not work.
- Next to nginx, Apache or Caddy the command no longer claims to add a temporary block when Let's Encrypt reuses an earlier validation (it then says "No new validation was needed" and touches nothing); the block message is printed only when a challenge is actually presented.
- **Public mode could not start the panel**: `public enable` writes `JOSJIS_LISTEN=0.0.0.0:PORT` (a cloud server's public IP is not on any interface), but the bind policy refused an unspecified address even with `--allow-public`, so the panel exited at once with "refusing to listen on a public or unspecified address". `--allow-public` now accepts `0.0.0.0` and `::`; without it they are still refused, and host names and multicast always are. Found on a real server (VM2, first real public run).
- **Public mode by IP address could not start the panel (second cause)**: `--public-origin https://IP:PORT` was refused with "passkeys need the panel to be opened by a host name", because the origin check applied the passkey rule. An https IP origin is accepted now; passkeys stay unavailable at an IP address (refused at request time, as before).
- **Public mode no longer needs port 80 to be free.** A real install showed that the ACME check (needed at issuance and at every renewal; an address certificate lives about 6 days) was answered by a listener on port 80, and `public enable` refused when nginx, Apache or Caddy already used it, which is almost every server. Now Josjis detects who is on port 80 and, for nginx, Apache or Caddy, leaves it running: the challenge is answered by a listener on a free port of 127.0.0.1 that serves only the current order's `/.well-known/acme-challenge/<token>`, and a small temporary Josjis-owned block in the web server (nginx `conf.d/zz-josjis-acme-<name>.conf`, an Apache virtual host in `sites-enabled`, a marked block at the end of the Caddyfile) matches only the panel's address or name on port 80 and passes only that path to the listener (other paths: 404). The web server's own test (`nginx -t`, `apache2ctl configtest`, `caddy validate`) runs before a reload, the server is reloaded and never restarted, the block is checked not to clash with a server of the same name or become the default server (`nginx -T`, `apache2ctl -S`), Josjis asks port 80 for the challenge itself before calling Let's Encrypt, and the block is removed and the server reloaded again afterwards, also on an error; a leftover block of a killed run is removed at the next `public enable` or `public renew`. If the block cannot be used, the last resort is to stop the web server for the seconds of the check, only after a typed `yes` or `--allow-stop-webserver` (recorded in `/etc/josjis/public.json`; only then may the renewal timer do it, unattended); otherwise the self-signed fallback and a plain message. Something else on port 80 is still refused, touching nothing. New flag `--allow-stop-webserver` for `public enable`, `setup --access public` and `install.sh`. Tested with fakes only; what a real nginx, Apache and Caddy do with the blocks has not been run (see docs/public-mode.md).
- **`josjis setup --access public` is accepted** (`install.sh --access public` already worked, and `setup --access` took only wireguard or tailscale); `--public` stays as an alias. Docs and usage text updated.
- **Two prepares in the same second no longer fail.** A release id is the time to the second, so a second prepare (Git or build) in the same second was refused with "try again". The id is now the next free second (same format, still sorted by time, so every rule for `releases/<id>` is unchanged), and choosing it and creating the folder is one locked step.
- **A release command keeps the end of its output.** Only the first 64 KiB was kept, so the end of a long migration (where its error is) was lost. The agent now keeps the first 16 KiB and the last 48 KiB with a "[... N bytes cut ...]" marker; secret filtering and escape stripping are unchanged.
- **A successful sign-in no longer ends the lock of another address.** `RecordLoginSuccess` cleared the failures and locks of every address of the account, so a guesser who was locked for a minute got a fresh budget the moment the owner signed in from elsewhere (found on a scratch panel on a real server: a lock set from VM1 was gone 40 seconds into its minute after a sign-in from VM2). A success now clears the account-wide count and lock and its own address only.
- **Auto-activation of a CI build now works.** The panel asked the agent as `artifact key <name>`, which the agent refused as an invalid actor (account names only allow a-z 0-9 . _ -), so the status call failed quietly and no build ever went live by itself on a real server (the unit tests used a fake agent that accepts any name). The agent now accepts `artifact key NAME` (the key-name alphabet, at most 40 characters) as an actor besides account names; it is only written to the audit log.

## [0.37.1] - 2026-12-04

Fixes and real-server notes from running PHP release commands, site removal with files, the planned MariaDB promote and the failover alert on two real servers. What stays untested is in [docs/todo.md](docs/todo.md).

### Documentation
- Real-server notes of 2026-12-04 for PHP release commands (phase 2), site removal with files, the planned MariaDB promote, the failover alert and the two-minute rule ([docs/todo.md](docs/todo.md), [docs/php-deploy-design.md](docs/php-deploy-design.md), [docs/replication.md](docs/replication.md)).

### Fixed (found on a real server, 2026-12-04)
- **A planned MariaDB promote (and a site removal that deletes files) could be cut off before the answer.** The server closes a response at 60 seconds, but the fenced promote waits up to 60 seconds for the replica (the old primary was fenced and, when the replica did not catch up, made writable again, but the caller saw a dropped connection), and a removal with `delete_files` may take six minutes. Handlers that wait for the agent longer now extend their own write deadline: the MariaDB and PostgreSQL promotes, `site.remove`, the sync copy drop, and any agent call with a limit over 30 seconds.
- **A release command that failed was always reported as "stopped at its time limit"** (`timed_out`, the note and the audit line), whatever its exit code: the runner read its context after cancelling it. A failing `migrate` now shows its own exit code and no time-limit note.

## [0.37.0] - 2026-12-04

New features, and fixes found by running the 0.36.0 features on two real servers (Debian 13, 442 MB and 939 MB). What ran on a real server and what only ran against fakes is in [docs/todo.md](docs/todo.md); read it before relying on a new feature.

### Added
- **PHP sites in release mode** (phases 1 and 2 of docs/php-deploy-design.md): a new or empty PHP site can take builds from CI or Git into `releases/<id>` with a persistent `data/` folder, a switch with a health check and a put-back, and a rollback. Phase 2 adds Prepare (stop at a prepared release), switch, discard, and a closed list of release commands for Laravel and Symfony run as the site's own user (migrations need a fresh backup). Nothing runs as part of a deploy. Phase 1 ran on a real server with Nginx; phase 2 only with fakes. API, CLI (`josjis releases`) and Deployments tab included.
- **Removing a site can delete its files** too (an unticked box in the removal dialog, `delete_files`): the folder, the site's user and group, logs and page cache. Never backups or databases. Only tested with fakes.
- **Site file sync copies say which release the site served** (the page and the CLI show it).

### Changed
- Removing a site deletes the Let's Encrypt certificate even when another site now uses a name on it (it could never renew).
- Database error text shown after a failed schema push no longer carries row values.
- Removing Docker also removes containerd, runc and tini when apt lists them as no longer needed.
- Remote servers: CPU, system and disk come from that server's own agent.

### Fixed (found on real servers)
- **n8n could freeze a small server** (a 939 MB server hung for 30 minutes and later hit the kernel's out-of-memory kill). The install now checks the memory free now, sizes the container's hard limit to it, and restarts only a few times. The id "n8n" was also refused by the panel.
- Nextcloud: the release's 121 same-folder links were removed and failed the integrity check; they are copied now.
- MongoDB: the install said "Add the MongoDB repository first" although it was added, and removal left `mongod` running.
- Redis watchdog: no agent call (and no audit entries) on a server without Redis.
- Backups of apps with a deployed release failed (release records were 0600); PHP release-mode Git deploys failed as `nobody` and left `releases/` too closed.
- MariaDB replication: the binary log goes in the data folder (Debian 13 has no `/var/log/mysql`), triggers work under a binary log, and the dump's second pass for views is accepted.
- Site file sync showed "undefined files" on the card and in the CLI.
- **MariaDB replication setup refused every real dump** ("it has no GTID position"): `mariadb-dump` writes the position at the end of the dump, not in its header, and writes it empty (`''`) when the primary has logged nothing since the binary log was switched on (the normal first setup). Found on two real servers.

- **The probe from a replica's agent always said "unreachable"** (PostgreSQL and MariaDB). The agent's unit allows only Unix sockets, so it could not open a TCP connection at all: the replica's view of the primary in the failover verdict was blind, and the agent's last check before a promote (does the old primary still answer?) could never refuse. The connection is now made by a throwaway unit (dynamic user, no capabilities, IPv4 only, only that one address reachable) running `josjis probe-tcp`. Found on two real servers.
- The MariaDB status of a primary showed no replicas: MariaDB lists a replica by host name when it can resolve one, and only addresses were accepted.

## [0.36.0] - 2026-12-03

New features, and fixes found by running Deploy from Git and the schema push on a real server (Debian 13, 442 MB). What ran on a real server and what only ran against fakes is in [docs/todo.md](docs/todo.md); read it before relying on a new feature.

### Fixed
- **Node.js and Python apps were killed at start on some servers.** The service's system call filter killed the process (SIGSYS) when it used a call the filter refuses (`pkey_alloc` for Node on CPUs with memory protection keys, `setgroups` for Gunicorn). App and process services now get a plain error instead (`SystemCallErrorNumber=EPERM`). An app written by an older version picks this up on its next deploy or restart.
- **A deploy that did not start was reported as live.** A Git deploy and an artifact activation now wait until the app answers on its port (about 16 seconds at most); if it does not, the previous release is put back and the failed one is deleted.
- **Removing the Python component could take most of the system with it.** On a real server `apt-get remove python3 gunicorn` also removed 68 packages, among them certbot, cloud-init, netplan.io and unattended-upgrades. `python3` and `curl` are never removed now, apt is asked first what a removal would take and it is refused if that is more than the component's own packages, and Node.js or Python cannot be removed while an app site uses it.
- A deploy of a Node.js or Python app is refused before anything is downloaded when its runtime is not installed, and a failed download says why (git's own message).
- The schema-only push refused every plan on MariaDB 11 because `mariadb-dump` 11 starts its output with a `/*M!999999\- enable the sandbox mode */` line; that exact line is now accepted.

### Added
- **Schema-only staging push** (`site.push` with `database: "schema"`, `site.push.plan`): adds the new tables, columns, indexes and constraints of the staging database to live and keeps the live rows. It refuses everything else (anything only on live, changed types, views, triggers, functions). Run on a real server with MariaDB 11.8 and PostgreSQL 17; MariaDB 10.11 and PostgreSQL 15 and 16 were not tried.
- **MariaDB primary and replica replication** with an assisted, fenced promote (`mdbrepl.*`, `josjis replication mariadb`). Only tested with fakes, not on two real servers.
- **MongoDB 9.0** from MongoDB's own repository as an explicit step with a pinned signing key (Debian 12 and 13 on amd64, Ubuntu 24.04 on amd64 and arm64), with databases, users and encrypted backups. Only tested with fakes.
- **One-click Nextcloud** (pinned release, a closed web-server preset for Nginx, Apache and Caddy) and **n8n** (an image pinned by digest, in a locked-down container). Only tested with fakes. Laravel has guidance only: Composer cannot be pinned.
- **ICMP ping monitors** in uptime, using an unprivileged ICMP socket in the panel (no new privilege). Run on a real server.
- **A light theme**, chosen on the Account page (dark stays the default; "follow the system" is offered). Looked at in a browser on the main pages only.
- Deploy from Git says on the Deployments page and in [docs/deploy-git.md](docs/deploy-git.md) what works (static, Go, Node.js, Python) and what does not (PHP, anything that has to build or install on the server).

### Changed
- `local` and `config` are reserved database names. MongoDB is left out of auto-heal.
- docs/deploy-git.md now describes what the code does; the old design text was replaced.

## [0.35.1] - 2026-12-03

**Security release. Upgrade from 0.35.0 (and 0.34.x where noted).** An independent-style review of 0.35.0 by three read-only AI reviewers (not a human audit) found problems in code that runs as root. Two of them reached the same critical issue separately; the race behind it was proved with tests. Everything below was fixed and re-checked; what ran on a real server and what only ran against fakes is in [docs/todo.md](docs/todo.md).

### Security
- **The root agent no longer follows links a site plants in its own folder.** Code running as a site's own user could rearrange a folder (swap a directory for a link to `/usr/local/bin` or `/etc` while the agent was walking it) so that root changed the owner or mode of files outside the site, which leads to root. Affected, before every site backup, copy, sync and stage, and on read-only code mode, secret rotation and WP-cron changes. Tree walks, single-file reads, writes and modes under `/var/www` now go through file descriptors and refuse links; `chmod -R`/`chown -R` through an external tool (which follows a link given on its command line) are gone; named pipes can no longer hang the agent; a stuck action no longer holds its slot for ever; Git release trees are handed back to root; unpacked streams have a size and entry cap. (Since 0.33.1, in part earlier.)
- **Database loads never run as a database superuser.** A dump that a site, a staging copy or a transferring server shaped could run SQL or shell commands as MariaDB root or the PostgreSQL superuser (`\!`, `COPY ... TO PROGRAM` behind a CHECK constraint). Every load (`transfer.import`, `wp.clone`, `wp.push`, `site.stage`, `site.push`, their rollbacks, `backup.restore`) now logs in as the database's own user or a throwaway one limited to that database, with the client's sandbox options, and a dump guard refuses statements that reach beyond one database. Checked on a real server with the reviewer's PostgreSQL attack. Backup restore of a database with views, triggers or routines is refused when the agent does not know the database's password (a known limit, see the todo).
- **A push that crashed no longer leaves the wrong thing to undo.** A journal is written before the first change; "Undo the last push" recovers an interrupted push, and never switches maintenance off over a half-loaded database. Removing the staging copy no longer drops the live site's undo.
- **Panel**: behind a local reverse proxy every visitor shared one rate-limit bucket, so a stranger could lock every administrator out (the limiters now use the visitor address from the proxy's headers); the session cookie, the `__Host-` prefix and HSTS are now on when the public origin is https; a device-bound passkey can no longer switch off its clone detection by asserting the backup-eligible flag; turning off the synced-passkey policy, turning on the Prometheus endpoint and turning on the public status page need a fresh authenticator code; a captured signed webhook body can no longer be replayed under a new delivery id; the "check this server directly" uptime mode follows redirects only on the same host.
- File sync stores are bounded (6 waiting packs, 24 hours, free space kept), and a server takes copies of a site only after an administrator accepted it there.
- **Documentation corrected:** the agent only checks who is on its socket; the role and the fresh-code time in a request are the panel's word, so a compromised panel counts as an administrator with a fresh code. The threat model says so plainly now.

### Changed
- Enabling a site file sync asks the target server to accept the site first (administrator, fresh code). Existing synced copies keep syncing.
- Some behaviour that relied on links under `/var/www` (a symlinked `wp-content`, `public` or `wp-config.php`) now fails instead of being followed.

## [0.35.0] - 2026-12-03

The five roadmap features. What was run on a real server (Debian 13, systemd, real Redis and MariaDB) and what was only tested with fakes is listed in [docs/todo.md](docs/todo.md); read it before relying on a feature that has no "real server" note.

### Added
- **Staging for static, PHP and app sites** (`site.stage`, `site.push`, `site.push.undo`, `site.link`, `site.pairs`): a copy with files, a chosen set of environment variables and a database of its own (tasks off, mail blocked, noindex, password-protected), and a push back to live with a mandatory pre-push backup, one job with one rollback, and an "undo the last push" that can also restore the database. For apps a push promotes the tested release. A Staging tab on the site page. Checked on a real server for PHP with MariaDB and for static sites; apps and PostgreSQL only with fakes.
- **Artifact deploys**: a per-site artifact key (`jja_...`) that can only upload a build; builds wait inert until an administrator activates one with a fresh authenticator code (unpacked with the same strict rules as restores, health check, rollback). `josjis artifacts`, a GitHub Actions example in the docs. Checked on a real server for a static site.
- **Per-branch previews** (Caddy only): a staging-style copy per branch, removed when the branch is deleted or after a set time, with a limit on how many exist. Only tested with fakes.
- **Per-site Redis instances**: a site's object cache can run in its own sandboxed Redis, so one site's endless script cannot block the others; the shared Redis stays the default. Checked on a real server.
- **Site file sync** (one way, to a managed server, verified by hashes) and **assisted failover** for the PostgreSQL replica (detection from three vantage points, a guarded one-click promote; never automatic, the reasons are in docs/replication.md). A replication card on the Databases page. Only tested with fakes.

### Fixed
- Backups, clones and moves of a PHP or app site read as the site's own user failed when the site had a root-owned `tmp/` (sites made by older builds) or a root-owned `shared/` folder; `tmp/` is handed back to the site user first and `shared/` (the panel's environment file) is left out of those archives.

### Security notes
- New actions: `redis.instance.*`, `sitesync.*`, `site.stage`, `site.push`, `site.push.undo`, `artifact.activate`, `preview.*`, `pgrepl.probe`. All are in the permission list and the registry tests. `sitesync.*`, `preview.expire` and `preview.branchgone` are operator level (a scheduler or a webhook runs them); the reasons and the accepted risks are in the [threat model](docs/threat-model.md).

## [0.34.0] - 2026-12-03

Everything below was checked on a real server (Debian 13, systemd, real Redis) before this release; the notes in [docs/todo.md](docs/todo.md) say what was run.

### Security
- **Backups, WordPress clones, staging copies and site moves** read a PHP or app site's folder as that site's own user in a sandboxed unit, not as root. A single-site backup refuses a folder that is not a listed site. The all-sites backup reads each site separately and no longer includes quarantine or staging folders. A file the site cannot read now fails the backup with a clear message.
- **SSH deploys** check the published host keys of github.com, gitlab.com and bitbucket.org strictly; other hosts are still trusted on first use inside the throwaway unit.
- **Redis**: it starts with `busy-reply-threshold`, and a watchdog (`redis.unstick`, every minute, as the scheduler) sends `SCRIPT KILL` when a site's Lua script blocks Redis, with an audit entry and a `redis.stuck` / `redis.unstuck` notification. The tuning drop-in uses `allkeys-lru` with a memory cap.
- **Passkeys**: an administrator can refuse synced passkeys for passwordless sign-in; turning passwordless sign-in on warns when the passkey is synced; a synced passkey whose counter does not rise is accepted and noted in the audit log.
- `install.sh` skips the build-provenance check with a note when the GitHub CLI is missing, too old or signed out. Releases run `govulncheck` before building.

### Added
- **Auto-heal pause** per service (Pause / Resume on the card; saved across restarts); auto-heal also waits while a job is running.
- `--trusted-proxy-hops N` for the status page and webhooks behind more than one proxy (default 1).
- **Uptime "This server directly"** for a site monitor: the check connects to this server on port 80 or 443 with the site name, for sites whose DNS does not point here yet.
- Site pages show five tabs; Tasks, Performance, Processes, Activity and SFTP sit behind "More".
- `tools/build.mjs` (a robust UI build), `tools/e2e/` (opt-in browser and API tests) and an `e2e` workflow.

### Changed
- **`josjis apply`**: a key missing from the file means "leave it as it is"; an empty value ("access": {}, "aliases": []) means "clear it". The plan lists what is left untouched. `josjis export` writes every key.
- The Access tab: "Block known scanners" is now "Block known attack tools".
- Empty lists on Sites, Databases and Docker show a message and a next step.

## [0.33.1] - 2026-12-02

Found by testing 0.33.0 on real servers and by an independent security review of everything added in 0.33.0. Nothing in it bypasses the password, the authenticator code, the lockout or the fresh-code rule.

### Security
- **Staging push (`wp.push`)**: the staging tree and the live files that are kept are now read by `tar` as the source site's own user, in a sandboxed unit that sees only that site's folder, not as root by path. A site can no longer swap a folder for a link while root copies it and so pull another site's files into the live site. The database dump leaves out triggers and routines and is imported with `--binary-mode`; after the import the live schema is checked for anything with another definer, and the push is put back if it finds one. Table names are checked before the push starts, a `wp-config.php` that is not a regular file is refused, and reading it can no longer block the agent.
- **SFTP**: the bind mounts are restarted after a restore swaps the site folder (they used to keep pointing at the quarantined tree), stale state is dropped when removing an account half fails, and `userdel` no longer uses `--force`.
- **`josjis apply`**: the plan lists everything a create will do (port, upstreams, task and process scripts and arguments) and marks an upstream that points at this server or a private network; a plan that removes a password, address rules or a rate limit needs `--yes`. The exported file is mode 0600.
- **Auto-heal** restarts a service at most three times in fifteen minutes even if it comes back and stops again. The Prometheus body is built on its own clock, so one aborted scrape cannot empty it for everyone. Sign-in challenges that need no session can no longer push out a registration or sign-in that is under way. More address ranges (NAT64 local use, Teredo, 6to4 relay, IPv4-compatible) are refused by the uptime and webhook checks.
- A list of accepted trade-offs is in [the threat model](docs/threat-model.md).

### Fixed
- `josjis export` stopped with an error on a server that has a static, proxy or balance site, and a Python app's entry (`app:app`) was refused when the exported file was applied.
- `--public-origin` with the default port (`https://host:443`) could never match; site-limited users can now manage their own passkeys; the sign-out dialog no longer says a code is needed (a passkey user has none).
- On a phone the top bar wrapped onto two rows, the site tabs onto four, and the tiles were one per row; now one slim bar, tabs in a scrolling row, tiles two across.
- Two tests of the request filter failed on a machine with nginx and under the race detector, which stopped the first 0.33.0 build; the opt-in S3 test now also runs the real client against a real S3 server.

## [0.33.0] - 2026-12-02

### Added
- **Per-site Redis logins.** Redis now refuses anonymous clients; each site with the object cache gets its own ACL user limited to its own key prefix, with no admin or dangerous commands. Existing installs are secured with one action (`redis.secure`).
- **SFTP accounts per site.** SFTP-only logins with public keys, chrooted to the site's folder, sharing the site user's rights, with no shell. `sshd -t` runs before and after the change and a bad change is undone.
- **Staging push to live** for WordPress: link a staging site to its live site, then push files, database or both. An encrypted backup comes first, maintenance mode covers the swap, the live wp-config.php, uploads, users and Redis drop-in are kept, and the live site is put back if any step fails.
- **Request filter per site** (a card on the Access tab): fixed rule groups (path traversal, scanner paths, request methods, oversized requests, opt-in SQL injection, XSS and WordPress) in block, log or off mode on Nginx, Apache and Caddy. Certificate renewals are never touched.
- **Uptime monitoring and a public status page** (new /uptime page). HTTP(S) or TCP checks of one of this server's sites or a public host name every 1 to 60 minutes, 90 days of daily results, `monitor.down` and `monitor.up` alerts, and an optional public `/status` page (off by default, published through a reverse proxy). Checks refuse every non-public address after DNS resolution and again when the connection opens.
- **Passkeys (WebAuthn).** Up to five per user, as a replacement for the authenticator code after the password, or optional sign-in with a passkey alone. Built in, no new dependency; origin and relying party come from configuration (`--public-origin`), challenges are single use, and failed attempts count towards the account lock.
- **Prometheus endpoint** (`/api/v1/metrics/prometheus`), off by default, served only to tokens with the new read-only `metrics:read` scope.
- **Auto-heal** (System page): per service, off by default; a stopped web server, PHP-FPM, database, Redis or CrowdSec is restarted through the existing action, at most 3 times in 15 minutes, then `service.heal_failed`.
- **`josjis export` and `josjis apply`**: describe sites and settings in one `josjis.json` (no secrets), dry run by default, deletes only with `--prune --yes` and only what the file lists as managed. A token never writes; every change is a step for the owner.

### Changed
- **New layout.** The menu is a side column with the brand on top and five sections (Platform, Manage, Observe, Security, Admin); it folds to a row of icons, and is a drawer on a narrow screen. The page is one rounded panel with a slim top bar (menu button, GitHub link, server and account). Pages that were only reachable from Settings now have their own place in the menu.
- **Renamed:** Server is now **System**, and Servers is now **Remote servers**. Addresses do not change. Monitoring and System are separate pages again, each with its own title.
- **Coloured tile rows** at the top of the Uptime, Certificates, Monitoring and System pages and of the Access, Performance, SFTP and Processes tabs, like the dashboard.
- **One confirmation dialog for the whole UI.** The browser's own alert, confirm and prompt boxes are gone. Dangerous actions say what will happen, and the fatal ones (removing a site, pushing staging to live, removing a web server or database) ask you to type the name first. Signing out and signing out other sessions ask too.
- **Dialogs** keep their title and buttons in view; only the middle scrolls. Scrollbars are slim everywhere. The logo has rounded corners.
- The Activity tab has pages, and empty lists keep their room.

### Fixed
- Dialogs moved with the page when it was scrolled and were cut off at the top.
- The dashboard's requests chart floated in the middle of its card.
- The Performance tab squeezed its right column into short lines.
- The Request filter card was hidden on the Access tab.
- Installing a second web server left the panel unable to remove or switch sites; the choice is now remembered.
- Enabling the Redis object cache failed on a wp-config.php without the usual comment anchor.
- WP-CLI commands failed on sites with the Redis object cache on, because the sandbox had no loopback network.
- SFTP account creation panicked in the real agent (no clock set).

## [0.32.0] - 2026-12-02

### Added
- **Access control per site** (new Access tab). Password protection of the whole site or one path (up to ten users, bcrypt hashes, never shown again), allow or refuse listed IPv4/IPv6 addresses and ranges, a per-visitor request limit (Nginx), blocking of known scanners, security headers from fixed choices (HSTS, X-Frame-Options, nosniff, Referrer-Policy, three Content-Security-Policy presets), one main address (www or bare) and hotlink protection for images. Certificate renewals are never blocked, and a change the web server rejects is undone.
- **Performance per site** (new Performance tab). php.ini settings from a fixed list, an Nginx page cache with lifetime choice, bypass for logged-in users, carts, admin and login pages, and an "Empty cache" button, a Redis object cache for WordPress, and app presets (plain, WordPress, Laravel, front controller, single-page app).
- **Certificates** (new /certificates page). Every site's certificate with its names and days left, a `cert.expiring` alert, uploading a certificate and key of your own (checked: key matches, valid now, chain in order, covers every name), and wildcard certificates through Cloudflare DNS (component "Certbot DNS for Cloudflare", the API token kept readable by root only).
- **Monitoring** (new /monitoring page). One sample a minute of CPU, memory, disk and network kept for 14 days in the panel's database, charts for 1 hour to 14 days, and alerts for CPU, memory and disk with hysteresis (`metric.cpu`, `metric.memory`, `metric.disk`).
- **Server page** (new /server page). Operating system updates (list, install security-only or all, reboot notice; the server is never restarted by the panel), automatic security updates on or off, a swap file of 256 MB to 8 GB, the time zone, the host name and the SSH keys of the login account (never removing the last key by accident).
- **Processes per site** (new Processes tab). Keep queue workers running: a script of the site with plain-word arguments as a systemd service as the site's own user, in the site's sandbox, unable to listen on the network, with a memory limit, restart on failure, state, uptime, log and start/stop/restart.
- **Python apps** next to Go and Node.js (Gunicorn on loopback, `module:callable`), a new Python component.
- **One-click Joomla 6.2.2** for an empty PHP site: a pinned release checked against its SHA-512, its own database, and Joomla's installer run with your admin account before the site goes live.
- **Scheduled malware scans** per site (daily or weekly, ClamAV or the built-in scanner) with `scan.found` and `scan.failed` alerts.
- **Team access.** An administrator can limit a viewer or operator to chosen sites, and an API token can be limited to sites when it is made. Limited users and tokens reach only their sites and their own account; every other attempt is refused and audited. Each website has an Activity tab listing who did what on it.

### Security
- Found by a review of this release's own code, before it shipped: on Apache the Laravel and front-controller presets replaced password and address rules for `/index.php` (the access sections now come after the preset's); path rules (password or address, on one path) did not cover the same path under `/index.php/` on a PHP site (they do now, on all three web servers); the page cache of a Laravel or front-controller site now skips any request that has a cookie, and every site's skip list also matches the decoded path (`/%61dmin`); the one-click installer no longer walks a tree the site user can change by path as root (it takes the tree from the user with fd-based `chown`/`chmod`, works on it, and hands it back); a removed site is forgotten by user limits and scan schedules, so a new site with the same name does not inherit them.
- The Redis object cache's documentation and UI now say plainly that all sites share one Redis without a password: a hostile site on the same server can write into another site's cache and take it over. Use it only on servers where every site is trusted; per-site Redis credentials are not built yet.

### Changed
- Basic authentication hashes use bcrypt cost 9 (the web server checks them on every request; cost 12 took about 330 ms of CPU each on a small server).
- A single self-signed certificate is accepted as a site's own certificate (a CA certificate in first place of a longer chain is still refused).
- The route audit and the OpenAPI document now read every route file, not only `server.go`.
- The agent unit gets `CacheDirectory=nginx/josjis` and `/etc/josjis-certs` as writable; updates rewrite the units.

### Not built yet
SFTP accounts per site (design in docs/sftp-design.md), staging push-to-live (docs/staging-design.md), a web application firewall (docs/waf-design.md), Nextcloud and Drupal one-click installers, wildcard certificates for sites on Caddy (upload one instead).

## [0.31.0] - 2026-12-02

### Security
- Scheduled tasks: a script path could carry a space, a semicolon or a plus sign into the task's systemd unit and start another command with full privileges. The script is now limited to letters, digits and `. _ - /`. Found by a review of this release's own new code, before it shipped.
- The Adminer page keeps Adminer's own Content-Security-Policy; the sandbox policy is added to it, not substituted for it, and the panel's policy is removed only for these pages.
- An Adminer address is tied to the panel session that opened it: signing out, revoking the session or removing the user ends it. Expired links no longer count toward the limit of open sessions, and Adminer's Referrer-Policy cannot override the panel's.
- The uploader of backups to remote storage no longer runs as root: a dynamic user with its settings as a systemd credential and the backup on standard input.
- Log files are opened without blocking, so a pipe planted at a log path cannot hang the agent.

### Added
- Backups: the daily backup is set on the Backups page (on or off, and the time) instead of a flag, and takes effect at once. The `--backup-daily` flag only gives the default until something is saved there.
- Browse a database with Adminer (Databases, the three dots, "Browse data"): a new tab with Adminer for that one database for half an hour. The pinned Adminer release is downloaded and checked like WP-CLI. A temporary database user that can reach only that database (on PostgreSQL it acts as the database's own role) is made for the session and removed when it ends, however it ends. Adminer runs in its own sandbox that reaches nothing but the local database server, behind a secret key, on a random loopback port; the panel signs in for you and keeps the cookies, so the temporary password never reaches the browser. The page is served from an unguessable address inside a browser sandbox with no origin, so nothing in it can touch the panel or its session. Needs the PHP extension for the engine (Components, PHP, Extensions, for PostgreSQL).
- Traffic and logs per site. Every site now writes its own access log (and error log on Nginx and Apache; Caddy rotates its own), existing sites get theirs the first time their traffic is asked for. A site's Overview shows requests per hour for the last 24 hours or 7 days, errors, data sent and the busiest pages and visitors, and a viewer for its recent requests and errors. The dashboard's "Requests · 24h" tile now shows the same for all sites. Only the end of each log is read, so a very busy site may be counted from a later hour, which is said on the chart.
- Scheduled tasks per PHP site, on a new Tasks tab: run a PHP script of the site (with a few plain arguments) or one of six WordPress tasks (run due tasks, delete expired transients, optimize tables, check for updates, flush the cache, delete old revisions) every few minutes, hourly, daily or weekly. Each task is a systemd timer that runs as the site's own user in the same sandbox as WordPress cron, with a time limit, "Run now", the last result and its output. Nothing takes a command line; tasks follow the site's PHP version and go when the site goes (`/sites/{domain}/tasks` in the API, up to ten per site).
- Domain names per site: aliases that serve the same site and redirect names that send visitors to the main domain with a permanent redirect (www to the bare domain, an old domain to the new one), up to ten in all, on Caddy, Nginx and Apache. Edit them on the site's Overview page (`POST /sites/{domain}/hosts`). One Let's Encrypt certificate covers the domain and all its names; a name that is not in the certificate yet redirects to the main domain until the certificate is renewed from the same page. HTTPS is now turned on from a dialog instead of browser prompts.
- Backups: copy to remote storage. Any S3-compatible service works (Amazon S3, Backblaze B2, Wasabi, Cloudflare R2, MinIO): set it up and test it from the Backups page, copy each new backup automatically or one by one, and see which backups are copied. The upload is made by a small sandboxed process with no privileges, which sees only its own settings and the one file; the secret key is readable by root only and is never shown, logged or put on a command line. Alerts also fire when only the copy fails. Files over 5 GB are not supported yet, and old copies are removed by a lifecycle rule at the provider.

## [0.30.0] - 2026-12-02

### Added
- PHP extensions. Each installed PHP version has an Extensions dialog on the Components page with a fixed list (APCu, BCMath, GMP, Imagick, LDAP, Memcached, PostgreSQL, Redis, SOAP, SQLite): install or remove one, with a fresh code. Nothing outside the list can be installed.
- PHP limits per site on the Protection tab: memory per request, largest upload and longest request, from presets (`php_memory`, `php_upload`, `php_time` in the API). Nginx is given the matching body size and timeout so an upload is not stopped before PHP sees it.
- The PHP version can be chosen when a site is created (PHP and WordPress), and `POST /sites` takes `php_version`.

## [0.29.0] - 2026-12-02

### Added
- Several PHP versions side by side. PHP 8.1 to 8.5 are components; the Sury repository (third party, explained and confirmed with a fresh code, signing key built in, low priority) is added from the Components page when a version is not in the distribution. Each PHP site has its own version (Protection page, `php_version` in the API); pools, private services, WP-CLI and the WP-Cron timer follow it, and a version in use cannot be removed. Sites that choose nothing stay on the distribution's version.

### Changed
- The dashboard's service list shows the first five installed services and a "View all" button that opens Components; the percent signs on the CPU and disk tiles have some room.
- The orange dashboard tile now links to Logs and Files instead of "Add a website".
- The network tile draws the last five minutes of upload and download speed as a line chart.
- The dashboard badge that showed the load now shows the distribution name (the load is on the CPU tile).
- The two-step dialog inside the panel is now the same dialog as the sign-in page (title, label, boxes, button); on the sign-in page the "Verify" label no longer sits under the arrow.
- The code boxes of the two-step dialog keep a fixed size instead of stretching across it.

## [0.28.2] - 2026-12-02

### Security
- Logging in to a WordPress site no longer writes through links. A hacked plugin could replace the site's `mu-plugins` folder with a link to a system folder, and the login helper, written as root, would then land there. It is now written through a handle that cannot leave the site's folder.
- Copying a site or restoring a backup no longer keeps setuid or setgid permission bits from the archive.
- Changing permissions in the file manager no longer follows a link to a file the site's code mode protects (such as `wp-config.php`).
- A zip made in the file manager is readable only by the site's user, so the web server cannot serve an archive that holds secrets. Downloading it from the panel still works.

### Added
- The dashboard's CPU, disk and network tiles, the service list and the last backup now show real values: load against the number of cores, disk use of `/`, current network speed, installed services with their state, and the newest backup.

## [0.28.1] - 2026-12-02

### Fixed
- The setup page lost its "1 Choose, 2 Install" steps when you reached it from the dashboard's "Choose what to install" link: the page change kept the dashboard's header. The setup page now loads on its own.
- On a phone-sized window the header wrapped, leaving the avatar alone on a second row, and the WordPress page's "Log in to WordPress" button ran out of its card. The header fits on one row, the buttons fill the card, and the table headers that had lost their columns are hidden.
- A dialog title could break in the middle of a word on a narrow screen ("Two-step chec k.").
- The first administrator's authenticator label, the installer's first line and the command line's usage text read Josjis, like the rest.

### Changed
- README: the first steps after signing in match what the panel does (the setup page is reached from the dashboard).

## [0.28.0] - 2026-12-02

### Added
- Servers: the server name in the header is a menu with a radio list of the servers you manage; picking one switches to it at once, and "Manage servers…" opens the Servers page. On that page the fingerprint is shown in groups of eight with "Copy fingerprint" and "Copy authorize command", servers are a table, and adding a server, the floating address and copying a site are dialogs.
- Backups: a tile row (back up now, how many, how big, the recovery key) above a table with a filter, paging, Verify, and a menu with Restore and Delete. A single website can be backed up, not only all of them or a database.
- Security: Firewall, Hardening and Agent permissions as three tiled pages. The firewall's change that waits to be kept is a tile with its countdown; adding a rule is a dialog; the hardening score is a tile; the 93 agent actions can be searched and filtered.
- Settings: General, API tokens, Account, Updates and Notifications share one frame (tabs next to the title) and tiles. A new token, new recovery codes and the sign-in details of a new user are shown once in a dialog with a Copy button; users are managed from a menu.
- The logo (design/logo.svg, 237 bytes) sits before the name in the header.
- Components: one list with a header row, search, a filter, paging, a memory bar, and a description for every component.

### Changed
- The name is written Josjis wherever a person reads it (the header, page titles, the name an authenticator app shows, the webhook test message). Configuration files keep their "Managed by JosJis" marker, which the agent uses to recognise them.
- The header stays at the top while a page scrolls, on screens wider than 860 px.
- Logs: the terminal fits the screen and scrolls inside, and loads the newest 500 events. "Denied" now counts only refused or failed steps (it counted every step that had started), and a step that has only started is INFO, not WARN.
- Docs: several PHP versions are on the roadmap, with the open question about third-party repositories in decisions.md.

### Fixed
- A dropdown in a scrolling dialog was cut off at the dialog's edge. The list is placed against the screen now and opens upward when there is no room below.
- The loading bar could stretch into a column the height of the page.

## [0.27.0] - 2026-12-02

### Added
- WordPress in one step: "Add website" has a WordPress type. It makes the PHP site and its database, installs WordPress, and finishes the setup with the admin account you give, so the setup wizard is never open to whoever finds the site first. The same dialog installs WordPress into an existing PHP site.
- A WordPress tab on a PHP site: log in to wp-admin in one click (a link that works once, for two minutes), plugins and themes (activate, update, update all, delete, add from wordpress.org), users (log in as, reset password), maintenance mode, visibility to search engines, a copy of the site on another domain (clone or staging), and an automatic backup of the files and the database before any update.
- WP-CLI runs these actions: one pinned release, checked against a SHA-512 built into the program, run as the site's own user with no network unless the task needs it. Passwords reach it on standard input; WP-CLI's own echo of them is removed from every answer and error.
- Docker: image suggestions in "Run container" (images already on the server, and a Docker Hub search), known ports, memory and environment filled in for common images, one-click starters on the empty page, a "Pulling image" row while an image downloads, and "Publish on a domain" to serve a container through the web server.
- File manager: permissions, zip and extract, cut, copy and paste, download, drag-and-drop upload.
- Databases: a menu per database (connection details, reset password, back up now, delete), a "Create database" dialog and sizes.
- Websites open as pages: "Manage" leads to a site page with Overview, Deployments, Environment, Files, WordPress and Protection tabs. "Add website" is a dialog.
- Moving between pages no longer reloads them, and the header stays in place. The dashboard has the server's address with a copy button, and lists have pages.
- A logo (design/logo.svg, 237 bytes).

### Changed
- Protection: two columns of cards (Containment, Checks, Backups, If the site is hacked) with the explanation under each setting, an "Apply changes" button that is on only when something changed, and dialogs for results and confirmations.
- "Confirm it's you" is a dialog like the others: same width and title, six fixed-size boxes, one confirm button.
- The checkbox and the options of a select follow the panel's design. The page is dark edge to edge on wide screens, and the loading bar no longer stretches into a column.

### Security
- A WordPress admin password, a reset password or a login token is never on a command line, in the audit log or in a task's result.

## [0.26.18] - 2026-12-02

### Fixed
- Text lines the designs had set to "no wrap" (the Environment page's notes, for one) were cut off at the card edge; they wrap now.
- A title in a side column ("Environment.") no longer breaks in the middle of the word; it is sized to fit.
- Deployments: the log panel had no padding, so its buttons sat on the panel edge. It has padding and a border like the other panels, and the buttons are a row above the log.

## [0.26.17] - 2026-12-02

### Fixed
- Site dialog: the action pills had different padding (the links were tighter than the buttons), and the domain was shown twice. All pills share one size now, the labels have a fixed column, and the domain appears only as the title.

## [0.26.16] - 2026-12-02

### Changed
- Websites: each site is one line with a single "Manage" button. The actions (HTTPS, Deploy, Env, Protect, Restart, WordPress) are in the site's dialog, and "Remove site" is set apart in red there instead of a bare "×" in the list. The domain is no longer underlined.

## [0.26.15] - 2026-12-02

### Fixed
- Header: the menu bar stretched wider than its links, so the first and last tab floated with large gaps (66 px and 83 px) inside the bar. It now fits its links with an even 6 px on all four sides, and sits in the middle of the free space.

## [0.26.14] - 2026-12-02

### Changed
- Header: the server pill now looks and acts like what it is, the server switcher. It has a chevron and a tooltip ("The server you are managing. Click to switch servers."), and on the dashboard it works too (it did nothing there before).

## [0.26.13] - 2026-12-02

### Changed
- Header: the round avatar is a button that opens a small menu below it with the account's name and role, "Account" and "Sign out". The separate sign-out button is gone. Esc and a click outside close it, and the arrow keys move between the items.

## [0.26.12] - 2026-12-02

### Changed
- Header: the signed-in account is a round avatar with the initial (and its name and role as a tooltip) before the sign-out button, linking to the Account page. The "owner · admin" chip on the dashboard is gone.

## [0.26.11] - 2026-12-02

### Changed
- Dashboard: the three facts under the title (account, uptime, load) are equal quiet chips on the title's baseline. The load chip used to be a lime pill that looked like a button; it now has a small status dot.
- Header: at about 1360 px the menu pushed the host and sign-out buttons off the edge. The menu now takes the space that is left, with tighter spacing, and the buttons stay flush right.

## [0.26.10] - 2026-12-02

### Fixed
- Setup: the two cards in the side column had different top and bottom padding than left and right (22/26 against 28 px), and an empty message line added a gap above the button. All four sides are 28 px now.

## [0.26.9] - 2026-12-02

### Fixed
- Setup: the "Tuning profile" card is as tall as its content instead of stretching down the column with an empty space under its button.
- Setup: the card claimed that every config change is shown as a diff before it is applied. That is not true; it now says which components are tuned to the server.

## [0.26.8] - 2026-12-02

### Changed
- Component names are just names ("Docker", "Certbot", "CrowdSec"...). The explanation that used to sit in brackets is now a tooltip (`desc` in `GET /api/v1/components`).

## [0.26.7] - 2026-12-02

### Changed
- Setup: the "1 Choose / 2 Install" pair in the header is a step indicator, not a menu. It is now a compact pair instead of a stretched bar, and it moves to "2 Install" while components are being installed.

## [0.26.6] - 2026-12-02

### Changed
- Page titles that have a whole row to themselves ("Pick what you need.", "Your server is up.") stay on one line. In a narrow side column (Settings, Security, Files...) they keep their two lines.

## [0.26.5] - 2026-12-02

### Changed
- Every page now sits in one centred column (at most 1400 px) with even padding and a steady gap between blocks. Before, content ran to the window edges and spacing differed from page to page.
- The menu marks the page you are on. Docker, Files and Servers wrongly lit up "Settings".
- Tab groups: no more clipped "Notifications" tab in Settings, API tokens, Account and Updates; groups with one tab and the two dead tabs on Websites are gone; the groups no longer sit above the page title.
- Websites: the actions of each site (Details, HTTPS, Deploy, Env, remove) are real buttons on their own line instead of overlapping the status; the list says which web server is in use instead of always "Caddy"; the HTTPS card counts the sites that have HTTPS instead of always saying "Enabled".
- Account: sessions and users are tidy rows; the text no longer wraps one word per line.
- Security: the note no longer runs under the big tick. Chips and pills no longer wrap their text.
- Tablet and phone widths: two-column pages stack, card rows become two columns, the menu scrolls without a scrollbar.

## [0.26.4] - 2026-12-02

### Fixed
- The code boxes in the two-step dialog were too tall. They are now nearly square (10:11), and 48 by 52 px when the window is short.

## [0.26.3] - 2026-12-02

### Fixed
- The code boxes in the two-step dialog were wider than tall in a wide, short window. They are now upright (4:5), and fixed at 48 by 58 px when the window is short.

## [0.26.2] - 2026-12-02

### Changed
- The two-step dialog on the sign-in page now matches the page: the same card shape and heading style, six equal code boxes, the same Verify button with its arrow, a blurred dark backdrop instead of a tinted one, and the recovery and cancel links on one line.

## [0.26.1] - 2026-12-02

### Changed
- Sign-in: the two columns are now equal in width, and the authenticator code is asked for in a dialog after the password step instead of sitting on the form. A wrong code returns to the password step with the reason.

## [0.26.0] - 2026-12-02

### Added
- PostgreSQL replication between two servers ([docs/replication.md](docs/replication.md)): `josjis replication setup` prepares the primary (settings, a replication user with a random password, one TLS access rule, a slot), copies it to an empty replica with `pg_basebackup` from a sandboxed unit, and starts a read-only standby. `replication` shows the role, replicas, backlog and state; `promote --yes` makes the replica writable; `disable --yes` removes the access from a primary. API: `GET/POST /api/v1/replication`, `/promote`, `/disable`. Five new agent actions, all audited, with a fresh second factor to change anything.
- `josjis servers` and `josjis servers select NAME`: manage another server from the command line, as the browser can. The choice is kept in the saved session.

### Fixed
- The command-line client kept cookies the panel set only for the login command; it now keeps a changed cookie without making the session look newer.
- The main program had its own copy of the list of client commands; it now uses the client's list.

### Verified
- On two Debian 13 virtual machines: 50 000 rows copied to the replica, new rows streamed, the replica refused writes until promoted and then accepted them, `disable` left no trace, and a copy that failed (access refused) put the old data folder back and left no password file. Setting up PostgreSQL on the second server through the relay worked too.
- Real runs found two bugs the unit tests missed, both fixed: a rewritten `pg_hba.conf` belonged to root so PostgreSQL could not start, and the agent has no clock set in its environment.

## [0.25.0] - 2026-12-02

### Added
- A layout for small screens: the sign-in page and every panel page now stack in one column below 860 px, with a menu that scrolls sideways. Before, the sign-in form was cut off on a phone.
- Loading and error states on every page: a thin bar while a request takes longer than a moment, and a notice when the panel cannot be reached, is busy (429) or fails (5xx).
- A Details button for each website: its type, web server, address or servers, HTTPS state, isolation, network limits and where to change them.
- A Settings button for installed MariaDB, PostgreSQL and Redis in the Components page: what this server's size recommends, whether it is in place, and a button to apply it.
- Design for deploying a build from CI and for per-branch previews ([docs/artifact-deploy-design.md](docs/artifact-deploy-design.md); not built).

### Fixed
- A route that does not accept API tokens now says so when called with one, instead of "not signed in".
- Restarting an app from the Websites page asked for an authenticator code but did not use it; it now confirms with the code first.

### Verified
- The installer, the update check, the update and the rollback were run against the real GitHub release: install v0.23.0 with `install.sh`, update to v0.24.0 from the panel, roll back.
- Release files from this version carry a build provenance attestation (the repository is public now).

## [0.24.0] - 2026-12-02

### Added
- Memory check before installing a component: the estimated memory of what is installed plus the new component must fit in the server's memory less 130 MB, or the install is refused with the numbers. `--force` on the command line, `{"force":true}` in the API and "Install anyway" in the panel override it. Measured: WordPress with MariaDB runs on 512 MB but not on 256 MB ([performance.md](docs/performance.md)).
- MariaDB, PostgreSQL and Redis are tuned for the server's size as part of their installation, not only by the setup wizard.
- Weights for balanced sites (`weights`, 1 to 100 per server, "address:port 3" in the form) on Nginx and Apache. Caddy refuses a weighted site instead of ignoring the weights.
- `GET /api/v1/openapi.json`: every route with its method, minimum role and token scope, generated from the route table and checked by a test.
- `GET /api/v1/jobs/{id}/events`: a server-sent event stream that ends when the task does.
- `GET /api/v1/audit?limit=N&before=SEQ` pages back through the audit log.
- [docs/ha-design.md](docs/ha-design.md): the design for keeping files in sync and a database that is not a single point of failure (not built).

### Changed
- Estimated memory now includes Docker (80 MB) and ClamAV (1100 MB).

## [0.23.0] - 2026-12-02

### Added
- A command-line client in the same binary ([docs/cli.md](docs/cli.md)): `josjis login`, `status`, `sites`, `services`, `components`, `databases`, `backups`, `firewall`, `hardening`, `update`, `audit`, `users` and `api METHOD PATH [JSON]`. It signs in with a password and an authenticator code (typed at a terminal, never from arguments or files) and keeps a private session file, or uses an API token from `JOSJIS_TOKEN`. It asks for a fresh code when the panel wants one, follows background tasks to the end, sends credentials over plain http only to loopback or private addresses, and never follows redirects.
- An MCP server, `josjis mcp` ([docs/mcp.md](docs/mcp.md)): read-only tools for status, sites, services, components, databases, backups, firewall, hardening, CrowdSec, updates and deployments, and with `--allow-write` a service restart. It uses an API token, so it can never run anything that needs an authenticator code; arguments are validated and escaped, and results are bounded.
- More token scopes for read-only routes: `deployments:read`, `databases:read`, `backups:read`, `firewall:read`, `security:read`, `update:read`.

## [0.22.0] - 2026-12-01

### Added
- Copy a site to another server (Servers page): files, and for a JosJis WordPress site its database, are packed on the source, carried between the two agents in small pieces over the mutual-TLS link, verified by SHA-256, and built from scratch on the target with a new database password. Never replaces an existing site; the packs are removed on both sides, also after a failure. Tried between two Debian 13 servers. See [docs/multi-server.md](docs/multi-server.md).
- The agent can read and append file pieces at an offset (`ReadChunk`, `Append`), restricted to the transfer folder by the actions that use them.

### Changed
- Restoring a site's files now shares one tested routine with the copy, and unpacks with `--no-same-owner`.

## [0.21.0] - 2026-12-01

### Added
- A floating address for the entry server (Keepalived, from the distribution): two servers share one IPv4 address, the primary holds it, and when its web server stops the secondary takes it over; it moves back when the web server returns. Configured from the Servers page (each server's own view, including a remote one through its relay), with the configuration tested before anything starts and rolled back if Keepalived rejects it or fails to start. Tried on two Debian 13 servers. See [docs/multi-server.md](docs/multi-server.md).
- Updates and `josjis setup --refresh-units` create the folders the agent unit lists (now including `/etc/keepalived`), so a changed unit never stops the agent from starting.

## [0.20.0] - 2026-12-01

### Added
- CrowdSec as an optional component (Components, and the setup page): the agent and the firewall bouncer, from the distribution's repositories. The Hardening checklist tells a running install from a stopped or half-installed one, and `GET /api/v1/security/crowdsec` reports the services and the number of bans. Tried on Ubuntu 24.04.
- Redis tuning: a memory cap by server size (1/16 of RAM, at least 16 MB) with `noeviction`, written as a systemd drop-in and applied with a restart, like the database profiles. Tried on Ubuntu 24.04 (2 GB: cap 122 MB).
- The setup page also offers Docker and CrowdSec.

## [0.19.1] - 2026-12-01

Found by running the full scenario (installs, tuning, databases, WordPress, file manager and a planted-link attack, backups and their verification, Docker, firewall, switching web servers) on Ubuntu 24.04 and Debian 12 and 13. All steps pass on all three.

### Fixed
- Switching the web server did not stop the old one on Ubuntu and Debian: `systemctl disable` on a service that still has a SysV script (nginx, apache2) calls `update-rc.d`, which fails inside the agent's read-only sandbox and aborted before anything was stopped. It now runs in a throwaway unit.

### Verified
- Ubuntu 24.04 and Debian 12 work, not just Debian 13.
- An existing 0.14.2 installation (real release binary) upgrades in place: schema 7 to 8, the account and its authenticator, an API token, an environment variable, the audit chain and the site list all survive.
- PostgreSQL tuning, MariaDB tuning, and ClamAV (found the EICAR test file; the built-in scanner found a webshell).
- A systemd drop-in survives `josjis setup --refresh-units`; edits made directly to the unit file do not.

## [0.19.0] - 2026-12-01

### Added
- Environment variables and webhook secrets are now kept per server. A site called `shop` on this server and one called `shop` on another no longer share or overwrite each other's variables; a webhook for another server's site lives at `/hooks/<server>/<site>`. Existing data is unchanged (this server's keys are the plain site name).
- Updates rewrite the systemd unit files from the new program before the restart (`josjis setup --refresh-units`), so a change in how a service is sandboxed takes effect without a manual `josjis setup`.
- The file manager works on static sites too (the live release; files stay readable by the web server), and the Files item in the top bar opens a list of sites.
- `make memcheck` builds the programs and fails if they hold much more memory than their budget at idle.

### Changed
- The agent's memory target is now 20 MB (it measures 17 MB resident, 10 MB of it anonymous).

## [0.18.4] - 2026-12-01

### Changed
- The setup page now shows which web server fits the server: on under 1 GB of RAM it suggests Nginx (about 33 MB lighter than Caddy) and notes that its HTTPS needs certbot; on larger servers it explains the trade-off and suggests nothing. No web server is preselected or preferred.
- The memory estimates for Nginx (10 MB) and Caddy (43 MB) now match what was measured.
- Docs no longer present Caddy as the default.

## [0.18.3] - 2026-12-01

### Fixed
- Webhooks behind the documented reverse proxy all looked like one sender (127.0.0.1), so one noisy sender could use up the shared rate limit and block real GitHub or GitLab deliveries, and the audit log showed the proxy's address. The sender's address is now taken from the proxy's `X-Forwarded-For` (last entry, loopback only) and each sender is limited separately.
- Docs: the relay and panel examples told you to edit the unit files, which `josjis setup` and updates overwrite; they now use `systemctl edit` drop-ins.

## [0.18.2] - 2026-12-01

Found by trying the file manager, Docker and webhooks on a real Debian 13 server (all worked as designed, including a hacked site's planted links being refused), and by profiling memory.

### Fixed
- Docker: on Debian 13 the `docker` command is in a separate `docker-cli` package, so every Docker call failed after a successful install. It is now installed too when the distribution has it.
- Docker: dropping every capability stopped ordinary images such as nginx from starting. Containers now keep a short list (CHOWN, SETUID, SETGID, DAC_OVERRIDE, FOWNER, NET_BIND_SERVICE, KILL) and nothing else.
- Choosing a different web server now stops the others and starts the chosen one; before, both could try to use port 80.
- Memory: the panel used 37 MB at idle and now uses 23 MB, because the 19 MiB used to hash the dummy password at start-up is returned to the system (also after sign-ins and password changes). The agent returns memory after verifying its log.

## [0.18.1] - 2026-12-01

Found by running the multi-server and balancing features on two real Debian 13 servers.

### Fixed
- Balanced sites on Caddy were rejected: Debian 13 ships Caddy 2.6, which does not know `health_passes` or `health_fails`.
- Balanced sites on Apache crashed `apache2ctl configtest` because of the `failonstatus` option; it is no longer written.

Verified on the two servers: adding a server (and refusing an unauthorized panel or a wrong fingerprint), installing a package on the second server from the first one's panel, revoking access, round robin, least busy and failover on Caddy, Nginx and Apache, and recovery after a backend goes away (a backend that returns is used again within about a minute).

## [0.18.0] - 2026-12-01

### Added
- Several servers, one panel ([docs/multi-server.md](docs/multi-server.md)). A relay (`josjis relay`, off by default, unprivileged, private addresses only) lets another server's panel reach this server's agent over mutual TLS 1.3 with pinned fingerprints; the agent still does all checks. New commands `relay-info` and `relay-authorize`, a Servers page, and a switch that makes every page act on the selected server.
- Balanced sites: a site of kind "Balance servers" shares traffic between two to eight servers (round robin, least busy or failover) with health checks and retry on Caddy, Nginx and Apache.
- Schema 8 (`servers`).

## [0.17.0] - 2026-12-01

### Added
- Docker (Components > Docker, then the Docker tab): start containers from a public image, and start, stop, restart, remove and read logs. Docker is the distribution's `docker.io` and is only installed when you click install. A container always gets fixed limits: published on 127.0.0.1 only, no volumes, no extra capabilities, no new privileges, memory and process caps, environment passed through standard input. Only containers the panel created (by label) can be touched. Everything needs an administrator and a fresh second factor.

## [0.16.0] - 2026-12-01

### Added
- File manager for PHP sites (Sites > protection page > Site files): browse, edit text files, upload small files, create, rename and delete, for administrators. Everything is confined to the site's public folder with `os.Root`, so a link planted by a hacked site cannot lead the root agent out of it (tested against relative, absolute and parent links). Reading, writing and deleting need a fresh second factor; with read-only code mode on, only uploads, cache and upgrade folders can change. Files are limited to 256 KB; the agent frame limit is now 512 KB to carry them.

## [0.15.0] - 2026-12-01

### Added
- Deploy on push from GitHub or GitLab ([docs/webhooks.md](docs/webhooks.md)). An administrator turns it on per site with a fresh second factor; the webhook can then only redeploy the repository, branch and folder that were fixed at that moment. Signatures are verified (HMAC-SHA256 for GitHub, constant-time token for GitLab), replays are ignored, failures all look like "not found", and deployments wait for the single task slot instead of being lost.

## [0.14.2] - 2026-12-01

Found by trying updates, hardening checks and the WordPress timer on a real Debian 13 server.

### Fixed
- The update download failed on a real server: its work folder was inside the agent's private state folder, which the unprivileged downloader cannot enter. It now works beside the site folders.
- The WordPress timer logged a PHP warning on every run because WordPress expects a host name; the timer now sets one.

## [0.14.1] - 2026-12-01

Found by a self-audit before going public.

### Fixed
- A panic inside an action (or inside the code that describes its target for the audit log) would have ended the root agent. It is now caught and answered as an ordinary failure.

### Added
- Tests that cover the whole program instead of one feature: every action is given hostile input and must refuse it with no side effects, the real route table is checked for guards, roles and CSRF, and new fuzz targets for the action parameters and webhook addresses. `govulncheck` reports nothing.
- `docs/threat-model.md`.

## [0.14.0] - 2026-12-01

### Added
- Webhook alerts (Settings > Notifications): a background task or scheduled backup fails, a site is isolated, an account is locked, or the disk passes 90 percent. One https address, stored encrypted, never shown again (only its host). The panel refuses addresses that point inside the machine or network (checked on the address actually dialled, redirects are never followed), and the same alert goes out at most once an hour.
- A `settings` table for small panel settings (schema 7).

## [0.13.0] - 2026-12-01

### Added
- WordPress scheduled tasks can run from a systemd timer every 5 minutes instead of on page loads (site protection page). The timer runs `wp-cron.php` as the site's own user inside the same limits as its PHP service, and WordPress's own trigger is switched off with a single marked line in `wp-config.php`. Turning it off, or removing the site, removes the timer and that line.

## [0.12.0] - 2026-12-01

### Added
- Updates page (Settings > Updates) and `josjis rollback`: check for a newer release, install it, and go back if needed. The download is verified against the release's SHA256SUMS, test-started in a sandbox and only then swapped in; the previous program is kept next to it. Only newer versions are accepted, and installing needs an administrator and a fresh second factor.
- A copy of the panel database is taken before an update. After a rollback to a program that cannot read the newer database, the copy is restored and the newer file is kept as `panel.db.newer`.
- After installing this version, run `sudo josjis setup` once so the agent may replace `/usr/local/bin/josjis`.

## [0.11.0] - 2026-12-01

### Added
- Security > Agent permissions: every action the root agent can run, with its minimum role, whether it needs a fresh second factor and what it does. A test fails if an action is added without a description, so the page cannot drift from the code.
- Security > Hardening: a read-only checklist (SSH root and password login, firewall, automatic updates, pending restart, backups, brute-force protection, WordPress code mode, HTTPS and second factor of the panel) with a plain explanation for each item. It never changes the server.

## [0.10.0] - 2026-12-01

### Added
- Account page: change your password (other sessions are signed out), replace recovery codes, see and end your own sessions.
- Administrators can create users (a one-time password, authenticator key and recovery codes are shown once), change roles, disable accounts and reset another user's sign-in. Changing a role or disabling signs the user out, a reset also revokes their API tokens, and the last active administrator is protected.
- Accounts created or reset by an administrator must choose their own password before anything else works.
- Sensitive account actions need a fresh authenticator code.

## [0.9.1] - 2026-12-01

Found by testing all of the above on a real Debian 13 server with Nginx, Apache and Caddy.

### Fixed
- Caddy sites did not get the rules that stop PHP running from uploads and serving dotfiles; Nginx and Apache already had them. All three now behave the same.
- WordPress could not be downloaded once site folders were closed, because the unprivileged downloader could no longer reach its work folder. Downloads and unpacking now happen beside the site and root moves the result in.
- A private PHP service could not start (its log target is not openable under systemd); it now logs through the journal.
- In read-only mode, a private PHP service could not read `wp-config.php`, because it did not carry the site's own group.
- The shared PHP-FPM refuses to run with no pool, so after the last PHP site was removed it failed and later sites could not be added. It is now stopped when the last pool goes and started again with the next one.
- The WordPress file check failed because the list of official checksums is larger than the runner's normal output limit; it is now read through a bounded stream.
- A PHP site's temp folder got the wrong group.
- Reports return empty lists instead of null.

## [0.9.0] - 2026-12-01

### Added
- Read-only code for WordPress sites: the code belongs to root, and the site can only write uploads and caches, so a hacked plugin cannot rewrite code or plant a webshell beside it. WordPress's own update screens are switched off while it is on; JosJis updates the core instead.
- WordPress core update: downloaded from wordpress.org, checked against the published checksum, unpacked with no network, content and configuration kept.
- Check WordPress files: compares the core with the checksums wordpress.org publishes for that exact version and lists changed, missing and unknown files and PHP planted in uploads.
- Check plugins against wordpress.org: outdated, current, or not listed there at all.
- Malware scan: a built-in scanner for common webshell patterns (nothing to install; it says a clean result is not proof). ClamAV is available only if you install it yourself from Components, and refuses to run on a server without about 1.2 GB of free memory.
- Take a site offline after a hack: its code stops, its network is cut, every file is kept; bring it back when it is clean.
- Change a WordPress site's database password and all keys and salts in one step, which also signs everyone out.
- Backups of a single website, and restore of a website or a database. A backup is read through completely before anything is touched, a website's current files are moved aside rather than deleted, and links in restored files are removed.
- Job results: reports from background tasks are returned to the page.

### Changed
- Operators may read the result of a background task (the reports above).

## [0.8.0] - 2026-12-01

### Added
- Containment between sites. A hacked site should not be able to reach the others:
  - Each site's folder is closed to every other site (`0750`, owned by the site's user, readable by the web server's group). Files are `0640`. A webshell in one site can no longer read another site, even through a shell command.
  - Each PHP site has its own temp and session folder, and PHP may only touch its own folder (`open_basedir` no longer includes the shared `/tmp`).
  - Shell functions (`exec`, `system`, `shell_exec`, `proc_open`, `popen` and similar) are blocked in PHP by default, with an option per site to allow them.
  - Optional private PHP service per site: its own sandboxed PHP-FPM that does not even see the other sites' folders, the panel's data or the backups. Costs some memory, so it is a choice per site.
  - Network limits per site, enforced on the user the site runs as: block outgoing mail (default), allow only web and DNS, or no limit. They need nftables, which you install yourself from Components; without it the setting is saved and the page says it is not enforced.
- A Protection page for each PHP site or app, and `POST /api/v1/sites/{domain}/options`.

### Changed
- WordPress files are written with `FS_CHMOD_DIR` 0750 and `FS_CHMOD_FILE` 0640.

## [0.7.0] - 2026-12-01

### Added
- Sites now work on Caddy, Nginx or Apache, not only Caddy. Each web server has its own driver: Nginx and Apache get one file per site (`josjis-<domain>.conf`), the configuration is checked before it is applied, and it is put back if the check or the reload fails. Files JosJis did not write are never touched. Apache runs with `.htaccess` ignored and the modules it needs enabled for you.
- PHP never runs from the uploads, cache, upgrade or tmp folders of a PHP site on any of the three servers, and dotfiles are never served.
- HTTPS for Nginx and Apache through certbot, which you install yourself from Components. You give a contact email and accept the Let's Encrypt agreement; renewal is automatic. Caddy keeps getting its certificates by itself.
- `GET/POST /api/v1/webserver`, `POST /api/v1/sites/{domain}/tls`, and an HTTPS button on sites that need it.

### Changed
- Adding a site now needs a web server to be installed. If more than one is installed you choose which one the panel uses; the choice is locked while sites exist.
- PHP sockets belong to the active web server's user.
- `josjis setup` also creates `/etc/nginx` and `/etc/apache2`, which the agent may write to.

## [0.6.2] - 2026-12-01

### Fixed
- The setup page showed nothing because the shared script assumed every page has a sign-out button; it now copes with pages that do not.
- The firewall page's Remove buttons were too small to see.

## [0.6.1] - 2026-12-01

### Fixed
- Found by testing on a real Debian 13 server: the agent could not list or create the folders it is allowed to use (`/etc/php`, `/etc/postgresql`, `/var/backups/josjis`, `/var/lib/josjis-agent`), which broke PHP sites, PostgreSQL tuning, backups and the backup key. Listing and creating an allowed folder is now permitted; removing or replacing one still is not.
- The package listing no longer fills the journal with warnings.

## [0.6.0] - 2026-12-01

### Added
- Encrypted backups of all websites and of each database the panel created: compressed, then sealed in 64 KiB chunks with XChaCha20-Poly1305. A backup that is cut short, reordered, extended or read with the wrong key fails. Verify, delete, keep-last-seven pruning, and a recovery key shown only to administrators with a fresh second factor.
- `josjis backup-decrypt` restores a backup's contents on any machine that has the key, without the panel or the agent.
- `--backup-daily HH:MM` for the panel makes backups every day (off by default).
- Firewall on nftables in its own `josjis` table, so other tables are untouched. SSH ports from `sshd_config` are always allowed. Every change is live at once, checked first, and undone automatically after 90 seconds unless you keep it, so a bad rule cannot lock you out. Confirmed rules load again at boot.
- Backups and Security pages; the Tasks tab became Backups.
- `GET/POST /api/v1/backups`, `/api/v1/firewall` and related routes.

### Fixed
- Backup list timestamps and a double slash in the app release check, both found by tests.

## [0.5.0] - 2026-12-01

### Added
- Apps: Go and Node.js applications run as systemd services, one system user per site, with a sandbox (read-only system, private temp, no capabilities, system call filter, memory cap from the tuning profile) and the site's environment variables loaded from `shared/.env`. A Go app runs the file `app` in the release; a Node.js app runs an entry file you name. There is no way to give a free-form command.
- Deploying to an app checks the release has its binary or entry file, switches the release, and restarts the service. Rollback restarts it too.
- `GET /api/v1/sites/{domain}/app` (status), `POST .../app/restart`, `GET .../app/logs` (administrators), and an App option when adding a website.

### Fixed
- Entry file names can no longer contain characters that would split a service command line.

## [0.4.0] - 2026-12-01

### Added
- PHP sites: each gets its own system user and its own PHP-FPM pool (`ondemand`, sized by the tuning profile, confined by `open_basedir`), served by Caddy over a private socket. The stock pool is switched off so no idle workers run.
- PHP-FPM as an installable component (with the extensions WordPress needs).
- One-click WordPress for PHP sites: downloaded from wordpress.org in a sandboxed unit, checked against the published checksum, unpacked with no network, given a MariaDB database and a `wp-config.php` with fresh salts, `DISALLOW_FILE_EDIT` and `FORCE_SSL_ADMIN`.
- `POST /api/v1/sites/{domain}/wordpress`, and a PHP option when adding a website.

## [0.3.0] - 2026-12-01

### Added
- Tuning profiles (tiny, small, medium, large) chosen from the server's RAM and CPU, with settings for MariaDB and PostgreSQL. The agent shows the plan, writes a managed drop-in, restarts the service, and restores the previous file if the restart fails. A file JosJis did not write is never overwritten.
- First-run setup page (`/setup`): pick a web server, runtimes and databases, see the memory budget for this server, and install and tune them in one go. The dashboard links to it while nothing is installed.
- `GET /api/v1/tuning` and `POST /api/v1/tuning/{component}/apply`.

### Changed
- `josjis setup` creates `/etc/mysql`, `/etc/postgresql` and `/etc/php`, which the agent may now write to.

## [0.2.1] - 2026-12-01

### Changed
- The units set `GOMEMLIMIT`, so panel and agent memory does not creep up during long sessions.
- `install.sh` accepts `JOSJIS_BASE` to install from a mirror or a local copy of a release; checksums are still required.

## [0.2.0] - 2026-12-01

### Added
- The panel shows its version under the logo once you are signed in, and `GET /api/v1/settings` reports it.
- A single `VERSION` file, a changelog check in the tests, and a release check that the tag matches the version.

### Changed
- CI runs only when started by hand, to save runner minutes.

## [0.1.0] - 2026-12-01

First tracked version. Everything built so far:

- Two-process design: unprivileged web panel and a root agent that only runs a fixed list of typed actions.
- Sign-in with argon2id, TOTP and recovery codes; sessions, CSRF protection, rate limiting, lockout; hash-chained audit logs.
- Dark web UI with self-hosted fonts and a strict CSP: sign in, dashboard, logs, settings, components, websites, deployments, environment variables, databases, API tokens.
- Install web servers, runtimes and databases from the distribution's repositories, with a fresh second factor.
- Websites on Caddy, static deploys from Git with rollback, PostgreSQL and MariaDB databases, encrypted environment variables, scoped API tokens.
- Installer (`install.sh`, `josjis setup`), hardened systemd units, release workflow with checksums and build provenance.
- Tested end to end on Debian 13 in a 512 MB VM.
