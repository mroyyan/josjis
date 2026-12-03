# Still to do

What is known and not done after 0.33.1. Each item says why it matters and what a fix looks like. Items that came out of the independent review of 0.33.0 are marked **review**; the accepted trade-offs of that review are in [the threat model](threat-model.md#known-trade-offs-reviewed-in-0330).

## Security

- **Backups and `wp.clone` read site trees as root, by path** (review). Same class of problem that `wp.push` had until 0.33.1: a site can swap a folder for a link while root copies it. Fix: read the tree as the site's own user in a sandboxed unit (as `siteTarArgv` does in `internal/actions/wppush.go`), or use the fd-based copier. Also look at `incident` restores and the quarantine copy.
- **One Redis for all sites** (review). A site with a Redis login can run `EVAL` (the WordPress plugin needs it) and freeze Redis for every site, and it can list the key names of other sites. Built as an opt-in (`redis.instance.*`: one sandboxed Redis service per site, see [site-performance.md](site-performance.md#a-redis-server-of-its-own-per-site-instances)); the shared Redis stays the default, with the watchdog. Left: the instances are unit-tested with fakes only (next item), and nothing makes the instance the default or moves existing sites by itself.
- **Per-site Redis instances on a real server**: not run yet. Check on Debian 13 and Ubuntu 24.04 with Redis 7 and 8: the unit starts under `ProtectSystem=strict`, `PrivateNetwork` and `SystemCallFilter=@system-service ~@privileged` (a denied call would show as the service failing at start); the plugin connects through `WP_REDIS_SCHEME=unix` from PHP-FPM with the pool's `open_basedir` (a unix socket outside the site's folder should not be subject to it; if it is, the socket has to move into the site's folder); `redis-cli` as the site's user reaches `/run/josjis-redis-<user>/redis.sock`; a stuck `EVAL` in one instance leaves the others and the shared Redis answering, and `redis.instance.unstick` frees it (SCRIPT KILL, then a restart). Also measure the real idle memory of an instance against the 8 MB the budget assumes.
- **Instances, backups and auto-heal**: a `wp-config.php` restored from before the switch points the site at the shared Redis (with a login that no longer exists there) until the switch is made again; auto-heal does not know the instance services, so a service an admin stopped stays stopped, and one that crashed is restarted by systemd's `Restart=on-failure` only. Copies (`wp.clone`) drop the instance's login lines like the shared ones.
- **Auto-heal restarts a service an administrator stopped on purpose** (review). Record a stop made from the panel and skip that service until it is started again, or add a maintenance flag per service; also skip while a component job runs.
- **`josjis apply`: a key left out of the file means "reset to the default"** (review). Today removing protection needs `--yes`, which is a guard, not a fix. Better: an absent `access`, `aliases` or `preset` means "do not touch" (pointers in the model), and an explicit `"access": {}` means "none".
- **Passwordless sign-in accepts synced passkeys** (review). Offer a setting that refuses credentials flagged as backed up for passwordless sign-in, and warn in the dialog that turns it on.
- **Public status page behind a CDN** (review). The rate limit keys on the last `X-Forwarded-For` entry, so behind two proxies everyone shares one bucket. Add a number of trusted proxy hops.
- A **passkey sign counter that is non-zero but does not rise** locks the key out for ever and counts towards the account lock (review). Warn or relax for synced credentials.

## Not tested on a real system yet

- **Site file sync and assisted failover** (0.35 work): everything ran against fake agents, fake file systems and fake probes, plus real tar archives and a real `os.Root` extraction in a temporary folder. Not run: a sync between two real servers (the real `systemd-run` sandboxed tar of a PHP site, a pack of hundreds of megabytes, a target with a full disk), a real `pgrepl.probe` against a stopped PostgreSQL, a fenced `pg_promote` on a real replica, the alert reaching a real webhook, and the two new cards in a real browser (they build and pass syntax checks only). Try: push a WordPress site with and without uploads to a second server, change one byte of the copy and sync again, stop PostgreSQL on a primary and read the verdict from the panel, then promote.

- **SFTP**: the clean-up after a half-failed removal only ran against fakes (the restart of the bind mounts after a restore is now verified, see below).
- **S3 through the panel itself.** The client was tested against a real S3 server (rclone), but the panel refuses loopback and private endpoints, so a full "back up and see it in the bucket" run needs a bucket on a public address (Backblaze B2 or Cloudflare R2 will do).
- **Apache and Caddy with the newest features** (SFTP, the filter on Apache with real traffic, staging push on a server that uses Caddy).
- **Staging copy and push of static, PHP and app sites** (docs/staging-generic-design.md): only run against fakes. To check on a real server: a PHP site with MariaDB and a Python app with PostgreSQL (copy, change on the copy, push files, environment and database, a forced failure, the undo with and without the database); PostgreSQL `DROP OWNED BY`, `SET ROLE` and a `--clean` restore especially; the maintenance page on Nginx, Apache and Caddy; the health check of an app; the sandboxed `tar` of a real PHP site.
- **Passkeys on a physical key or a phone.** The ceremony passed with Chrome's virtual authenticator only.

## Product

- **Staging, what is left** (docs/staging-generic-design.md): the **schema-only** push (step 5); a switch to turn `noindex` off on an unlinked copy; hide the Staging tab on WordPress sites (it refuses with a pointer to the WordPress tab); copy a live site's aliases, headers and rules (today only the password and `noindex` are set); the pre-push backups are not shown apart in the Backups page beyond a `pre_push` field of the API; the push confirms "Back up and push" only in the UI (the API takes a fresh code but no typed name).

- **Roadmap features, in the order to build them:**
  1. ~~Staging for every site kind~~ built (steps 1-4), see the item below.
  2. **Artifact mode for deploys.** The build runs in CI; the panel only receives the result through a narrow per-site upload key, and activation stays a human step. Designed in [artifact-deploy-design.md](artifact-deploy-design.md). Fits the app promotion in the staging design.
  3. **Per-branch preview.** Each branch gets its own address. Caddy only; builds on staging and deploy, so after 1 and 2. Designed in [artifact-deploy-design.md](artifact-deploy-design.md).
  4. ~~**Per-site Redis instances.**~~ built and checked on a real server; The only full fix for a site's endless Lua script (the watchdog only limits the damage, and cannot kill a script that already wrote data). Big and security-sensitive.
  5. ~~**Keeping data in sync between servers**~~ built (one-way file sync, assisted failover), only tested with fakes; and a database that is not a single point of failure (file sync, automatic failover). PostgreSQL primary and replica with a manual promote exists, see [replication.md](replication.md). Biggest and least needed for one person, so last.
- **Uptime "check this server directly"** is done (a site monitor can connect to this server on port 80/443 with the site name). Checked on the server: a name without DNS fails the normal way and passes the direct way in 3 ms.
- **The e2e scripts** (`tools/e2e`, `api` and `mobile`) ran against the Lightsail panel through the tunnel: 14/14 API checks and 29/29 pages at 375 px with no sideways scroll, including the new site tabs. The `passkey` and `dialogs` scripts and `e2e.yml` on GitHub have not run against a real server.
- **Site tabs** are grouped: Tasks, Performance, Processes, Activity and SFTP sit behind "More" (open by itself on one of those pages). Checked on the server at 1440 px; not yet at phone width.
- **The Access tab** no longer has two things with the same name: the user-agent filter is "Block known attack tools" (tile "Attack tools"). The path-based request filter ("Scanner paths") lives on the Protection tab, not on Access, so nothing needs moving.
- **Mobile**: the drawer, tiles and dialogs were checked at 375 px by script. Look at them on a real phone.
- **The first request after a PHP setting changes** can answer 502 for a moment while the pool reloads. Check that the reload is graceful.
- Light theme (the UI is dark only).

## Sync and failover, left for later

- **Restore from a sync copy** is manual (create the site there, copy the files from `current`). A one-click "use this copy" action that creates the site and unpacks into it would need the same checks as a backup restore, plus a decision about its database.
- **MariaDB replication** is not built; WordPress sites that use one are only covered by the file copy and the backups.
- **Hard and symbolic links** in a site are not copied by the sync (reported as skipped). Sites that depend on them (some frameworks link `storage`) need a per-site decision.
- **Sync is every N hours from the last attempt**, not at a chosen time of day; a failed run retries after 30 minutes. No bandwidth limit.
- **The failover watcher needs a vantage point that survives the primary.** Say so at setup time in the UI when the panel runs on the primary.

## Build and tooling

- **`node tools/fonts.mjs` and `livepages.mjs` fail now and then** with `design/build/fonts.css` missing when they are chained after `uibuild.mjs`; running them again works. Find out why (a race with the output folder being rewritten?) and make `make ui` one step.
- **The screenshot script** (`tools/` and the scratch scripts used for the README images) cannot sign in any more since the sign-in page changed for passkeys; keep a script in the repository that does, so the README images can be retaken.
- **MinIO no longer publishes container images**, so the S3 test instructions in `docs/` should name `rclone serve s3` instead. The opt-in test is `go test ./internal/s3 -run TestLiveS3` with the `JJ_S3_*` variables (see the comment in `internal/s3/s3_live_test.go`).
- Remove the leftover `.claude/worktrees` of the agents that built 0.33.

## Verified on a real server (Lightsail, Debian 13, 442 MB of RAM, 2026-12-03)

Kept here so it is not tested twice. Everything below ran against the public internet, with the release binaries, not a local VM.

- **Install from the release** (`install.sh`, `init-admin`, enable) on a server with 442 MB and no swap. The panel and the agent use 44 MB together; the profile is `tiny` by itself; swap was set up from the panel; nginx, PHP 8.4 and MariaDB were installed from the panel in 11 to 25 seconds each and the server kept 252 MB available.
- **Let's Encrypt (HTTP-01)** from the panel for a name under `sslip.io`: valid chain, TLS 1.3, HTTP/2, a 301 from HTTP, checked from outside with full verification.
- **Public status page** behind an nginx proxy that forwards only `/status` and `/status.json`: everything else answers 404, the page shows display names only, the rate limit holds, and a forged `X-Forwarded-For` does not get around it. The uptime monitor of kind "site" works with real DNS.
- **In-panel update** 0.33.0 to 0.33.1 and 0.32.0 to 0.33.1, with the audit chain intact and the site still answering.
- **Rollback after a migration**: the old program restores the copy of the database taken before the update, keeps the newer one as `panel.db.newer`, and the panel starts. Starting the old program on a database that was migrated earlier than the last snapshot fails with a clear message and a restart loop; that is safe (nothing is written) but it does not recover by itself.
- **Wildcard certificate through Cloudflare** (DNS-01, a token limited to one zone with `Zone: DNS: Edit`): `*.uji.pigo.my.id` and `uji.pigo.my.id` issued, chain valid, no `_acme-challenge` record left in DNS afterwards, and `certbot renew --dry-run` with the stored token succeeds.
- **SFTP on the public sshd**: login from the internet, locked in the site folder, no shell, password login off, other keys refused; after a **restore** the mount is restarted, so a new session sees the restored folder.

## Gaps found by that run

- **Publishing the status page is only documented for Caddy.** With nginx managed by Josjis there is no supported way to forward only `/status`; the test used a hand-edited server block and a systemd drop-in for `--allow-host`, which Josjis overwrites at the next change. Add a supported option (for example a "status page" host that Josjis itself renders with the two exact locations), or document an nginx example.
- **A downgrade that was not preceded by an update restart-loops the panel.** If someone puts an older program on a newer database by hand, the panel exits with "the database is newer than this program" and systemd restarts it for ever. Add a back-off or a `josjis rollback`-like repair command, and say what to do in the update docs.
- **Backups of the site take a name, not a site**: `POST /api/v1/backups` wants `{"scope":"site","name":"<domain>"}`. The error for a wrong field is only "invalid request"; name the field.
- **Empty lists** (Sites, Databases, Docker) wrote their message and then `paginate` erased it, and the card stretched over the whole screen. They now show a centred message with the next step (fixed after 0.33.1; Sites on a fresh install was one of them). The other lists already handled it.
- **Auto-heal pause** (build with the stage-0/1 fixes): paused nginx stayed stopped for 150 s, and after resume the next tick started it again.
- **Backups as the site user**: `scope: sites` and `scope: site` run in the sandboxed unit; a root-only file or folder in the site is refused with a clear error and the file name in the agent log. Found on the way: a site made by an older build had `tmp` owned by root, so its backup failed after the upgrade until `tmp` was chowned. New sites get the right owner. Backup, clone and move now hand `tmp` back to the site user first; checked on the server by making it root-owned again.
- **Redis watchdog on real Redis 8**: with a stuck `EVAL`, `PING` answers BUSY, `AUTH` still works, and `redis.unstick` (as `scheduler`) killed the script within 38 s and wrote an audit entry.
- **Per-site Redis instance on a real server** (Redis 8.0.2, 442 MB, WordPress): switching on starts a sandboxed service with a unix socket; the site's PHP (PHP-FPM pool, `open_basedir` on) reaches it and WordPress writes its cache there (42 keys after a page load); a stuck `EVAL` is killed in 19 s; switching back restores `wp-config.php`, removes the service and the site uses the shared Redis again. This settles the `open_basedir` and sandbox worries listed for the feature. Not yet run: a crash and restart of the instance, memory pressure, removal of the Redis component while instances exist.
- **Staging of a PHP site with a MariaDB database, on a real server**: `site.stage` made a protected copy (new database, own password, files, three environment variables); `site.push` with files and "replace everything" took the pre-push backups (marked) and put the staging files and rows on live; `site.push.undo` with the database brought back the old files and the old rows, after a safety backup. Found on the way: the backup of a PHP or app site read as the site's own user failed on `shared/` (root-owned, holds the panel's environment file), which also stopped the push before it changed anything; `shared/` is now left out of those archives (the panel keeps the variables and writes the file again). Not run on a real server: PostgreSQL, apps (go/node/python), the maintenance page on all three web servers.
- **Staging of a static site, on a real server**: copy (protected, noindex), push of files (a new release becomes `current`, backup taken first) and undo (`current` back to the old release); live showed v1, then v2, then v1 again.
- **`josjis apply` with absent keys**, through the CLI against the server: a file with only `domain` and `kind` for a PHP site that has other settings gives "Nothing to do", and the plan lists what was left untouched. **Synced-passkey policy** switches on and off through the API and shows in the passkey list; **`--trusted-proxy-hops`** refuses 0, 11 and text with a clear message on the server's own binary.
