# Still to do

What is known and not done after 0.33.1. Each item says why it matters and what a fix looks like. Items that came out of the independent review of 0.33.0 are marked **review**; the accepted trade-offs of that review are in [the threat model](threat-model.md#known-trade-offs-reviewed-in-0330).

## Security

- **Backups and `wp.clone` read site trees as root, by path** (review). Same class of problem that `wp.push` had until 0.33.1: a site can swap a folder for a link while root copies it. Fix: read the tree as the site's own user in a sandboxed unit (as `siteTarArgv` does in `internal/actions/wppush.go`), or use the fd-based copier. Also look at `incident` restores and the quarantine copy.
- **One Redis for all sites** (review). A site with a Redis login can run `EVAL` (the WordPress plugin needs it) and freeze Redis for every site, and it can list the key names of other sites. Fix: one Redis instance per site on its own unix socket, with its own `maxmemory`. Until then a watchdog that runs `SCRIPT KILL` when Redis answers BUSY would limit the damage.
- **Auto-heal restarts a service an administrator stopped on purpose** (review). Record a stop made from the panel and skip that service until it is started again, or add a maintenance flag per service; also skip while a component job runs.
- **`josjis apply`: a key left out of the file means "reset to the default"** (review). Today removing protection needs `--yes`, which is a guard, not a fix. Better: an absent `access`, `aliases` or `preset` means "do not touch" (pointers in the model), and an explicit `"access": {}` means "none".
- **Passwordless sign-in accepts synced passkeys** (review). Offer a setting that refuses credentials flagged as backed up for passwordless sign-in, and warn in the dialog that turns it on.
- **Public status page behind a CDN** (review). The rate limit keys on the last `X-Forwarded-For` entry, so behind two proxies everyone shares one bucket. Add a number of trusted proxy hops.
- A **passkey sign counter that is non-zero but does not rise** locks the key out for ever and counts towards the account lock (review). Warn or relax for synced credentials.

## Not tested on a real system yet

- **Wildcard certificates through Cloudflare** (needs a Cloudflare token).
- **SFTP**: restarting the bind mounts after a restore, and the clean-up after a half-failed removal, only ran against fakes. Run a real restore with an SFTP account signed in.
- **In-panel update 0.33.0 to 0.33.1** (the 0.32 to 0.33 step passed).
- **S3 through the panel itself.** The client was tested against a real S3 server (rclone), but the panel refuses loopback and private endpoints, so a full "back up and see it in the bucket" run needs a bucket on a public address.
- **Apache and Caddy with the newest features** (SFTP, the filter on Apache with real traffic, staging push on a server that uses Caddy).
- **Passkeys on a physical key or a phone.** The ceremony passed with Chrome's virtual authenticator only.

## Product

- **Uptime: a "site" monitor uses public DNS**, so a site whose DNS is not pointed at this server yet shows as down. Offer "check this server directly" (connect to the local web server with the site's name), with the same address guard.
- **Site tabs.** Ten tabs is a lot. Group them, or move rarely used ones (Tasks, Activity, Processes) under one.
- **The Access tab is long** and has two things with nearly the same name: "Block known scanners" (by user agent) and the request filter group "Scanner paths" (by path). Rename one and put the request filter on its own tab.
- **Mobile**: the drawer, tiles and dialogs were checked at 375 px by script. Look at them on a real phone.
- **The first request after a PHP setting changes** can answer 502 for a moment while the pool reloads. Check that the reload is graceful.
- Light theme (the UI is dark only).

## Build and tooling

- **`node tools/fonts.mjs` and `livepages.mjs` fail now and then** with `design/build/fonts.css` missing when they are chained after `uibuild.mjs`; running them again works. Find out why (a race with the output folder being rewritten?) and make `make ui` one step.
- **The screenshot script** (`tools/` and the scratch scripts used for the README images) cannot sign in any more since the sign-in page changed for passkeys; keep a script in the repository that does, so the README images can be retaken.
- **MinIO no longer publishes container images**, so the S3 test instructions in `docs/` should name `rclone serve s3` instead. The opt-in test is `go test ./internal/s3 -run TestLiveS3` with the `JJ_S3_*` variables (see the comment in `internal/s3/s3_live_test.go`).
- Remove the leftover `.claude/worktrees` of the agents that built 0.33.
