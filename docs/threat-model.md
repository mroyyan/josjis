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
