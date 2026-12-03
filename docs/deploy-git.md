# Deploy from Git

> **What is built.** The panel downloads a branch or tag into a new release and switches the site to it. It does **not** detect the project or run a build step: nothing from a repository is ever executed on the server. Commit the files to serve (static sites) or the finished program (apps: a Go binary named `app`, the Node.js entry file with `node_modules`, or the Python package). Releases live in `/var/www/<domain>/releases/`. Deploys can also run on push, see [webhooks.md](webhooks.md).

## What works and what does not

Deploy from Git copies the files of a branch or tag into a new release and switches the site to it. **It builds and installs nothing on the server.** The panel shows the same text on the Deployments page.

| Site | Works | What to commit | Tested |
|---|---|---|---|
| Static (React, Vue, Svelte, Astro, Hugo, plain HTML) | Yes | The finished files, for example the `dist` or `build` folder | Real server (Lightsail, Debian 13, 2026-12-03): deploy, a second commit, rollback, a branch that does not exist (site unchanged). Also unit tests |
| Go app | Yes | A compiled program named `app` (built for the server, for example `GOOS=linux GOARCH=amd64 CGO_ENABLED=0`) | Real server, 2026-12-03: deploy, a second commit, rollback; a release without `app` is refused; a program that exits at start is put back to the previous release |
| Node.js app | Yes, after the fixes of 2026-12-03 | The entry file and `node_modules`, committed (nothing runs `npm install`) | Real server, 2026-12-03, Node.js 20.19 from Components: deploy with a committed dependency, a second commit, rollback, a missing entry file refused, a crash at start put back, a deploy without Node.js refused. **Before the fix every Node.js app died at start** (see below) |
| Python app | Yes, after the fixes of 2026-12-03 | The package with the WSGI module, plus pure-Python dependencies as folders (nothing runs `pip install`) | Real server, 2026-12-03, Python 3.13 and Gunicorn 23 from Components: a standard-library WSGI app and one with a vendored package, a second commit, rollback, an import of a package that is not installed put back. **Before the fix every Gunicorn worker died at start** |
| PHP (Laravel, Symfony, WordPress custom) | **No** | Use SFTP or the file manager | Planned, design in [php-deploy-design.md](php-deploy-design.md) |
| Java, .NET, Ruby on Rails | **No** | No runtime for them in Josjis | Not planned |

Also not done on the server: `npm install`, `composer install`, `pip install`, `go build`, asset compilation, and database migrations. If the project needs any of them, run them in CI and offer the result as a build ([artifact mode](#deploying-a-build-from-ci-artifact-mode)), which works for static sites and Go, Node.js and Python apps; PHP sites are not covered by it yet.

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

1. Checks the site (a static site or an app the panel manages), that Git is installed, and for a Node.js or Python app that its runtime is installed.
2. Downloads the branch or tag with `git clone --depth 1 --single-branch` into `releases/<date>-<time>/`, in a throwaway systemd unit as `nobody` (no privileges, read-only system, 256 MB, 240 s, no hooks, no submodules, objects checked). Only the newest commit of that branch arrives.
3. Gives the release to root (read-only for the web server and the app), deletes `.git`, and **removes every symbolic link** in it, without saying so (a committed `node_modules/.bin` loses its links; a layout made of links, like pnpm's, does not work: use npm's).
4. For an app, checks the file the runtime starts: `app` (Go), the entry file (Node.js), `module.py` or `module/__init__.py` (Python). A release without it is removed and nothing changes.
5. Switches `current` to the new release. For an app: writes the service again if this version renders it differently, restarts it, then checks for up to about 16 seconds that systemd reports it running and that `http://127.0.0.1:<port>/` answers with a status below 500. If not, `current` goes back to the previous release, the app is started there, and the new release is deleted; the error says so. A failed deploy of an app takes those 16 seconds.
6. Keeps the five newest releases plus the live one and deletes the rest.

The job shows the result or the error; there is no build log. The app's own output is on its Logs card (`GET /api/v1/sites/{domain}/app/logs`). The list of releases records the repository, branch and time, not the commit. Release names have one-second precision.

## What the runtimes need

- **Go**: nothing. The program reads `PORT` and `HOST` (127.0.0.1) from its environment.
- **Node.js**: install **Node.js** from Components (Debian's `nodejs`, 20.19 on Debian 13). The service runs `/usr/bin/node <entry>` from `current`; `require()` finds the committed `node_modules`. Packages with native add-ons must be built for the server's Node.js and architecture before they are committed.
- **Python**: install **Python** from Components (`python3` and `gunicorn`). The entry is `module:callable` (for example `app.wsgi:application`); the service runs `python3 -m gunicorn --bind 127.0.0.1:<port> --workers 2 <entry>` from `current`, which is on the import path. Dependencies come from two places only: pure-Python packages committed as folders at the top of the repository (as `node_modules` for Node.js), and Debian packages (`python3-flask`, `python3-django`, ...) that an administrator installs outside the panel. There is no virtualenv and no `pip install`, so packages with compiled parts that Debian does not ship cannot be used. An import that fails stops the workers, the check after the start fails, and the previous release is put back.
- Every app runs as its own user with a read-only release; it can write only to `/var/www/<domain>/data`. Python cannot write `__pycache__` there, which only costs start-up time.

## Rollback

- Rollback points `current` at an earlier release that is still kept and restarts the app. Nothing is downloaded again. It does **not** run the check after the start (it must finish within 15 seconds): look at the site after a rollback.
- The panel keeps the five newest releases and the live one.

## Environment variables

- Stored encrypted by the panel, per site.
- Written to `shared/.env`, `0600`, owned by root. systemd reads it when it starts the app and hands the values to the app as environment variables; the site's user cannot read the file.
- There is no build step and no build log, so values never pass through one.

## Download security

- The download runs as `nobody`, not root and not the site's user, in a throwaway sandboxed unit with memory, task and time limits, no access to home folders or panel secrets, and only the new release folder writable.
- Nothing from the repository runs during a deploy: no hooks, no submodules, no build. The app runs the new code only when it is started, as the site's user, in its own sandbox.

## Open questions

- How to handle PHP: designed in [php-deploy-design.md](php-deploy-design.md) (no `composer install` on the server; `vendor/` comes from CI or the repository).
- Recording the commit of each release.

## Deploying a build from CI (artifact mode)

Building on the server costs memory and gives build tools access to the host. The alternative: build in CI and hand the server a finished `.tar.gz`. The design is in [artifact-deploy-design.md](artifact-deploy-design.md); in short:

1. An administrator makes an **artifact key** for the site (Deployments tab, "Artifact keys", or `josjis artifacts key-new SITE --name github`), with a fresh authenticator code. It is shown once. It can do one thing: `PUT /api/v1/sites/{domain}/artifacts/{sha256}`. It cannot deploy, read anything or call another route, and it expires in 90 days unless you choose otherwise.
2. CI uploads the build. The panel checks that the body's SHA-256 is the one in the address, that the file is a gzip tar of at most 256 MiB with only files and folders (no absolute names, `..`, links or device files), and keeps it **inert** in its own folder. The site keeps serving the old release.
3. The build shows as **waiting** on the Deployments tab and in `josjis artifacts SITE`. An administrator **activates** it with a fresh authenticator code, after comparing the hash with what CI printed. The agent unpacks it into a new release, switches the site and keeps the old release for rollback. For an app, the same check as a Git deploy follows the start: an app that does not run and answer on its port is put back to the previous release.

An API token can never start a deploy, and neither can an artifact key: the only way a build goes live is a person's code.

### GitHub Actions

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

## Per-branch previews

A preview is a temporary copy of a static site or app, built from one branch, under its own address (`feature-login-217d2b.preview.example.com`), protected by a password, hidden from search engines, with an empty environment and no database. It never touches the live site. **Caddy only**: Caddy gets a certificate for each preview name by itself; with Nginx or Apache the panel refuses and says why.

1. Once: an administrator sets the **preview domain** (Deployments tab, Previews, Settings; or `josjis previews config --preview-domain preview.example.com`), after pointing a wildcard DNS record (`*.preview.example.com`) at the server. The most previews at once (3 by default, at most 10) and the days a preview lives (7 by default, at most 30) are set there too.
2. Per branch: an administrator presses **Preview a branch** (the build comes from the site's own Git repository, the one auto-deploy or the last Git deploy used) or **Preview** on a waiting CI build tagged with a branch (`?branch=` or `--branch`). A fresh authenticator code is asked for, and the password of the preview is shown once.
3. Pressing it again for the same branch refreshes the preview. It is removed by hand, when the branch is deleted (the signed webhook of [webhooks.md](webhooks.md)), or when its days are over.

Nothing makes a preview without a person: pushes, uploads and pull requests (including those from forks) never do. There is no way to name another repository. On a small server an app preview is refused when free memory is low (about 96 MB each, with 192 MB kept in reserve); static previews cost no memory. See [artifact-deploy-design.md](artifact-deploy-design.md) for the details.
