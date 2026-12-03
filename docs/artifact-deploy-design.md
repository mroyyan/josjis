# Deploying a build from CI, and per-branch previews

Status: **artifact mode is built (unit-tested only, see "As built" below); per-branch previews are not built yet.**

## Why it needs a design

Today a site is deployed by the panel: it clones the repository with a deploy key and builds on the server (see [deploy-git.md](deploy-git.md)). Building on the server costs memory and gives build tools access to the host. A common alternative is to build in CI and hand the server a finished **artifact**.

The obstacle is a security rule that must not move: **an API token can never start a deploy**, because a deploy needs a fresh second factor. So CI cannot simply call `POST /deploy` with a token. Weakening that rule for convenience is not acceptable; the answer has to be a credential that can do *less* than a token, not more.

## A narrower credential: an artifact key

An **artifact key** is a per-site secret that allows exactly one thing: offering a build to that site. It cannot deploy, read anything, or call any other route.

* Created by an administrator for one site (fresh second factor), shown once, stored hashed. Revocable; expires in 90 days by default.
* Sent as `Authorization: Bearer jja_...` to one route only: `PUT /api/v1/sites/{domain}/artifacts/{sha256}`.
* The route stores a `.tar.gz` of at most a configured size into a **staging** area next to the site, named by its SHA-256, after checking that the hash of the body matches the name in the URL. Nothing is unpacked or run. The site keeps serving the old release.
* Every upload is audited with the key's name, size and hash.

## Activating an artifact is still a human decision

An uploaded artifact appears in the panel (and `josjis` CLI) as "waiting". An administrator activates it with a fresh second factor:

1. The agent unpacks it into a new release folder with the same extraction rules as backup restore (no absolute paths, no `..`, no links that leave the folder, size and file-count limits, `os.Root` confinement).
2. It runs the same health check and atomic switch as a Git deploy, and keeps the old release for rollback.

Two controls make this practical without breaking the rule:

* **Auto-activate for static sites** only, off by default, chosen by the administrator per site. A static site's files are served, never executed, so the risk of an unattended switch is limited to its content. PHP sites and apps never auto-activate.
* **A signed statement from CI** (optional): the artifact's SHA-256 can be pinned in a GitHub or GitLab release or tag that the panel already trusts through the webhook secret. Activation then only needs the person to click, not to compare hashes.

## Per-branch previews

A preview is a second, temporary site built from a branch.

* Name: `<branch-slug>.<preview-domain>`, where the preview domain is one the administrator sets once and points at the server with a wildcard DNS record.
* Certificates: Caddy can issue them on demand for the wildcard domain; Nginx and Apache would need a DNS-01 wildcard certificate, which needs a DNS provider's API credentials. Those credentials are exactly the kind of secret the panel avoids holding, so **previews are offered only with Caddy**, and with Nginx or Apache only over HTTP on a private network.
* Source: a preview is an artifact (above) or a Git deploy of that branch into its own folder. It runs with the same isolation as any site.
* Limits: a small fixed number of previews at once, each removed when the branch is deleted (webhook) or after a set number of days. No preview can read another site's files or environment variables; it gets its own empty environment unless the administrator copies values in.
* Safety: preview sites are not indexed (`X-Robots-Tag: noindex`), and are never created from a fork's pull request, because that would run an outsider's code.

## Tests required before building

* Upload with a wrong hash, an oversize body, a body that is not a gzip, and an archive with `../`, absolute paths, symlinks and device files: all refused before anything is unpacked.
* An artifact key cannot call any other route (route audit test).
* Activating twice, and rolling back after activation.
* A preview from a fork is never created.

## Open questions

* Whether auto-activation of static sites is worth the extra setting.
* Whether to support GitHub's artifact attestations as the proof of origin for an upload.

## As built: artifact mode

What the code does, and where it made a choice the design left open.

**The key.** `POST /api/v1/sites/{domain}/artifact-keys` (administrator, fresh second factor) makes a key `jja_<43 characters>` for one static site or app (`name`, `expires_days`, 90 by default, at most 365; at most ten active keys per site). The secret is returned once; only its SHA-256 is stored (table `artifact_keys`, migration 12). `GET` lists a site's keys (name, first characters, creator, last use, expiry; never the secret or the hash), `DELETE .../artifact-keys/{id}` revokes. Removing a site revokes its keys and deletes its waiting builds. The prefix is not the API token's (`jj_`): an API token on the upload route, and a key on any other route, are refused as a bad credential.

**The route.** `PUT /api/v1/sites/{domain}/artifacts/{sha256}` is guarded by its own wrapper (`artifactKey` in `internal/web/artifacts.go`) which accepts only `Authorization: Bearer jja_...`, never a cookie or an API token, and only for the key's own site (another site answers 403 and is audited). `authed` and `api` never look at such a key, so it reaches no other route; `TestAnArtifactKeyReachesNoOtherRoute` walks the real route table to prove it. The body is the `.tar.gz`; the optional query `?branch=NAME` tags the build with a branch (used by the previews). The cap is 256 MiB (`josjis panel --artifact-max-mb`, at most 2048). The body is streamed to a private temporary file in the panel's own folder while its SHA-256 is computed; if the hash differs from the one in the address the upload is refused. A check of every member then runs without unpacking (`actions.ScanArtifact`): it is **stricter than backup restore**, refusing the whole archive for an absolute name, `..`, a backslash, an empty or over-long name part, a name twice, any link, device file or pipe, no files at all, or a size over 2 GiB unpacked or 100,000 files (the decompressed size is capped while it is read, so a gzip bomb stops early). Only then is the file renamed to `<sha256>.tar.gz` with a record `<sha256>.json` (size, files, key name, branch). Mode 0600, folder 0700. Nothing is unpacked or run, and the live site is untouched.

**Where it waits.** In the panel's data folder, `/var/lib/josjis/artifacts/<domain>/`, not literally "next to the site": the panel runs unprivileged and cannot write `/var/www`, and a file under a site's folder could be served. The agent reads it from there (it is a fixed path in the agent, never a parameter). At most five builds wait per site; two uploads run at once; each key and each address may upload 20 a minute (burst 6); wrong keys draw from the sign-in budget of the address, as bad API tokens do. Every upload writes two audit rows, `started` (before anything is stored; if the audit cannot be written, nothing is) and `ok` or `refused`, with the key's name (`key:<name>` as the actor), the size, the hash, the file count and the branch.

**Activation.** `POST /api/v1/sites/{domain}/artifacts/{sha256}/activate` (administrator, fresh second factor, a background task) runs the agent action `artifact.activate`: it opens the waiting file without following links, copies it into the agent's own folder (`/var/lib/josjis-agent/artifacts`) while hashing, and refuses if the hash is not the name (so a panel that swapped the file after the administrator saw the hash gets nowhere), scans it again, unpacks it as root into `releases/<id>` with the same Go code and `os.Root` confinement as a site file sync (`readSyncTar`: no member can leave the folder, links are never created, entry, file and byte limits), verifies the unpacked tree against the scan's tree hash, sets modes (`u=rwX,go=rX`), checks that an app has its program, records the release (`ReleaseMeta` gained `artifact` and `branch`), switches `current` with the same atomic symlink replacement as a Git deploy, prunes old releases (five kept) and, for an app, restarts it. The health check is the one a Git deploy has: the service must start. Unlike a Git deploy, an app that does not start puts the previous release back and the failed one is removed. The old release stays and `deploy.rollback` returns to it. A failed activation keeps the build waiting. A successful one deletes the waiting file.

**Waiting builds** are listed by `GET /api/v1/sites/{domain}/artifacts` (operator; the `deployments:read` token scope) and discarded by `DELETE .../artifacts/{sha256}` (administrator). The Deployments tab has a "Builds from CI" card and a keys card; the CLI has `josjis artifacts ...` ([cli.md](cli.md)).

**Not built.** Auto-activation of static sites (the open question; the answer here is no: an unattended switch is exactly the thing the design is careful about, and it would need its own setting and tests). The signed statement from CI (a pinned hash in a release or tag). GitHub artifact attestations. Artifacts for PHP sites (a PHP site has no release folders; deployments are for static sites and apps, as for Git). Artifacts on another managed server: the build is kept on the server that runs the panel, so the Deployments card is hidden when another server is selected.
