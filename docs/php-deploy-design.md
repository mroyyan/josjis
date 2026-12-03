# Deploying PHP sites from CI (design)

Status: **phase 1 built**, tested on a real server with Nginx only (2026-12-03; see [As built: phase 1](#as-built-phase-1) at the end). **Phase 2 built, unit-tested only** (2026-12-03; see [As built: phase 2](#as-built-phase-2)). Phase 3 is not built. The open questions were answered with the recommended answers. Written against 0.36.0. It covers Laravel, Symfony, plain PHP and the custom themes and plugins of a WordPress site, deployed by **artifact mode** (a `.tar.gz` built in CI, offered with an artifact key, activated by an administrator with a fresh code) and by **Deploy from Git** (a branch with `vendor/` committed). The roadmap item is "PHP sites in Deploy from Git and in artifact mode" ([roadmap.md](roadmap.md)).

The rule this design keeps: **nothing from a repository or a build is executed on the server as part of a deploy, and every pin is verified.** (Phase 2 makes the wording exact: a deploy never runs a command, a webhook never does; an administrator with a fresh code can run one of a few fixed framework commands as the site, as a separate audited step.) Composer, npm and asset builds run in CI. Running a framework's own command on the server (migrations) is a real need; it is designed below as a **separate, explicit action**, not as a step of the deploy, so the rule stays literally true and the exception is visible and audited on its own.

## Where things stand today

What the code does now, and why PHP is refused:

- **Releases exist for static sites and apps only.** `deploy.run` (`runDeployKey`, `internal/actions/deploy.go`) and `artifact.activate` (`artifactRelease`, `internal/actions/artifact.go`) both start with `deployableSite`, which accepts `kind` `static` or `app` and answers "deployments are for static sites and apps the panel manages" for anything else. A release is `/var/www/<domain>/releases/<YYYYMMDD-HHMMSS>/`, root-owned and made world-readable by `releaseModes` (`apps.go`: `u=rwX,go=rX`, execute bits kept); `current` is a relative link `releases/<id>[/<dir>]` written atomically (`strictSymlink`: a temporary link renamed over); `pruneReleases` keeps five plus the live one; `deploy.rollback` points `current` back.
- **A PHP site has a single tree.** `preparePHPSite` (`php.go`) makes `/var/www/<domain>/public` (the site user's, group the web server, 0750/0640), `tmp/` (0700) and locks the site root to `<site user>:<web group>` 0750. The web root is `phpDocRoot` (`perf.go`): `public/`, or `public/public` with the Laravel preset. The PHP-FPM pool (`phpSettings`) has `open_basedir = /var/www/<domain>/`, temp and sessions in `tmp/`, `disable_functions` with the exec family plus `symlink` and `link` (unless `allow_exec`), `security.limit_extensions = .php`. With `isolation: service` the site has its own sandboxed FPM unit (`serviceUnit`) that sees only its own folder under `/var/www`.
- **Things that assume `public/`.** The file manager (`fmDir`), SFTP (lands in `/site/public`), processes (`procExec`: `php /var/www/<d>/public/<script>`, `WorkingDirectory=public`), scheduled tasks (`cronjobs.go`), read-only code mode (`applyCodeMode`, WordPress only), every WordPress action (`wordPressSite` looks for `public/wp-config.php`), one-click installs, staging (`stageCopyFiles`, `stagePush.stageFiles`/`swap`), backups (`streamSiteTree`, which leaves `shared/` out), incident handling, Redis and the hardening checks: 22 files in `internal/actions` build a path with `/public`.
- **PHP already has one safe tree swap.** `site.push` of a PHP staging copy (`stagepush.go`) reads the staging `public/` with `tar` as the site's own user in a sandbox (`siteTarArgv`), unpacks it as root into the root-only `/var/www/.push-<live>`, strips links, copies the live `keep` paths across, hands the tree to the site user and swaps it in with two renames under the 503 maintenance page, keeping the old tree for undo. That is the model for a "deploy into `public/`" option below.
- **Links.** Releases have their links removed (`StripSymlinks`), archives with any link are refused outright (`ScanArtifact`), PHP cannot make links (`symlink`, `link` disabled), SFTP refuses them (`-P symlink,hardlink`), and every root operation under `/var/www` goes through descriptors and never follows a link (`safetree.go`; [threat model](threat-model.md#root-inside-a-sites-folder)).
- **Laravel today** is "build elsewhere, upload by SFTP or the file manager, unpack, write `.env` by hand, wrap `artisan` in a `.php` file for tasks and processes" ([apps-and-processes.md](apps-and-processes.md#laravel-decision-guidance-not-a-one-click-install)). It works, but nothing is atomic, there is no rollback and nothing checks the result.

## 1. The layout decision

Three ways to give a PHP site atomic deploys.

| | A. Every PHP site moves to `releases/` + `current` | B. Deploy into the existing `public/` with a swap | C. Releases as an opt-in per site (new or empty sites first) |
|---|---|---|---|
| Switch | Atomic (see "Web root" below) | Two renames, like `site.push`; atomic per rename but not for files kept from live | Same as A |
| Rollback | Instant: the previous release is still on disk | One previous tree kept aside (as `.push-prev-*`); the kept paths must be moved back too | Same as A |
| Persistent data (`storage/`, uploads, `.env`) | Lives outside the release, linked in | Copied or moved from the live tree into the new one at every deploy: O(size) for a copy and racy (a write between copy and swap is lost), or moved under the maintenance page (seconds of 503 at every deploy) | Same as A |
| OPcache | New paths for every release, so no stale code (below) | Same paths, new content: stale until `revalidate_freq` (2 s by default) and **never noticed** if a file keeps its mtime; needs a PHP-FPM reload, which on the shared pool reloads every site of that PHP version | Same as A |
| `open_basedir` | Unchanged (`/var/www/<domain>/` covers `releases/` and the data folder) | Unchanged | Unchanged |
| Laravel web root | `releases/<id>/public` | `public/public`, as today | Same as A |
| WordPress | Fights WordPress's own updater, plugin installer and `wordpress.update`, all of which write into the code | Natural for one theme or plugin folder | WordPress sites are not offered it |
| Blast radius | Every feature that assumes `public/` changes for every PHP site at once, and every existing site needs a migration | None: the layout does not change | Only sites that opted in; every feature checks the mode and either supports it or refuses with a clear message |

**Decision (recommended): C, with B kept for one narrow case.**

- **C for applications** (Laravel, Symfony, plain PHP and front-controller sites): a PHP site can be put in **release mode**. In phase 1 that is only allowed when the site is new or still holds only the placeholder `index.php` (`preparePHPSite` writes it), so nothing has to be migrated. Converting a site that already holds an app is a later, separate action (below), because it is the risky part.
- **B only for WordPress custom code**: a build that holds exactly one folder under `wp-content/themes/` or `wp-content/plugins/` is swapped into the live tree with two renames. WordPress core and third-party plugins stay WordPress's business (its updater, `wordpress.update`, WP-CLI). This is phase 3.
- **A is rejected**: it would change how every existing PHP and WordPress site is laid out in one release, with a migration of live data on servers nobody here can look at.

### The web root: name the release, do not follow `current`

Static sites and apps are served through `current` (`nginxStaticBody`: `root /var/www/<d>/current`). For PHP that is not good enough:

- PHP-FPM caches `realpath()` results for `realpath_cache_ttl` (120 s by default). After `current` moves, workers keep resolving `current/...` to the old release for up to two minutes, and includes resolved through `__DIR__` follow.
- OPcache, with its default `revalidate_path=0`, looks up the main script by the path the web server sent, so `.../current/public/index.php` can keep returning the old compiled script.
- Nginx can work around it with `$realpath_root` in `SCRIPT_FILENAME` and `DOCUMENT_ROOT`; Caddy has a `resolve_root_symlink` option of `php_fastcgi` (to be checked against the Caddy version the distributions ship); **Apache's `proxy_fcgi` has no equivalent**, so the third web server would need a PHP-FPM reload, which on the shared pool restarts PHP for every site of that version.

**Decision: the web server configuration names the release itself.** A PHP site in release mode gets a `Release` field in its record, and `phpDocRoot` returns `/var/www/<d>/releases/<id>/<web dir>`. The switch is `stageApply(ctx, env, domain, func(s *Site) { s.Release = id })` (`stage.go`), which already re-renders the configuration of the active web server, validates it, reloads it and puts the old record back if the reload fails. All three web servers reload gracefully; requests in flight finish on the old release, which is still on disk.

Consequences:

- **The first request after the switch cannot run stale code.** `SCRIPT_FILENAME` is a path OPcache has never seen, so the script is compiled from the new file; `__DIR__` is the real release path, so Composer's autoloader (its paths are relative to `vendor/composer/`), the framework's includes and the views all resolve inside the new release. No PHP-FPM reload is needed, so the switch never touches other sites.
- **OPcache memory.** Compiled scripts of old releases stay in the shared memory until it fills, when OPcache resets itself (for every pool of that PHP master, on the shared pool). That is a short slowdown, not wrong code. A site with `isolation: service` could reload its own FPM after a switch to free it; not done by default (open question 10).
- **`current` stays**, written after the web server switched, for the command line: processes, scheduled tasks and release commands use `/var/www/<d>/current/...` and resolve it when they start (each is a new process, so the realpath cache does not apply).
- **The web dir** is a closed choice: `public` (Laravel, Symfony, most frameworks; forced by the Laravel preset) or the release root (plain PHP). With the release root as web dir, everything in the release is reachable except dotfiles; the panel says so when that is chosen and the release holds `vendor/` or `composer.json`.
- If the agent dies between the web server switch and the `current` link, the two disagree until the next deploy or rollback. The site record is the truth; `deploy.list` reports `live` from the record for PHP sites and flags a `current` that differs, and the next deploy or rollback writes both.

### Converting an existing PHP site (later, opt-in)

The risky part, so it is a separate action (`site.releases.convert`, administrator, fresh code), not part of phase 1:

1. A site backup, marked `pre-push` (kept a week; the mechanism `site.push` uses).
2. The administrator names the persistent paths (the closed list below plus up to five of their own). The agent refuses if one does not exist in `public/`.
3. The code is copied as the site's own user (`siteTarArgv`, the persistent paths excluded) into a root-only folder, links stripped, modes set, and checked like a release. The live site keeps serving meanwhile.
4. Maintenance page on. Each persistent path is **renamed** (not copied) from `public/<path>` to `data/<path>`: same file system, instant, nothing written meanwhile is lost because the 503 page is up. The links are made, the release becomes live (`stageApply`), the health check runs (with the maintenance page off for the check).
5. `public/` minus the moved paths is renamed to `/var/www/.pre-releases-<domain>` (root-only) and kept until the administrator removes it. Undo renames the paths back, restores `public/`, and clears release mode.

What makes it risky, plainly: a path the administrator forgot (a custom upload folder) stays in the old tree and the new release cannot write there; the health check catches it only if the home page touches it. The guided alternative stays available: make a new site in release mode, deploy, copy the data, then move the domain.

## 2. Persistent paths and links

### Where persistent data lives

`shared/` is taken: it holds the panel's environment file (`env.apply` writes `shared/.env`, root, 0600) and backups of PHP and app sites leave it out on purpose (`streamSiteTree`). Persistent PHP data therefore lives in **`/var/www/<domain>/data/`**, owned by the site user (0750, group the web server), the same name apps already use for their one writable folder. It is part of the site backup.

### What is linked: a closed list

Each release-mode site records a list of **persistent paths**: relative paths that, in every release, are links into `data/`. The vocabulary:

| Preset | Default persistent paths | Notes |
|---|---|---|
| Laravel | `storage` (folder), `.env` (file) | The agent creates Laravel's skeleton in `data/storage` once (`app/public`, `framework/cache/data`, `framework/sessions`, `framework/views`, `logs`). `public/storage` (what `artisan storage:link` makes) is a link the agent makes too, to `data/storage/app/public`. |
| Front controller (Symfony) | `var/log` (folder), `var/sessions` (folder), `.env.local` (file) | `var/cache` is **not** shared: it belongs to one release (see "Writable inside the release"). |
| Plain PHP | none | The administrator adds what the app needs. |
| Any | up to five more, chosen by the administrator | Same rules as `site.push`'s `keep` (`keepPathRe`: letters, digits, `. _ - /`, no leading dot except the named dotfiles above, no `..`, no trailing slash). |

The list is stored on the site and copied into each release's record (`ReleaseMeta` gains `links`), so a rollback to an older release keeps the links that release was made with.

### Why links, and why they do not reopen the link attacks

The safe-tree work exists because **the site** can plant links where **root** later walks. The links here are different in who makes them and where they live:

- **Root makes them, in a folder only root can write.** After the release is unpacked and checked, the agent creates each link with `symlinkat` inside the release folder, which is root-owned (`releaseModes`). The target text is fixed by the agent: `../../data/<path>` with the depth computed from the path, never taken from the archive, the repository or a client. The site user cannot change or replace a link in a root-owned folder.
- **Root never follows them.** Every later root operation on a release is one that already refuses or ignores links: `SetTree` changes a link's owner and never follows it, `StripSymlinks` is not run on a release after the links are made (it is run before), `removeAt`/`pruneReleases` unlink, `digestTree` walks under `os.Root`. A test walks every agent path that touches a release with a hostile `data/` (a `data/storage` replaced by a link to `/etc`) and checks that nothing is read or written outside the site.
- **What does follow them, and is it new?** PHP running as the site user (bound by `open_basedir`, which checks the resolved path, and in a private service by the mount namespace) and the web server for static files under the web root (`public/storage` for Laravel). If the site replaces `data/storage/app/public` with a link elsewhere, the web server would follow it. That is **not new**: a site that has `allow_exec` can already plant such a link in `public/` today, and one without it cannot make links at all (PHP's `symlink` is disabled, SFTP refuses links, the file manager has no way to). Two small hardenings come with release mode: the agent `lchown`s its links to the site user so Apache's `SymLinksIfOwnerMatch` (already on for PHP sites) accepts them and still refuses a link the site's code planted to a file it does not own; and Nginx gets `disable_symlinks if_not_owner` for release-mode sites (checked on a real server on 2026-12-03: it serves the agent's links and refuses a link the site's user planted to a root-owned file or folder).

### Alternatives that were looked at

- **Bind mounts** (systemd `BindPaths=data/storage:releases/<id>/storage`). Only a private PHP service has its own mount namespace; the shared pool, the web server and SFTP see the global table, so a mount per release would be global mount units to create and remove at every deploy. Worse, a bind mount **follows a link in its source** (the reason SFTP binds the site root and not `public`, see [sftp-design.md](sftp-design.md)): a site that swaps `data/storage` for a link to `/etc/...` would get root to mount that into its own tree. Rejected.
- **Copying** the persistent data into each release: the cost and the race of option B, at every deploy. Rejected.
- **Pointing the framework at the data folder by configuration** (Laravel's `APP_*_CACHE` variables, Symfony's `APP_CACHE_DIR`/`APP_LOG_DIR`, a storage path from the environment): it avoids links, but the values must reach PHP-FPM as `env[...]` lines in the pool, and a value that changes per release means a pool reload per deploy (all sites on the shared pool). It also only covers what the framework lets you move; `.env` itself cannot be moved that way. Kept as a possible refinement for `var/cache`, not the base mechanism.

### Writable inside the release

Some frameworks write into their code tree at run time: Symfony's `var/cache` (the compiled container, keyed to the project folder, so it cannot be shared across releases) and Laravel's `bootstrap/cache` (written only when `packages.php`/`services.php` are missing or out of date, and by `config:cache`). A closed list per preset (`bootstrap/cache` for Laravel, `var/cache` for front controller; nothing else) names folders that the agent creates in the release and gives to the site user **as empty folders or with the archive's files in them**, after the rest of the release is root's. Plainly: what PHP writes there is PHP that the framework includes, so the site can change code in those folders. That is what the frameworks require, and it is narrower than a PHP site today, where the site can change all of its code.

## 3. What a build may contain

The archive rules of artifact mode stay as they are (`ScanArtifact`: no absolute names, `..`, backslashes, links, devices or pipes, no duplicates, 100,000 files and 2 GiB unpacked at most, gzip bombs stopped while reading; then `readSyncTar` under `os.Root`, a tree hash check, `releaseModes`). A Laravel `--no-dev` build is typically 5,000 to 15,000 files and 30 to 80 MB, well inside the limits. PHP adds:

- **Refused** (the whole build, with the name in the message, so CI is fixed rather than surprised):
  - anything at or under a persistent path of the site (`storage/`, `.env`, `var/log/`, ...): that is the site's data; the release links it. CI excludes it (`tar --exclude=./storage --exclude=./.env`);
  - `.git/` at any depth (artifact mode; a Git deploy already deletes the top `.git`);
  - for the WordPress folder deploy: anything outside the one `wp-content/themes/<slug>/` or `wp-content/plugins/<slug>/` folder, and a `wp-config.php` anywhere.
- **Allowed**: PHP files (they are the point), `vendor/`, built assets, `.htaccess` (ignored: `AllowOverride None`), `.user.ini` (PHP-FPM reads it, but it cannot touch `php_admin_value` settings, so `open_basedir`, `disable_functions` and the temp folders stay as Josjis writes them), `.phar` files (served as files at most; only `.php` runs).
- **Execute bits are dropped** in PHP releases (`releaseModes` without `KeepExec`): PHP-FPM needs none, `artisan` and `bin/console` are run as `php artisan`, and a compiled program in a release then needs a deliberate `chmod` by code that is allowed to run commands.
- **Not checked**: what the PHP does. As for an app, activating a build is the human decision ([threat model](threat-model.md#known-trade-offs-reviewed-in-0330), "A hostile build that is activated").

A Git deploy of a PHP site applies the same rules to the downloaded tree (after `releaseOwnedByRoot` and `StripSymlinks`), refusing the release rather than the archive.

## 4. Activation, and what does not run

### The steps of a PHP release (artifact or Git)

The shared core (`artifactRelease` and `runDeployKey` both end in it, the way both end in `checkAppRelease` and `startOrPutBack` for apps):

1. Checks: the site is a PHP site in release mode, not isolated, not in maintenance by a push, its PHP version installed. Git deploy: Git installed, as today.
2. The release folder is filled: artifact (copy-hash-scan-unpack, as today) or Git (clone as `nobody` into a folder beside the sites, since `nobody` cannot reach the site's 0750 folder; given to root, `.git` removed, links stripped, then moved into `releases/`).
3. PHP checks: no member under a persistent path, no `.git`; the web dir exists; for the Laravel preset, `public/index.php`, `artisan` and `vendor/autoload.php` exist (a build without `vendor/` is the most common mistake and is refused with "the release has no vendor/autoload.php: run composer install in CI"); for front controller, `public/index.php`.
4. `releaseModes` without execute bits; the persistent links made and `lchown`ed; the writable-in-release folders given to the site user; the release record written with `links`, `artifact` or `repo`/`ref`.
5. Switch: `stageApply` sets `Release` (web server re-rendered, validated, reloaded, or nothing changes); then `current` is written.
6. After the switch: the page cache is emptied (`purgeCache`, as `site.push` does: pages cached from the old release name asset files the new one may not have); enabled processes are restarted (`restartProcs`); the health check (section 7) runs and, on failure, everything from step 5 is put back.
7. `pruneReleases` (five kept plus the live one; open question 9).

### What does not run on the server

No `composer install`, no `npm`, no asset build, no `artisan` or `bin/console`, no `php` at all as part of `artifact.activate` or `deploy.run`. Composer's own scripts (`post-autoload-dump` runs `package:discover`, which loads every package) run in CI, where `composer.lock` is reviewed, as [apps-and-processes.md](apps-and-processes.md#laravel-decision-guidance-not-a-one-click-install) already argues.

### Release commands (migrations and caches): a separate action

Laravel and Symfony sites need migrations, and Laravel runs noticeably faster with a cached configuration that must be built with the server's paths and environment. Building `config:cache` in CI is wrong (it bakes the CI runner's paths and whatever secrets CI had into `bootstrap/cache/config.php`), so the honest answer is either "not at all" or "on the server, as the site".

**Design (recommended, phase 2):** two pieces, neither of them part of a deploy.

- **A prepared release.** `artifact.activate` and `deploy.run` get `switch: false`: steps 1 to 4 run, the release is recorded as `prepared`, nothing is switched. `release.switch` (administrator, fresh code) does steps 5 to 7 on a prepared release.
- **`release.run`** (administrator, fresh code, a background job, its own entry in the permission review) runs **one command from a closed list** on a prepared or live release:

  | Preset | Commands |
  |---|---|
  | Laravel | `migrate` (`php artisan migrate --force`), `config-cache` (`config:cache`), `route-cache` (`route:cache`), `view-cache` (`view:cache`), `event-cache` (`event:cache`), `optimize-clear` (`optimize:clear`) |
  | Front controller (Symfony) | `doctrine-migrate` (`php bin/console doctrine:migrations:migrate --no-interaction --allow-no-migration`), `cache-warmup` (`cache:warmup`) |
  | Plain, WordPress | none |

  The id is the only parameter besides the domain and the release; the argument vector is a constant in the agent. It runs with the site's PHP CLI (`phpCLIFor`), as the site user, in a throwaway unit with the sandbox of the site's processes (`procService`: no privileges, read-only system, only the site's folder visible, panel and agent data hidden, `SocketBindDeny=any`, the site's outgoing-network policy), with the release folder **read-only** except its writable-in-release folders, `data/` and `tmp/` writable, the working directory the release itself (so the framework's base path is the real release path, the one the web server will use), `MemoryMax=512M`, `RuntimeMaxSec=600`. Its output (last 8 KiB, printable characters only) goes into the job's result for the administrator; it is not written to the audit log (it can carry SQL and paths). After it, root walks the release again (`SetTree`, `StripSymlinks` on the writable folders) so nothing but regular files and folders is left in them.
- **`migrate` and `doctrine-migrate` need a database named for a backup.** The panel cannot know which database a generic PHP site uses (only WordPress says so), so the administrator picks one of the panel's databases; an encrypted backup of it, marked `pre-push`, is taken first, and the command is refused if it cannot be. The job's result names the backup.
- **The UI chains them**: "Activate" on a waiting build offers ticks for the preset's commands; with any ticked, the dialog runs prepare, the commands in a fixed order (migrations first, then caches) and the switch, with one fresh code (the five-minute window covers the sequence; a sequence that outlasts it asks again). A failed command stops before the switch: the live site is untouched, **except for what a failed migration already did to the database** (MariaDB DDL is not transactional; PostgreSQL migrations usually are, per migration).
- **Never automatic.** A webhook deploy (`deploy.auto`, operator level, no fresh code) of a PHP site deploys and switches without any command, as for apps; a site that cannot run without its migrations should not have deploy-on-push. Nothing stores "run migrate on every deploy".

**The trade-off, plainly.** `release.run` executes the uploaded code. What is **not** new: the site runs that same code, as the same user, with the same files, database credentials and network policy, on every request; the sandbox is the one its processes and scheduled tasks already have. What **is** new:

1. It runs before any visitor has reached the release, at a moment the agent chooses, and the agent waits for it (bounded by the unit's time limit and the job's timeout).
2. It runs in PHP's command line, which does not read the pool's `php_admin_value` lines, so `disable_functions` does not apply and `exec()` works. The systemd sandbox is the wall, as for every scheduled task and process today.
3. A migration can destroy data, and no rollback of the code undoes it. The backup before it is the only way back.
4. The project's rule changes from "nothing from a build ever runs on the server" to "nothing runs as part of a deploy; an administrator can run one of a few fixed framework commands as the site, with a fresh code, and it is audited as such". The docs and the permission page must say exactly that.

**The alternative, if that rule must stay absolute** (open question 2): leave `release.run` out, and document what already works: a scheduled task or process on a small wrapper file (`bin/migrate.php`) that the site's own code provides, run by hand from the Tasks tab after a deploy. It is the same code as the site, as the same user, with no backup and no order guarantee relative to the switch. Release commands are the same capability with a backup, a fixed list and an order.

## 5. How release mode meets the rest of the panel

- **Read-only code.** A release is root's and read-only to the site, so release mode **is** read-only code, without the WordPress-specific `site.codemode` (which refuses non-WordPress sites already). What the site can write: `data/`, `tmp/` and the writable-in-release folders. The caveat that already applies to read-only mode applies here too, and is the same weakness: the site owns `/var/www/<domain>`, so its code can rename `releases/` aside and put a folder of its own under that name, which the web server would then serve ([threat model](threat-model.md#root-inside-a-sites-folder), "The site's folder stays the site's"). Closing it means moving releases out of the site-owned folder (open question 12).
- **File manager.** Its root for a release-mode site becomes the site folder, with `releases/` and `current` listed but read-only (every write under them refused with "code comes from deploys") and `data/` writable. `.env` is edited there (`data/.env`).
- **SFTP.** Accounts land in `data/` instead of `public/` (the mount is the site root already, so only the start folder of `internal-sftp -d` changes). Code cannot be changed over SFTP: the release is root's.
- **Page cache.** Emptied after every switch and rollback (`purgeCache`).
- **Processes (queue workers).** In release mode a process runs `php /var/www/<d>/current/<script>` with `WorkingDirectory=/var/www/<d>/current`; the script may also be exactly `artisan` (Laravel) or `bin/console` (Symfony), with the existing argument rules (`queue:work`, `messenger:consume` pass `jobArgRe`). Every enabled process is restarted after a switch and a rollback (`restartProcs`, as `site.push` does for apps), and the names of those that did not restart are in the result. A restart sends SIGTERM: Laravel's worker finishes its current job if PHP's `pcntl` is available in the CLI (it is in Debian's `php-cli`), and systemd kills it after `TimeoutStopSec=30s`; longer jobs are cut and retried by the queue.
- **Scheduled tasks.** Same path change (`current/<script>`, `artisan schedule:run`); each run is a new process, so it picks the new release by itself. A task already running at the switch finishes on the old release.
- **Backups.** A site backup of a release-mode site keeps the live release, `data/` and `tmp/` and leaves out the other releases (`--exclude=./releases/<id>` for each one, the five kept releases being up to five times the size of `vendor/`). **Restore has to make the links again**: root's restore strips links, so after a restore the agent re-creates each release's links from its record. Without that a restored Laravel site has no `storage`.
- **Staging, previews, site sync, transfer.** Phase 3. Until then each refuses a release-mode PHP site with a message naming the feature; `site.stage` would copy the live release like an app's plus `data/` as the site user, which also brings the live `.env` (and its database password) along, which the copy's existing password check would then refuse.
- **WordPress features, one-click installs, Redis object cache.** Refused on a release-mode site (they look for `public/wp-config.php`).
- **Maintenance page.** Not used by a deploy (the switch is a reload). The release-command dialog offers it during migrations.

## 6. Rollback

`deploy.rollback` for a release-mode PHP site: refuses a release that was only prepared and never live (its commands may not have run), then the same switch as a deploy (record, web server reload, `current`), page cache emptied, processes restarted, and (unlike today's rollback, which must finish in 15 seconds) the health check, with the result reported but nothing put back: a rollback is already the way back.

**The database is not rolled back.** Code goes back; the schema and the rows stay as the newer code and its migrations left them. If the older code cannot work with the newer schema, the way back is the backup taken before `migrate` (a `backup.restore` of that database, destructive, its own decision). The Deployments tab says this next to Rollback whenever a migration ran after the release being rolled back to. The panel recommends migrations that both versions can run on (add a column first, remove it in a later release), as the staging design does.

## 7. The check after the switch

**Phase 1: an HTTP check through the web server.** As for apps (`appHealthy`), a throwaway unprivileged unit runs `curl` (if installed) against the site itself: `https://<domain><path>` with `--resolve <domain>:443:127.0.0.1 --insecure` (or `http://` on port 80 for a site without a certificate yet), no redirects followed, 5 s per try, up to five tries two seconds apart. A status of **500 or more on every try, or no answer**, puts the previous release back (record, reload, `current`, processes) and removes the new one; the error says "the site answered 500 on the new release; the previous release was put back". `<path>` is `/` by default; the site may set a health path (`^/[A-Za-z0-9._/-]{0,100}$`; Laravel 11 and later answer `/up`).

What it cannot see, said in the result: a site behind password protection answers 401, a forced redirect 301, an address rule 403, all before PHP runs. Those count as passing (they are not errors), and the result says `"reached_php": "unknown", "status": 401`; the UI shows "the check did not reach your code". A Laravel error page with `APP_DEBUG=false` is a 500, so the common failures (a missing class, a bad `.env`, an unwritable `storage`) are caught.

**Phase 2: a check before the switch, straight to PHP-FPM.** The agent speaks FastCGI to the site's pool socket (root can connect to the `0660` socket) and sends one `GET <path>` with `SCRIPT_FILENAME` set to the **new** release's `index.php`, `HTTP_HOST` the domain and `HTTPS=on`, then reads only the status (a bounded read, the body discarded; the parser fuzzed, because the answer comes from the site's code). This tests the release before any visitor sees it, regardless of the site's access rules, and warms OPcache for the new paths. It is new code in the root agent that parses what a site's code writes, which is why it is not in phase 1.

Neither check proves the app works; they catch a release that cannot boot.

## 8. CLI, API, UI and a CI example

**Agent and records.**

- `Site` gains `Releases bool` (`releases`), `Release string` (`release`, the live release id), `WebDir string` (`web_dir`: `""` or `public`), `Links []string` (`links`), `HealthPath string` (shared with balance sites' `health_path`, which already exists). Validated with the other site fields: `Release` must match `releaseIDRe` and exist; `Links` the closed vocabulary plus `keepPathRe`.
- `ReleaseMeta` gains `links`, `prepared` and, after `release.run`, `commands` (ids and times).
- New actions: `site.releases` (turn release mode on for an empty PHP site, set web dir, links and health path; administrator, fresh code), and in phase 2 `release.switch`, `release.run`; in phase 3 `site.releases.convert` and `wp.folder.activate`. `deployableSite` accepts a PHP site in release mode. Each new action gets its `permissionDocs` text.

**API.** Existing routes stay; `POST /sites/{domain}/artifacts/{sha256}/activate` and `POST /sites/{domain}/deploy` accept `{"switch": false}` (phase 2). New: `POST /sites/{domain}/releases` (release mode settings), `POST /sites/{domain}/releases/{id}/switch`, `POST /sites/{domain}/releases/{id}/run` with `{"command": "migrate", "backup_database": {"engine": "mariadb", "name": "shop"}}`. All administrator with a fresh code, never an API token, never an artifact key. Artifact keys can be made for a release-mode PHP site.

**CLI.** `josjis artifacts activate SITE SHA` gains `--prepare` (phase 2), `--run migrate,config-cache` and `--backup-db mariadb:shop` (it chains prepare, run, switch, as the UI does); `josjis releases SITE switch ID` and `josjis releases SITE run ID COMMAND`.

**UI.** PHP sites get the Deployments tab when in release mode; a PHP site in the old layout shows a short card that explains release mode and, if the site is empty, a "Use releases" button. The activation dialog lists the preset's commands (phase 2) and the database picker for a migration. The Overview says "Code comes from deploys" instead of offering the file manager for code.

**GitHub Actions (Laravel).**

```yaml
name: build-and-offer
on:
  push:
    branches: [main]
jobs:
  build:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
      - uses: shivammathur/setup-php@v2       # pin to a commit in a real workflow
        with:
          php-version: '8.4'                  # the server's PHP version
          extensions: mbstring, intl, pdo_mysql
      - run: composer install --no-dev --optimize-autoloader --no-interaction --prefer-dist
      - run: npm ci && npm run build          # Vite: public/build
      # Do NOT run config:cache or optimize here: it would bake this runner's paths and secrets.
      - run: |
          tar -czf build.tar.gz \
            --exclude=./.git --exclude=./node_modules --exclude=./storage \
            --exclude=./.env --exclude=./tests .
      - name: Offer the build to the server
        env:
          JOSJIS_ARTIFACT_KEY: ${{ secrets.JOSJIS_ARTIFACT_KEY }}
          JOSJIS_URL: ${{ secrets.JOSJIS_URL }}
        run: ./josjis artifacts upload example.com build.tar.gz --branch "${GITHUB_REF_NAME}"
```

Symfony is the same with `APP_ENV=prod composer install --no-dev --optimize-autoloader` and `--exclude=./var`; do not run `composer dump-env prod` in CI (it writes the CI environment's secrets into `.env.local.php`). For Deploy from Git, commit the same tree: `vendor/` and `public/build/` committed on a deploy branch (for example a workflow that pushes the built tree to `deploy/main`), never `storage/` or `.env`. Extensions the app needs must be installed on the server's PHP (Components); the build's PHP version should match the site's.

The same fork rule as today: never run a workflow that uses the key on a pull request from a fork.

## 9. Tests and phases

### Tests to write

- **Layout and switch**: a release-mode site renders its web root as `releases/<id>/<web dir>` on Nginx, Apache and Caddy; a reload failure leaves the old record, the old configuration and `current` untouched; `deploy.list` reports the record's release and flags a `current` that disagrees.
- **Links**: the links are made with fixed relative targets, owned by the site user, in a root-owned folder; an archive or repository with a member under a persistent path, a `.git`, or (WordPress folder) anything outside the one folder is refused before anything changes; every agent path that touches a release (`releaseModes`, `SetTree`, `pruneReleases`, rollback, backup, restore, the writable-in-release hand-over) is run with `data/` swapped for a link to a folder outside the site and must not read, change or remove anything outside it (in the style of `TestChownTreeModeIsNotRedirectedByAFolderSwappedForALink`).
- **Modes**: no execute bit and no setuid bit survives in a PHP release; only the closed writable-in-release folders belong to the site user.
- **Health**: 500 on every try puts the old release back (record, reload, `current`, processes restarted) and removes the new one; 401 and 301 pass with `reached_php: unknown`; no `curl` falls back to "not checked".
- **Processes and tasks**: unit files for release-mode sites use `current/` and allow exactly `artisan` and `bin/console` besides `.php` files; a switch and a rollback restart enabled processes and report those that failed.
- **Refusals**: release mode on a site with content other than the placeholder; WordPress actions, one-click installs, `site.codemode`, staging, previews and sync on a release-mode site; an API token or an artifact key on every new route (extend `TestAnAPITokenCanNeverActivateOrDiscardOrMakeKeys` and the route-table walk).
- **Backups**: a backup leaves out the non-live releases; a restore re-creates the links.
- **Phase 2**: `release.run` accepts only the closed ids, builds the argument vector from constants, runs as the site user with the release read-only, refuses `migrate` without a backup, never runs from `deploy.auto`; a failed command leaves the live release; the FastCGI check's parser is fuzzed with hostile answers (huge headers, no status, binary, slow writer).
- **Real server** (before any of it is called done): a Laravel 12 app on Debian 13, PHP 8.4, MariaDB, on Nginx, then Apache and Caddy: activate, a second build, rollback, a build without `vendor/` refused, a build that throws at boot put back, a queue worker restarted, `public/storage` serving an upload, `disable_symlinks` and `SymLinksIfOwnerMatch` accepting the agent's links and refusing a planted one, OPcache serving the new code on the first request after the switch (a page that prints a build id, requested in a loop during the switch).

### Phases

1. **Smallest honest slice.** Release mode for **new or empty** PHP sites with the plain, Laravel or front-controller preset; artifact activation and Git deploy into it; the closed links into `data/`; writable-in-release folders; the web root rendered as the release path; processes and tasks on `current`; page cache purge; the HTTP check with put-back; rollback; file manager and SFTP adapted; backups without old releases and restore with links; every other feature refusing release-mode sites clearly. **No commands on the server.** Laravel works without `config:cache` (slower, correct); migrations are run the way they are today (a task on a wrapper file), and the docs say so.
2. **Prepared releases, release commands, the FastCGI check.** `switch: false`, `release.switch`, `release.run` with the closed list and the database backup before a migration, the chained dialog and CLI.
3. **Existing sites and WordPress.** `site.releases.convert` (under the maintenance page, with undo), the WordPress theme or plugin folder deploy (option B: one folder swapped with two renames, the previous one kept for rollback, file times set to the unpack time so OPcache sees the change, and a reload of the site's own FPM when it has `isolation: service`; on the shared pool a window of up to `revalidate_freq` seconds where old and new files of that folder can mix, which the UI says), staging, previews and sync of release-mode sites.
4. **Maybe: code outside the site's folder**, so the site cannot rename `releases/` (open question 12).

## What is hard, plainly

- **The layout touches everything that knows `public/`** (22 files). Phase 1 makes most of them refuse release-mode sites rather than support them; that is honest but means a release-mode site loses staging, previews and sync until phase 3.
- **Persistent paths are the framework's knowledge, not the panel's.** The closed defaults cover a standard Laravel or Symfony app; anything else is the administrator naming paths, and a forgotten one shows up as an error at run time.
- **Migrations break the clean rule.** The design keeps them out of the deploy and behind their own action, but `release.run` is still the first time Josjis itself starts a site's code at a moment of its choosing.
- **The health check is shallow** in phase 1 and blind behind the site's own access rules.
- **The site can still swap its own code** by renaming folders it owns, as with read-only mode today. Release mode does not make that worse and does not fix it.
- **Nothing here has run on a real server.** The realpath and OPcache reasoning, `disable_symlinks`, `SymLinksIfOwnerMatch` with the agent's links, and Caddy's behaviour all need the real-server run listed above.

## Open questions (with the recommended answer)

1. **Layout.** Opt-in release mode for new or empty PHP sites first, conversion of existing sites later, WordPress only as a theme/plugin folder deploy? *Recommended: yes.* Converting every PHP site (option A) is too much change on servers nobody can inspect.
2. **Release commands at all?** Build `release.run` (closed list, separate action, fresh code, database backup before a migration, never from a webhook), or keep "nothing from a build ever runs on the server" absolute and leave migrations to tasks on wrapper files? *Recommended: build it in phase 2, as a separate action, and change the documented rule to "nothing runs as part of a deploy".* Laravel sites need migrations, and the wrapper-file route runs the same code with fewer guarantees.
3. **Web root.** Render the release path into the web server configuration (a graceful reload per deploy), rather than serve through `current` with `$realpath_root` and Caddy's symlink option and no answer for Apache? *Recommended: render the release path.* It is the same on all three web servers and makes stale OPcache impossible by construction.
4. **Where persistent data lives.** `data/` (site-owned, in backups, the name apps already use), not `shared/` (root's, holds the panel's environment file, left out of backups)? *Recommended: `data/`.*
5. **The panel's environment variables for PHP sites.** Phase 1 leaves `.env` as a file the administrator writes in `data/` with the file manager. Rendering the panel's encrypted variables into it later means a dotenv dialect (phpdotenv expands `${...}` inside double quotes, which systemd's format does not), so it is its own small design. *Recommended: file in `data/` for now; design the rendering separately.*
6. **Deploy on push for PHP release-mode sites.** Allowed, with no commands, as for apps? *Recommended: yes*, with the Deployments tab warning that a pushed build that needs a migration will run on the old schema until someone runs it.
7. **Execute bits.** Drop them in PHP releases? *Recommended: yes*; nothing in PHP-FPM needs them.
8. **A build that contains a persistent path** (`storage/`, `.env`). Refuse it, or leave those members out and say so? *Recommended: refuse*, so CI is fixed once rather than shipping a `.env` with secrets through the artifact store on every build.
9. **Releases kept.** Five, as for static sites and apps, with backups taking only the live one? *Recommended: five*; a Laravel `vendor/` is tens of megabytes, and fewer kept releases would make PHP the odd one out. Revisit if small servers fill up.
10. **OPcache memory after many deploys.** Reload a site's own PHP-FPM after a switch when it has `isolation: service`? *Recommended: no by default*; old scripts waste memory but are never served, and OPcache resets itself when full. Recommend `isolation: service` for busy Laravel sites in the docs.
11. **Backup before a migration.** Mandatory, with the database named by the administrator? *Recommended: mandatory.* It is the only way back from a bad migration, and the panel cannot guess the database.
12. **Code the site cannot touch at all.** Move releases out of the site-owned folder (for example `/var/www/.releases/<domain>/`, root-owned, bound read-only into the pool, tasks and processes; the web server and PHP-FPM both need read access, which on the shared pool needs a group or an ACL that does not exist today)? *Recommended: not now*; decide together with the existing todo item about making `/var/www/<domain>` root's, after a real-server test.
13. **Processes running `artisan` or `bin/console` directly** (not only `.php` files) in release mode? *Recommended: yes, exactly those two names*, which removes the wrapper files the Laravel guidance asks for today.
14. **Health check of phase 1.** HTTP through the web server after the switch, with 401/403/301 counted as passing and reported as "did not reach your code"; the FastCGI check before the switch in phase 2? *Recommended: yes.* The FastCGI client is new parsing code in the root agent and should come with its fuzz tests, not in the first slice.

## As built: phase 1

Built on 2026-12-03 with the recommended answer to every open question. Unit-tested, then checked on a real server with Nginx the same day (below, "On a real server"); [todo.md](todo.md) lists what is still to check, and [deploy-git.md](deploy-git.md#php-sites-release-mode) is the user's description. Code: `internal/actions/phprelease.go` (and its tests), with small changes where the rest of the panel meets it.

**Records and actions.** `Site` gained `releases`, `release`, `web_dir` and `links`; `health_path` (of balanced sites) is allowed for release-mode sites too. `ReleaseMeta` gained `php`, `links` (each `{path, data}`), `writable` and `web_dir`; `prepared` and `commands` (phase 2) were not added. New agent actions: `site.releases` (administrator, fresh code: turn release mode on for an empty PHP site, change the preset, web folder, persistent paths and health path, or turn it off before the first release) and `site.releases.info` (operator: the settings, whether the site can be put in release mode and why not, what each preset brings). Both have `permissionDocs`. API: `GET`/`POST /api/v1/sites/{domain}/releases` (the `POST` is never reachable with an API token or an artifact key; tested with the route walk and `TestAnAPITokenCanNeverActivateOrDiscardOrMakeKeys`). CLI: `josjis releases SITE`, `releases on SITE [--preset] [--web-dir public|root] [--link PATH]... [--health-path]`, `releases off SITE`, `releases rollback SITE ID`. Artifact keys can be made for a PHP site in release mode.

**The steps of a release** are `activatePHPRelease`, the shared end of `deploy.run` and `artifact.activate`, run under one lock: the site read again and checked (release mode, not isolated, not in maintenance, its PHP installed); the build check (`checkPHPBuild`: a walk by descriptor, `ListTree`, new in `safetree.go`, refusing `.git` at any depth, anything at or under a persistent path or a web link, any link, device or pipe, a file where a needed folder goes, a missing web folder, and for Laravel a missing `public/index.php`, `artisan` or `vendor/autoload.php` with the composer message; for front controller `index.php` in the web folder); `data/` and the preset's folders in it (Laravel's `storage` skeleton) made with descriptor-based `MkdirAll` and `Chown` as the site's user; the release made root's, 0755/0644, **without execute bits** (`SetTree` without `KeepExec`); the writable folders (`bootstrap/cache`, `var/cache`) given to the site's user; the links made (`symlinkat` through the strict `Symlink`, target `../` times the depth plus `data/<path>`) and `lchown`ed to the site's user and the web server's group; the record written 0644 (so the site's backup, made as the site's user, can read it); the switch; the check; prune.

**The switch** is `releaseApply`, which is `stageApply` **without the PHP-FPM step**: `stageApply` rewrites and reloads the site's pool (and restarts a private PHP service), which the design's reasoning says is not needed and which would touch every site of the shared pool. So the switch re-renders, validates and reloads only the web server and saves the record, and puts nothing in place when the web server refuses. Then `current` is written, the page cache emptied and enabled processes restarted. `phpDocRoot` names `releases/<id>[/public]` only for a release id that matches the pattern; anything else in a hand-edited record falls back to the old `public/`. Until the first release the placeholder `public/` answers; after the first release goes live, `public/` is removed if it still holds only the placeholder.

**The check after the switch** is as designed: `curl` in a throwaway unit as `nobody` (`sandboxArgv`), `--resolve <domain>:443:127.0.0.1 --insecure` first on Caddy or a site with a certificate, then `http` on port 80 when https gives no answer, no redirect followed, `--max-time 5`, five tries two seconds apart for a deploy. 500 or more on every try, or no answer, puts everything back (record, web server, `current`, page cache, processes) and deletes the new release; the very first release failing puts the placeholder back. 401, 403 and 3xx pass with `reached_php: "unknown"` and a note. Without `curl`: `checked: false`, passes. **Deviation:** a rollback uses three tries, not five, because the panel waits for a rollback within one request (its server writes for 60 s at most; the rollback route now waits up to 55 s, the agent action up to two minutes).

**Rollback** refuses a release without a PHP record or with another web folder, switches as a deploy does, checks, reports, puts nothing back, and says "code only".

**Around the panel.** Processes and tasks of a release-mode site run `php /var/www/<d>/current/<script>` with `WorkingDirectory=.../current`; `artisan` and `bin/console` are accepted as scripts by exactly those names, only in release mode. The file manager opens the site's folder and refuses every change outside `data/` ("code comes from deploys"). SFTP accounts made for a release-mode site land in `/site/data` (a `start` field on the account; release mode cannot be turned on while the site has accounts, so no existing account has to move). A site backup excludes every release but the live one (and their records); a restore of a release-mode site is refused for a backup with no release, and otherwise makes the layout again (`restoreReleaseLayout`: data/ and tmp/ to the site, each release root's and read-only, writable folders, links from each release's record, checked against the closed list, falling back to the site's settings when the record is missing or names anything else; web server and `current` on the live release or the newest one). `deploy.autoset` accepts a release-mode site, refuses a subfolder for it and returns a warning about migrations; the Deployments tab shows the same.

**Refusals**, each with a message naming the feature: WordPress (every action that goes through `wordPressSite`: WP tools, code mode, the object cache and Redis instances, WordPress cron, rotate), `wordpress.install`, one-click installs, staging (`site.stage`, `site.link`, `site.push`, the schema plan) and previews (all through `stageEligible`), `sitesync.pack`, `transfer.pack`, `site.preset` (the preset is set with the release settings, before the first release), WordPress tasks. Tested in `TestOtherFeaturesRefuseAReleaseModeSiteClearly`. Turning release mode on is refused for a site that holds more than the placeholder, WordPress, tasks, processes, SFTP accounts, a staging pair, read-only code, WordPress cron or the object cache, or the WordPress or Nextcloud preset.

**Other deviations and choices.**
- Persistent paths: the preset's own cannot be left out; up to five more; besides the design's rules (`keepPathRe`, no `..`, no dotfile but `.env` and `.env.local`), a path may not overlap another, a writable folder, the web folder or its `index.php`, `vendor`, `artisan`, `bin/console`, `composer.json` or `composer.lock`, and has at most eight parts.
- Folders in `data/` are made only for the presets' folder paths; a path the administrator adds is not created (it may be a file); the docs say to create it with the file manager.
- A Git deploy of a PHP site refuses the `dir` (subfolder) option: deploy the top of a deploy branch.
- `deploy.list` reports `live` from the record and `current_differs` when `current` disagrees.
- Release mode can be turned off again before the first release (not in the design; cheap and useful for a wrong preset).
- `releases/` itself is made root's (0755) when release mode is turned on and before every release (not in the design): a folder the site made there before would otherwise let it change releases in place. The site can still rename `releases/` aside, as the design says.
- The front-controller preset defaults to `public/` and may use the release itself; plain PHP defaults to the release itself and may use `public/`.

**Not built in phase 1 (phases 2 and 3, as planned; phase 2 came afterwards, see [As built: phase 2](#as-built-phase-2)):** prepared releases (`switch: false`), `release.switch`, `release.run` and migrations with a database backup, the FastCGI check before the switch, `site.releases.convert`, the WordPress theme or plugin folder deploy, staging, previews, sync and transfer of release-mode sites, rendering the panel's environment variables into `.env`, an FPM reload for `isolation: service` sites after a switch.

**Unit-tested:** the rendering on all three web servers, the switch and the put-back with a fake web server, the check with a fake `curl`, the links and modes on a temporary folder with hostile layouts (a `data/storage` and a writable folder swapped for links to a folder outside, links, pipes, odd names and a hard link in a release, nothing outside changed), the artifact refusals (links, hard links, devices, `..`, absolute names, backslashes, too many entries).

**On a real server** (2026-12-03: Lightsail, Debian 13, PHP 8.4 with OPcache on, Nginx, 442 MB of RAM; a hand-made Laravel-shaped build, not a real Laravel app). Checked: the realpath and OPcache reasoning holds on Nginx (a page polled every 0.1 s during a switch showed the new build from the first answer after the reload and never the old one again, with no PHP-FPM reload); `disable_symlinks if_not_owner` serves the agent's links (owned by the site's user, target the site's user's) and refuses a link the site's user plants to a root-owned file or folder; a `data/storage`, a folder in it, `data/` or `releases/` swapped for a link to `/etc` stops the next deploy with nothing outside the site changed; the build refusals (`.env`, `storage/`, `.git`, no `vendor/autoload.php`, and at upload links, hard links and `..`); the check and put-back of a release answering 500; rollback; a task on `artisan` and a worker process from `current/`, restarted after a switch; the page cache emptied after a switch; a backup and a restore; Deploy from Git of a branch with `vendor/` committed; the plain preset. The site's code renaming `releases/` aside and planting its own release folder works as the threat model says: it is served until the next deploy, which makes `releases/` root's again; a rollback to the planted folder is refused.

**Found and fixed there:** a Git deploy of a PHP site could not work at all: the downloader (`nobody`) could not reach `releases/` inside the site's 0750 folder; it now downloads into `/var/www/.deploy-<domain>-<id>` (root's folder beside the sites), and the tree is moved into `releases/` after it is root's, checked, and `releases/` is locked. A restore left `releases/` 0700 and the records 0600 (tar runs as root with the agent's umask): every request answered "File not found" and the next backup, made as the site's user, failed; `restoreReleaseLayout` now locks `releases/` and writes each record again 0644. A Git release did not record its commit. Not checked: Apache, Caddy, the front-controller preset, a real framework, the file manager and SFTP of such a site, the check behind a password or without `curl`, `isolation: service`, OPcache filling up.

## As built: phase 2

Built on 2026-12-03 with the recommended answers (open questions 2 and 11: build `release.run` as a separate action; the backup before a migration is mandatory). **Unit-tested only: nothing of phase 2 has run on a real server.** Code: `internal/actions/phprun.go` (prepared releases, `release.switch`, `release.discard`, `release.run`), `internal/actions/fcgicheck.go` (the check before the switch), with their tests; `phpRelease` and `goLive` in `phprelease.go`; routes in `internal/web/releases.go`; CLI in `internal/cli/releases.go`; UI in `tools/src/releases.js`.

**The rule, worded exactly.** Nothing from a build or a repository runs **as part of a deploy**: `deploy.run`, `deploy.auto` (the webhook) and `artifact.activate` never run a command. An administrator with a fresh code can run **one command from a fixed list** on a release, as the site's user, as a separate action that is audited on its own. A webhook can never prepare a release or run a command: `deploy.auto` takes the domain and nothing else, is operator level without a second factor, and the three phase 2 actions are administrator level with a fresh code (tested at the agent, the panel route and the webhook route).

**Prepared releases.** `deploy.run` and `artifact.activate` take `"prepare": true` (**deviation:** the design named it `"switch": false`). Steps 1 to 4 of a release run (checks, root's and read-only, links into `data/`, writable folders, record), and the record says `prepared` with `prepared_until` (24 hours later). Nothing is switched, reloaded or restarted. At most **three** prepared releases per site; a fourth is refused and its files removed. A prepared release is never pruned while it may still be switched to; once its time is over the next prepare or prune removes it, and `deploy.list` shows it as `expired` until then. `deploy.rollback` refuses a prepared release ("prepared and never live"). Backups leave it out (they keep only the live release). New, not in the design: `release.discard` (administrator, fresh code) removes a prepared release that never went live and warns when a migration ran on it.

**`release.switch`** (administrator, fresh code, a background task): the release must be prepared and not expired, a real folder (a release swapped for a link, or a `releases/` the site renamed and replaced, is refused: `releases/` is locked again and the release is checked by `Readlink` and a descriptor walk), with a PHP record for the site's current web folder and links of the closed list. Its writable folders are walked again (links removed, the site's user's, no execute bit). Then the check before the switch (below), the switch, the HTTP check and the put-back of phase 1. **Deviation:** when a switch of a prepared release fails, the previous release is put back and the prepared one is **kept as prepared** (phase 1 deletes a new release that fails), so it can be mended (`optimize-clear`) and switched again, or discarded. On success the record is no longer `prepared` and gets `switched`.

**The check before the switch** (section 7, phase 2) is built as designed, in its simplest honest form: the agent connects to the site's own PHP-FPM socket (`phpSocket`, root can open the 0660 socket; the agent's unit already allows `AF_UNIX`), sends one FastCGI `GET` of the health path (`/` by default) with `SCRIPT_FILENAME` the **new** release's `<web dir>/index.php`, `DOCUMENT_ROOT` its web folder, `HTTP_HOST` the domain, `HTTPS=on` for a site with a certificate, and reads only the status of the answer (`Status:` header, 200 when there is none). The reader is bounded (4,096 records, 1 MiB read, 16 KiB of headers kept, body discarded, a 15-second deadline on the connection) and fuzzed (`FuzzFCGIStatus`), and tested with stderr first, huge and never-ending headers, binary, truncated records, a slow writer, statuses out of range. It runs before **every** switch of a Laravel or front-controller site (a deploy, an activation, a webhook deploy and `release.switch`), not before a rollback (which must stay short). Choices: **only a definite answer of 500 or more stops a switch** ("nothing was switched"); no answer, an answer it cannot read, a plain PHP site (no single front controller) or a release without `index.php` in its web folder count as "not checked" and the switch goes on to the HTTP check of phase 1, which is proven on a real server and still puts the previous release back. Plainly: the check is a request, the same thing a visitor's request does; it runs the release's `index.php` under the pool's settings (its `disable_functions`, `open_basedir`), before any visitor sees the release. It warms OPcache for the new paths. What it cannot know: whether the release behaves the same behind the web server's own `fastcgi_param` lines (the agent sends a fixed set close to Nginx's `fastcgi_params`).

**`release.run`** (administrator, fresh code, a background task of at most 45 minutes, `EffectDestructive` in the permission review). Parameters: the domain, the release, `command` (an id), `live` (must be set to run on the live release; a prepared one is the default), and `backup_database` `{engine, name}` for a migration only. Unknown fields are refused; nothing a caller sends becomes part of an argument vector. The list (the user's list, which **differs from the design's**: it adds `optimize` and Symfony's `cache-clear`, and Doctrine's migration has `--env=prod`):

| Preset | id | Runs |
|---|---|---|
| Laravel | `migrate` | `php artisan migrate --force` |
| | `config-cache`, `route-cache`, `view-cache`, `event-cache` | `php artisan config:cache`, `route:cache`, `view:cache`, `event:cache` |
| | `optimize`, `optimize-clear` | `php artisan optimize`, `optimize:clear` |
| Front controller (Symfony) | `doctrine-migrate` | `php bin/console doctrine:migrations:migrate --no-interaction --allow-no-migration --env=prod` |
| | `cache-clear`, `cache-warmup` | `php bin/console cache:clear` / `cache:warmup --no-interaction --env=prod` |
| Plain PHP | none | |

`storage:link` is **left out on purpose**: the agent makes `public/storage` itself (phase 1), and a release is read-only to the site, so the command could only fail.

How it runs: `systemd-run --pipe --wait --collect` as the site's user and group, `UMask=0027`, `WorkingDirectory` the release itself (so the framework's base path is the path the web server will use), `php<version>` of the site and the entry point by its absolute path in the release. Sandbox (the processes' one): `NoNewPrivileges`, no capabilities, `ProtectSystem=strict`, `ProtectHome`, `PrivateTmp`, `PrivateDevices`, kernel, clock, host name and control group protection, `ProtectProc=invisible`, `ProcSubset=pid`, `RestrictNamespaces`, `RestrictRealtime`, `RestrictSUIDSGID`, `LockPersonality`, native system calls in `@system-service` minus `@privileged @resources`, `TemporaryFileSystem=/var/www:ro` with only the site's folder bound in **read-only** (`BindReadOnlyPaths`), and writable only `data/`, `tmp/` and the release's writable folders (`bootstrap/cache` or `var/cache`); the panel's and agent's data, backups, certificates and `/etc/ssh` inaccessible; `MemoryMax=512M`, `TasksMax=64`, `RuntimeMaxSec=600`, `KillMode=control-group` and `TimeoutStopSec=10s`, so a command that hangs is stopped at ten minutes with every process it started. **What the unit may reach:** `RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6` (a migration needs the database over its local socket or the loopback address), `SocketBindDeny=any` (it cannot listen), and the site's outgoing-network rules, which are nftables rules on the site's user and so apply to the unit too (by default everything but mail ports; `strict`: the web and DNS only). There is no private network: the design's "the site's outgoing-network policy" is the limit, the same as for the site's tasks and processes.

The output: the runner keeps the first 64 KiB; the agent replaces every known secret (`[filtered]`) before anything is cut (values of keys named like a secret, values of 12 characters or more, and the password of any URL, from `data/.env`, `data/.env.local`, the release's `.env` and the panel's `shared/.env`, read without following links and at most 64 KiB each), drops terminal escapes and control characters, and keeps the first 2 KiB and the last 6 KiB. The result has the exit code, whether it timed out, and the output; it is the task's result for the administrator and **never written to an audit log**. The agent's audit line names the site, the release, the command id and the database (its target) and adds `exit=N` (and `timed-out`, and the backup's name) through a new `AuditDetailer` interface; the panel's closing audit line adds the same. A command that exits non-zero is a failed task whose output stays readable. After the command, root walks the writable folders again (links removed, modes set) and the release's record gets the command (`id`, time, exit code, database, backup; the last 20).

**Migrations and the database.** A migration requires `backup_database`, and it must be a MariaDB or PostgreSQL database **the panel made** (its list) **and the one the site's settings name**: for Laravel `DB_DATABASE` (or the path of `DB_URL`/`DATABASE_URL`) in `data/.env`, with `DB_CONNECTION` agreeing on the engine; for Symfony the path of `DATABASE_URL` in `data/.env.local`, or else in the release's own `.env`, its scheme agreeing on the engine (**deviation, stricter than the design**, which let the administrator pick any database of the panel's). The backup is the existing `backup.create` path (`createBackupLocked`, encrypted, scope `database`), marked `pre-push` (kept at least a week); if it fails, or cannot be marked, the migration does not run and the error says so. The result, the record and the audit name the backup. **A rollback of the code never rolls back the database**; the backup is the way back (`backup.restore`, its own destructive decision). The UI and the docs say so next to the command, the switch and the rollback.

**One release action per site at a time.** While a command runs (it does not hold the release lock: it may take ten minutes), the site is marked busy, and every other release action on it (another command, a switch, a discard, a rollback, a deploy or activation, a settings change) is refused with "a release command is running for this site". Other sites are not affected. The panel's own rule of one background task at a time still applies on top.

**Not built (deviations from the design):** the chained dialog ("Activate" with ticks that runs prepare, the commands and the switch with one code) and the CLI's `artifacts activate --run ... --backup-db` chain: each step is its own action (UI: Prepare, Run a command, Switch; CLI: `releases prepare`, `releases run`, `releases switch`). The maintenance page offered during migrations. The note next to Rollback that names a migration that ran after the release rolled back to (the UI says it in general). Rendering the panel's environment variables into `.env` (open question 5: its own design; `.env` stays a file the administrator writes in `data/`). An FPM reload after a switch for `isolation: service` sites (open question 10: no).

**What is new in risk** (also in [threat-model.md](threat-model.md) and [security.md](security.md)): Josjis now starts a site's code at a moment of its choosing (a command, and the request before a switch); PHP's command line does not read the pool's `php_admin_value` lines, so **`disable_functions` does not apply and `exec()` works** in a command, as in every task and process: the systemd sandbox is the wall; a migration can destroy data and only the backup brings it back; a command on a prepared release shares `data/` and the database with the live site.

**Unit-tested:** prepare by Git and by artifact (not switched, recorded, linked, at most three, expiry, never pruned, never rolled back to); switch with both checks, a 500 before the switch (nothing switched), a 502 after it (put back, kept prepared), expired and not-prepared refused; discard; the closed list against metacharacters, option injection, other presets' ids and extra fields; the argument vector and every sandbox property; a release path with `..`, another site's release, a release swapped for a link (in memory and on disk), the live release without `live`; the database checks (not the panel's, not the site's, another engine, a hostile name, MongoDB, a URL), the backup taken first, a backup failure blocking the migration; output flooding capped, secrets and escapes filtered, exit codes, a command stopped at its limit; one action per site; admin, fresh code, the agent refusing an operator and a stale code; the webhook path reaching only `deploy.auto` with the domain; API tokens and artifact keys refused on every new route; the audit lines; the FastCGI request's parameters and hostile answers (fuzzed).
