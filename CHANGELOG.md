# Changelog

All notable changes, newest first. Versions follow [SemVer](docs/versioning.md).

## [0.3.0] - 2026-12-01

### Added
- Tuning profiles (tiny, small, medium, large) chosen from the server's RAM and CPU, with settings for MariaDB and PostgreSQL. The agent shows the plan, writes a managed drop-in, restarts the service, and restores the previous file if the restart fails. A file JosJis did not write is never overwritten.
- First-run setup page (`/setup`): pick a web server, runtimes and databases, see the memory budget for this server, and install and tune them in one go. The dashboard links to it while nothing is installed.
- `GET /api/v1/tuning` and `POST /api/v1/tuning/{component}/apply`.

### Changed
- `josjis setup` creates `/etc/mysql`, `/etc/postgresql` and `/etc/php`, which the agent may now write to.

## [0.2.1] - 2026-12-01

### Changed
- The units set `GOMEMLIMIT`, so panel and agent memory does not creep up during long sessions.
- `install.sh` accepts `JOSJIS_BASE` to install from a mirror or a local copy of a release; checksums are still required.

## [0.2.0] - 2026-12-01

### Added
- The panel shows its version under the logo once you are signed in, and `GET /api/v1/settings` reports it.
- A single `VERSION` file, a changelog check in the tests, and a release check that the tag matches the version.

### Changed
- CI runs only when started by hand, to save runner minutes.

## [0.1.0] - 2026-12-01

First tracked version. Everything built so far:

- Two-process design: unprivileged web panel and a root agent that only runs a fixed list of typed actions.
- Sign-in with argon2id, TOTP and recovery codes; sessions, CSRF protection, rate limiting, lockout; hash-chained audit logs.
- Dark web UI with self-hosted fonts and a strict CSP: sign in, dashboard, logs, settings, components, websites, deployments, environment variables, databases, API tokens.
- Install web servers, runtimes and databases from the distribution's repositories, with a fresh second factor.
- Websites on Caddy, static deploys from Git with rollback, PostgreSQL and MariaDB databases, encrypted environment variables, scoped API tokens.
- Installer (`install.sh`, `josjis setup`), hardened systemd units, release workflow with checksums and build provenance.
- Tested end to end on Debian 13 in a 512 MB VM.
