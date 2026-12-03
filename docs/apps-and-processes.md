# Processes, Python apps, one-click apps and scheduled scans

## Processes (workers and queues)

A PHP site or an app can keep up to ten long-running processes, on its Processes tab (`/sites/{domain}/processes`). A process is:

- for a PHP site, a `.php` file of the site run with the site's PHP version;
- for a Node.js app, a `.js`, `.mjs` or `.cjs` file of the current release run with Node.js;
- for a Python app, a `.py` file of the current release run with `python3`;
- for a Go app, the app itself (`current/app`) with other arguments;

plus up to five plain-word arguments, a memory limit (64 MB to 1 GB) and whether it runs (and starts at boot). The script path may use letters, digits and `. _ - /` only, because it becomes a word of a systemd unit; arguments use the same characters as scheduled tasks.

Each process is a systemd service `josjis-proc-<id>` that runs as the site's own user with the sandbox of the site's scheduled tasks (PHP) or of its app service (apps): no privileges, a read-only system, only the site's own folder visible under `/var/www`, the panel's and agent's data hidden. It restarts five seconds after a failure (at most ten times in five minutes), and `SocketBindDeny=any` stops it from listening on any network address: a worker connects out, it never serves. The site's outgoing-network policy applies, because it is keyed on the user.

Start, stop and restart are on the page, with the state, how long it has run, how many times systemd restarted it, and the last lines of its journal. When the site is isolated or its PHP is removed, its processes are stopped and switched off (start them again once the site is back). When the site's PHP version changes, they are rewritten and restarted on the new version. When the site is removed, they go with it.

## Python apps

A new app runtime next to Go and Node.js. The site's entry is `module:callable` (for example `app.wsgi:application`, which is `app/wsgi.py` or `app/wsgi/__init__.py` and the name `application`), and the service runs the distribution's Gunicorn: `python3 -m gunicorn --bind 127.0.0.1:<port> --workers 2 --timeout 60 <entry>` from the current release, in the same sandbox as Go and Node.js apps (`MemoryDenyWriteExecute=yes`). Install **Python** from Components first (Debian/Ubuntu packages `python3` and `gunicorn`).

Dependencies come from two places: pure-Python packages committed as folders at the top of the repository (the release folder is on the import path, so `import tinylib` finds `tinylib/__init__.py`), and the distribution's packages (`python3-flask`, `python3-django`, ... installed by an administrator outside the panel). Josjis does not create a virtualenv or run `pip install -r requirements.txt` during a deploy: that downloads and runs code from PyPI as part of every deploy, which the deploy sandbox is not designed for. A deploy checks that the entry module exists in the release, and after the start that Gunicorn answers on the port; an import that fails puts the previous release back. Checked on a real Debian 13 server (Python 3.13, Gunicorn 23) on 2026-12-03, where it also turned out that Gunicorn's workers call `setgroups`, which the service's system call filter used to answer by killing them: the app and process services now make a refused call fail with `EPERM` instead (see [deploy-git.md](deploy-git.md#found-on-the-real-server-and-fixed-2026-12-03)).

## One-click apps

**Joomla 6.2.2**, into an empty PHP site on PHP 8.3 or newer (site Overview, "Install Joomla"). The release is `Joomla_6.2.2-Stable-Full_Package.tar.gz` from Joomla's GitHub releases; Joomla publishes its SHA-256 there, the download was checked against it, and its SHA-512 is in the program. The install:

1. downloads it in a sandbox without privileges (https only, also on redirects) and checks the SHA-512 while reading it back;
2. unpacks it with no network, removes links, and moves it to a staging folder beside the public one, which the web server does not serve;
3. creates a database and a user with a random password;
4. runs Joomla's own command-line installer (`installation/joomla.php install`) as the site's user in its sandbox, with the admin account chosen in the panel; the admin and database passwords are its answers on standard input, never on a command line;
5. removes the `installation` folder (Joomla does too), points the configuration at the public folder, makes `configuration.php` readable by the site only, and only then swaps the staging folder in.

So the web installer is never reachable and the first visitor cannot claim the site. Any failure removes the staged files and the database; the placeholder page stays.

Every one-click install is opt-in (nothing is installed until an administrator presses the button and gives a fresh second factor), is one job of the closed action `oneclick.install` (the app is chosen by id; no address, checksum, path or option comes from the client), and is written to the audit log with the app's id only (never a password). A release whose checksum has not been copied from the project's published list carries `TODO-PIN` in the program and is refused before anything is downloaded.

### Nextcloud (design and as built)

**What is pinned.** `https://download.nextcloud.com/server/releases/nextcloud-35.0.3.tar.bz2`, and the SHA-512 Nextcloud publishes beside it (`nextcloud-35.0.3.tar.bz2.sha512`: `d2dd90ba…9f82ae9f`, the full value is in `internal/actions/apps.go`). The value was copied from that published file; on 2026-12-03 a real download matched it twice (the install on a test server, and `sha512sum -c` on a second machine). A mismatch is refused and nothing is unpacked. Nextcloud 35 needs PHP 8.3 or newer and MariaDB 10.11 or newer.

**What the installer does**, into an empty PHP site on PHP 8.3+ (site Overview, "Install Nextcloud"):

1. checks the memory budget: Nextcloud needs about 512 MB on top of the installed components' estimates (the same estimates and system reserve the component installer uses); a server with less is refused, and there is no force switch;
2. downloads the release in the unprivileged sandbox (https only, also on redirects, at most 400 MB) and checks the SHA-512 while reading it back;
3. undoes the bzip2 compression in the agent with Go's own reader (only after the checksum matched, so it is the project's file; no `bzip2` program is needed), then unpacks the tar in the sandbox with no network, dropping the leading `nextcloud/` folder. The release holds 121 links of the form `x.js.map.license -> x.js.license` (licence notes next to the JavaScript); a link whose target is a plain name in the same folder and a regular file of at most 1 MiB is replaced by a copy of that file, and every other link is removed. Without the copies Nextcloud's own integrity check reports 76 missing files ("Some files have not passed the integrity check");
4. creates a MariaDB database and user with a random password, and an empty data folder `/var/www/<domain>/nextcloud-data` beside the public folder (owner the site's user and group, 0750; refused if anything is already there);
5. runs `occ maintenance:install` as the site's user in its sandbox (no network but the database socket), with the staging folder mounted over the public folder's path so every path Nextcloud writes down is already the final one; the options are closed (`--database=mysql`, the database name and user, `--database-host=localhost`, the admin name and email from the panel, `--data-dir` as above); the database password and then the admin password are the answers to its two hidden questions on standard input, never on a command line;
6. sets `trusted_domains` to the site's domain and `overwrite.cli.url` to `https://<domain>` with `occ config:system:set`;
7. makes `config/config.php` readable by the site only, switches the site to the **Nextcloud preset** (below; the page cache goes off), and only then swaps the staging folder in.

Any failure removes the staged files, the data folder and the database, and puts the previous preset back; the placeholder page stays.

**What it refuses.** A site that is not an empty PHP site, PHP older than 8.3, MariaDB or the command-line PHP not installed, too little memory, an existing `nextcloud-data`, an app already installed, and every field outside the closed rules (the same as Joomla: the admin name is lower-case letters, digits and `_`, the email a plain address, the password one line of 12 to 128 characters).

**Web server rules (the `nextcloud` preset).** A closed preset like the others (`internal/actions/apppresets.go`), rendered for Nginx, Apache and Caddy from constants, never from text a person typed. It also stays available on the Performance tab:

- only Nextcloud's entry points run PHP: `index`, `remote` (WebDAV, the sync clients), `public`, `cron`, `status`, `core/ajax/update`, `ocs/v1`, `ocs/v2`, `ocs-provider/index`, `updater/index` (`.php`, with the path after them passed as `PATH_INFO`); any other `.php` is a 404 and never reaches PHP;
- `/build`, `/tests`, `/config`, `/lib`, `/3rdparty`, `/templates`, `/data` and `/autotest`, `/occ`, `/issue`, `/indie`, `/db_`, `/console` are a 404 (case-insensitive), before anything else (on Apache as a mod_rewrite rule, so no later section can undo it);
- `/.well-known/carddav` and `/.well-known/caldav` redirect to `/remote.php/dav/`; the rest of `/.well-known/` (except certificate challenges) to `/index.php/.well-known/...`;
- requests up to 512 MB (or the site's own upload limit plus one), `.mjs` and `.wasm` with the right types;
- links keep `/index.php/` in them (Josjis does not turn on Nextcloud's pretty URLs, so nothing else has to be rewritten); on Nginx a folder's `index.php` answers (`try_files $uri $uri/ /index.php$request_uri`), so `/ocs-provider/` and `/updater/` resolve as Nextcloud's setup check expects;
- `X-Robots-Tag: noindex, nofollow` and `X-Permitted-Cross-Domain-Policies: none` are always sent (Nextcloud's setup check asks for them and the Access tab has no switch for them). Its other recommended headers come from the site's **Access** tab: HSTS, `X-Frame-Options: SAMEORIGIN`, `nosniff` and a `Referrer-Policy` such as `no-referrer`; with those set the "HTTP headers" warning goes away;
- the request filter's "request methods" group is refused for such a site (WebDAV needs PROPFIND, MKCOL, MOVE, COPY, LOCK), and the page cache cannot be turned on.

**Left to the administrator.** Background jobs stay in Nextcloud's default "AJAX" mode (a scheduled task calling `cron.php` as the site's user can be added on the Tasks tab). PHP extensions Nextcloud needs (gd, zip, intl, mbstring, xml, curl, mysql) come with the distribution's PHP packages; a missing one makes the installer fail and everything is undone. Only the main domain is trusted; another name needs `occ config:system:set trusted_domains`. Removing the site keeps its folder (with `nextcloud-data`) and its database: drop the database on the Databases page and remove `/var/www/<domain>` by hand. A fresh install still shows a few of Nextcloud's own notices that are the administrator's choice: the background job mode (cron has not run yet), the maintenance window, the optional mimetype migration, no memory cache (APCu or Redis) and no default phone region. Nextcloud updates itself with its own updater (which the preset lets run) as the site's user, the same way WordPress does.

**Checked on a real server (Debian 13, 939 MB, Nginx, PHP 8.4, MariaDB 11.8, Let's Encrypt; 2026-12-03).** The 249 MB download took about 9 minutes at 300 to 500 KB/s and the whole install about 10 minutes (the job may take 20); the checksum matched; `occ maintenance:install` took the two passwords on standard input in the order above; `trusted_domains` and `overwrite.cli.url` were set; the data folder is `/var/www/<domain>/nextcloud-data` (0750, the site's user and group) and `config.php` is readable by the site only. From outside: `/config/config.php`, `/data/`, `/lib/`, `/3rdparty/`, `/occ`, `/console.php`, `/build/`, `/tests/`, any other `.php` and the upper-case `/CONFIG/...` answer 404; `/.well-known/caldav` and `carddav` redirect to `/remote.php/dav/`, the rest of `/.well-known/` to `/index.php/.well-known/...`; `.mjs` files are served as `text/javascript`. The browser sign-in form (it needs the `Origin` header, as browsers send it), WebDAV `PUT` of 3 MB and 30 MB files, `GET` (same bytes), `PROPFIND`, `MKCOL` and `MOVE` worked. **Found and fixed:** the removed links made the integrity check fail, `/ocs-provider/` did not resolve, and two headers were missing (all above). Memory: after the install and a few uploads the server had about 345 to 380 MB available (MariaDB about 220 MB resident, PHP-FPM workers 40 to 60 MB each). Not run: Apache and Caddy, a desktop sync client, CalDAV/CardDAV clients, the 2 GB server; Apache's `PATH_INFO` handling still comes from reading Apache's documentation.

### Laravel (decision: guidance, not a one-click install)

**Why not a button.** A one-click install here means: one file, its checksum published by the project, compiled into Josjis, checked before anything runs. Laravel cannot be installed that way:

- `laravel/laravel` is a skeleton without its dependencies. Its GitHub release (v13.11.0 when this was written) has no release file at all, only the source archive, and the repository has no `composer.lock`, so the exact set of about a hundred packages (`laravel/framework`, Symfony, Guzzle, Monolog...) is chosen by Composer at install time from whatever Packagist lists that day.
- Composer would have to run on the server with network access. Pinning `composer.phar` itself is easy (it is one file with a published signature), but it does not pin what it downloads: Packagist's metadata for GitHub-hosted packages carries an empty `shasum` (checked for `laravel/framework` v13.45.0: `"shasum":""`), so Composer checks each archive only against TLS and the commit reference, not against a hash anyone published. Restricting the sandbox to "Packagist only" is not possible either: the archives come from `api.github.com`/`codeload.github.com`, and systemd's address filters work on IP addresses, not names.
- Composer runs package scripts and plugins (`post-autoload-dump` runs `artisan package:discover`, which loads every package's code) as the site's user during the install.

So a button would run code from a hundred unpinned sources on the server, which is exactly what Josjis refuses to do for Git deploys ("nothing from a repository or a build is executed on the server as part of a deploy"; the fixed framework commands an administrator can run on a PHP release, [deploy-git.md](deploy-git.md#release-commands-phase-2-unit-tested-only), are the app's own code, never `composer install`). It would be dishonest to show it next to Joomla and Nextcloud as if it had the same guarantee.

**What to do instead (build elsewhere, serve here).**

1. Create a PHP site on PHP 8.3+ and choose the **Laravel** preset on its Performance tab (web root `public/public`, only `index.php` runs, `.env` and the code are never served).
2. On your own machine or in CI, where your `composer.lock` is committed and reviewed: `composer install --no-dev --optimize-autoloader`, `npm ci && npm run build` if you use Vite, then pack the project (without `.env`, `storage/logs/*`, `node_modules`) as a `.tar.gz` or `.zip`.
3. Upload it to the site's folder through an SFTP account of the site (key only) or the file manager, and unpack it with the file manager (links and unsafe names are skipped; one unpack takes at most 20,000 files and 512 MB, enough for a `--no-dev` vendor folder). The app goes in the site's `public/` folder, so its own `public/` becomes the web root.
4. Create the database on the Databases tab and write `.env` in the file manager (`APP_KEY` made with `php artisan key:generate --show` on your machine, `APP_ENV=production`, `APP_DEBUG=false`, the database name, user and password).
5. Database migrations, the queue worker and the scheduler: a Process or scheduled task runs a `.php` file of the site, so add a small wrapper file to your app (for example `bin/migrate.php` that runs `artisan migrate --force`) and run that; a queue worker is a Process on a wrapper for `queue:work`.

**The trade-off, plainly.** Your build machine resolves and runs the dependencies, so you decide when they change and you can review `composer.lock`; the server only receives files. Josjis does not check what is inside the upload. Artifact deploys (with an inert waiting build and an activation by a person) exist for static sites and apps only; for PHP sites they are on the list in [artifact-deploy-design.md](artifact-deploy-design.md).

### n8n (design and as built)

**What is pinned, and why Docker.** n8n's npm package (`n8n`) has a checksum of its own in the npm registry, but installing it pulls several hundred dependencies, plus native modules that download prebuilt binaries, none of them covered by a checksum n8n publishes; that is the same problem as Laravel. n8n's official Docker image, on the other hand, can be named by its digest, and Docker refuses an image whose content does not hash to that digest, so the whole file system (n8n, Node.js and every dependency) is fixed. Josjis therefore runs `docker.io/n8nio/n8n@sha256:ea94f42e…8d3f61b3` (the full value is in `internal/actions/apps.go`): the multi-architecture (amd64, arm64) index Docker Hub lists for the tag `3.4.3`, which was also `stable` and `latest` on 2026-12-03. The digest was read from Docker Hub's tag API (`hub.docker.com/v2/repositories/n8nio/n8n/tags/3.4.3`); a real pull by that digest worked on 2026-12-03 (1.32 GB).

**The trade-off, plainly.** The digest guarantees the image is the one n8n pushed under that tag; it does not say what is inside. You trust n8n's build of the image and its Docker Hub account, as you would trust their npm account, but nothing is resolved or built on your server and the content cannot change under the same pin.

**What the installer does**, for an existing **reverse-proxy site** (add the domain as a reverse proxy to a free local port first; site Overview, "Install n8n"):

1. checks Docker is installed (Components), the memory budget (about 640 MB on top of the installed components' estimates), that the panel has no n8n container for this site, that its data volume does not exist, and that no old encryption key is kept for it; anything left over is refused, never reused;
2. pulls the image by digest;
3. makes a random encryption key and keeps it in `/var/lib/josjis-agent/n8n/<container>.env` (root only, 0600, folder 0700), so the container can be made again with the same key; n8n also writes it into its own data. The panel never sees the key;
4. creates a Docker volume `josjis-n8n-<id>` (the names are a hash of the domain) for `/home/node/.n8n` (SQLite database, settings);
5. starts the container with the hardening of the Docker page and more: no capabilities at all (`--cap-drop ALL`), `no-new-privileges`, 1 GB of memory and no swap, one CPU, 512 processes, no host folder, no host network, `--restart unless-stopped`, and only `127.0.0.1:<site port>` published, so it is reachable through the site's web server only;
6. passes a closed environment on standard input (never on a command line): `N8N_HOST` and `WEBHOOK_URL`/`N8N_EDITOR_BASE_URL` as `https://<domain>/`, `N8N_PROTOCOL=https`, `N8N_PROXY_HOPS=1`, `N8N_PUSH_BACKEND=sse` (the site's proxy passes no WebSocket upgrade), `DB_TYPE=sqlite`, diagnostics and version checks off, `N8N_BLOCK_ENV_ACCESS_IN_NODE=true`, and the owner account: `N8N_INSTANCE_OWNER_MANAGED_BY_ENV=true` with the email, the user name as first name, and a bcrypt hash (cost 12) of the password, so the owner exists before the first visitor arrives and the plain password is never stored;
7. checks that the container is running.

Any failure removes the container, the volume and the key.

**What it refuses.** Any site that is not a reverse-proxy site, an isolated site, a server without Docker or with too little memory, a second install, a leftover volume or key, and every field outside the closed rules (no image, port, volume or variable comes from the client).

**Web server rules.** None of its own: the reverse-proxy site already passes `Host`, `X-Forwarded-For` and `X-Forwarded-Proto`, and its access rules (password, address rules) apply in front of n8n. Webhooks are `https://<domain>/webhook/...`; leave the request filter's "request methods" group off if your webhooks use PUT or DELETE.

**Why SQLite, not PostgreSQL.** The container runs on Docker's bridge network; the server's PostgreSQL listens on 127.0.0.1, which a container cannot reach without opening PostgreSQL to the Docker network. SQLite in the volume keeps the database inside the container's own data.

**Left to the administrator, and limits.** While the owner is managed this way n8n overwrites the owner's details at every start and locks them in its UI, and the panel has no action yet to change them (it is on the to-do list). Removing the container on the Docker page keeps the volume and the key. Updating n8n means a new Josjis release with a new pin. Anyone with an n8n account can run code (the Code node) inside the container, which has outbound network access: it is contained by the container's limits, not by n8n. Backups of the panel do not include the Docker volume.

**Checked on a real server (Debian 13, 939 MB, Nginx; 2026-12-03), partly by hand.** The panel's install was refused for memory on that server (MariaDB, PHP and Docker installed: 370 + 640 MB over a budget of 809), as designed; the container was then made by hand with exactly the installer's arguments and environment. The pull by digest, the owner from `N8N_INSTANCE_OWNER_*` with Go's `$2a$` bcrypt hash (sign-in works, a wrong password gets 401), the container with no capabilities at all (the Code node works too), the editor over HTTPS, a webhook workflow and server-sent events through Nginx all work: n8n sends `X-Accel-Buffering: no`, so Nginx does not buffer the stream. n8n used 410 to 460 MB idle with a higher start-up peak, so 640 MB is about right and n8n does not fit beside MariaDB on a 1 GB server. When it did not fit (MariaDB running, no swap), the first start made the whole server unresponsive for about 30 minutes before the kernel stopped n8n, and Docker started it again: trust the memory check. Not run: the panel's own install job end to end, Apache and Caddy.

**Not shipped:**

- A one-click Laravel install (see above), and Drupal and Ghost (dropped from scope).
- A read-only code mode for Joomla: the WordPress one keeps `wp-content/uploads` writable and is not right for Joomla's folders.

## Scheduled malware scans

On a site's Protection page: on or off, ClamAV or the built-in scanner, daily or weekly, and the time. The schedule and the last result (time, scanner, how many suspicious files, the first twenty, or the error) are kept in the panel's settings. The panel runs due scans one at a time, as the `scheduler` user with the operator role, through the agent's `site.scan` (so ClamAV runs in its sandbox with no network and a 2 GB memory cap, and the memory guard stays: under about 1.2 GB free the agent refuses ClamAV). Without ClamAV, or with too little free memory, the built-in scanner runs instead and the result says so. A scan that is due runs within six hours of its time, so a restart of the panel does not skip it. When something is found the webhook gets `scan.found`; when the scan fails, `scan.failed`. Schedules are for the sites of the server the panel runs on.
