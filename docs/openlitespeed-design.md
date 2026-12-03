# OpenLiteSpeed driver (design)

> Status: **design only, nothing is built.** The facts about the vendor's repository below were checked on 2026-12-03 against the repository itself and the OpenLiteSpeed 1.9.5 source code; nothing was installed on a server. Everything marked "check on a real system" is a guess until it is run on a throwaway Debian 13 amd64 and Ubuntu 24.04 arm64 server. The last two sections are the open questions and a frank recommendation on whether to build this at all.

OpenLiteSpeed (OLS) would be the fourth web server next to Caddy, Nginx and Apache. Neither Debian nor Ubuntu packages it, so, like extra PHP versions (Sury) and MongoDB ([mongodb-design.md](mongodb-design.md)), it would come from the vendor's own repository as an explicit step an administrator confirms with a fresh code, with a signing key built into the program and trusted for that one source only.

## What the vendor publishes (researched 2026-12-03)

Sources:

- The vendor's setup script: https://repo.litespeed.sh (read, not run)
- The repository: https://rpms.litespeedtech.com/debian/dists/ (`Release`, `Release.gpg`, `main/binary-<arch>/Packages`)
- The keys: https://rpms.litespeedtech.com/debian/lst_repo.gpg and `.../lst_debian_repo.gpg`
- The source code: https://github.com/litespeedtech/openlitespeed, tag `v1.9.5` (released 2026-11-26): `src/main/lshttpdmain.cpp` (the `-t` test), `src/main/httpserver.cpp` (WebAdmin switch, update check, CDN trust), `src/http/authuser.cpp` (password hashes), `dist/conf/httpd_config.conf.in`, `dist/admin/misc/lshttpd.service.in`
- Documentation: https://docs.openlitespeed.org/commands/ (commands, `openlitespeed -t`), https://docs.openlitespeed.org/config/advanced/acme/ (its own ACME support), the External App pages of the OLS manual (FastCGI apps on `UDS://` sockets)
- The 2022 WebAdmin vulnerabilities: https://nvd.nist.gov/vuln/detail/CVE-2022-0073 and https://unit42.paloaltonetworks.com/openlitespeed-vulnerabilities/

**Current release: 1.9.5** (package `openlitespeed`, version `1.9.5-3+<codename>`).

| Release | amd64 | arm64 | Josjis |
|---|---|---|---|
| Debian 13 (trixie) | yes | yes | both |
| Debian 12 (bookworm) | yes | yes | both |
| Ubuntu 24.04 (noble) | yes | yes | both |
| Debian 10/11, Ubuntu 18.04/20.04/22.04, 26.04 ("resolute") | served | served | not a Josjis release |

Every `Release` file lists `Architectures: amd64 arm64` and the `openlitespeed` package is in both lists for all three releases (unlike MongoDB, Debian on arm64 is fine). The bookworm and trixie builds declare the same dependencies (`libc6 (>= 2.34)`), so they are most likely one build packaged twice.

**What the package pulls in.** `openlitespeed` depends on `rcs`, `openssl`, `libexpat1` and, notably, on **`lsphp83`, `lsphp83-common` and `lsphp83-mysql`**: the vendor's own PHP 8.3 build is installed with the web server whether it is used or not. The repository also has `lsphp81` to `lsphp86`, `ols-modsecurity` and `ols-pagespeed`. Every other package name in it starts with `lsphp` or `ols-`, so no package of the repository has the name of a Debian or Ubuntu package (unlike Sury's `php-common`): pinning it low cannot replace a system package.

### How the repository is signed

- The `Release` files are signed (detached `Release.gpg`; there is no `InRelease`) by **"LiteSpeed Technologies Inc (LiteSpeed Technologies Inc GnuPG Key) <info@litespeedtech.com>"**, RSA 4096, created 2016-10-27, no expiry.
- Fingerprint: **3E89 2522 DB44 E1B0 63D3 66C5 011A A62D EDA1 F085** (long key id 011AA62DEDA1F085). Published at `https://rpms.litespeedtech.com/debian/lst_repo.gpg` (binary, SHA-256 `186cd78298b9349134c38130f48b015e87fc228b9a9ca9aeb0c65e47630ed2d5` as fetched).
- Checked while writing this: the signatures of the trixie, bookworm and noble `Release` files of 2026-12-01 verify with this key ("Good signature").
- The vendor's script also installs a second key, `lst_debian_repo.gpg`: DSA 1024 from 2012 (fingerprint 4225 9994 257E 19EB 6A91 CA85 3F6F 6270 8308 4D0E). It signs nothing in the current Debian repository. **Josjis would not trust it.**
- The `Release` files have **no `Valid-Until`**. An attacker who can answer for the repository (a compromised mirror, or the network if plain HTTP were used) could keep serving an old, correctly signed `Release` and so hold back a security update without apt noticing. HTTPS removes the network attacker; the vendor itself is trusted anyway.
- The key was fetched over HTTPS from the vendor only. Unlike MongoDB's, it has not been compared with a second source yet: **the lead must compare the fingerprint with a source of their own before this is built** (for example the key on keyserver.ubuntu.com, and the vendor's own documentation).

### What the vendor's own setup does, and why Josjis would not use it

`repo.litespeed.sh` downloads both keys **over plain HTTP** into `/etc/apt/trusted.gpg.d/`, where apt trusts them for **every** repository on the machine, and writes `deb http://rpms.litespeedtech.com/debian/ <codename> main` (plain HTTP). Josjis would do what it does for Sury and MongoDB instead: the RSA key only, compiled in and checked against the fingerprint before it is written, `signed-by=` so it is trusted for this one source, `https://`, and a low pin priority.

### Things the program does on its own (from the 1.9.5 source)

- **It phones home.** Once a day, unconditionally (`onTimer60Secs` → `checkOLSUpdate`), a worker fetches `https://openlitespeed.org/packages/release?ver=<version>&os=<os>&env=<panel>…`, and downloads `https://quic.cloud/ips?ln`; when that list changes it **gracefully restarts itself**. There is no setting that turns either off in OLS (only the build flag `IS_LSCPD`).
- **It trusts CDN address ranges by default.** `autoDetectCdn` defaults to 3: the QUIC.cloud list above and a built-in list of Cloudflare ranges are added to the "trusted" access list, and `useIpInProxyHeader` defaults to 2 ("trusted addresses only"), so a request that arrives through Cloudflare or QUIC.cloud may set the client address with a header. For Josjis that would make address rules, logs and CrowdSec believe a header. Both must be written as `0`.
- **The configuration test** (`openlitespeed -t`) parses the configuration without starting, then exits **0** when the test log is empty, **1** when it has warnings and **2** when it has an `[ERROR]` line. It always reads `$SERVER_ROOT/conf/httpd_config.conf`; it cannot be pointed at a candidate file. OLS is lenient: many bad values are a warning and are skipped, not a failure.
- **WebAdmin can be switched off.** `disableWebAdmin 1` in `httpd_config.conf` skips loading the admin configuration and never starts the admin listener (port 7080).
- **Basic-auth password files** accept bcrypt (`$2y$`, `$2a$`, `$2b$`), `$apr1$`, `{SHA}` and crypt; bcrypt is in 1.8.5 and later. Josjis's existing `.htpasswd` files (bcrypt, cost 9) would work as they are.
- **The vendor's systemd unit** (`lshttpd.service`, alias `openlitespeed.service`; the docs call it `lsws`) is `Type=forking` with `KillMode=none`, `ExecReload=lswsctrl restart` (a graceful restart), and accounting switched off. The main process runs as root; workers run as the configured `user`/`group` (default `nobody`/`nogroup`).

### Its own ACME client

Since 1.9 OLS can get certificates itself (`mod_acme`), but only after `/usr/local/lsws/admin/misc/install_acme.sh` installs the `acme.sh` shell client into `/usr/local/lsws/acme`, a script and client that do not come from the signed repository. Josjis would not use it (security.md principle 8: no `curl | bash`). HTTPS would come from certbot, as for Nginx and Apache.

## How OLS fits Josjis's rules

OLS is built around four things Josjis cannot use as they are. The driver would switch each off:

| OLS feature | Why it is attractive | What Josjis does |
|---|---|---|
| **WebAdmin** console on port 7080, which edits the configuration and restarts the server | It is how OLS is meant to be run | **Always off** (`disableWebAdmin 1`); the admin listener is also written for `127.0.0.1` with `allow 127.0.0.1` only, as a second line in case a future release ignores the switch, and the firewall never opens 7080. It runs PHP as the server and had a command injection to root in 2022 (CVE-2022-0073/0074). Josjis writes the whole configuration, so a second editor would fight it and would be a way around every check in the agent. No option to turn it on. |
| **`.htaccess`** rewrite rules (OLS reads only the rewrite part, when `autoLoadHtaccess` or `RewriteFile` is set) | Apache-style apps "just work" | **Never read.** Same rule as Apache's `AllowOverride None`: a hacked site must not change its own server rules. |
| **lsphp** (LSAPI, the vendor's PHP builds), with suEXEC through the root helper `lscgid` | Faster PHP start, what the LSCache plugin is tested with | **Not used.** PHP stays the distribution's (or Sury's) PHP-FPM, reached as a FastCGI external app. See below. |
| **mod_acme** | Automatic certificates | **Not used** (unpinned `acme.sh`). certbot, as for Nginx and Apache. |

### PHP: PHP-FPM through a FastCGI external app, not lsphp

OLS can talk to any FastCGI server: an `extprocessor` of type `fcgi` with `address UDS://run/php/<site>.sock` and `autoStart 0` (OLS does not start it). That is exactly the socket Josjis's PHP-FPM pool, or the site's private PHP service, already listens on (`phpSocket(s)`, owner the web server's user, 0660). So:

- **Per-site isolation is unchanged.** PHP runs as the site's own user, in the shared FPM's pool or in the site's own sandboxed service (`TemporaryFileSystem=/var/www:ro`, its own folder only, `MemoryMax`, no capabilities), with the closed php.ini list, `open_basedir`, the disabled functions and the per-site egress rules. Nothing about PHP depends on the web server.
- **Why not lsphp with suEXEC:** lsphp processes are started by `lscgid`, a root helper, outside Josjis's systemd sandbox: no per-site unit, no `MemoryMax`, no private view of `/var/www`, and the php.ini closed list would need a second implementation. It is also a second PHP stack with the vendor's own versions, extensions and update schedule. Using it would give up principle 4 ("one Linux user per website, and apps run sandboxed") for a small speed gain.
- **The cost:** the vendor's `lsphp83` is installed anyway (a dependency of the package) but never configured: Josjis's `httpd_config.conf` has no `lsphp` external app and no `scriptHandler` for it. And the main attraction of OLS for WordPress, the LSCache plugin, may or may not work over FastCGI: the plugin looks for signs that it runs behind LiteSpeed (`X-LSCACHE`, `SERVER_SOFTWARE`). **Check on a real system**; it decides whether the page cache is worth offering at all.

### The account OLS runs as

Josjis gives a site's files to `<site user>:<web server group>` (0750/0640), and SFTP accounts, the file manager, staging pushes and one-click installs all use `ws.User()` for that group. The vendor default `nobody:nogroup` cannot be used: `nogroup` is shared by other daemons, which would then read every site. The driver writes `user www-data` / `group www-data` (the same account as Nginx and Apache; only one web server is active at a time, and `webserver.set` already refuses to switch while sites exist), so `User()` returns `www-data` and nothing else in the agent changes. The folders OLS writes to (`/usr/local/lsws/tmp`, `cachedata`, `logs`, `/tmp/lshttpd`, `/dev/shm/ols`) are given to `www-data`. **Check on a real system** that a package upgrade does not give them back to `nobody`; if it does, the agent repairs them before each restart.

## What the driver has to implement

The driver is one more `webServer` (`internal/actions/webserver.go`): `ID() "openlitespeed"`, `User() "www-data"`, `Apply(sites)`, plus `serverPackages["openlitespeed"] = "openlitespeed"`, `serviceUnits["openlitespeed"]` (already `lshttpd.service`), `serverWithSites` (a managed header in `httpd_config.conf`), the reload target of `tls.issue`, and log paths. The table says how each feature maps and in which phase it comes.

| Feature | Caddy / Nginx / Apache today | OLS mechanism | Phase |
|---|---|---|---|
| Static site, SPA preset | all three | vhost `docRoot` = `current`; SPA: vhost rewrite to `/index.html` when the file does not exist | 1 |
| PHP site (plain, WordPress) | all three | `extprocessor` fcgi per site + vhost `scriptHandler { add fcgi:<app> php }` | 1 |
| Laravel and front-controller presets | all three | `docRoot` moves to `public/public` (Laravel); rewrite unknown paths to `/index.php`; any other `.php` refused by an `exp:` context | 1 |
| Nextcloud preset | all three | Possible with contexts and rewrites, but long and fragile | refused, later |
| No PHP in `uploads`, caches, `tmp`; no dotfiles | all three | `exp:` contexts answering 403; `.ht*` is denied by OLS itself. PHP-FPM's `security.limit_extensions` stays the second line | 1 |
| Reverse proxy to a Go, Node or Python app | all three | `extprocessor` type `proxy`, `address 127.0.0.1:<port>`; context `/` type `proxy` | 1 |
| WebSockets for apps | all three pass them | OLS needs a separate `websocket` block per path | 2 (check) |
| Balanced site (several upstreams, weights, failover) | all three | Not known to be in OLS's free edition in a usable form | refused |
| Aliases, redirect hosts, HTTP → HTTPS | all three | listener `map <vhost> name, alias…`; redirect hosts as a small vhost whose only rule is `R=301` to the main domain; certificate challenges always exempt | 1 |
| Let's Encrypt | Caddy itself; certbot for Nginx/Apache | certbot `--webroot` into `/var/www/<domain>/acme`, served by a `/.well-known/acme-challenge/` context of each vhost; deploy hook `systemctl reload lshttpd.service` | 1 |
| Uploaded certificates, DNS-01 through Cloudflare | all three | Same files, written in `vhssl { keyFile certFile }` | 1 |
| Staging maintenance page (503) | all three | vhost rewrite `RewriteRule ^ - [R=503,L]` with a fixed 503 page (the 1.9.5 rewrite parser accepts any status code after `R=`; check the answer is a 503) | 1 |
| Isolated site (incident) | all three | Same 503 page | 1 |
| Per-site logs (viewer, statistics, CrowdSec) | all three | vhost `accessLog` / `errorlog` to `/usr/local/lsws/logs/josjis-<domain>.{access,error}.log`, with `logFormat` written out as the combined format so the existing parsers read it | 1 |
| Password protection (basic auth) | all three | a `realm` per site with `userDB` at `/usr/local/lsws/conf/josjis-auth/<domain>.htpasswd` (bcrypt is read), `required valid-user` on the context of the whole site or one path; the challenge context has none | 2 |
| Allow or deny addresses | all three | `accessControl { allow … deny … }` on the vhost or a path context. Correct only because `useIpInProxyHeader 0` and `autoDetectCdn 0` are written | 2 |
| Security headers, HSTS, CSP presets, `noindex` | all three | context `extraHeaders` (Apache `Header` syntax); check that they are also sent on error answers | 2 |
| Canonical host (www or bare) | all three | rewrite with `RewriteCond %{HTTP_HOST}` | 2 |
| Scanner user agents, hotlink protection | all three | rewrite rules, the Apache renderings reused (OLS's engine follows mod_rewrite and uses PCRE) | 2 |
| Rate limit per site | Nginx only | OLS's `perClientConnLimit` is server-wide, not per site | refused (as on Caddy and Apache) |
| Request filter (WAF-lite groups) | all three; log mode Nginx and Apache | the Apache `RewriteCond`/`RewriteRule … [F]` rendering at vhost level; the filter test corpus must also pass through OLS. **Block mode only** (no conditional log like Apache's `CustomLog … env=`), as on Caddy | 2 |
| Page cache | Nginx (FastCGI cache) | LSCache (built in). Closed: on/off and the same lifetimes. Off: `module cache { ls_enabled 0 }` for the vhost. On: the cache answers only what the app marks cacheable (WordPress plugin), or, for other PHP sites, `enableCache 1` with `reqCookieCache 0`, `respCookieCache 0` and the Nginx bypass list (methods, cookies, admin paths, `Authorization`) as rewrite rules that set `Cache-Control: no-cache`. Purge: the site's own storage folder through the same safe handle as Nginx's. **Only if** the plugin works over FastCGI and storage can be per vhost (check) | 2 |
| Redis object cache | independent of the web server | unchanged | 1 |
| Per-branch previews | Caddy only | OLS could only get a certificate per preview name through `mod_acme`, which needs the unpinned `acme.sh`. Same answer as Nginx and Apache | refused |
| SFTP accounts | independent | unchanged, because the web server group stays `www-data` | 1 |
| ModSecurity with the Core Rule Set | planned | the vendor's `ols-modsecurity` package | with the CRS roadmap item |
| HTTP/3 (QUIC) | not offered | `quicEnable 0` | not planned |

**Refused, with a plain message, in phase 1:** everything on a site's Access tab, the request filter, the page cache, the Nextcloud preset, balanced sites, previews and the per-site rate limit. Nothing is silently ignored: the same `invalid("… is not available on OpenLiteSpeed yet")` pattern the rate limit uses on Caddy and Apache. Because `webserver.set` only switches while there are no sites, an administrator chooses OLS knowing this, and no existing site can lose a protection by a switch.

## The generated configuration (a closed set)

The panel writes all of it; there is no free text and nothing is edited by hand or by WebAdmin.

```
/usr/local/lsws/conf/httpd_config.conf          the whole server: written by Josjis (managed header)
/usr/local/lsws/conf/josjis/<gen>/<domain>.conf  one vhconf per site, in a generation folder
/usr/local/lsws/conf/josjis-auth/<domain>.htpasswd   root:www-data 0640 (phase 2)
/usr/local/lsws/admin/conf/admin_config.conf    127.0.0.1:7080, allow 127.0.0.1 only (never used)
```

`httpd_config.conf` always contains, whatever the sites are: `user www-data`, `group www-data`, `disableWebAdmin 1`, `autoDetectCdn 0`, `useIpInProxyHeader 0`, `autoWhiteListLocalIps 0`, `showVersionNumber 0`, `quicEnable 0`, `enableChroot 0`, no `lsphp` external app, no `scriptHandler` at server level, no CGI context, no `vhTemplate`, tuning sized by the tuning profile (`inMemBufSize`, `totalInMemCacheSize`, `totalMMapCacheSize`, `maxConnections`, the `perClientConnLimit` defaults), one listener on `*:80` and, when any site has a certificate, one on `*:443` (`secure 1`, a self-signed fallback certificate made by the agent, the per-site certificates by SNI from each `vhssl`), and one `virtualHost` per site pointing at its file in the current generation. Every vhconf has `rewrite { enable 1 autoLoadHtaccess 0 }` and never a `RewriteFile`.

**Values.** Each value written is one of: a validated domain (`validate.Domain`), a port, a number from a closed range, a path built only from the domain and constants, a hash-derived name (`jj_<12 hex>` for external apps and realms, like `cacheZone`), or a constant from the agent. OLS's own syntax has two traps that the renderer must never reach with site data: `{`/`}` blocks and here-documents (`rules <<<END_rules … END_rules`, `extraHeaders <<<END_extraHeaders`). A test checks that every rendered line outside the constants matches a narrow alphabet, has no newline inside a value and never contains `<<<`, `END_`, `{` or `}` from a site field.

**Generations.** OLS reads several files; Nginx's "one file per site, restore on failure" is replaced by: write a new generation folder, write `httpd_config.conf.josjis-new` that points at it, test, then rename `httpd_config.conf` into place (the only step that changes what OLS will read), and keep the previous generation for a rollback. Old generations are removed after the next successful apply.

## Install and the repository step

The same shape as `repo.mongodb.enable` (`internal/actions/mongorepo.go`):

1. **Components, OpenLiteSpeed, Install.** The agent checks the release (bookworm, trixie, noble) and the architecture (amd64, arm64) against a compiled-in table and refuses anything else before writing a file. Without the repository it answers "Add the OpenLiteSpeed repository first"; the dialog says who runs it (LiteSpeed Technologies), the fingerprint, that it also installs the vendor's PHP 8.3 (unused), and that OLS contacts openlitespeed.org and quic.cloud daily unless its outgoing traffic is blocked (below).
2. **`repo.litespeed.enable`** (admin, fresh code, a job): checks the compiled-in key (`internal/actions/keys/litespeed-repo.gpg`) holds exactly one primary key with the fingerprint above (the existing `pgpkey.go` reader), writes `/usr/share/keyrings/josjis-litespeed.gpg`, `/etc/apt/preferences.d/josjis-litespeed` (priority 100 for origin `rpms.litespeedtech.com`) and `/etc/apt/sources.list.d/josjis-litespeed.list`:
   `deb [arch=amd64 signed-by=/usr/share/keyrings/josjis-litespeed.gpg] https://rpms.litespeedtech.com/debian/ trixie main`
   then `apt-get update`; if apt cannot read or verify the lists, all three files are removed. `repo.litespeed.disable` removes them, and is refused while OLS is installed.
3. **The memory check** with an estimate of 30 MB until measured. A graceful restart runs old and new workers side by side for up to `gracefulRestartTimeout` (written as 30 s, not the default 300 s), so peak use around a change is about double.
4. **Install** `openlitespeed` (which pulls `lsphp83*`). The package starts the server with its example configuration and WebAdmin; the agent stops it right after the install, writes its own configuration (WebAdmin off) and only then starts it. **Check on a real system** what the package's scripts do: whether they start the server, set a WebAdmin password, or open 7080; the firewall is default deny either way.
5. **Outgoing traffic.** The worker processes run as `www-data`; an nftables rule in Josjis's egress table refuses new outgoing connections from `www-data` to anything but loopback. That stops the daily update check and the quic.cloud download (and the self-restart it can cause), and costs nothing in phase 1 because proxies only go to `127.0.0.1`. The rule is written only while OLS is the active web server: Nginx and Apache run as the same user and their balanced sites proxy to other servers. **Check** that the server still starts and serves when those fetches fail.

## The service's sandbox

A drop-in `/etc/systemd/system/lshttpd.service.d/99-josjis.conf`, written like MongoDB's. The main process keeps root (it binds 80/443, reads keys, sets the worker user), so the goal is to fence root, not to remove it:

- `KillMode=mixed` instead of the vendor's `none`, so a stop does not leave workers behind (check that `lswsctrl restart` keeps working).
- `CapabilityBoundingSet=CAP_NET_BIND_SERVICE CAP_SETUID CAP_SETGID CAP_CHOWN CAP_DAC_OVERRIDE CAP_FOWNER CAP_KILL` (exact list to be found on a real system), `NoNewPrivileges=yes` (no suEXEC is used), `ProtectSystem=strict` with only the OLS runtime folders and logs writable, `ProtectHome=yes`, `PrivateDevices=yes`, kernel and control group protections, `RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6 AF_NETLINK`, `InaccessiblePaths=-/var/lib/josjis -/var/lib/josjis-agent -/var/backups -/etc/ssh`.
- `/var/www` stays readable (it serves every site) and read-only; `/usr/local/lsws/conf` read-only for the server (only the agent writes it).
- `MemoryMax` from the tuning profile and accounting back on.

The agent's own unit needs `/usr/local/lsws/conf` and `/usr/local/lsws/admin/conf` in `ReadWritePaths` (`deploy/systemd/josjis-agent.service`), plus the cache folder in phase 2.

## Apply: test, restart, check, roll back

1. Render everything from the site list (pure functions, golden-tested).
2. **Test the candidate without touching the live files:** a throwaway `systemd-run` unit with `BindReadOnlyPaths=<candidate conf>:/usr/local/lsws/conf`, `PrivateTmp`, `NoNewPrivileges`, no network, runs `/usr/local/lsws/bin/openlitespeed -t`. Only exit code 0 passes; 1 (warnings) is refused too, because OLS skips what it warns about and the site would then run without the rule. The first lines of the output go into the error. (Check on a real system that the generated base configuration tests with 0 and where the test log is written.)
3. Swap in the generation and `httpd_config.conf`, then `systemctl reload lshttpd.service` (a graceful restart).
4. **Check that it serves:** for each changed site, the agent writes a random file into `/var/www/<domain>/acme/.well-known/acme-challenge/` and fetches it over `127.0.0.1:80` with the site's `Host` (a throwaway unprivileged unit with `curl`, as the staging push does). A wrong answer counts as a failure. This also catches what `-t` cannot: a vhost that loads but is not mapped.
5. On any failure: put back the previous `httpd_config.conf` and generation, reload again, return "OpenLiteSpeed rejected the generated configuration; the previous configuration was restored".

## The supply-chain trade-off

What Josjis would add to the server's trust:

- A third party's repository, signed with a 2016 RSA key, without `Valid-Until`, whose packages run maintainer scripts as root on install and upgrade. That is the same class of trust as Sury and MongoDB, but the vendor's own instructions show less care (keys over plain HTTP into apt's global keyring, a second DSA-1024 key).
- A web server that is root in its main process and faces the internet, with a smaller user base than Nginx or Apache, security fixes on the vendor's schedule, not the distribution's (Debian's security team does not cover it), and a history of a WebAdmin command injection.
- A PHP stack (lsphp83) installed only because of a package dependency.
- Software that phones home daily and restarts itself on a downloaded list unless its traffic is blocked.

What makes it acceptable, if it is built: the explicit step with a fresh code and a dialog that says all of the above, the key pinned and scoped to this source, HTTPS, the low pin (no name collisions anyway), WebAdmin off with no way to turn it on, `.htaccess` never read, no lsphp, CDN trust off, outgoing traffic blocked, the systemd drop-in, and removal from the same page.

## Tests

- **Golden files** for each site kind and option combination (static, SPA, PHP pool and service, each preset, app proxy, aliases, redirects, TLS from Let's Encrypt and uploaded, maintenance, isolated), one file per case under `internal/actions/testdata/ols/`, plus the whole `httpd_config.conf` for an empty and a full site list.
- **Invariants on every rendering:** `disableWebAdmin 1`, `autoDetectCdn 0`, `useIpInProxyHeader 0`, `quicEnable 0`, `user www-data`; never `lsphp`, `autoLoadHtaccess 1`, `RewriteFile`, `type cgi`, `setUIDMode`, `vhTemplate`; the certificate challenge context in every vhost; the no-exec and dotfile contexts in every PHP vhost.
- **Injection tests:** the narrow-alphabet and no-here-document checks above, and every malicious input used for the other drivers (newlines, braces, `<<<`, quotes, `..`) refused before rendering.
- **Refusals:** each feature marked "refused" returns the plain error on OLS, and the Access, filter and performance views say "not available" for it.
- **Apply flow with a fake runner:** a failed `-t` changes no live file; a failed reload restores the previous files and reloads; a failed serve check restores; the generation folders are cleaned only after success.
- **The repository step:** the key file's SHA-256 and fingerprint (a test fails if the file changes), the release and architecture table, the exact `sources.list` line, removal on a failed `apt-get update`, refusal on unsupported systems.
- **The filter corpus** (phase 2) run through PCRE with OLS's variable names.
- **On a real system** (manual, written down in this file when done): see the next section.

## Phased plan

- **Phase 0, now:** this document; the open questions answered; the key compared with a second source; a one-day spike on a throwaway Debian 13 amd64 VM to settle the decisive unknowns (the LSCache plugin over FastCGI, `-t` giving 0 on the base configuration, running as `www-data` across a package upgrade, the egress block not breaking start-up).
- **Phase 1: static, PHP and proxy.** The repository step, install, the locked base configuration, the sandbox drop-in, static and SPA sites, PHP sites (pool and private service; plain, WordPress, Laravel and front-controller presets; no-exec and dotfile rules), app sites behind the proxy, aliases and redirect hosts, HTTPS with certbot and uploaded certificates, per-site logs, the maintenance and isolation page, the apply flow with test, check and rollback. Everything else refused. Roughly the size of the Apache driver plus the MongoDB repository step, and a real-server round on at least two of the six release/architecture pairs.
- **Phase 2: the Access tab, filter and cache.** Basic auth, address rules, headers, canonical host, scanner block, hotlink, the request filter in block mode, and LSCache if the spike showed it works. WebSockets for apps.
- **Later, only if asked:** the Nextcloud preset, ModSecurity through `ols-modsecurity` (with the CRS roadmap item).
- **Never:** WebAdmin, `.htaccess`, lsphp and suEXEC, `mod_acme`/`acme.sh`, trusting CDN headers.

## What still has to be checked on a real system

- What the package's install and upgrade scripts do: start the server, set a WebAdmin password, change ownership back to `nobody`, overwrite `httpd_config.conf` (is it a conffile?).
- That `-t` on Josjis's base configuration exits 0, where its log goes, and that it works under the bind-mounted candidate.
- That FastCGI to PHP-FPM over `UDS://` works for a PHP site, `PATH_INFO` and the front controller, and how the absolute socket path is written.
- That the LSCache WordPress plugin enables itself and caches over FastCGI; that cache storage and purges are per vhost.
- That `R=503` answers 503; that `extraHeaders` are sent on error answers; which rewrite variables exist (`THE_REQUEST`, `REQUEST_FILENAME` at vhost level).
- That workers can read the certificates as `www-data`, or whether the root main process loads them (Let's Encrypt keys are root-only).
- That the server starts and stays up with outgoing traffic blocked, and that `autoDetectCdn 0` really leaves the trusted list empty.
- The sandbox drop-in (capabilities, `KillMode=mixed`, graceful restart under it), and idle and restart-peak memory on a 512 MB and a 1 GB server.

## Open questions (with recommended answers)

1. **Build it at all?** Recommended: **not now.** Run the phase 0 spike first; build phase 1 only if the LSCache-over-FastCGI and `-t` checks pass, and only if someone actually needs OLS. Otherwise keep it on the roadmap as "considered, deferred" (see below).
2. **PHP: FPM or lsphp?** Recommended: **PHP-FPM only**, never lsphp. Per-site sandboxing is a principle; speed is not.
3. **`.htaccess`?** Recommended: **never read**, as on Apache.
4. **WebAdmin?** Recommended: **always off, no switch**, with the 127.0.0.1 listener as a second line.
5. **Run as which user?** Recommended: **`www-data`**, like Nginx and Apache, so no other part of the agent changes.
6. **HTTPS?** Recommended: **certbot**, as for Nginx and Apache; not `mod_acme`.
7. **Phase 1 scope?** Recommended: **static, PHP and proxy plus HTTPS, logs and the maintenance page**; the Access tab, filter and cache refused with a plain message until phase 2.
8. **Page cache?** Recommended: offer LSCache **only if** the WordPress plugin works over FastCGI; otherwise say "use Nginx for a page cache".
9. **Block the server's outgoing traffic?** Recommended: **yes**, by default and without a switch, for `www-data` while OLS is the active web server (it would have to be lifted if balanced sites ever come to OLS).
10. **Which releases?** Recommended: **all six** pairs the vendor builds (Debian 12/13 and Ubuntu 24.04, amd64 and arm64), with real tests on at least trixie amd64 and noble arm64 before release.
11. **Which key?** Recommended: **only the RSA-4096 key** (3E89 … F085), compared with a second source by the lead; never the DSA-1024 key.
12. **HTTP/3?** Recommended: **off**; it needs UDP 443 in the firewall and is not offered on the other servers.

## Recommendation

Honestly: **this is probably not worth building.**

The reasons people pick OpenLiteSpeed are `.htaccess` compatibility, lsphp, the WebAdmin console, its own ACME client and the LSCache WordPress plugin. Josjis has to switch off the first four for its security model to hold, and the fifth may not even work once PHP runs through PHP-FPM. What remains is a fourth renderer for features Nginx already provides (including a page cache and the Redis object cache), behind a third-party repository with a weaker signing setup than Sury's or MongoDB's, a root main process with an unconfigurable daily phone-home and self-restart, a configuration test that tolerates mistakes, and a smaller security track record. The cost is not only the build (phase 1 is about the size of the Apache driver plus a repository step; phase 2 doubles it): every future web feature (Access options, filter groups, presets, previews) would have to be designed, written and tested four times instead of three, and each OLS release would need checking against the assumptions above.

If there is real demand (for example someone moving WordPress sites from a LiteSpeed host who wants LSCache), the cheap next step is the one-day spike in phase 0. If the LSCache plugin works over FastCGI and the configuration test is strict enough, phase 1 is defensible; if not, mark OpenLiteSpeed "considered and not planned" in the component matrix and point people to Nginx with the page cache.
