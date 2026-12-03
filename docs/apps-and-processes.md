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

Dependencies: only what the distribution packages (`python3-flask`, `python3-django`, ... installed by an administrator outside the panel). Josjis does not create a virtualenv or run `pip install -r requirements.txt` during a deploy: that downloads and runs code from PyPI as part of every deploy, which the deploy sandbox is not designed for. A deploy checks that the entry module exists in the release.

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

**What is pinned.** `https://download.nextcloud.com/server/releases/nextcloud-35.0.3.tar.bz2`, and the SHA-512 Nextcloud publishes beside it (`nextcloud-35.0.3.tar.bz2.sha512`: `d2dd90ba…9f82ae9f`, the full value is in `internal/actions/apps.go`). The value was copied from that published file; the release itself has not been downloaded here and hashed, so the first real install is also the first check that the two agree (a mismatch is refused, nothing is unpacked). Nextcloud 35 needs PHP 8.3 or newer and MariaDB 10.11 or newer.

**What the installer does**, into an empty PHP site on PHP 8.3+ (site Overview, "Install Nextcloud"):

1. checks the memory budget: Nextcloud needs about 512 MB on top of the installed components' estimates (the same estimates and system reserve the component installer uses); a server with less is refused, and there is no force switch;
2. downloads the release in the unprivileged sandbox (https only, also on redirects, at most 400 MB) and checks the SHA-512 while reading it back;
3. undoes the bzip2 compression in the agent with Go's own reader (only after the checksum matched, so it is the project's file; no `bzip2` program is needed), then unpacks the tar in the sandbox with no network, dropping the leading `nextcloud/` folder; links are removed;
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
- links keep `/index.php/` in them (Josjis does not turn on Nextcloud's pretty URLs, so nothing else has to be rewritten);
- the request filter's "request methods" group is refused for such a site (WebDAV needs PROPFIND, MKCOL, MOVE, COPY, LOCK), and the page cache cannot be turned on.

**Left to the administrator.** Background jobs stay in Nextcloud's default "AJAX" mode (a scheduled task calling `cron.php` as the site's user can be added on the Tasks tab). PHP extensions Nextcloud needs (gd, zip, intl, mbstring, xml, curl, mysql) come with the distribution's PHP packages; a missing one makes the installer fail and everything is undone. Only the main domain is trusted; another name needs `occ config:system:set trusted_domains`. Nextcloud updates itself with its own updater (which the preset lets run) as the site's user, the same way WordPress does.

**Not tested on a real system.** The rules and the install are covered by unit tests only; the order of the two hidden questions and the Apache `PATH_INFO` handling come from reading Nextcloud's and Apache's code and documentation.

### Laravel (decision: guidance, not a one-click install)

**Why not a button.** A one-click install here means: one file, its checksum published by the project, compiled into Josjis, checked before anything runs. Laravel cannot be installed that way:

- `laravel/laravel` is a skeleton without its dependencies. Its GitHub release (v13.11.0 when this was written) has no release file at all, only the source archive, and the repository has no `composer.lock`, so the exact set of about a hundred packages (`laravel/framework`, Symfony, Guzzle, Monolog...) is chosen by Composer at install time from whatever Packagist lists that day.
- Composer would have to run on the server with network access. Pinning `composer.phar` itself is easy (it is one file with a published signature), but it does not pin what it downloads: Packagist's metadata for GitHub-hosted packages carries an empty `shasum` (checked for `laravel/framework` v13.45.0: `"shasum":""`), so Composer checks each archive only against TLS and the commit reference, not against a hash anyone published. Restricting the sandbox to "Packagist only" is not possible either: the archives come from `api.github.com`/`codeload.github.com`, and systemd's address filters work on IP addresses, not names.
- Composer runs package scripts and plugins (`post-autoload-dump` runs `artisan package:discover`, which loads every package's code) as the site's user during the install.

So a button would run code from a hundred unpinned sources on the server, which is exactly what Josjis refuses to do for Git deploys ("nothing from a repository is ever executed on the server"). It would be dishonest to show it next to Joomla and Nextcloud as if it had the same guarantee.

**What to do instead (build elsewhere, serve here).**

1. Create a PHP site on PHP 8.3+ and choose the **Laravel** preset on its Performance tab (web root `public/public`, only `index.php` runs, `.env` and the code are never served).
2. On your own machine or in CI, where your `composer.lock` is committed and reviewed: `composer install --no-dev --optimize-autoloader`, `npm ci && npm run build` if you use Vite, then pack the project (without `.env`, `storage/logs/*`, `node_modules`) as a `.tar.gz` or `.zip`.
3. Upload it to the site's folder through an SFTP account of the site (key only) or the file manager, and unpack it with the file manager (links and unsafe names are skipped; one unpack takes at most 20,000 files and 512 MB, enough for a `--no-dev` vendor folder). The app goes in the site's `public/` folder, so its own `public/` becomes the web root.
4. Create the database on the Databases tab and write `.env` in the file manager (`APP_KEY` made with `php artisan key:generate --show` on your machine, `APP_ENV=production`, `APP_DEBUG=false`, the database name, user and password).
5. Database migrations, the queue worker and the scheduler: a Process or scheduled task runs a `.php` file of the site, so add a small wrapper file to your app (for example `bin/migrate.php` that runs `artisan migrate --force`) and run that; a queue worker is a Process on a wrapper for `queue:work`.

**The trade-off, plainly.** Your build machine resolves and runs the dependencies, so you decide when they change and you can review `composer.lock`; the server only receives files. Josjis does not check what is inside the upload. Artifact deploys (with an inert waiting build and an activation by a person) exist for static sites and apps only; for PHP sites they are on the list in [artifact-deploy-design.md](artifact-deploy-design.md).

**Not shipped:**

- A one-click Laravel install (see above), and Drupal and Ghost (dropped from scope).
- A read-only code mode for Joomla: the WordPress one keeps `wp-content/uploads` writable and is not right for Joomla's folders.

## Scheduled malware scans

On a site's Protection page: on or off, ClamAV or the built-in scanner, daily or weekly, and the time. The schedule and the last result (time, scanner, how many suspicious files, the first twenty, or the error) are kept in the panel's settings. The panel runs due scans one at a time, as the `scheduler` user with the operator role, through the agent's `site.scan` (so ClamAV runs in its sandbox with no network and a 2 GB memory cap, and the memory guard stays: under about 1.2 GB free the agent refuses ClamAV). Without ClamAV, or with too little free memory, the built-in scanner runs instead and the result says so. A scan that is due runs within six hours of its time, so a restart of the panel does not skip it. When something is found the webhook gets `scan.found`; when the scan fails, `scan.failed`. Schedules are for the sites of the server the panel runs on.
