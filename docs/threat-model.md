# Threat model

What Josjis protects, from whom, and which test fails if a protection is removed.

## What is worth protecting

| Asset | Why it matters |
|---|---|
| Root on the server | The agent runs as root. Anything that can make it run what it likes owns the machine. |
| Panel accounts and sessions | They are the way to the agent. |
| Site data and secrets | Files, database passwords, environment values, backups and their key. |
| The other sites on the server | One hacked site must not become all hacked sites. |

## Trust boundaries

```
 browser ──HTTPS/HTTP──▶ panel (user josjis, no privileges) ──unix socket──▶ agent (root, sandboxed)
                                                                                    │
                                                          closed list of typed actions, no shell
                                                                                    ▼
                                                     systemd, package manager, files in a few folders
```

* The browser is untrusted. Everything it sends is validated again by the panel.
* The panel is trusted less than root. It can only ask for registered actions, and the agent checks role and second factor itself.
* Site code (PHP, Node, Go apps) is untrusted. It runs as its own user, in its own sandbox.
* Downloads (packages, WordPress, WP-CLI, releases, the update itself) are untrusted until verified.

## Attackers and what stops them

| Attacker | Goal | Defence | Checked by |
|---|---|---|---|
| Anyone on the network | Guess or brute-force a login | argon2id, lockout with growing delay, rate limits per address and per account, second factor on every account, one error message for every credential problem | `internal/web` login, lockout and rate tests |
| Anyone on the network | Skip sign-in on some route | Every `/api/v1` route is wrapped by a guard; the route table is read from the source, so a new route is covered automatically | `TestEveryAPIRouteIsGuarded`, `TestEveryGuardedRouteRefusesAnonymousAndLowerRoles` |
| A malicious web page | Make a signed-in browser act | Same-origin check, CSRF token on every state-changing route, strict cookies, Host allow-list against DNS rebinding | `TestEveryStateChangingRouteNeedsTheCSRFToken`, host and cross-site tests |
| A stolen session cookie | Reuse a session | Cookie is bound to the browser's user agent, idle and absolute timeouts, sessions end on password change, role change, disable or reset | session tests, account tests |
| A stolen password only | Act as the user | Second factor at sign-in; a fresh code (5 minutes) for anything sensitive, replay of a code is refused | reauth and replay tests |
| A phishing site | Collect a password and a code and replay them | Optional passkeys: the browser signs only for the panel's own origin, the user is verified on the device, each challenge is used once and expires in two minutes, a lower sign counter is refused ([passkeys.md](passkeys.md)) | `internal/webauthn` and passkey tests with a software authenticator |
| A low-privilege user | Do admin work | Role checked by the panel and again by the agent; tokens never exceed their owner's role and never run second-factor actions | role matrix tests, token tests |
| A compromised panel process | Run commands as root | No action runs a command line. Parameters are typed and strictly decoded, paths stay inside a few folders, programs come from a short allow-list | `TestEveryActionRefusesHostileInputWithoutSideEffects`, `FuzzActionParams`, runner allow-list test |
| A bug in an action | Crash or confuse the agent | Panics become ordinary failures; audit entry is written before anything runs, and if it cannot be written nothing runs | `TestAPanickingActionDoesNotTakeTheAgentDown`, audit-failure test |
| A malicious site | Read or change other sites | Own user, own group, private PHP service option, closed folders, no shell functions, outgoing network policy, read-only code mode | containment tests, run on a real server (see testing.md) |
| A tampered download | Get code running as root | HTTPS only, published checksums required and compared in Go, the new program is test-started in a sandbox before it replaces anything, the old one is kept | update tests |
| An admin who pastes a hostile webhook address | Make the panel call internal services (SSRF) | https only, no credentials, public addresses only, checked on the address actually dialled, no redirects | `TestValidateURL`, `TestTheDialRefusesInternalAddresses...`, `FuzzValidateURL` |
| A network attacker, or a stranger who finds the relay port | Manage or impersonate another server | The relay needs a client certificate whose fingerprint was authorized on that server (checked at every handshake), TLS 1.3 only; the panel accepts only the pinned server certificate; the relay listens on private addresses only | `internal/relay` tests |
| A compromised source server during a site copy | Plant files on the target | The target checks a hash of what arrived against what the source declared (this detects damage, not a lying source), never replaces an existing site, removes links from the unpacked files, and only builds a site under a valid domain name; a source that is compromised can still send hostile site files, as any site upload could | `internal/actions/transfer_test.go` |
| Someone with a database or backup copy | Read secrets | Secrets are sealed with XChaCha20-Poly1305 bound to what they belong to; backups are encrypted per chunk and detect truncation and reordering | secretbox and backupcrypt tests |
| Someone who edits the logs | Hide their tracks | Hash-chained audit logs, append-only in the database, verified at start and with `josjis audit-verify` | audit tests |
| A stolen artifact key (a leaked CI secret) | Get code running on a site | The key can only `PUT` a build for its one site; it cannot activate, read, list or call any other route; the build is kept inert, checked (hash, gzip, every member name and type, size) and never run until an administrator activates it with a fresh code. Worst case: the waiting list fills with junk (five at most, rate limited) or a hostile build waits for a careless click; revoke the key and discard the build | `TestAnArtifactKeyReachesNoOtherRoute`, `TestAKeyOpensOneRouteForOneSiteOnly`, `TestUploadRefusesBadBodiesBeforeKeepingAnything`, `TestAKeyStopsWorkingWhenRevokedExpiredOrTheSiteIsRemoved`, `TestKeyAndUploadRateLimits` |
| An API token (or anyone with one) | Start a deploy | Tokens never reach the activation, discard or key routes (session only, fresh code); the artifact upload route accepts only `jja_` keys | `TestAnAPITokenCanNeverActivateOrDiscardOrMakeKeys` |
| A stranger who can send a signed webhook (or holds the hook secret) | Remove previews, or make the server build their code | A signed push for a deleted branch removes only recorded previews of exactly that site and branch; no event creates a preview or builds anything (pull requests and forks are never looked at, and a preview's repository is the site's own, never a parameter) | `TestADeletedBranchRemovesItsPreviewsAndNothingElseOnTheSignedHook`, `TestAPreviewIsNeverMadeFromAWebhookOrAPullRequest`, `TestPreviewFromGitUsesOnlyTheSitesOwnRepository` |
| A preview (code of a branch) | Reach live data | The preview is its own site with its own user, port and folders; it gets an empty environment, no database and no live-only values (`site.stage` is given nothing to copy), tasks switched off, outgoing mail blocked, and a password; live is only read | `TestPreviewFromAnArtifactIsAProtectedCopyAndLiveIsUntouched`, `TestAnAppPreviewRunsItsOwnReleaseOnItsOwnPort` |
| A hostile build archive | Write outside the release, fill the disk or run on the host | Refused as a whole before unpacking: absolute names, `..`, links, devices, pipes, duplicate names, more than 100,000 files or 2 GiB unpacked (capped while decompressing); unpacked by Go code under `os.Root`, verified against a tree hash, modes normalised (no setuid); the activation hashes the file as it copies it, so a swapped file is refused | `TestScanArtifactRefusesHostileArchives`, `TestUnpackerConfinesMembersWithoutTheScan`, `TestActivateRefusesWhatDoesNotMatch` |

## What an action may never do

* Run a shell, or accept a program name, argument list or free-form path from a client.
* Return or log a secret. Targets written to the audit log are checked against a marker value (`TestTargetsNeverPanicOrLeakSecretValues`).
* Change anything before its parameters are fully validated.
* Be added without a plain-language description: the Security > Agent permissions page is built from the registry, and a test fails if a description is missing or stale.

## What is not defended against

* **Root on the server.** Whoever has it owns Josjis too.
* **A compromised panel that is authorized on other servers.** It controls all of them (see multi-server.md).
* **PostgreSQL replication ([replication.md](replication.md)).** The replication user can only read the WAL stream, only from one address, over TLS, with a random password that only the two agents see. The link does not check the primary's certificate, so someone who can take over the private address could pose as the primary and feed the replica false data; keep it on a private network you control. `pgrepl.replica` replaces a server's data, so it refuses a server that has databases and keeps the old folder; the copy runs in a sandbox that can reach only the primary's address. Tests: the password never appears in a command line, files PostgreSQL reads keep the postgres owner, and a failed copy puts the old data back.
* **Kernel and hypervisor bugs.** Sandboxing narrows what a hacked site can reach; a kernel exploit goes around it.
* **A malicious or careless administrator.** Administrators are trusted with everything the registry offers.
* **Malware the scanner does not know.** The built-in scanner and optional ClamAV catch common patterns only. Read-only code, containment and backups are what limit the damage.
* **Phishing of the authenticator and the password together.** There is no hardware-key support yet.
* **Compromise of the release pipeline.** Checksums come from the same release as the binary; build provenance (`gh attestation verify`) is the second check once the repository is public.
* **Denial of service** by a flood of requests beyond the rate limits.

## Reporting

See [security.md](security.md#vulnerability-disclosure).

## Team access and per-site activity (feature F)

A viewer or operator can be limited to a list of sites, and an API token can be limited to a list of sites when it is made. The worry is a limited user (or token) reaching another site, server-wide data, or a stronger user's work: a confused deputy.

**One check, default deny.** `scopeServe` (internal/web/sitescope.go) runs inside `authed` and `api`, so it covers every guarded route, including routes that features add later. For a limited principal: a route under `/api/v1/sites/{domain}` passes only when `{domain}` is valid and exactly one of its sites (the router has unescaped it once; upper case, a trailing dot, `..`, encoded slashes and NUL are refused); `GET /sites` is filtered (only `sites` and `webserver` are kept; an answer that does not parse is not passed on); a job is visible only when its action is a known site task and its target is one of its sites; its own account, sign-out, reauth, `/me`, `/settings` and `/openapi.json` are allowed. Everything else is refused with 403 and an audit entry `scope.denied`. Roles still apply inside the allowed sites.

**Visible server-wide: nothing but the version.** The dashboard, `/system`, `/traffic`, components, databases, backups (of any site), firewall, Docker, servers, updates, security, settings, users, tokens, notifications and the audit log are refused. Pages for those send a limited user to `/sites`.

| Path an attacker might try | Why it fails |
|---|---|
| Another site's routes, tricks on the name | exact match against the validated list; matrix test over every route in the package |
| The site list, search | filtered server side; the UI search works on the filtered list |
| A job started by an admin (`/jobs/{id}`, SSE `/events`) | only site tasks of an allowed site; component, backup, update, Docker and transfer tasks never |
| The audit log | admin only; the Activity tab shows time, user, plain action and result of one site, never target, detail or IP |
| Backups, file manager, WP login links, Adminer | backups are server-wide (refused); files, WP login and Adminer are admin-only and an admin is never limited |
| The server cookie (pick another server with a site of the same name) | any selected server is refused for a limited principal |
| Becoming admin | the database refuses to limit an admin and to promote a limited user (triggers), and the check refuses everything if it ever finds both |
| Widening a token | no route changes a token; the database refuses to update or delete a live token's list; the token's list is intersected with its owner's |
| MCP server and CLI | they use tokens, so the token's list applies to them like to any client |
| Webhooks and notifications | incoming hooks use the site's own secret; outgoing alerts go to the admin's address and are not readable by a limited user |

**Limits.** A limited operator sees the names of other panel users who acted on its sites (in Activity). Changes to a site are recorded under its name by the same check (`site.METHOD:route`), but activity on another managed server under the same name is not separated for unlimited users. A user created with a limit exists for a moment without it (the UI sets the limit before showing the sign-in details, and the user cannot sign in before the admin passes them on).

## Known trade-offs (reviewed in 0.33.0)

An independent review of the code added in 0.33.0 found nothing that bypasses the password, the authenticator code, the lockout or the fresh-code rule. These points are accepted or still open, and are written down here so nobody has to find them again.

| Point | What it means | Why it stays, or what to do |
|---|---|---|
| **Lua in the shared Redis** | A site that has a Redis login can run `EVAL`, because the WordPress Redis plugin needs it for selective flush. An endless script makes Redis answer BUSY to every site until it is killed. | Two layers. **Default (shared Redis):** Redis starts with `busy-reply-threshold 2000`, and a watchdog (the panel's `redis.unstick` every minute, as `scheduler`) sends `SCRIPT KILL` when `PING` answers BUSY, then writes an audit entry and sends `redis.stuck`/`redis.unstuck`. It does **not** prevent the blocking (it lasts up to about a minute per script, and a site can start the next script at once), cannot kill a script that already wrote data (then only a Redis restart helps and the alert says so), and does not remove the site's login. **Opt-in per-site instance** (`redis.instance.create`): the site's cache runs in a Redis server of its own, so the script blocks only that site; `redis.instance.unstick` (same watchdog, same actor) kills the script or, if that fails, restarts that one instance, which holds only a cache. Sites that stay on the shared Redis keep the shared-mode limits. `redis.secure` restarts the shared Redis. |
| **Per-site Redis instance** | The instance runs as the site's own user, so PHP of that site can signal it, read its process environment, and, in the instant a status check runs, read the instance admin password from the environment of the short-lived `redis-cli` unit (it runs as the same user). With it the site could `CONFIG SET` its own instance (raise `maxmemory`, change `busy-reply-threshold`) and nothing else. | The password gives admin of **that site's own instance only**: no other site, no shared Redis, no file the site could not already write as its user (`enable-protected-configs no` and `enable-debug-command no` keep `CONFIG SET dir` and `DEBUG` off, `MODULE` is off, no TCP port, no network in the unit). The unit's `MemoryMax`, `TasksMax` and `MemorySwapMax=0` hold whatever the site does with `maxmemory`. The socket folder is 0700, so no other site can enter it. The ACL file is root-owned (group: the site), so the site cannot rewrite its own rules and have them loaded after a crash. Not prevented: a site that kills its own instance only hurts itself (systemd restarts it after 2 s). |
| **Synced passkeys as the only factor** | With passwordless sign-in on, a passkey kept in a cloud account (iCloud Keychain, Google, a password manager) is the only thing between that cloud account and the panel. | It is the person's choice and is off by default. Mitigated: an administrator can turn on "Refuse synced passkeys for passwordless sign-in" (Account page), which is enforced when passwordless sign-in is turned on and again at the sign-in itself. Still open when the setting is off: use a hardware key or a device-bound passkey for an administrator, or leave passwordless sign-in off. Sensitive actions still ask for the authenticator code. Related, accepted: a synced passkey whose sign counter does not rise is accepted and noted in the audit log, because several synced authenticators misreport it (non-synced keys are still refused). |
| **Key names in Redis** | The key pattern limits reading and writing, but `SCAN`, `DBSIZE` and `SELECT` are not limited by it. A site can list the names of other sites' keys, not their values. | Names are prefixed with a hash of the domain, not a secret. |
| **Staging is trusted by live** | A push gives the staging site's owner everything it carries to live: code, must-use plugins, `.user.ini`, options such as `active_plugins`, and (unless users are kept) its users. | By design. A compromised staging site compromises live at the next push, so push only from a staging site you trust. |
| **Staging of static, PHP and app sites is trusted by live** | Same as above: a push gives the staging site's owner everything it carries to live: files, the variables an administrator ticks, and (when replaced) the whole database. A promoted app release runs as the live app with the live environment. | By design: push only from a staging site you trust, tick only variables you mean, and read the plan. The copy itself cannot reach live data: it has its own database and password, live-only variables are left out, and a copy is refused if the live database's name or password would remain in it. |
| **A push interrupted by a crash** | If the agent dies in the middle of a push the live site can be left in maintenance mode (the 503 page) and, for PHP, with the new tree swapped in. Nothing clears the flag by itself. | The next push is refused with a message; "Undo the last push" (Staging page of the live site) puts files and environment back and switches maintenance off; the pre-push backups are kept for at least a week and named in the push's error. |
| **The password of a copy is shown once** | The first administrator to read the finished task gets it; another administrator who reads it first takes it. It lives in the panel's memory until read (or until the task list drops it) and is never stored. | Set another on the copy's Access page. Operators and the event stream never carry it. |
| **Uptime monitors as a port probe** | An administrator can aim a TCP monitor at any public host and port, and the stored error phrases differ (refused, timed out). | Only administrators create monitors. It is the same reach an administrator already has with a shell on the server. |
| **Status page behind a CDN** | The public status page and `/hooks/` limit requests per address using `X-Forwarded-For`. With the default one trusted hop the last entry is used, so behind a CDN plus a local proxy everyone shares one bucket. | Start the panel with `--trusted-proxy-hops 2` (the number of proxies in front) so the visitor is picked from the right place; see [uptime.md](uptime.md). A wrong, too-high number makes the panel fall back to the connection's address, never to a forgeable entry. |
| **Auto-heal and a service stopped on purpose** | Auto-heal restarts a service that is stopped, including one an administrator stopped deliberately. | Press Pause for the service in the Auto-heal card first (it is skipped until resumed or restarted from the panel); every service is skipped while a package job runs. See [autoheal.md](autoheal.md). |
| **`josjis apply` and absent keys** | A site in `josjis.json` that has no `access` key is read as "no access rules", so applying it removes password protection and address rules. | The dry run shows it, and removing protection needs `--yes`. Export first and edit that file instead of writing one by hand. |

| **Site sync copies files off the server** | A site pushed to another server is as exposed as that server. The target's folder is root-only, but anyone with root there has the files, and the web-served copy of a site's secrets (config files, `.env`) is in them. | Off until an administrator turns it on per site, with a fresh code; uploads are left out by default. Choose a target at least as trusted as this server. Nothing flows back, and the copy never becomes a live site by itself. |
| **An operator can place a verified pack on a target** | The `sitesync.*` actions are operator level so the scheduler can run them. An operator-level caller on the target can write a pack into the sync store of any domain name. | The store is root-only and not served; a pack must pass the path, link, size and hash checks; three releases are kept per site and 200,000 files or 8 GiB is the cap. It cannot touch a live site or any path of its choosing. |
| **No automatic failover** | A dead primary stays dead until an administrator promotes the replica. | Deliberate: the panel's server is not an independent third vote and a closed action list cannot power a machine off, so an automatic promote could create two primaries. The alert and the fenced, confirmed promote are the safe middle ([replication.md](replication.md#why-there-is-no-automatic-mode)). |
| **Failover evidence is only as good as its vantage points** | A partition that hides the primary from the replica's server, the panel's server and its own agent, while it keeps serving the sites, looks like a dead primary. | The administrator must confirm the old primary is switched off or cut off from the writers; the panel cannot know. The probes sit on three different paths and any single answer blocks the promote. |
| **A compromised panel and the waiting builds** | The waiting builds sit in the panel's own data folder, so a compromised panel can add, delete or replace them. | It cannot activate anything (that needs an administrator's fresh code, checked by the agent), and the agent refuses a file whose hash is not the one the administrator was shown (it copies and hashes in one pass before unpacking). It can plant a hostile build with a plausible name: compare the hash with what CI printed before activating. |
| **A hostile build that is activated** | An administrator who activates a build puts its files on the site. A static site serves them; an app runs the program in it. | By design: activating is the human decision. The agent refuses archives with links and devices and keeps the release root-owned and read-only to the site, but cannot judge a program. Build in CI you trust, protect the key, and do not run key-using workflows for forks. |
| **Operator-level removal of previews** | `preview.branchgone` (the webhook) and `preview.expire` (the scheduler) are operator level and need no second factor, so the panel can call them unattended. | They take no path and no site name that is not already a recorded preview: they can remove only sites that `preview.create` (an administrator with a fresh code) made, found in the agent's own record. A site that merely looks like a preview is untouched (`TestRemovingPreviewsByHandByBranchAndByAge`). Someone holding the webhook secret can delete previews, not anything else. |
| **Previews are many certificates and a little memory** | Each preview gets its own certificate from Let's Encrypt and, for an app, a running process. | A cap on previews at once (3 by default, 10 at most), and an app preview is refused when free memory is below about 288 MB. Previews expire after 7 days by default. |
