# Performance tab of a site

`/sites/{domain}/performance` gathers what makes one site faster or changes how its requests reach the code. Every change is admin-only and asks for the authenticator code; the agent checks the role and code time the panel states again (a guard against a panel bug; a compromised panel counts as an administrator, see threat-model.md). Nothing on this page takes free text: each value is one of a fixed list or a number in a range, and the code that writes the configuration checks the value a second time, so not even a hand-edited site list can put a line of its own into a configuration file.

(The server-wide tuning of databases and PHP pools is described in [performance.md](performance.md).)

## PHP settings (php.ini)

Written into the site's own PHP-FPM pool, or its private PHP service, as `php_admin_value`/`php_admin_flag` lines next to the memory, upload and time limits. `php_admin_*` means the site's code cannot change them back with `ini_set`.

| Setting | Values |
|---|---|
| `display_errors` | on, off |
| `error_reporting` | production (`E_ALL & ~E_DEPRECATED & ~E_STRICT`, written as 22527), all (`E_ALL`, 32767) |
| `max_input_vars` | 1000 to 100000 |
| `max_input_time` | 10 to 600 seconds |
| `session.gc_maxlifetime` | 300 to 604800 seconds |
| `date.timezone` | one of 125 IANA names built into the program |
| `opcache.enable` | on, off |

"Default" (nothing written) leaves PHP's own value from the distribution's php.ini.

`error_reporting` is written as a number because PHP-FPM hands pool values to PHP as plain strings, where `E_ALL & ...` is not evaluated.

Not offered, on purpose:

- `opcache.memory_consumption` (and the other OPcache sizes): OPcache's shared memory is allocated once by the PHP-FPM master for every pool. It is a server setting (`PHP_INI_SYSTEM`); in a pool it is silently ignored.
- Anything that weakens the sandbox: `disable_functions`, `open_basedir`, `auto_prepend_file`, `auto_append_file`, `allow_url_include`, `allow_url_fopen`, `sys_temp_dir`, `upload_tmp_dir`, `session.save_path`, extensions. A request that names one is refused (unknown field).

API: `POST /api/v1/sites/{domain}/phpini` with any of `display_errors`, `error_reporting`, `max_input_vars`, `max_input_time`, `session_gc_maxlifetime`, `date_timezone`, `opcache_enable`. A field left out keeps its value; `"default"` (or 0 for numbers) goes back to PHP's default. The existing `POST /sites/{domain}/options` is unchanged and keeps these settings.

## Page cache (Nginx)

Nginx keeps finished pages of a PHP site and answers repeat visits without running PHP.

- On and off per site, with a lifetime of 1, 5, 10 or 30 minutes, 1 or 6 hours, or 1 day (10 minutes by default). Responses 200, 301 and 302 are kept; PHP's own `Cache-Control`, `Expires` and `Set-Cookie` are respected, so a page that sets a cookie is never stored.
- Never cached: anything but GET and HEAD; requests with WordPress login, password-protected post, commenter or WooCommerce cart cookies (`wordpress_logged_in_*`, `wordpress_sec_*`, `wp-postpass_*`, `comment_author_*`, `woocommerce_*`); admin, login and API paths (`/wp-admin`, `/wp-login.php`, `/xmlrpc.php`, `/wp-json/`, `/admin`, `/login`, `/cart`, `/checkout`, `/my-account`, ...); query strings that look like them (`preview=`, `login=`, `action=`, `_wpnonce=`, `token=`, `key=`, ...); and every request that carries an `Authorization` header.
- Every PHP answer carries `X-Josjis-Cache: HIT`, `MISS` or `BYPASS` (stale and revalidated answers count as HIT).
- The zones are declared at http level in `/etc/nginx/conf.d/josjis-cache-zones.conf`, regenerated from the site list each time the configuration is written (and removed when no site uses the cache). Each site has its own zone and folder, `/var/cache/nginx/josjis/<domain>`, owned by the web server's user with mode 0700. The folder above it is created by systemd for the agent (`CacheDirectory=nginx/josjis` in its unit) and belongs to root.
- **Empty cache** removes everything inside the site's folder through a handle that cannot leave it: links are removed as links and never followed, and a cache folder that is itself a link is refused.
- Turning the cache off also empties it. Removing a site leaves its (inert) cache folder behind, unless the removal also deletes the site's files (`delete_files`, [api.md](api.md)).
- Apache and Caddy: not available ("not available on this web server"). A site that had the cache on simply serves without it there.

API: `POST /api/v1/sites/{domain}/cache` `{"enabled":true,"ttl":600}` and `POST /api/v1/sites/{domain}/cache/purge`.

## Object cache (WordPress and Redis)

For WordPress sites when the Redis component is installed. Turning it on:

1. Redis is locked down if it is not yet (see below; the first time this restarts Redis), and the sites that turned the cache on before logins existed get theirs;
2. as the site's own user through WP-CLI: `wp plugin install redis-cache --activate` (the Redis Object Cache plugin from wordpress.org; the only step with network access), then `wp config set` for `WP_REDIS_HOST` (127.0.0.1), `WP_REDIS_PORT` (6379), `WP_REDIS_DATABASE` (1 to 15, derived from the domain), `WP_REDIS_PREFIX` and `WP_CACHE_KEY_SALT` (`jj` and 12 hex digits of a hash of the domain), and one-second timeouts;
3. the site gets its own Redis user, named like its prefix (`jj` and 12 hex digits), with a new random password (40 letters and digits). The agent itself writes `WP_REDIS_USERNAME`, `WP_REDIS_PASSWORD` and `WP_REDIS_SELECTIVE_FLUSH` at the top of `wp-config.php`, through a handle that stays inside the site's folder, so the password is never on a command line;
4. the plugin's `object-cache.php` drop-in is copied into `wp-content` by the agent the same way. An object cache drop-in of another plugin is never replaced.

Turning it off removes the drop-in (only if it is the Redis one), the constants and the login lines, deactivates the plugin, removes the site's Redis user (its open connections are closed) and deletes its keys. A failure part way undoes what was done. It is refused while the site's code is read-only. Removing the site also removes its Redis user and keys. Changing its PHP version or isolating it does not touch either. Copying a site (`wp.clone`) does not copy the login: the copy has no object cache until it is turned on for it.

### How Redis is locked down

Redis is started with an ACL file that only the agent writes, `/etc/josjis-redis/users.acl` (root:redis, 0640): the systemd drop-in `/etc/systemd/system/redis-server.service.d/99-josjis.conf` (the same file as the memory tuning) adds `--aclfile` to Redis's command line, and tuning keeps it there. In the file:

- `user default off resetpass resetkeys resetchannels -@all`: a connection that does not log in can run nothing, not even `PING`;
- `josjis-admin` with every right, for the agent only. Its password is in `/var/lib/josjis-agent/redis-admin.env` (root, 0600), which systemd reads as root for the throwaway `redis-cli` units the agent runs (their own dynamic user, loopback only, no privileges). It is never on a command line;
- one user per site with the object cache on: `user jj… on #<SHA-256 of its password> ~jj…:* resetchannels -@all +@read +@write +@keyspace +@connection +@transaction +eval +evalsha -@admin -@dangerous`. It can reach only keys that start with its own prefix (in any database number), has no Pub/Sub channels, and has no administrative or dangerous command: no `CONFIG`, `FLUSHDB`, `FLUSHALL`, `KEYS`, `INFO`, `DEBUG`, `ACL`, `SHUTDOWN`, `MODULE`, `MIGRATE`, `CLIENT LIST/KILL`, `FUNCTION`, `SCRIPT`. The file holds only the hash of its password; the password itself is in the site's `wp-config.php` and nowhere else.

The agent changes the file and has Redis re-read it with `ACL LOAD`; `ACL SAVE` and `CONFIG REWRITE` are never used. After every change it checks that it can still log in and that an anonymous connection is refused, and puts the previous file back otherwise. The users survive a Redis restart and a reboot because Redis reads the file when it starts; a missing or broken file keeps Redis from starting rather than opening it.

The plugin's **Flush cache** button runs `FLUSHDB`, which a site may not run, so `WP_REDIS_SELECTIVE_FLUSH` makes it delete only the site's own keys (`SCAN` and `DEL` in a script). The plugin's diagnostics cannot read `INFO` and do not show Redis's version or memory.

**Lock Redis down** (on the Performance tab while Redis is still open, or `redis.secure`) does all of this for a Redis installed before this version: it restarts Redis once (Debian's Redis saves its data on a clean shutdown, and it is a cache anyway), gives every site that has the object cache on its own login in its `wp-config.php` (read-only code included), and removes the logins and keys of sites that no longer use it. Installing the Redis component does it right away, so a new Redis is never open.

Limits:

- Unless a site has [a server of its own](#a-redis-server-of-its-own-per-site-instances), the sites share one Redis process: its memory (the tuning cap, `noeviction`) and its CPU. A site can fill the memory or keep Redis busy for the others; it cannot read or change their keys.
- A site's user can see key names of other sites through `SCAN` (not their values), and the number of keys per database. `SORT ... BY/GET` on other keys needs full key access in Redis 7 and later, which no site has.
- The Redis component is for the WordPress object cache. Applications on a site (Node.js, Python, Go, or PHP code of its own) get **no** Redis login: Redis refuses them. An application that needs Redis should run its own (for example in Docker). This is deliberate: one shared, password-free Redis was the problem.
- Redis still listens on localhost only (the distribution's default; Josjis never changes it).

API: `POST /api/v1/sites/{domain}/redis` `{"enabled":true}` (runs as a job); `POST /api/v1/redis/secure` `{}` (admin, second factor, runs as a job). `GET /api/v1/sites/{domain}/perf` says `"redis_access": "locked"` or `"open"`.

## A Redis server of its own (per-site instances)

Opt-in, for a site whose object cache is on (Performance tab: **Redis server: Own server**, or `POST /api/v1/sites/{domain}/redis/instance`). Why: with the shared Redis, an endless Lua script of one site blocks the cache of every site until the panel kills it. With a server of its own it blocks only that site.

What creating one does (the agent action `redis.instance.create`, admin, fresh second factor, runs as a task):

1. checks the site (WordPress, cache on, code writable), that Redis is installed, and the memory budget (see [performance.md](performance.md#per-site-redis-instances-opt-in); refused on a server that cannot spare it, unless forced);
2. writes `/etc/josjis-redis/instances/<user>.conf` (no secrets), `<user>.acl` (hashes only), and the unit `josjis-redis-<user>.service`, enables and starts it, and checks that the agent can log in and that an anonymous connection is refused. `<user>` is the site's system user (`p` and ten hex digits), so no site name ever reaches a file name, a unit name or the socket path;
3. changes the site's `wp-config.php`: a new password and `WP_REDIS_SCHEME` `unix` and `WP_REDIS_PATH` `/run/josjis-redis-<user>/redis.sock` (the plugin then ignores the host and port); the prefix, database number and the other constants stay;
4. marks the site (`redis_instance` in the site list) and removes its user and keys from the shared Redis.

A failure at any step puts back the old `wp-config.php`, removes the service and its files, and leaves the site on the shared Redis. The new cache starts empty; WordPress refills it.

The instance: runs as the site's user; `port 0` (no TCP) and no network in the unit; the socket in a folder only that user can enter; `maxmemory` (default 16 MB on a 442 MB server) with `allkeys-lru`; no persistence; `busy-reply-threshold 2000`; `MemoryMax`, `TasksMax`, `NoNewPrivileges`, no capabilities, `ProtectSystem=strict`, private temp and devices, other sites' and the panel's folders hidden. The site's user in it has the same rules as in the shared Redis (key prefix, no administrative commands).

**Going back** (`{"enabled":false}`, action `redis.instance.remove`): Redis is locked down if it is not yet, the site gets a user and password in the shared Redis, `wp-config.php` gets the shared login (no socket lines), the site is unmarked, then the instance is stopped and deleted. If a step fails, the site stays on its instance. Turning the object cache off, or removing the site, removes its instance too. Turning the cache **on** for a site that has an instance is refused: remove the instance first.

**Migration notes.** Existing sites stay on the shared Redis; nothing moves by itself. Moving a site to an instance and back empties its cache once. `redis.secure` ("Lock Redis down") skips sites with an instance and removes any shared user they still had. A copy of a site (`wp.clone`) drops the login and socket lines like it drops the shared login, so the copy has no object cache until it is turned on. Restoring an older `wp-config.php` from a backup brings back the setting it had; remove and create the instance again (or turn the cache off and on) to make `wp-config.php` and the service agree. The status (`GET /api/v1/redis/instances`) shows each instance's service state, whether it answers, and its memory.

**Watchdog.** The panel's minute watchdog calls `redis.instance.unstick` after the shared one. For each instance it sends `PING` as the instance's admin; only if the answer is BUSY does it send `SCRIPT KILL` (twice, a second apart), and if the instance is still blocked it restarts that instance's service. A restart is fine here because the instance holds only a cache, and it answers the one case the shared Redis cannot handle (a script that already wrote). A kill or restart is written to the audit log and sent as `redis.stuck` naming the site; `redis.unstuck` follows if it still failed before. The watchdog calls the agent only when there is something to check: the panel first looks (without the agent) for `/usr/bin/redis-server`, the shared Redis's lock-down file `/etc/josjis-redis/users.acl` and an instance file in `/etc/josjis-redis/instances/`; on a server without Redis it makes no call, so the agent's audit log gets no entries from it (each agent call is two). It runs no other command and touches no other service. An instance that is not running and not BUSY is left to systemd (`Restart=on-failure`).

Limits: the instance runs as the site's own user, so the site's PHP can signal it, and can read the agent's admin password in the environment of a status check's `redis-cli` while one runs; that makes it admin of its own instance, nothing more (see the [threat model](threat-model.md)). Each instance costs memory; on a small server prefer the shared Redis. Applications other than the WordPress object cache still get no Redis login.

## App presets

How requests reach the code. Certificate checks (`/.well-known/acme-challenge/`) keep working with every preset, and dotfiles (`.env`, `.git`) are never served.

| Preset | Kind | Web root | Behaviour |
|---|---|---|---|
| plain (default), wordpress | PHP | `<site>/public` | As before: files as they are, anything else goes to `index.php`; any `.php` file can run |
| laravel | PHP | `<site>/public/public` | Laravel's own `public/` folder is the web root, so the app (with `.env`) sits outside it. Only `/index.php` runs; other `.php` files answer 404. The folder is created, owned by the site, when it does not exist |
| front-controller | PHP | `<site>/public` | Every request that is not a file goes to `index.php`, and no other `.php` file can run (Symfony, Slim, ...) |
| plain (default) | static | `<site>/current` | Files as they are; a missing file is a 404 |
| spa | static | `<site>/current` | A missing path is answered with `/index.html`, for single-page apps |

Rendered for Nginx (`try_files`, a `^/index\.php(/|$)` location and a 404 for other PHP files), Apache (`FallbackResource`, `.php` files denied except `<Location "/index.php">`) and Caddy (`php_fastcgi ... { try_files {path} index.php }`, other PHP files 404, `try_files {path} /index.html` for single-page apps).

API: `POST /api/v1/sites/{domain}/preset` `{"preset":"laravel"}`; `GET /api/v1/sites/{domain}/perf` returns everything the tab shows.

## Agent actions

| Action | Role | Second factor |
|---|---|---|
| `site.perf` | operator | no |
| `site.phpini`, `site.preset`, `site.cache`, `site.cache.purge`, `wp.redis`, `redis.secure`, `redis.instance.create`, `redis.instance.remove` | admin | yes |
| `redis.instance.status` | admin | no |
| `redis.instance.unstick` (the watchdog, as `scheduler`) | operator | no |
