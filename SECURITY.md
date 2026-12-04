# Security policy

## Reporting a vulnerability

Please do not open a public issue for security problems. Report privately through GitHub: open the repository's **Security** tab and choose **Report a vulnerability** (private vulnerability reporting, <https://github.com/mroyyan/josjis/security/advisories/new>). Only the maintainers can see the report, and it stays private until a fix is released. There is no e-mail address or PGP key for reports.

Include the version or commit, steps to reproduce, and the impact you expect. A panel that is reachable from the internet (the opt-in public mode) makes a report about sign-in, sessions, rate limits, the certificate handling or the installer especially valuable: say if you tested against a public panel you own.

You get an answer within a few days. This is a small project run by one maintainer, so there is no bounty; reporters are credited in the release notes unless they prefer not to be.

## Scope

In scope: authentication and sessions, the panel/agent boundary, the agent's action list, input validation, the audit log, secret storage, network binding, and the installer.

Out of scope: vulnerabilities in applications you deploy, server misconfiguration outside the panel, and attacks that already require root on the server.

## Known limits

- Removing the newest audit entries leaves a valid chain prefix and is not detected by the hash chain alone. Ship the head hash elsewhere or make the file append-only with `chattr +a`.
- An attacker with root can change anything, including the encryption key and the audit log.
- If the panel account is compromised, an attacker can request any action in the agent's fixed list that the hijacked role allows. They cannot run arbitrary commands.

## How we work

- All input is untrusted and validated strictly before use.
- No shell is ever involved. Programs the agent may start are a fixed list.
- Every change to the agent's action list needs tests proving hostile input is rejected.
- Dependencies come from the official Go module proxy and are checksum-verified. `govulncheck` runs on every change.
