# Performance and footprint

Goal: the panel feels light on the smallest VPS, and services the user installs through the panel are tuned too, so users never feel "this panel is heavy".

The numbers in this document are **targets and starting points**, not measurements. All of them must be measured and verified before becoming promises (see "How to verify").

## 1. The panel's own footprint

The panel is installed empty, so only the panel and the agent count.

| Metric | Target |
|---|---|
| Binary size (single file, panel and agent) | ≤ 15 MB |
| Panel idle RAM (non-root) | ≤ 25 MB |
| Agent idle RAM (root) | ≤ 15 MB |
| CPU at idle | close to 0% (no continuous polling) |
| Start time | < 1 second |
| Disk (binary, data, logs) on a fresh install | < 50 MB |
| Dependencies installed with the panel | none |
| Minimum server RAM to install the panel | 256 MB |

### Measured

Debian 13 VM, 2 vCPU, 2 GB RAM, empty panel after 60 seconds idle.

| Metric | Target | 0.14.1 | 0.18.2 |
|---|---|---|---|
| Binary | ≤ 15 MB | 14 MB | 14 MB |
| Panel idle RSS | ≤ 25 MB | 37 MB | **23 MB** |
| Agent idle RSS | ≤ 20 MB (was 15) | 14 MB | 17 MB (9 MB heap, 8 MB of the binary's own pages) |
| CPU at idle | ~0% | 0% | 0% |

The panel dropped by 14 MB with no change of language or design. Profiling showed that hashing the dummy password at start-up (argon2id uses 19 MiB on purpose) left that memory with the Go runtime for minutes. The panel now returns it at start-up, a few seconds after any request that hashes a password, and every ten minutes. A sign-in still needs that memory while it runs (three at once peaked at about 63 MB), and gives it back afterwards.

The agent's target moved from 15 to 20 MB. It grew with the features it serves, and the cost is mostly Go's own runtime and the program's pages; tuning the garbage collector saved about 1 MB, which is not worth the CPU. Both programs are measured by `make memcheck` (anonymous memory: panel at most 20 MB, agent at most 16 MB; currently 11 and 10 MB), so a change that makes them much heavier fails a check.

With Caddy, PHP-FPM 8.4, MariaDB and one WordPress site installed and idle, the whole VM used 522 MB (MariaDB 155, Caddy 43, PHP-FPM 41, panel and agent 64 at the time). Under 15 seconds of 20 concurrent requests to the uncached front page, memory peaked at 565 MB and fell back to 526 MB.

### Small servers (measured with 0.23)

Debian 13, 1 vCPU, no swap, nginx, PHP-FPM 8.4, MariaDB, one WordPress site, 20 concurrent requests to an uncached page for 15 seconds.

| Server memory | Result |
|---|---|
| 512 MB (464 MB usable) | Works. 236 MB used when idle, peak 326 MB under the load, no errors, no out-of-memory kills. About 4 requests a second, because PHP is limited to 3 workers (`ondemand`). |
| 256 MB (213 MB usable) | Does **not** work for WordPress with MariaDB. Idle use is already 190 MB, and under load MariaDB is killed by the kernel and the site answers 500. Tuning MariaDB (32 MB buffer pool) brought it from 94 MB to 71 MB, which is not enough. |

So: **512 MB is the practical minimum for WordPress with MariaDB.** A 256 MB server is for static sites, proxies and Go or Node apps with a small database (PostgreSQL or SQLite). Because the numbers are estimates and servers differ, the panel now checks before installing: it adds up the estimated memory of what is installed and of the new component, and refuses when it would not fit in the server's memory less 130 MB for the system, the panel and the agent. A person who knows better can still install with `--force` (command line, API) or "Install anyway" (web). MariaDB, PostgreSQL and Redis are tuned for the server's size as part of their installation.

### Per-site Redis instances (opt-in)

Each site that gets its own Redis server (`redis.instance.create`) costs one more `redis-server` process: about 8 MB idle (an estimate, still to be measured on a real server) plus the data in its cache, which stops at its `maxmemory`. The default `maxmemory` is a thirty-second of the server's memory, between 16 and 128 MB: **16 MB on a 442 MB server**, 32 MB on 1 GB, 128 MB from 4 GB. The unit's `MemoryMax` is `maxmemory` plus half of it plus 24 MB (48 MB for the default 16 MB). There is no persistence, so the process never forks and never doubles. The panel checks a budget before creating one, the same way it does for components: the estimates of what is installed, the other instances' `maxmemory` plus 8 MB each, and the system's 130 MB must fit in the server's memory. A size above a quarter of the memory is refused outright; a failed budget is refused unless forced. On a server of 768 MB or less (the tiny profile) every creation carries a warning, because the shared Redis (about 10 MB) stays installed and one shared Redis costs less than several instances. Three sites with the default size add at most 72 MB on a 442 MB server, when their caches are full.

## 2. Design rules to stay light

**Process**
- One static Go binary. No runtime, no interpreter, no extra packages.
- The agent is quiet when idle: it only waits on the unix socket, with no polling loop.
- No scanners or background tasks run unless requested.
- A Go memory limit is set (`GOMEMLIMIT`) and the number of goroutines is capped.

**UI**
- Static HTML generated from the designs, plus a few kilobytes of plain JavaScript per page that calls the JSON API. No framework, no SPA, no third-party script. The UI is built ahead of time (`make ui`) and embedded in the binary, so the server needs no Node.
- All assets are embedded in the binary (`go:embed`) and precompressed (brotli and gzip).
- Self-hosted fonts, only the subsets in use (woff2). No CDN.
- Icons are inline SVG, no icon fonts.
- No large charting library; simple charts are drawn as SVG on the server.

**Data**
- SQLite in WAL mode with a small cache. No extra database server.
- Metrics are read directly from `/proc` and kept in a small ring buffer. No metrics agent (an optional Prometheus endpoint reads the same numbers).
- Metrics sampling is slow (for example every 60 seconds) when nobody has the UI open, and faster (every 2 to 5 seconds) only while the dashboard page is open.
- Logs and history have size and age limits, and are rotated automatically.

**Realtime**
- Server-Sent Events for build logs and live metrics, active only while the page is open.

## 3. Tuning services the user installs

When the user chooses components, the panel detects the server's RAM, CPU, and disk, then picks a **profile** to generate suitable configuration.

| Profile | Server RAM | Character |
|---|---|---|
| Tiny | < 512 MB | As frugal as possible, processes started on demand |
| Small | 512 MB to 1 GB | Frugal, with a little headroom |
| Medium | 1 to 4 GB | Balanced |
| Large | > 4 GB | Makes use of the resources |

Each driver implements `tune(profile)`, which generates configuration from templates with validated values. Example starting points (to be benchmarked before becoming defaults):

| Component | What is tuned |
|---|---|
| Nginx | `worker_processes` follows core count, small `worker_connections` on Tiny, compression, `keepalive`, small buffers |
| Caddy | `GOMEMLIMIT` and connection limits |
| Apache | `mpm_event`, small `MaxRequestWorkers`; flagged as heavier for low RAM |
| OpenLiteSpeed | process limits and cache |
| PHP-FPM | `pm = ondemand` on Tiny, `pm.max_children` computed as RAM divided by worker size, small `opcache` |
| PostgreSQL | small `shared_buffers`, low `max_connections`, small `work_mem`, autovacuum tuning |
| MySQL or MariaDB | small `innodb_buffer_pool_size`, `performance_schema` off on Tiny, low `max_connections` |
| MongoDB | small `wiredTigerCacheSizeGB`; flagged as heavy for low RAM |
| Redis | `maxmemory` (an eighth of the RAM, at least 64 MB) with `allkeys-lru`, unless you set `maxmemory` in `redis.conf`; `busy-reply-threshold 2000` for the Lua watchdog; per-site instances (opt-in) get their own `maxmemory` (a thirty-second of the RAM, 16 to 128 MB), `allkeys-lru` and `MemoryMax` |
| Go or Node.js apps | `GOMEMLIMIT` or `--max-old-space-size`, and `MemoryMax` in systemd |

System-level tuning (always ask for the user's approval first):
- Journal size limits (`journald`) and log rotation.
- Offering swap or zram for low-RAM servers.
- An appropriate `vm.swappiness`.
- Unused distro-bundled services can be offered for disabling.

Tuning rules:
- Values always enter through templates, never free-form strings.
- The panel shows a configuration **diff** before applying.
- The old configuration is backed up, so it can be restored.
- Users may change the profile or override values themselves.
- Every change is recorded in the audit log.

## 4. RAM cost in the wizard

The first-run wizard and the "Install component" screen show each component's estimated RAM and a total budget bar compared against the server's RAM. This is **informational only**, not a restriction. Users may choose anything, and the panel warns when a choice would strain the server.

## 5. Features that can be heavy and how they are handled

| Feature | Problem | Mitigation |
|---|---|---|
| Git builds on a small server | `go build` and `npm install` can exhaust RAM | Artifact mode (build in CI, the panel only receives the result), local builds with RAM and time limits, warnings on low RAM |
| Backups | Compression and encryption use CPU and RAM | Streaming without loading everything into memory, low priority (`nice` and `ionice`) |
| Log viewer | Reading large log files | Read from the tail of the file, paginate, never load it fully |

## 6. How to verify

- **Budget test in CI**: built (`TestIdleMemoryBudget`, run by the `ci` workflow).
- **256 MB and 512 MB test VMs**: install the panel, then install components one by one and record actual RAM usage.
- **Benchmark each tuning profile** with a simple load test before making it the default.
- **Binary size** is tracked at every release.
- Measurement results are recorded in the repo so anyone can check the "lightweight" claim.

## Measured

Release build (static, stripped) on Debian 13 in a 512 MB VM, with no panel components installed:

| | Resident memory |
|---|---|
| Agent, idle | about 10 MB |
| Panel, just started | about 33 MB |
| Panel, after a session of API calls, installs and deploys | about 50 MB |

With Caddy, MariaDB, PHP-FPM running a WordPress site, a Go app and the firewall on, the same VM showed the agent at about 12 MB and the panel at about 35 MB. MariaDB was about 95 MB after tuning for a 512 MB server (the profile sets the buffer pool to 46 MB and turns the performance schema off).

Both units score "OK" in `systemd-analyze security` (agent 2.3, panel 1.3). The panel grows with use because Go keeps freed memory around; `GOMEMLIMIT` is not set yet. Figures for components such as Caddy or MariaDB are not included: those are chosen by the user and cost what they cost anywhere.
