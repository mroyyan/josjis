# Deploying a build from CI, and per-branch previews

Status: **design only, not built.**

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
