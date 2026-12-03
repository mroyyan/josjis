# Previews made by a push, without a person

Status: **design only, nothing here is built.** It extends the per-branch previews of [artifact-deploy-design.md](artifact-deploy-design.md#as-built-per-branch-previews) and the webhook of [webhooks.md](webhooks.md).

## What exists today

* A preview is made only by `preview.create` (administrator, fresh second factor). It is `site.stage` with nothing to copy (own user, folders, port and process; empty environment; no database; tasks off; outgoing mail blocked; `noindex`; a random password for the user `staging`, shown once to that administrator), then the branch is deployed into the copy from a waiting artifact or from the live site's **own** repository with the live site's deploy key.
* The signed webhook of a site does exactly two things: a push to the configured branch redeploys live (`deploy.auto`), and a deleted branch removes that branch's recorded previews (`preview.branchgone`). A push to any other branch answers `other branch ignored`: **a webhook does not even refresh an existing preview today.** Pull-request events are ignored.
* Limits: at most `max` previews on the server (3 by default, at most 10), `days` of life (7, at most 30), an app preview refused below about 288 MB of `MemAvailable`, one creation at a time. The panel's scheduler runs `preview.expire` every hour.
* Nothing from a repository is built on the server. A Git deploy downloads committed files (`git clone --depth 1` as `nobody` in a throwaway `systemd-run` unit with hooks off, `protocol.allow=never` except https/ssh, `fsckObjects`, no submodules, 256 MB memory, 240 s); `.git` is removed, links are stripped, the release becomes root's. A static site's files are served; an **app's committed program is run** as the site's user.

The wish: an opt-in mode where a push to a new branch creates its preview by itself.

## The threat, plainly

Automatic creation changes **who can make something run on the server**. Today it is an administrator with a fresh code. With this mode it is whoever can make the signed webhook fire for a matching branch.

| Who | What they can do with auto mode | Why |
|---|---|---|
| Anyone with write access to the repository (people, bots, CI tokens with `contents: write`, GitHub Apps, a stolen contributor account) | Create a branch and get its files served (static) or its program run (app) on this server, within the limits below | A push needs no review. Branch protection usually guards only `main`; any other branch name is free unless the repository restricts who may create it |
| A fork's author | Nothing | A fork's push fires the fork's own webhooks, not this repository's. Pull-request events stay ignored. The clone source is always the live site's own repository, never a parameter, so a fork's commits cannot be fetched even by a forged payload (a `refs/pull/N/head` ref is not a branch and is refused) |
| Someone holding the webhook secret (GitHub HMAC key, or GitLab token) | Forge a push for **any branch that already exists in the repository**, including old, stale ones; trigger clones of names that do not exist (each fails in the sandbox) | The secret proves the request, not the code. They cannot choose the code: it is fetched from the real repository with the deploy key. They can resurrect an old branch with known holes as a password-protected preview |
| A flood of branches (a script, a misbehaving bot, a compromised account) | Use up the caps, the creation rate, Let's Encrypt's certificate budget and disk | Bounded by the limits below; at the cap, creations are dropped and an alert is raised |
| The code of a preview | Same as any site: run as its own user in its own sandbox | A static preview runs nothing on the server. An app preview runs the branch's program: **that is remote code execution, as an unprivileged sandboxed user, for everyone with push access.** Today that power belongs to whoever can land code on the auto-deploy branch, which is usually protected; auto app previews would hand it to every writer of any matching branch |

Two consequences shape the whole design:

1. **Phase 1 creates static previews only.** A static preview serves files and runs nothing on the server. App previews come later, opted in separately, with a tighter sandbox (see "Phases").
2. **The repository decides who may create branches.** The panel cannot know who pushed beyond what the signed payload says. The real control over "who" is the host's: GitHub rulesets ("Restrict creations" for `preview/**`) or GitLab protected branches with "Allowed to push and merge" on a wildcard. The UI says so next to the switch.

A further risk that already exists with manual previews and grows with automatic ones: **cookie tossing.** JavaScript on `x.preview.example.com` can set a cookie for `example.com`, which the live site will receive. For auto mode the preview domain should be a **separate registered domain** (for example `example-preview.dev`) or the live sites must not trust cookies they did not set. The panel cannot stop this; it warns when auto mode is switched on and the preview domain shares its registered domain with a site of the server.

## The opt-in setting

Off by default, per live site, set by an administrator with a fresh second factor. It lives in the **agent's** record (`/var/lib/josjis-agent/previews.json`, next to the existing settings), written only by a new admin + sensitive action, so the unattended action that creates previews cannot widen it (a panel bug that skipped a check still meets the agent's copy).

| Field | Form | Default | Bounds |
|---|---|---|---|
| `auto` | on / off | off | needs: Caddy, a preview domain set, the site's webhook (auto-deploy) set up, a static site (phase 1) |
| `prefixes` | a list of branch-name prefixes, matched literally from the start, case-sensitive | `["preview/"]` | 1 to 5 entries; each `[a-z0-9][a-z0-9._-]{0,30}/` (lower case, ends with `/`); the part after the prefix must be non-empty. No regular expressions, no globs, no "every branch" |
| `pushers` | optional list of user names allowed to trigger creation (GitHub `pusher.name`, GitLab `user_username`) | empty = anyone the repository lets push | at most 10, `[A-Za-z0-9-]{1,39}`. It narrows; it is only as true as the signed payload |
| `auto_max` | most automatic previews of this site at once | 2 | 1 to 5, and at most the server's `max` minus 1 |
| `auto_days` | days an automatic preview lives after its **last** push | 3 | 1 to 14 |
| `auto_per_hour` | new automatic previews of this site per rolling hour | 3 | 1 to 10 |
| password | one access password for all automatic previews of the site | generated, shown once when auto mode is switched on | rotatable (fresh code); stored only as the Caddy basic-auth hash in the agent's record |

Never matched, whatever the prefixes say: tags; the live site's own auto-deploy branch (that one deploys live); a ref that is not `refs/heads/...`; a branch that fails `GitRef` or is over 100 characters; a deleted branch (it removes instead).

## Hard limits

Every number is enforced in the agent, where the counters are kept in the same record, so they survive a restart of the panel.

* **Per site:** `auto_max` automatic previews at once. Previews made by a person do not count against it but do count against the server cap.
* **Per server:** the existing `max` (at most 10) covers manual and automatic previews together, and **automatic previews can use at most `max − 1` slots**, so a person can always make one.
* **Memory:** the existing check (96 MB per app preview, 192 MB reserve). In phase 1 automatic previews are static and use none; the check applies unchanged when apps arrive.
* **Rate:** `auto_per_hour` new previews per site, and a fixed **10 new automatic previews per hour per server**. Refreshes of existing previews are limited separately: per branch at most one every 2 minutes (pushes in between are merged into the next), and 30 per site per hour.
* **Certificates:** a fixed **20 new preview names per rolling 7 days per server**. Let's Encrypt allows 50 certificates per registered domain per week, and that budget is shared with every live site under the same registered domain. A refresh reuses the name and the certificate Caddy already holds.
* **Disk:** creation is refused when `/var/www` has under 2 GiB free; after the clone a release over 512 MiB is removed and the creation refused. The clone itself has no disk quota (a `systemd-run` unit cannot cap bytes written); this is a check after the fact, not a hard bound, and the UI help says so.
* **Lifetime:** `auto_days` from the last push. A preview whose branch keeps receiving pushes lives on; the per-site cap bounds how many.
* **Queueing vs dropping:** there is no persistent queue. At most **2 automatic creations wait** per server (separate from the 4 deployments that may wait), each for at most 10 minutes for the task slot, as `runHookDeploy` does. A newer push for a branch that is already waiting replaces the waiting one. Anything beyond is **dropped**, never deferred.
* **At the cap** (site cap, server share, either rate or the weekly name budget): the push is answered `202 {"result":"preview skipped","reason":"..."}`, nothing is created, an audit row is written, the branch goes on the site's "skipped" list (the last 10, shown in the UI with the reason and a button to make it by hand), and the alert `preview.cap` is raised (at most once per site per 6 hours). An existing preview is **never** removed to make room.

## What an automatic preview gets, and what it never gets

Gets: its own site (user, folders), the branch's committed files, `X-Robots-Tag: noindex, nofollow` and a disallow-all `robots.txt`, basic auth with the site's automatic-preview password, outgoing mail blocked (the `smtp` network limit), tasks and processes copied **switched off**, an expiry.

Never gets: any live environment value (it starts empty, and the future "copy chosen variables into a preview" will be offered for person-made previews only), a database (none; "a database for a preview" stays a manual feature), live-only values, the live site's aliases, a way to name another repository, an artifact (phase 1), an unprotected address (the `unprotected` choice of `site.stage` is not reachable from auto mode).

## Build safety

Nothing is built. Auto mode uses the same download as a Git deploy: the clone runs as `nobody` in a throwaway sandboxed unit with the deploy key handed in as a systemd credential, Git hooks and system/global config off, only https and ssh, pinned host keys for the big hosts, objects checked, no submodules, no tags, depth 1; the result is made root's before anything looks at it, `.git` is removed and links are stripped. The cloned files never see the key.

What that means for a hostile branch: its content is **code the repository's writers pushed**. For a static preview it is HTML and JavaScript served to visitors who have the password, under the preview domain (phishing or cookie tossing, above). For an app preview it would be a program run on the server; that is why apps wait for phase 2, where an automatic app preview additionally gets the network limit `strict` (no outbound connections at all) unless the administrator chose otherwise for automatic previews, `MemoryMax` and `CPUQuota` on its unit, an `auto_apps` switch of its own, and a per-site cap of one.

The deploy key is the live site's read-only key. Auto mode does not widen what it can read (it could already read every branch), and it is never given to the preview.

The commit that was built is recorded: before `.git` is removed the agent reads `HEAD` and the branch's ref (regular files, read on descriptors, 40 or 64 hex characters). If it differs from the payload's `after` (a newer push raced in), both are recorded and audited.

## Authenticating the webhook

Unchanged and reused: GitHub HMAC-SHA256 over the body, GitLab's token compared in constant time, every failure `404`, a rate limit per sender address, a 10 MB body cap, the delivery id and a hash of the body remembered for an hour (`hookGuard`).

Added for creation:

* **Repository match.** The payload's repository (`repository.ssh_url` / `clone_url` for GitHub, `project.git_ssh_url` / `git_http_url` for GitLab) must be the site's own repository. A secret reused across repositories cannot create previews of the wrong one. (The clone would use the right repository anyway; this stops the creation early and is audited.)
* **Freshness (GitHub).** `repository.pushed_at` is inside the signed body; a delivery whose push is older than one hour is ignored for creation. This closes replay after the in-memory hour (or a panel restart that forgot it).
* **Idempotence.** The agent skips a creation or refresh when the branch's preview already holds that commit. This holds across restarts and is the only replay defence GitLab gets beyond the hour (its token signs nothing).
* **Pushers.** When `pushers` is set, the payload's pusher must be on the list.

## Cleanup

* **Deleted branch:** the existing `preview.branchgone` already removes recorded previews of that site and branch; automatic ones are recorded the same way.
* **Expiry:** the existing hourly `preview.expire`, using the last-push expiry.
* **Stuck or half-made creations.** Today the record is written only at the end, so an agent killed between `site.stage` and the record leaves a site that no removal action can see. Fix (it helps manual previews too): write a `creating` record (site name, branch, start time) **before** `site.stage`; turn it into a normal record on success; remove it with its site on failure. `preview.expire` removes `creating` records older than one hour, with their site. The automatic job has a 10-minute limit in the panel (the clone itself stops at 240 s), and the agent action a 15-minute timeout.
* **Auto mode switched off:** existing automatic previews stay until they expire; a button removes them all at once (fresh code).

## Audit and alerts

* Every automatic creation, refresh, skip and failure is audited in the panel under actor `webhook`, action `preview.auto`, target the preview's name, with `branch`, requested commit (`after`), built commit, pusher and result (`created`, `refreshed`, `skipped: <reason>`, `failed: <message>`). The agent's own audit log records the action call as always.
* Alerts (new names in `notifications.go` and cooldowns in `notify`): `preview.auto_created` (on by default: a new public address now serves pushed content; 0 cooldown), `preview.cap` (6 hours per site), `preview.auto_failed` (1 hour per site). `job.failed` is not reused, so they can be routed apart.

## Agent actions

| Action | Role | Second factor | Parameters | Notes |
|---|---|---|---|---|
| `preview.autoconfig` | admin | yes | `domain`, `auto`, `prefixes`, `pushers`, `auto_max`, `auto_days`, `auto_per_hour`, `password_hash` (bcrypt, from the panel) | checks every bound above; refuses unless Caddy, a preview domain, auto-deploy and (phase 1) a static site |
| `preview.autocreate` | operator | no | `domain`, `branch`, `commit` (the payload's `after`), `pusher` | creates or refreshes. It takes **no** hash, repository, folder, password or `unprotected`; the agent re-checks the opt-in, prefixes, pushers, caps, rates, weekly names, disk and kind from its own record. Classed `EffectChange` in `permissionDocs`, with the same argument as `preview.branchgone`: it can only make what an administrator's setting allows |
| `preview.status` | operator | no | unchanged | adds the auto settings (never the hash), counters and the skipped list |

The registry rule "making a site is an administrator's act" is bent here on purpose, the way `preview.expire` bends the rule for removal. That needs a line in the threat model's "Known trade-offs".

## Panel, API, CLI and UI

* `handleHook`: after the signature and dedup checks, a push to a branch that is not the auto-deploy branch, on a site with auto mode, goes to a new `runHookPreview` (bounded waiting as above) instead of `other branch ignored`. Sites without auto mode behave exactly as today.
* API: `GET /api/v1/sites/{domain}/previews/auto` (operator, `deployments:read`), `PUT .../previews/auto` (admin, fresh code; the password comes back once as `secret` when auto mode is first switched on), `POST .../previews/auto/password` (admin, fresh code; a new password, applied to existing automatic previews), `DELETE .../previews/auto/all` (admin, fresh code). Tokens never reach the write routes.
* CLI: `josjis previews auto show|set|password|clear DOMAIN`.
* `josjis apply`: **not** included. Switching on unattended creation should stay a human act with a code.
* UI (Deployments tab, Previews card): an "Automatic previews" section per site with the switch, the prefixes as chips, the pushers, the three numbers, the password (shown once, rotate button), the repository advice ("restrict who may create `preview/` branches on GitHub/GitLab") and the cookie warning when it applies. The preview list gains a badge (`by push` / by user name), the branch, the short commit and "expires 3 days after the last push". A "Skipped" list shows the last 10 refusals with a "Make it now" button (the existing manual flow). The server settings show "new preview names this week: n of 20".

## Tests to write

* The opt-in is off by default; with it off, a signed push to a new branch creates nothing (keeps `TestAPreviewIsNeverMadeFromAWebhookOrAPullRequest` true for sites without it).
* Prefix matching is literal: `preview/x` matches `preview/`; `previewx`, `Preview/x`, `x/preview/y`, `preview/` (empty rest), tags, the auto-deploy branch and `refs/pull/1/head` never do; `preview.autoconfig` refuses prefixes outside the closed form (regex characters, `*`, upper case, no trailing `/`, more than 5).
* `preview.autocreate` refuses with no setting in the agent's record even if the panel calls it (panel-bug line); refuses any extra field (`sha256`, `repo`, `unprotected`, `password`).
* Caps: per site, the server share (`max − 1`), per-site and per-server rates, the weekly name budget, disk floor and the post-clone size; at each cap nothing is created, nothing is removed, the audit row and one `preview.cap` alert are written, the branch is on the skipped list.
* Waiting: a third waiting creation is dropped; a newer push for a waiting branch replaces it; refresh merging within 2 minutes.
* Webhook: wrong repository in the payload, stale `pushed_at`, the same commit twice (across a simulated panel restart), a pusher not on the list, a fork-shaped payload, a GitLab replay after the hour: none creates.
* The preview has an empty environment, no database, `noindex`, the site's auto password, tasks off and `smtp` blocked; a static live site only in phase 1 (an app site is refused by `preview.autoconfig` and by `preview.autocreate`).
* A creation killed between `site.stage` and the final record is cleaned by `preview.expire` after an hour; a `creating` record younger than that is left alone.
* The built commit is read from the clone and recorded; a differing `after` is audited.
* Route audit: the new write routes refuse tokens; the GET needs `deployments:read`.
* Real-server checks (todo): a real GitHub and GitLab push to `preview/x` on Caddy, the certificate, the password, the deletion, a burst of 20 branches against the caps.

## Phases

0. **Groundwork that helps manual previews too:** the `creating` record and its sweep; recording the built commit; the disk floor and size check; the repository-match check in the webhook. Run manual previews on a real Caddy server first (still open in [todo.md](todo.md)); automatic creation on top of an untested base would hide its bugs.
1. **Static sites, Git source, this server only.** `preview.autoconfig`, `preview.autocreate`, the per-site password, the limits, refresh of matching previews on push, audit, the three alerts, the UI section, the tests above.
2. **Apps**, behind `auto_apps`: network `strict` by default, memory and CPU limits on the unit, one automatic app preview per site, only after manual app previews have run on a real server and the 96 MB estimate is measured.
3. **Artifacts and other servers.** A tagged CI upload may create or refresh a preview only when its `?commit=` matches the commit the signed webhook reported for that branch within the last hour, so a leaked artifact key alone cannot create one. Previews on a managed server through `/hooks/{server}/{domain}`.

## Open questions (with the recommended answer)

1. **Static only in phase 1?** Recommended: yes. Automatic app previews give remote code execution to every writer of a matching branch; ship them later, opted in separately, with `strict` networking.
2. **Must auto mode require the site's auto-deploy webhook, or may a site have a "previews only" webhook?** Recommended: require it in phase 1 (it already holds the repository and the secret); add a previews-only hook later if someone needs previews without auto-deploying live.
3. **Prefix list only, or also an "every branch" option?** Recommended: prefixes only, default `preview/`. "Every branch" invites the flood and makes the repository's branch rules useless as a control.
4. **The `pushers` allow-list in phase 1?** Recommended: yes, optional and empty by default; it is cheap and the strongest control the panel itself can offer.
5. **One shared password per site for automatic previews, or one per preview?** Recommended: one per site, shown once and rotatable; nobody is there to read a per-preview password.
6. **Should a push also refresh previews a person made?** Recommended: yes for static ones whose branch matches the prefixes; never for a person-made app preview in phase 1.
7. **Require a separate registered domain for previews when auto mode is on (cookie tossing)?** Recommended: warn, do not require; many people have one domain. Revisit if a real site is affected.
8. **Lifetime counted from the last push, with no absolute ceiling?** Recommended: yes, 3 days by default; the per-site cap bounds the count, and a living branch keeps its address.
9. **Alert on every automatic creation by default?** Recommended: yes; a new address serving pushed content is worth a message, and it can be muted.
