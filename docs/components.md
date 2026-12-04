# Component matrix

> Status today: Caddy, Nginx, Apache, Go, Node.js, PHP-FPM, PostgreSQL, MariaDB, Redis, MongoDB (from MongoDB's own repository, as an explicit step; checked on Debian 13 amd64, see [mongodb-design.md](mongodb-design.md)), Git, certbot, nftables, ClamAV, CrowdSec and Docker can be installed from Components; each is installed only when you click. The tuning notes below are the design; profiles by RAM are built for MariaDB and PostgreSQL, and Redis gets a memory cap (1/16 of the RAM, at least 16 MB) with `noeviction`, so a full Redis refuses writes instead of silently deleting keys.

**Removing a component** removes its packages with `apt-get remove` (configuration and data stay). Before that the agent asks apt what the removal would take with it and refuses when that is more than the component's own packages, naming them. `python3` and `curl` are never removed (the Python and PHP components list them), and Node.js or Python cannot be removed while an app runs on it. Found on a real Debian 13 server on 2026-12-03: removing Python used to run `apt-get remove python3 gunicorn`, which also removed certbot, cloud-init, netplan.io, unattended-upgrades and the AWS tools.

The panel is installed empty. **Every component below is the user's choice**; the panel installs none of them and defaults to none. The "Phase" column is the order in which drivers are built, not what ships in the installation.

Each component is installed through a **driver**. Components in the same category share the same interface, so adding a new option does not change the panel core. See [architecture.md](architecture.md).

## Web server

**Choosing one.** None is installed until you pick it, and none is preferred. Measured with one site on a 2 GB VM: Nginx about 10 MB, Caddy about 43 MB (Apache is estimated at 30 MB, not measured). Caddy gets and renews HTTPS certificates by itself; Nginx and Apache need certbot, which you install from Components and run per site. On a server under 1 GB the setup page suggests Nginx; otherwise it describes the trade-off and leaves the choice to you. If more than one is installed, the panel asks which one to use and stops the others.

Interface: create vhost, reverse proxy, SSL, reload, configuration check.

| Component | Phase | Notes |
|---|---|---|
| Caddy | MVP | Automatic HTTPS, simplest configuration |
| Nginx | Built | Most widely used |
| Apache | Built | |
| OpenLiteSpeed | Not planned | Decided not to build; a design is kept in [openlitespeed-design.md](openlitespeed-design.md) |

## Application runtime

Interface: detect project, build, run, restart, health check, stop.

| Component | Phase | Notes |
|---|---|---|
| Go | MVP | Build a binary, then run it behind a reverse proxy |
| Node.js | Built | Much like Go: a process behind the proxy |
| PHP-FPM | Built | Different pattern (FPM pools), the most special cases |

## Database

Interface: create database and user, delete, backup, restore, size.

| Component | Phase | Backup tool |
|---|---|---|
| PostgreSQL | MVP | `pg_dump` |
| MySQL or MariaDB | Built | `mysqldump` |
| MongoDB | Built, checked on Debian 13 amd64 (9.0 from repo.mongodb.org, Debian 12/13 amd64 and Ubuntu 24.04 amd64/arm64 only; [mongodb-design.md](mongodb-design.md)) | `mongodump --archive` |
| Redis | Built (install, memory cap, locked down: per-site ACL users for the WordPress object cache, no anonymous access) | RDB snapshot |

## Security

| Component | Phase | Notes |
|---|---|---|
| Firewall (nftables) | MVP | Default deny |
| CrowdSec | MVP | Detects and blocks attacker IPs, uses community blocklists |
| Private network | Built | Chosen in the installer or with `josjis access`: WireGuard (Josjis sets it up) or Tailscale (guidance only; Josjis does not install it). Headscale works through the Tailscale mode. The default is still an SSH tunnel; see [private-access.md](private-access.md) |

## Adding a new component

1. Pick a category and read its interface.
2. Write the driver: installation (from the official repo, with signature verification), configuration from templates, supported actions, and tuning profiles for Tiny, Small, Medium, and Large ([performance.md](performance.md)).
3. Register the new actions in the agent's allowlist ([security.md](security.md)).
4. Add tests, including tests that malicious input is rejected.
5. Define the supported versions and their status (latest, stable, security-only, EOL), as well as its settings page.

## Versions and per-component settings

Each component declares the versions that can be installed and the options that may be changed. An option is listed only if it is safe to change through the panel. Values always go through templates and are validated, then shown as a diff before being applied.

| Component | Versions | Main settings | Restart needed |
|---|---|---|---|
| PHP-FPM | 8.4, 8.3, 8.2 (security-only), 8.1 (EOL). Multiple versions active at once | `memory_limit`, `upload_max_filesize`, `post_max_size`, `max_execution_time`, opcache, `display_errors`, FPM pool (`pm`, worker count), extensions (mbstring, intl, gd, redis, imagick, and others) | FPM reload |
| Nginx | stable, mainline | `worker_processes`, `worker_connections`, `keepalive_timeout`, `client_max_body_size`, gzip, brotli, HTTP/3, `server_tokens` | Reload (validated with `nginx -t`) |
| PostgreSQL | 17, 16 | `shared_buffers`, `work_mem`, `maintenance_work_mem`, `effective_cache_size`, `max_connections`, autovacuum, slow query log, extensions (pg_trgm, pgcrypto, postgis, pgvector) | Restart for `shared_buffers` and `max_connections` |
| MySQL or MariaDB | 8.4 LTS, 8.0 | `innodb_buffer_pool_size`, `innodb_log_file_size`, `max_connections`, slow query log, charset, `performance_schema` | Restart for some InnoDB options |
| Redis | 7.4 | `maxmemory`, `maxmemory-policy`, persistence (RDB, AOF), password, `databases` | Not for most options |
| Node.js and Go | Node 24, 22 LTS, 20, 18 (EOL), Go 1.23 | Default version, package manager, Corepack, per-app memory limit (`--max-old-space-size`, `GOMEMLIMIT`), restart policy, build cache | Per app |
| Docker | 27.x | `data-root`, log limits, `live-restore`, `userns-remap`, scheduled cleanup, registry mirror | Daemon restart for some options |
| CrowdSec | 1.6 | Detection scenarios, ban duration, bouncers, whitelist, community blocklists | Reload |
| MongoDB | 9.0 only (8.0 and 7.0 are not served for Debian 13; 6.0 is end of life) | WiredTiger cache from the tuning profile; fixed: authentication always on, 127.0.0.1 and a unix socket only, server-side JavaScript off, journal every 100 ms | Restart |

Options locked for security (cannot simply be changed): remote access to databases and Redis, MongoDB authentication. Opening them requires a firewall rule approved with 2FA.
