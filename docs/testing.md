# Testing

## Automated

```sh
make test     # vet and tests with the race detector
make vuln     # govulncheck
make fuzz     # short fuzz run on the input validators
```

Two kinds of test look at the whole program rather than one feature:

* **Registry audit** (`internal/actions/registry_audit_test.go`): every registered action is given hostile input (wrong shapes, unknown fields, trailing data, oversized documents, traversal and injection) and must refuse it without panicking, running a command or changing a file. Their audit targets are checked for leaked secrets.
* **Route audit** (`internal/web/routes_audit_test.go`): the real route table is read from `server.go`, so every API route, including ones added later, is checked to refuse anonymous callers and lower roles, and to demand the CSRF token.

The site sync tests (`internal/actions/sitesync_test.go`) use real tar archives and a real `os.Root` extraction in a temporary folder, with hostile names, links, devices, duplicates, limits and tampered packs; the failover tests (`internal/web/failover_test.go`) walk every combination of evidence through the verdict and prove the watcher never calls promote and the promote refuses while anything answers. Neither has run against two real servers.

Fuzz targets run with `go test -fuzz`: `FuzzActionParams`, `FuzzDecode` (actions), `FuzzValidateURL` (notify) and the validators.

Two more checks are opt-in and sit outside `make test`:

* **UI build check** (`make ui-check`): builds the web UI twice and fails if the output differs or a stray file appears. `make ui` is `node tools/build.mjs`, which runs the steps in order in staging folders and stops at the first failure.
* **End-to-end tests** (`make e2e`, [tools/e2e](../tools/e2e/README.md)): sign in to a running panel and exercise passkeys (headless Chrome with a virtual authenticator), every confirmation dialog, and a 375 px wide layout. They take the panel address and a test administrator from environment variables and refuse to run against anything but loopback unless `JJ_E2E_ALLOW_REMOTE=1`. The `e2e` workflow (started by hand) installs a release on a runner and runs the API part of them.

The same sign-in is used to retake the README screenshots: `node tools/e2e/readme-shots.mjs` (1440x900, dark theme) writes `docs/img/*.png` from a panel that has sample sites.

The unit and web tests run against fake runners and file systems. That is fast and thorough about validation, but it cannot see problems that only exist on a real server (sandbox rules, file permissions, programs that are missing). So changes to the agent, the unit files or the installer are also tried in a VM.

## On a real server (VM)

Any Debian 13 or Ubuntu 24.04 machine works; a throwaway VM is best. A 512 MB VM is a good size because it matches the smallest target.

1. Build the release binary: `CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o josjis ./cmd/josjis`
2. Copy it to the server and run `sudo ./josjis setup`.
3. Create the administrator: `sudo -u josjis josjis init-admin --data /var/lib/josjis`
4. Start the services: `sudo systemctl enable --now josjis-agent josjis-panel`
5. Open an SSH tunnel with the port the setup printed (it is also in `/etc/josjis/panel.env`): `ssh -L PORT:127.0.0.1:PORT you@server`, then sign in at `http://localhost:PORT`.
6. Exercise each area: install a web server, add a site, install Git and a database engine, create and drop a database, deploy a public repository, roll back, set an environment variable, create a token.
7. Check the sandbox: `systemd-analyze security josjis-agent.service josjis-panel.service`, and look for blocked system calls with `sudo dmesg | grep type=1326`. The syscall number is in the line; `ausyscall <number>` names it.

Verify the audit logs afterwards: `josjis audit-verify --db /var/lib/josjis/panel.db` and `--file /var/lib/josjis-agent/audit.log`.

Also checked this way: the installer from a real release (a tampered download is refused), package installs, tuning, PHP sites and WordPress, an app as a systemd service, encrypted backups decrypted offline with the wrong key refused, and the firewall (changes undone after 90 seconds, rules loaded again after a reboot).

Containment was tried the way an attacker would: a webshell in one site trying to read another site, run shell commands, write outside its folder, run PHP from uploads, send mail, or read the panel's data, on each of Caddy, Nginx and Apache, with the shared pool and with a private PHP service. Read-only code, the file check against wordpress.org's checksums, the scanner, isolation, secret rotation and restoring a website from a backup were run on a real WordPress site.

Problems found this way so far: missing data folders, an agent sandbox that listed folders that did not exist yet, blocked `chown`, a socket directory the panel could not enter, package installs and `caddy validate` that need rights the agent sandbox deliberately lacks, folders created private by the agent's umask, a runner allowlist that had drifted from the code, `runuser` needing syscalls the sandbox should not allow, and the agent's file layer refusing to list or create the very folders it is allowed to use.
