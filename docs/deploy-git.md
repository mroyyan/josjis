# Deploying: builds from CI, and Git

There are two ways to put a finished site on the server. **Builds from CI is the main one** (first section below): CI builds and tests, then uploads one archive with an artifact key, and the server only unpacks it. **Deploy from Git** (second section) is the secondary path: the panel downloads a branch with a deploy key. In both, nothing from your repository is built or run on the server as part of a deploy.

For a CI runner to reach the panel the panel must be reachable from the runner: use the [public mode](public-mode.md) or a private network the runner is on. A panel reached only through your own SSH tunnel cannot take CI uploads (the Deployments tab reminds you of this next to the workflow it generates).

> **What is built.** The panel downloads a branch or tag into a new release and switches the site to it. It does **not** detect the project or run a build step: nothing from a repository is executed on the server as part of a deploy (a PHP site in release mode can have one framework command from a fixed list run by an administrator as a separate step, [below](#release-commands-phase-2-run-on-a-real-server-with-nginx-2026-12-04)). Commit the files to serve (static sites), the finished program (apps: a Go binary named `app`, the Node.js entry file with `node_modules`, or the Python package), or, for a PHP site in release mode, the PHP application with `vendor/` and its built assets. Releases live in `/var/www/<domain>/releases/`. Deploys can also run on push, see [webhooks.md](webhooks.md).

## Deploying a build from CI (artifact mode)

Building on the server costs memory and gives build tools access to the host. The alternative: build in CI and hand the server a finished `.tar.gz`. The design is in [artifact-deploy-design.md](artifact-deploy-design.md); in short:

1. An administrator makes an **artifact key** for the site (Deployments tab, "Artifact keys", or `josjis artifacts key-new SITE --name github`), with a fresh authenticator code. It is shown once. It can do one thing: `PUT /api/v1/sites/{domain}/artifacts/{sha256}`. It cannot deploy, read anything or call another route, and it expires in 90 days unless you choose otherwise. When you make it you can **pin it to one branch** (an upload for another branch is refused) and to **allowed source addresses** (CIDR ranges the key may be used from); a key used for auto-activation lives at most 30 days.
2. CI uploads the build. The panel checks that the body's SHA-256 is the one in the address, that the file is a gzip tar of at most 256 MiB with only files and folders (no absolute names, `..`, links or device files), and keeps it **inert** in its own folder. The site keeps serving the old release.
3. The build shows as **waiting** on the Deployments tab and in `josjis artifacts SITE`. (With auto-activation on for its branch it goes live by itself; see below.) Otherwise an administrator **activates** it with a fresh authenticator code, after comparing the hash with what CI printed. The agent unpacks it into a new release, switches the site and keeps the old release for rollback. For an app, the same check as a Git deploy follows the start: an app that does not run and answer on its port is put back to the previous release.

An API token can never start a deploy, and neither can an artifact key: unless you turn on auto-activation (below), the only way a build goes live is a person's code.

### Auto-activation: push, test, build, live, with no one in the loop (opt-in)

Off by default, per site. An administrator turns it on for **one branch** (Deployments tab, or `josjis artifacts auto SITE --on --branch main --yes`), with a fresh authenticator code and the site's domain typed again. From then on a build uploaded with `?branch=main` (the `branch` tag) is activated by the server itself, as soon as it is stored: the same unpacking, health check and put-back of the previous release as an administrator's activation, the old release kept for rollback. A build with another branch, or none, still waits for an administrator. Turn it off with `josjis artifacts auto SITE --off` (a code is asked for).

What you give up: **whoever holds the artifact key can change what the site serves**, by uploading a build tagged with that branch. So: use a protected branch, give the key only to workflow runs on that branch (a GitHub environment with required branches), never to runs on pull requests from forks, and revoke the key if it leaks. Three failed activations in a row (a build that does not start, a broken archive) switch it off by itself and send a notification; every activation is in the audit log as "artifact key NAME" with the build's hash and branch. If another task is running when the build arrives, it stays waiting (a notification says so); activate it by hand. **A PHP site in release mode is only switched: no migration runs**, so a release that needs one must be deployed by hand (prepare, migrate, switch), or leave auto-activation off for that site. Details and the threat model: [artifact-deploy-design.md](artifact-deploy-design.md#as-built-auto-activation).

```yaml
name: test-build-deploy
on:
  push:
    branches: [main]            # the branch the site is set to auto-activate
jobs:
  deploy:
    runs-on: ubuntu-latest
    environment: production     # holds the secrets; restrict it to the main branch
    steps:
      - uses: actions/checkout@v4
      - run: npm ci && npm test && npm run build   # tests first: a failing test stops the upload
      - run: tar -czf build.tar.gz -C dist .
      - name: Upload; the server activates it
        env:
          JOSJIS_ARTIFACT_KEY: ${{ secrets.JOSJIS_ARTIFACT_KEY }}
          JOSJIS_URL: ${{ secrets.JOSJIS_URL }}
        run: ./josjis artifacts upload example.com build.tar.gz --branch "${{ github.ref_name }}"
```

### GitHub Actions

The Deployments tab generates a workflow for you after you make a key (it uploads with `curl`, so the runner needs nothing but the key and the panel's address; the `josjis` command line client does the same). Status: the key, the upload and the automatic go-live ran on real servers with uploads made by `curl` like the generated workflow; a real GitHub Actions run against a real panel has not been done.

Store the key as the repository secret `JOSJIS_ARTIFACT_KEY` and the panel's address as `JOSJIS_URL` (the panel must be reachable from the runner, for example through its HTTPS address; use `--allow-host` on the panel for that name). The `josjis` binary is the same one that runs the panel; download it from the release and verify it as in [verifying-releases.md](verifying-releases.md).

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
      - run: npm ci && npm run build        # or: go build -o app ./cmd/app
      - run: tar -czf build.tar.gz -C dist .   # for an app, the folder holding the "app" program
      - name: Offer the build to the server
        env:
          JOSJIS_ARTIFACT_KEY: ${{ secrets.JOSJIS_ARTIFACT_KEY }}
          JOSJIS_URL: ${{ secrets.JOSJIS_URL }}
        run: ./josjis artifacts upload example.com build.tar.gz --branch "${GITHUB_REF_NAME}"
```

Without the CLI, the same thing with `curl` (the hash goes in the address):

```sh
sha=$(sha256sum build.tar.gz | cut -d' ' -f1)
curl --fail-with-body -X PUT --data-binary @build.tar.gz \
  -H "Authorization: Bearer $JOSJIS_ARTIFACT_KEY" -H "Content-Type: application/gzip" \
  "$JOSJIS_URL/api/v1/sites/example.com/artifacts/$sha?branch=$GITHUB_REF_NAME"
```

Never run a workflow that uses the key on a pull request from a fork: it would hand your key to an outsider's code. Use `on: push` (as above) or `pull_request` only from the same repository, and keep the key in an environment with required reviewers if you can.

## Deploy from Git (secondary): what works and what does not

Deploy from Git copies the files of a branch or tag into a new release and switches the site to it. **It builds and installs nothing on the server.** The panel shows the same text on the Deployments page.

| Site | Works | What to commit | Tested |
|---|---|---|---|
| Static (React, Vue, Svelte, Astro, Hugo, plain HTML) | Yes | The finished files, for example the `dist` or `build` folder | Real server (Lightsail, Debian 13, 2026-12-03): deploy, a second commit, rollback, a branch that does not exist (site unchanged). Also unit tests |
| Go app | Yes | A compiled program named `app` (built for the server, for example `GOOS=linux GOARCH=amd64 CGO_ENABLED=0`) | Real server, 2026-12-03: deploy, a second commit, rollback; a release without `app` is refused; a program that exits at start is put back to the previous release |
| Node.js app | Yes, after the fixes of 2026-12-03 | The entry file and `node_modules`, committed (nothing runs `npm install`) | Real server, 2026-12-03, Node.js 20.19 from Components: deploy with a committed dependency, a second commit, rollback, a missing entry file refused, a crash at start put back, a deploy without Node.js refused. **Before the fix every Node.js app died at start** (see below) |
| Python app | Yes, after the fixes of 2026-12-03 | The package with the WSGI module, plus pure-Python dependencies as folders (nothing runs `pip install`) | Real server, 2026-12-03, Python 3.13 and Gunicorn 23 from Components: a standard-library WSGI app and one with a vendored package, a second commit, rollback, an import of a package that is not installed put back. **Before the fix every Gunicorn worker died at start** |
| PHP: Laravel, Symfony (front controller), plain PHP, **in release mode** | Yes, on a new or empty PHP site put in release mode ([below](#php-sites-release-mode)) | The application with `vendor/` (`composer install --no-dev` in CI) and its built assets, on a deploy branch; never `storage/`, `.env`, `var/log`, `var/sessions`, `.env.local` or `.git` | **Tested on a real server with Nginx** (2026-12-03, Debian 13, PHP 8.4): Laravel preset by artifact and by Git, plain preset by Git, see [below](#php-sites-release-mode). Apache, Caddy and the front-controller preset are unit-tested only. **Phase 2 (prepared releases, release commands, the check before the switch) is unit-tested only** |
| PHP sites in the old layout (code in `public/`), WordPress | **No** | Use SFTP or the file manager. Converting an existing site and deploying a WordPress theme or plugin folder are phase 3 of [php-deploy-design.md](php-deploy-design.md) | Not built |
| Java, .NET, Ruby on Rails | **No** | No runtime for them in Josjis | Not planned |

Also not done on the server: `npm install`, `composer install`, `pip install`, `go build`, asset compilation, and database migrations as part of a deploy. If the project needs any of them, run them in CI and offer the result as a build ([artifact mode](#deploying-a-build-from-ci-artifact-mode)), which works for static sites, Go, Node.js and Python apps, and PHP sites in release mode. Database migrations of a PHP site are never run by a deploy; an administrator runs them as a separate step on a prepared release, after a backup: see [release commands](#release-commands-phase-2-run-on-a-real-server-with-nginx-2026-12-04).

Not run on a real server yet: an SSH repository with a deploy key (GitHub, GitLab or another host), a deploy started by a webhook, the `dir` (subfolder) option, previews, an artifact activation of an app (the same check and put-back, unit-tested only), an app's processes after a deploy, and a server without `curl` (the check after the start then only asks systemd whether the service runs).

### Found on the real server and fixed (2026-12-03)

- **Node.js and Python apps never started.** The app service's system call filter killed the process (SIGSYS) on a call it does not allow: Node.js 20 calls `pkey_alloc` on CPUs with memory protection keys (the Lightsail Xeon has them), Gunicorn's workers call `setgroups`. Both cope with a refused call, so app and process services now get `SystemCallErrorNumber=EPERM` (the call fails instead of killing). A deploy, a rollback and a restart write the service again, so apps made by an older version get the change on their next deploy or restart.
- **A deploy said "live" for an app that did not run** (a program that exits at start, Node.js not installed, the two above): the site answered 502 and nothing was put back. A deploy, and an artifact activation, now wait for the app to run and answer on its port, and put the previous release back when it does not.
- **A Node.js or Python app could be deployed without its runtime.** The deploy now says "install Node.js from Components first" (or Python) before downloading anything, and the component cannot be removed while such a site exists.
- **Removing the Python component removed half the system.** It ran `apt-get remove python3 gunicorn`; on Debian that also removes everything that needs `python3` (certbot, cloud-init, netplan.io, unattended-upgrades, ...). `python3` is now kept, and a removal that apt says would take other packages with it is refused ([components.md](components.md)).
- **A failed download said only "check the address, the branch and the deploy key".** It now adds git's own reason, for example `Remote branch nosuch not found in upstream origin` or `repository '...' not found`.

## Repository addresses

- `https://host/owner/name` or `https://host/owner/name.git` (two to five path parts, an optional port, no user name or password in the address), or `git@host:owner/name.git` with the site's deploy key. `http://`, `file://`, local paths and anything else are refused.
- The download is shallow (`git clone --depth 1`), so the server must speak git's **smart HTTP**, as GitHub, GitLab, Gitea, Forgejo and `git http-backend` do. A repository published as plain files ("dumb HTTP", `git update-server-info` behind a web server) fails with `dumb http transport does not support shallow capabilities`.
- No host is refused: any name the server can reach works, including the server itself and private addresses. Only administrators with a fresh authenticator code can start a deploy.
- Over SSH the host keys of github.com, gitlab.com and bitbucket.org are pinned and checked strictly; any other host is trusted on first use for that one download.

## What a deploy does

1. Checks the site (a static site, an app, or a PHP site in release mode the panel manages), that Git is installed, and for a Node.js or Python app that its runtime is installed.
2. Downloads the branch or tag with `git clone --depth 1 --single-branch` into `releases/<date>-<time>/`, in a throwaway systemd unit as `nobody` (no privileges, read-only system, 256 MB, 240 s, no hooks, no submodules, objects checked). Only the newest commit of that branch arrives.
3. Gives the release to root (read-only for the web server and the app), deletes `.git`, and **removes every symbolic link** in it, without saying so (a committed `node_modules/.bin` loses its links; a layout made of links, like pnpm's, does not work: use npm's).
4. For an app, checks the file the runtime starts: `app` (Go), the entry file (Node.js), `module.py` or `module/__init__.py` (Python). A release without it is removed and nothing changes.
5. Switches `current` to the new release. For an app: writes the service again if this version renders it differently, restarts it, then checks for up to about 16 seconds that systemd reports it running and that `http://127.0.0.1:<port>/` answers with a status below 500. If not, `current` goes back to the previous release, the app is started there, and the new release is deleted; the error says so. A failed deploy of an app takes those 16 seconds.
6. Keeps the five newest releases plus the live one and deletes the rest.

A PHP site in release mode goes through the same download, then the steps of [PHP sites](#php-sites-release-mode) (the build check, the links into `data/`, the switch of the web server and the check over HTTP) instead of 4 and 5.

The job shows the result or the error; there is no build log. The app's own output is on its Logs card (`GET /api/v1/sites/{domain}/app/logs`). The list of releases records the repository, branch and time, not the commit. Release names have one-second precision.

## What the runtimes need

- **Go**: nothing. The program reads `PORT` and `HOST` (127.0.0.1) from its environment.
- **Node.js**: install **Node.js** from Components (Debian's `nodejs`, 20.19 on Debian 13). The service runs `/usr/bin/node <entry>` from `current`; `require()` finds the committed `node_modules`. Packages with native add-ons must be built for the server's Node.js and architecture before they are committed.
- **Python**: install **Python** from Components (`python3` and `gunicorn`). The entry is `module:callable` (for example `app.wsgi:application`); the service runs `python3 -m gunicorn --bind 127.0.0.1:<port> --workers 2 <entry>` from `current`, which is on the import path. Dependencies come from two places only: pure-Python packages committed as folders at the top of the repository (as `node_modules` for Node.js), and Debian packages (`python3-flask`, `python3-django`, ...) that an administrator installs outside the panel. There is no virtualenv and no `pip install`, so packages with compiled parts that Debian does not ship cannot be used. An import that fails stops the workers, the check after the start fails, and the previous release is put back.
- Every app runs as its own user with a read-only release; it can write only to `/var/www/<domain>/data`. Python cannot write `__pycache__` there, which only costs start-up time.

## Rollback

- Rollback points `current` at an earlier release that is still kept and restarts the app. Nothing is downloaded again. For a static site or an app it does **not** run the check after the start: look at the site after a rollback. A PHP site in release mode is checked after a rollback, and the result is reported ([PHP sites](#php-sites-release-mode)).
- The panel keeps the five newest releases and the live one.

## Environment variables

- Stored encrypted by the panel, per site.
- Written to `shared/.env`, `0600`, owned by root. systemd reads it when it starts the app and hands the values to the app as environment variables; the site's user cannot read the file.
- There is no build step and no build log, so values never pass through one.

## Download security

- The download runs as `nobody`, not root and not the site's user, in a throwaway sandboxed unit with memory, task and time limits, no access to home folders or panel secrets, and only the new release folder writable.
- Nothing from the repository runs during a deploy: no hooks, no submodules, no build. The app runs the new code only when it is started, as the site's user, in its own sandbox.

## PHP sites (release mode)

Built on 2026-12-03 from phase 1 of [php-deploy-design.md](php-deploy-design.md). **Tested on a real server, Nginx only** (2026-12-03: Debian 13, PHP 8.4 with OPcache on, 442 MB of RAM), with a hand-made Laravel-shaped build (front controller, `vendor/autoload.php`, `artisan`, `bootstrap/cache`), not a real Laravel app:

- Artifact mode: key, upload, activation; the web server configuration names `releases/<id>/public`; a page requested in a loop during a switch showed the new build from the first answer after the reload and never the old one again, without a PHP-FPM reload; the check's own request already reached the new code. A file written under `storage/` stayed across releases. A second build, a rollback, a build answering 500 (put back, the new release deleted, the build stays in the waiting list). Refused: `.env`, `storage/`, `.git`, a build without `vendor/autoload.php` (the composer message), and at upload a link, a hard link and a `..` name.
- Deploy from Git of a deploy branch with `vendor/` committed (served from the server itself over smart HTTP), a branch holding `.env` refused, the commit recorded. The plain preset (the release itself as web root) with a persistent path of your own.
- Nginx `disable_symlinks if_not_owner`: the agent's `public/storage` link is served; a link the site's user plants in `data/storage/app/public` to a root-owned file, or that folder swapped for a link to `/etc`, is not served (the request falls through to `index.php`); a link to the site's own file is served.
- The site's user swapping `data/storage`, a folder inside it, `data/` or `releases/` for a link to `/etc`: the next deploy is refused with a clear message and nothing outside the site changed; PHP could not read through such a link (`open_basedir`).
- A task on `artisan` from `current/`, a worker process restarted on the new release after a switch, the page cache emptied after a switch, a backup and a restore (links, `.env` and `storage/` back), and a backup after the restore.
- **Found and fixed** on that server: a Git deploy of a PHP site failed for every site (the downloader could not reach the site's 0750 folder; it now downloads beside the sites and the tree is moved in); a restore left `releases/` 0700 and the records 0600 (the site answered "File not found" and the next backup failed); a Git release did not record its commit.
- **Not run:** Apache (`SymLinksIfOwnerMatch`) and Caddy, the front-controller preset, a real Laravel or Symfony app, the check behind a site password or without `curl`, the file manager and SFTP of a release-mode site, `isolation: service`, OPcache filling up.

A PHP site takes deployments only in **release mode**, and release mode can be turned on only for a **new or empty** PHP site (its `public/` holds nothing but the placeholder page, no tasks, processes, SFTP accounts, WordPress or staging pair): Deployments tab, "Use releases", or `josjis releases on SITE --preset laravel` (administrator, fresh code). Converting a site that already holds an app is not built (phase 3).

- **Presets.** Laravel (web folder `public/`, forced), front controller (Symfony and most frameworks; `public/` by default) and plain PHP (the release itself by default; then every file of the release can be requested except dotfiles, so keep `vendor/` and `composer.json` out of such a release or use `public/`). WordPress and Nextcloud are not offered.
- **Where things are.** Each release is `/var/www/<domain>/releases/<id>/`, root's, read-only to the site, **no execute bit anywhere**. The web server configuration names the live release itself (`root .../releases/<id>/public`), not `current`; a switch re-renders, checks and gracefully reloads the web server, and puts the old configuration back if it is refused. PHP-FPM is not reloaded. `current` is written after the switch, for processes and tasks.
- **The site's data** lives in `/var/www/<domain>/data/` (the site's user's) and is linked into every release, by the agent, with fixed relative targets (`storage -> ../../data/storage`): Laravel `storage` and `.env` (plus `public/storage -> ../../../data/storage/app/public`, what `artisan storage:link` would make), Symfony `var/log`, `var/sessions` and `.env.local`, and up to five more paths you name (`public/uploads`, ...; the agent does not create these in `data/`: make the folder or file there yourself, or writes to it fail). The agent makes Laravel's `storage/` skeleton once. **Write `.env` yourself** in `data/` with the file manager; the panel's environment variables are not written into it (a later design). A persistent path under the web folder (`public/uploads`) is served as it is, and with the plain PHP preset a `.php` file the site writes there would also run; the Laravel and front-controller presets run only `index.php`.
- **Writable in a release**: only Laravel's `bootstrap/cache` and Symfony's `var/cache`, given to the site's user in each release (the framework writes PHP there that it includes).
- **What a build may not hold**, refused as a whole with the name in the message: `.git` at any depth, anything at or under a persistent path (`storage/`, `.env`, `public/storage`, ...), any link, device or pipe. A Laravel build without `vendor/autoload.php`, `artisan` or `public/index.php` is refused ("run composer install in CI"); a front-controller build needs `index.php` in its web folder.
- **The check before a switch** (phase 2, run on a real server with Nginx 2026-12-04): for the Laravel and front-controller presets the panel first sends one request for the health path to the new release's `index.php` through the site's own PHP-FPM socket (FastCGI), before any visitor can reach it. An answer of 500 or more switches nothing; no answer or an answer it cannot read counts as "not checked" and the check after the switch decides. Not run before a rollback.
- **The check after a switch**: an unprivileged `curl` asks the site through the web server on this machine (`--resolve <domain>:443|80:127.0.0.1`, no redirect followed) for its health path (`/` by default; Laravel 11 and later answer `/up`), five tries two seconds apart. A **500 or more on every try, or no answer, puts the previous release back** (record, web server, `current`, processes) and deletes the new one. 401, 403 and redirects pass but are reported as "did not reach your code" (a password, an address rule or a forced redirect answers first). Without `curl` the check is skipped and the result says so. After a switch (and after a put-back) the page cache is emptied and the site's enabled processes are restarted; those that did not restart are named in the result.
- **Rollback** (`deploy.rollback`, `josjis releases rollback SITE ID`) is the same switch to a kept release, with a shorter check (three tries) whose result is reported but puts nothing back. **Code only: the database is never rolled back.**
- **Migrations do not run as part of a deploy.** Nothing from a build runs as part of a deploy: no `composer`, no `npm`, no `artisan`, no `bin/console`, no `php`. Prepare the release, run its migration (after a backup) and its caches as separate steps, then switch: see [release commands](#release-commands-phase-2-run-on-a-real-server-with-nginx-2026-12-04) (phase 2, **unit-tested only**). A task on `artisan` with `migrate --force` run once from the Tasks tab still works, without the backup and the order. Prefer migrations both versions of the code can run on (add a column first, remove it in a later release).
- **Processes and tasks** run `php /var/www/<domain>/current/<script>` from `current/`; besides `.php` files, exactly `artisan` and `bin/console` are allowed as scripts (`artisan queue:work`, `artisan schedule:run`, `bin/console messenger:consume async`).
- **Files and SFTP.** The file manager opens the site's folder: `releases/` and `current` read-only, `data/` writable. New SFTP accounts land in `data/`.
- **Backups** of the site keep the live release, `data/` and `tmp/`, not the other releases. A restore makes each release root's and read-only again, gives back its writable folders, makes its links again from its record, and points the web server and `current` at the live one. A backup made before release mode is refused for a site in release mode.
- **Deploy on push** works (no commands run, ever: a webhook can neither prepare a release nor run a command): the Deployments tab and the API warn that a pushed release that needs a migration runs on the old schema until someone runs it. The `dir` (subfolder) option is refused for PHP: deploy the top of a deploy branch.
- **Not available for a site in release mode yet** (each refuses with a message): WordPress tools, one-click installs, the object cache, read-only code mode (a release is read-only already), staging, previews, pushes, site sync and moving to another server; the preset in the Performance tab is fixed once a release is live.

Known limits, plainly: the site's user owns `/var/www/<domain>`, so its code could rename `releases/` aside and put a folder of its own there (the same weakness as read-only code mode; the threat model says so). Seen on the real server: a `releases/<live id>/` made by the site's user is served until the next deploy; that deploy makes `releases/` root's again and goes live, a rollback to the planted folder is refused, and the planted folder stays in `releases/` (and in the list) until removed by hand. PHP's own `rename()` is enough for this; it needs no `allow_exec`. On Caddy, a link the site's own code plants in `data/` (possible only with `allow_exec`) is followed when served; Nginx gets `disable_symlinks if_not_owner` and Apache already has `SymLinksIfOwnerMatch` for that. OPcache keeps compiled scripts of old releases until its memory is full and resets itself.

### Release commands (phase 2, run on a real server with Nginx 2026-12-04)

Built on 2026-12-03 from phase 2 of [php-deploy-design.md](php-deploy-design.md#as-built-phase-2). **Run on a real server on 2026-12-04** (Debian 13, PHP 8.4, Nginx, MariaDB; a small Laravel-shaped and a Symfony-shaped app made for the test, not real Laravel or Symfony; details in [todo.md](todo.md#verified-on-a-real-server-lightsail-debian-13-442-mb-of-ram-2026-12-03)). What was not run is listed there.

The rule, exactly: **nothing from a build or a repository runs as part of a deploy**, and a webhook never prepares a release or runs a command. What an administrator can do, with a fresh authenticator code, as separate steps:

1. **Prepare** a release instead of switching to it: "Prepare" on a build from CI, "Prepare only" on Deploy from Git, `josjis releases prepare SITE --artifact SHA256` or `--repo URL --ref BRANCH`, or `"prepare": true` on `POST /api/v1/sites/{domain}/deploy` and `.../artifacts/{sha256}/activate`. The release is checked, made read-only and linked to `data/` exactly as for a deploy, and is **not live**. At most three at once; each waits 24 hours, then it is removed. A prepared release cannot be rolled back to; it can be discarded.
2. **Run a command** from the preset's fixed list on it (or on the live release, when you say so): `josjis releases run SITE COMMAND --release ID` (or `--live`), "Run a command" on the Prepared releases card, `POST /api/v1/sites/{domain}/releases/{id}/run`. You choose an id; you never type a command line:
   - Laravel: `migrate` (`php artisan migrate --force`), `config-cache`, `route-cache`, `view-cache`, `event-cache`, `optimize`, `optimize-clear`.
   - Symfony (front-controller preset): `doctrine-migrate` (`php bin/console doctrine:migrations:migrate --no-interaction --allow-no-migration --env=prod`), `cache-clear`, `cache-warmup` (both `--env=prod`).
   - Plain PHP: none. `storage:link` is not offered: the panel makes `public/storage` itself.
3. **Switch** to it: "Switch", `josjis releases switch SITE ID`, `POST /api/v1/sites/{domain}/releases/{id}/switch`. Before the switch the panel asks the new release's `index.php` for the health path **straight through the site's own PHP-FPM** (Laravel and front-controller presets): an answer of 500 or more switches nothing. Then the switch and the HTTP check of phase 1; if that fails, the previous release is put back and this one stays prepared.

**A migration needs a backup first.** You name the database the site uses (`--backup-db mariadb:shop`, the picker in the dialog); it must be a database the panel made **and** the one your settings name (`DB_DATABASE` or `DB_URL` in `data/.env` for Laravel; `DATABASE_URL` in `data/.env.local`, or the release's own `.env`, for Symfony), on the same engine. An encrypted backup of it is taken and kept at least a week; if the backup fails, the migration does not run. **A rollback of the code never rolls back the database. The backup is the way back** (Backups, restore that file: it replaces the whole database). Prefer migrations both versions of the code can run on.

**How a command runs.** As the site's user, with the release's own code, in the sandbox of the site's processes: the release is the working folder and **read-only** (except `bootstrap/cache` or `var/cache`), `data/` and `tmp/` writable, the rest of `/var/www` hidden, no privileges, no listening socket, the site's outgoing-network rules, the database reachable over its local socket or the loopback address, 512 MB, and **ten minutes** at most, after which the command and every process it started are stopped. PHP's command line **ignores the pool's `disable_functions`**, so the command can run programs, as every task and process can: the sandbox is the wall. A command on a prepared release shares `data/` (storage, `.env`, caches) and the database with the live site: a cache command clears shared caches, a migration changes the database the live site is using.

**What you see.** The task shows the exit code and the output (the first 2 KiB and the last 6 KiB; known secrets from the site's env files replaced by `[filtered]`, terminal colours removed). A non-zero exit is a failed task. The audit log records the site, the release, the command, the database, the backup and the exit code, **never the output**. Only one release action runs per site at a time.

### GitHub Actions for a Laravel site

Make an artifact key for the site (it must be in release mode first) and store it as `JOSJIS_ARTIFACT_KEY`; then activate each build on the Deployments tab with your code. For a release that needs a migration, prepare it instead, run `migrate` (and `optimize`), then switch, as the comment at the end of the workflow shows.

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
          php-version: '8.4'                  # the server's PHP version for this site
          extensions: mbstring, intl, pdo_mysql
      - run: composer install --no-dev --optimize-autoloader --no-interaction --prefer-dist
      - run: npm ci && npm run build          # Vite: public/build
      # Do NOT run config:cache or optimize here: it would bake this runner's paths and secrets into the build.
      # Run them on the server instead, as release commands (below).
      - run: |
          tar -czf build.tar.gz \
            --exclude=./.git --exclude=./node_modules --exclude=./storage \
            --exclude=./public/storage --exclude=./.env --exclude=./tests .
      - name: Offer the build to the server
        env:
          JOSJIS_ARTIFACT_KEY: ${{ secrets.JOSJIS_ARTIFACT_KEY }}
          JOSJIS_URL: ${{ secrets.JOSJIS_URL }}
        run: ./josjis artifacts upload example.com build.tar.gz --branch "${GITHUB_REF_NAME}"
      # CI stops here: the key can only offer the build. A person then, with
      # their own session and authenticator code (never from CI):
      #   josjis releases prepare example.com --artifact <sha256 printed above>
      #   josjis releases run example.com migrate --release <id> --backup-db mariadb:shop
      #   josjis releases run example.com optimize --release <id>
      #   josjis releases switch example.com <id>
```

For Symfony use the front-controller preset, `APP_ENV=prod composer install --no-dev --optimize-autoloader`, and `--exclude=./var --exclude=./.env.local` (do not run `composer dump-env prod` in CI: it writes the runner's secrets into `.env.local.php`). For Deploy from Git, commit the same tree to a deploy branch (a workflow that pushes the built tree, `vendor/` and `public/build/` included, to `deploy/main`), never `storage/` or `.env`, and deploy that branch. The PHP extensions the app needs must be installed on the server (Components); the build's PHP version should match the site's. Never run a workflow that uses the key on a pull request from a fork.

## Per-branch previews

A preview is a temporary copy of a static site or app, built from one branch, under its own address (`feature-login-217d2b.preview.example.com`), protected by a password, hidden from search engines, with an empty environment and no database. It never touches the live site. **Caddy only**: Caddy gets a certificate for each preview name by itself; with Nginx or Apache the panel refuses and says why.

1. Once: an administrator sets the **preview domain** (Deployments tab, Previews, Settings; or `josjis previews config --preview-domain preview.example.com`), after pointing a wildcard DNS record (`*.preview.example.com`) at the server. The most previews at once (3 by default, at most 10) and the days a preview lives (7 by default, at most 30) are set there too.
2. Per branch: an administrator presses **Preview a branch** (the build comes from the site's own Git repository, the one auto-deploy or the last Git deploy used) or **Preview** on a waiting CI build tagged with a branch (`?branch=` or `--branch`). A fresh authenticator code is asked for, and the password of the preview is shown once.
3. Pressing it again for the same branch refreshes the preview. It is removed by hand, when the branch is deleted (the signed webhook of [webhooks.md](webhooks.md)), or when its days are over.

Nothing makes a preview without a person: pushes, uploads and pull requests (including those from forks) never do. There is no way to name another repository. On a small server an app preview is refused when free memory is low (about 96 MB each, with 192 MB kept in reserve); static previews cost no memory. See [artifact-deploy-design.md](artifact-deploy-design.md) for the details.
