# API

The panel exposes a JSON REST API under `/api/v1`. It is the same API the web pages use, so it has no more power than the UI.

## What is implemented today

Bearer tokens (`Authorization: Bearer jj_...`) reach only the routes marked **token**; every other route needs a browser session. A token is never more than an operator, can never run an action that needs a second factor, and every change made with one is audited first. Roles are viewer < operator < admin. "Fresh 2FA" means the session confirmed its authenticator code within the last 5 minutes (`POST /auth/reauth`); the agent enforces it too.

| Endpoint | Role | Notes |
|---|---|---|
| `POST /auth/login` `{"username","password"}`; `/totp`, `/recovery` `{"code"}`; `/reauth` `{"code"}` (a signed-in session confirms its authenticator code again); `/logout` | | sign-in and second factor. `/totp` and `/recovery` follow `/login` (they use the pending session it started); `/reauth` and `/logout` need a signed-in session. A wrong credential is `401` with one message for every problem |
| `POST /auth/passkey/options`, `/auth/passkey` | | second step with a passkey instead of the code, after the password (needs the pending session). `options` returns `challenge`, `rpId`, `userVerification: "required"` and `allowCredentials`; the second call sends `credential_id`, `client_data`, `authenticator_data`, `signature`, `user_handle` (base64url). Limits and lockout as `/totp`; see [passkeys.md](passkeys.md) |
| `POST /auth/passkey/login/options`, `/auth/passkey/login` | | passwordless sign-in with a discoverable passkey, for users who turned it on. Same fields; no session needed. A passkey counts as password and second factor |
| `GET /system` | viewer | **token** `system:read`. `hostname`, `distro`, `ip`, `ips`, `cpu_cores`, `load` (three numbers as text), `uptime_seconds`, `mem_total_kb`, `mem_available_kb`, `swap_total_kb`, `disk_total`, `disk_used`, `net_rx`, `net_tx` (a field the system cannot read is absent). For a selected other server the agent there answers |
| `GET /me`, `GET /settings` | viewer (session only) | `/me`: `user` `{username,role}`, `csrf` (send it in the `X-CSRF-Token` header on every change), `reauth_left` (seconds the last second-factor confirmation still counts, 0 when none), and `sites` only for a user limited to some sites. `/settings`: `mfa_required` (always true), `https`, `port`, `version`. Neither reaches a token |
| `GET /services/{service}`, `POST /services/{service}/restart` | viewer, operator | **token** `services:read`, `services:write`. The service is one of the closed list the panel manages |
| `GET /components` | viewer | **token** `components:read` |
| `POST /components/{id}/install`, `/remove` | admin | fresh 2FA; runs as a job. Install refuses what would not fit in memory; `{"force":true}` installs anyway. Extra PHP versions are components named `php8.1` to `php8.5`; removing one that a site uses is refused |
| `GET /php/{version}/extensions` | operator | **token** `components:read`. The closed list of extra extensions of one installed PHP version, with what is installed and available |
| `POST /php/{version}/extensions/{ext}/install`, `/remove` | admin | fresh 2FA; runs as a job. Only the listed extensions: apcu, bcmath, gmp, imagick, ldap, memcached, pgsql, redis, soap, sqlite3 |
| `GET /backups/remote`, `GET /backups/schedule` | operator | **token** `backups:read`. Where backups are copied to (never the secret key) and the daily backup time |
| `PUT /backups/remote`, `DELETE /backups/remote` | admin | fresh 2FA. Saves or forgets the S3-compatible storage: `{"endpoint","region","bucket","prefix","access_key","secret_key","path_style","enabled"}` (`prefix` is the folder, `enabled` is copy automatically; the secret key is never returned) |
| `POST /backups/remote/test`, `POST /backups/{file}/upload` | admin, operator | runs as a job. Writes and deletes a tiny test file; copies one backup |
| `PUT /backups/schedule` | admin | the daily backup: `{"enabled":true,"time":"03:00"}` |
| `POST /sites/{domain}/hosts` | admin | fresh 2FA. `{"aliases":[],"redirects":[]}`: other names that serve the site or redirect to it (up to ten) |
| `GET /sites/{domain}/tasks`, `POST /sites/{domain}/tasks`, `DELETE /sites/{domain}/tasks/{id}`, `POST .../{id}/run`, `GET .../{id}/log` | operator for reads, admin for the rest | **token** `sites:read` for reads; writes need a fresh 2FA except run. Scheduled tasks of a PHP site: a script of the site or one of the listed WordPress tasks. `POST` `{"id","name","kind":"php"\|"wp","script","args","preset","schedule":{"every":"minutes"\|"hourly"\|"daily"\|"weekly","minutes","hour","minute","day"},"timeout","enabled"}`: `id` empty creates (8 hexadecimal characters once saved); `name` up to 40 letters, digits, spaces, `.`, `-`, `_`; `timeout` 5 to 3600 s (required); a `php` task has a `script` (a `.php` file of the site, plain path characters only, not from an upload folder) and up to five `args`, a `wp` task has a `preset` instead; `every` `minutes` takes `minutes` 1, 2, 5, 10, 15 or 30, `hourly` takes `minute` (0 to 59), `daily` takes `hour` and `minute`, `weekly` also `day` (`Mon` to `Sun`); fields that do not belong to the chosen `every` must be 0 or empty |
| `GET /sites/{domain}/stats?hours=`, `GET /sites/{domain}/logs?kind=&lines=`, `GET /traffic` | operator, operator, viewer | **token** `sites:read` / `system:read`. Requests per hour, busiest pages and visitors; the last lines of a site's access or error log; the last 24 hours of all sites |
| `POST /databases/{engine}/{name}/adminer` | admin | fresh 2FA, no body. Opens a half-hour Adminer session for one SQL database; answers `url` (under `/adminer/{token}/`), `token` and `expires`. The database password is never in the answer |
| `POST /adminer/{token}/close` | admin | no fresh 2FA, no body. Closes the session (`{"result":"closed"}`, also when it was already closed) |
| `POST /repos/sury/enable`, `/disable` | admin | fresh 2FA; runs as a job. Adds or removes the third-party Sury repository (needed for PHP versions the distribution does not ship) |
| `POST /repos/mongodb/enable`, `/disable` | admin | fresh 2FA; runs as a job. Adds or removes MongoDB's own repository (needed for the `mongodb` component; refused on releases and machines the vendor does not build the server for) |
| `GET /jobs/{id}`, `GET /jobs/{id}/events` | operator | state and result of a background task; the second is a server-sent event stream that ends with the task |
| `GET /openapi.json` | viewer | **token** `system:read`; every route with its method, minimum role and token scope |
| `GET /sites` | viewer | **token** `sites:read`. Each site is its record; `product` (absent when unknown) is the application it runs: `wordpress`, `laravel`, `symfony`, `nextcloud`, `joomla` or `n8n`. It is set by the agent after a WordPress or one-click app install, a WordPress copy, or release mode with the `laravel` preset, and cannot be set in a request. When the agent starts it also sets it once on older PHP sites that have none, only when exactly one rule matches (preset `nextcloud`; a regular `wp-config.php` in `public`; a regular `configuration.php` plus an `administrator` folder), never over an existing value. Do not rely on the list being closed: show a generic icon for a value you do not know |
| `POST /sites`, `DELETE /sites/{domain}` | admin | fresh 2FA; body `{"domain","kind","port","runtime","entry","upstreams","lb","health_path","weights","php_version"}`; `domain` required; `kind` is `static`, `php`, `proxy`, `app` or `balance`; `port` (1024 to 65535, not 2019) only for `proxy` and `app`, none for the others; `runtime` (`go`, `node` or `python`) and `entry` only for `app`; `php_version` (`8.1` to `8.5`, installed) only for `php`; a `balance` site takes `upstreams` (2 to 8 of `host:port`, IPv4 or a host name), `lb` (`round_robin`, `least_conn` or `failover`), an optional `health_path` and optional `weights` (one per server, 1 to 100, not with `failover`, Nginx and Apache only). The site list is `{"sites":[...],"webserver":"nginx"}`. A delete also deletes the site's Let's Encrypt certificate from certbot; the answer's `certificate` is `deleted`, or says why it was kept (certbot is missing or failed, the certificate was not issued through Josjis); it is absent when there was none. Delete takes an optional body `{"delete_files": true}` (a boolean, nothing else): see "Removing a site" below. The databases are never deleted with a site (drop them on the Databases page); without `delete_files` the folder in `/var/www`, with a one-click app's data folder such as `nextcloud-data`, stays too |
| `POST /sites/{domain}/options` | admin | fresh 2FA. `{"isolation":"pool"\|"service","allow_exec":bool,"egress":"smtp"\|"strict"\|"off","php_version","php_memory","php_upload","php_time"}`. `isolation`, `allow_exec` and `egress` **replace** the site's values (a field left out means off, so send all three); `isolation: "service"` and `allow_exec` are for PHP sites, `egress` for PHP sites and apps. `php_version`: empty keeps it, `default` returns to the default, or `8.1` to `8.5`; `php_memory` 32 to 2048 MB, `php_upload` 1 to 1024 MB and `php_time` 5 to 600 s: left out keeps the value, 0 returns to the default |
| `POST /sites/{domain}/codemode`, `/wpcron`, `/isolate`, `/unisolate`, `/rotate`, `/tls` | admin | fresh 2FA. `codemode` `{"mode":"readonly"\|"writable"}`; `wpcron` `{"enabled":bool}`; `isolate`, `unisolate` and `rotate` (WordPress salts and keys) take no body; `tls` `{"email","agree":true,"method":"http"\|"dns-cloudflare"}` (always a job; `method` left out is `http`) |
| `POST /sites/{domain}/wordpress`, `/wordpress/update` | admin | fresh 2FA; jobs (`/wordpress/update` takes no body). Install takes `title`, `admin_user`, `admin_password` (12 to 128 characters) and `admin_email`, and finishes the WordPress setup in the same step |
| `GET /sites/{domain}/wp/{info,plugins,themes,users,updates}` | operator | the state of a WordPress site, read through WP-CLI as the site's user |
| `POST /sites/{domain}/wp/change` | admin | fresh 2FA. body `{"op","slug","user_id","on","password"}`. `op` is `plugin-` `activate`, `deactivate`, `update`, `delete` or `install` (with `slug`), `theme-` `activate`, `update`, `delete` or `install` (with `slug`; a theme cannot be deactivated), `plugin-update-all`, `theme-update-all`, `setting-maintenance`, `setting-indexing` (with `on`), `user-password` (with `user_id` and `password`, 12 to 128 characters). Updates and installs run as a job |
| `POST /sites/{domain}/wp/login` | admin | fresh 2FA; `{"user_id":1}`; returns a token for a login link that works once, for two minutes |
| `POST /sites/{domain}/wp/clone`, `/wp/snapshot` | admin | clone to a new domain (`target`, optional `staging`), or back up the site's files and database; both run as jobs, the clone needs fresh 2FA |
| `POST /sites/{domain}/wp/push` | admin | push this staging site to the live site it is recorded as a copy of (`scope`: `files`, `database` or `both`; `uploads`; `skip_users`): a job with fresh 2FA that backs up the live site first and rolls back on failure ([design](staging-design.md)) |
| `POST /sites/{domain}/wp/link`, `GET /wp/pairs` | admin, operator | `{"live":"example.com"}` records, or `{"live":""}` forgets, that this site is the staging copy of another (fresh 2FA); list the pairs (**token** `sites:read`) |
| `POST /sites/{domain}/stage` | admin | make a staging copy of a static, PHP (not WordPress) or app site (`target`; optional `database {engine,name}` with `db_vars {url,name,user,password}` naming the environment variables that hold its connection; `live_only` names left out of the copy; `replace {NAME: value}` for variables that need another value; `unprotected`): a job with fresh 2FA. The password of the copy is not in the task's result: the first `GET /jobs/{id}` of the finished task by an administrator carries it as `secret`, once ([design](staging-generic-design.md)) |
| `POST /sites/{domain}/push` | admin | push this staging copy to the live site it is recorded as a copy of: `files` (an app's tested release is promoted), `keep` (PHP paths of `public/` that stay as they are on live), `env` (the names of the variables to take from staging; live-only and database variables are refused), `database` (`replace`, or `schema` with `schema_token` from `GET .../push/schema`: only what the staging structure adds is applied, live rows stay): a job with fresh 2FA that takes encrypted backups first (marked pre-push, kept at least 7 days), uses maintenance mode while the database or PHP files are swapped, and rolls back on any failure |
| `GET /sites/{domain}/push/schema` | admin | what a schema-only push from this staging copy would add to the live database (`changes`: kind, table, name), the statements (`sql`), what it refuses (`refused`; then no token) and the `token` a `schema` push must carry; the push makes the plan again and refuses if it changed. Only reads ([design](staging-generic-design.md#schema-only-as-built-step-5)) |
| `POST /sites/{domain}/push/undo` | admin | undo the last push to this live site: `database: false` puts back the files or release and the environment; `database: true` (only when the push replaced the database or changed its structure, with `confirm` set to the site's domain) also restores the database from the backup taken before the push. A job with fresh 2FA |
| `POST /sites/{domain}/stage/link`, `GET /stage/pairs` (**token** `sites:read`), `GET /sites/{domain}/stage/plan` | admin, operator, admin | fresh 2FA to change. Record (`live`, with optional `database {engine,live,staging}`, `db_vars`, `live_only`) or forget (`live: ""`) a pair made by hand; list the pairs with the last push to each live site; what the Staging tab shows (variable names and how they differ, never values) |
| `POST /sites/{domain}/wordpress/verify`, `/wordpress/plugins`, `/scan` | operator | read-only reports, run as jobs; `/scan` takes `{"engine":"clamav"\|"builtin"}` (default `builtin`) |
| `GET /sites/{domain}/deployments` | operator (**token** `deployments:read`) | releases, which one is live; a Git release has `repo`, `ref` and `commit` (the full 40-hex id of the commit it checked out; absent for releases made by older versions or when git did not say), a CI build has `artifact` (its SHA-256) and `branch`; for a PHP site in release mode `php: true`, `live` taken from the site's record, and `current_differs` when `current` does not point at the live release (the next deploy or rollback puts it right); a prepared release has `prepared: true`, `prepared_until` and `expired`, and a release that ran commands lists them in `commands` (`id`, `at`, `exit`, `database`, `backup`) |
| `GET /sites/{domain}/releases` | operator (`deployments:read`) | release mode of a PHP site: `releases`, `release` (the live one), `preset`, `web_dir`, `links`, `health_path`, whether it `can_enable` it now and `why_not`, and per preset the persistent paths, writable folders and files a release needs ([deploy-git.md](deploy-git.md#php-sites-release-mode)); phase 2 adds `commands` (`id`, `runs`, `migration`) of the site's preset (and of each preset), `max_prepared`, `prepared_hours` and `command_seconds` |
| `POST /sites/{domain}/releases` | admin | fresh 2FA (never an API token or an artifact key). `{"enabled": true, "preset": "laravel"\|"front-controller"\|"plain", "web_dir": "public"\|"", "links": ["public/uploads"], "health_path": "/up"}` puts a **new or empty** PHP site in release mode or changes its settings (absent fields keep the site's value or take the preset's default; `links` are the paths besides the preset's own, at most five; the preset and web folder are fixed once a release is live); `{"enabled": false}` turns it off before the first release only. `400` with the reason when the site is not empty, holds WordPress, has tasks, processes or SFTP accounts, or a path is not allowed |
| `POST /sites/{domain}/deploy`, `/rollback`, `/deploy-key` | admin | fresh 2FA; deploy is a job and takes `{"repo","ref","dir","prepare"}` (`repo` and `ref` are required: a repository address and a branch or tag; `dir` and `prepare` optional), rollback takes `{"release":"ID"}` (optional: the previous release), `deploy-key` no body. For a PHP site in release mode the result of a deploy, an activation and a rollback also has `health` (`checked`, `status`, `reached_php`: `yes` or `unknown` when a password, an address rule or a redirect answered first, `note`) and `not_restarted` (processes that did not restart); a deploy and an activation also have `precheck` (the FastCGI request to the new release before the switch, same fields; `checked: false` with a note when it could not ask); a rollback adds `note` (code only, the database is not rolled back) and `warning` when its check failed. `dir` is refused for a PHP site. Deploy takes `"prepare": true` for a PHP site in release mode (phase 2, run on a real server with Nginx 2026-12-04): the result is `{"release", "result": "prepared", "expires", "live", "note"}` and nothing is switched |
| `POST /sites/{domain}/releases/{id}/run` | admin | fresh 2FA, a job (never an API token, an artifact key or a webhook; phase 2, run on a real server with Nginx 2026-12-04). `{"command": "migrate", "backup_database": {"engine": "mariadb", "name": "shop"}}` runs **one command id** of the site's preset (Laravel: `migrate`, `config-cache`, `route-cache`, `view-cache`, `event-cache`, `optimize`, `optimize-clear`; front controller: `doctrine-migrate`, `cache-clear`, `cache-warmup`; the ids and what they run are in `GET /sites/{domain}/releases`, `commands`) on a prepared release, or on the live one with `"live": true`. A migration needs `backup_database`: a MariaDB or PostgreSQL database the panel made and the site's `.env` (Symfony: `.env.local` or the release's `.env`) names; it is backed up first and the migration does not run if that fails. Any other field is refused. The job's result: `domain`, `release`, `live`, `command`, `runs`, `exit_code`, `ok`, `timed_out`, `output` (first 2 KiB and last 6 KiB, secrets filtered), `output_cut`, `database`, `backup`, `note`; a non-zero exit makes the job `failed` with the result kept. The audit records the exit code, never the output |
| `POST /sites/{domain}/releases/{id}/switch` | admin | fresh 2FA, a job (phase 2, run on a real server with Nginx 2026-12-04). Puts a **prepared** release live: its writable folders checked, the FastCGI request before the switch (500 or more switches nothing), the switch, the HTTP check; on failure the previous release is put back and this one stays prepared. The result is a deploy's (`release`, `result: "live"`, `previous`, `precheck`, `health`, `not_restarted`, `commands`) |
| `DELETE /sites/{domain}/releases/{id}` | admin | fresh 2FA, no body (phase 2, run on a real server with Nginx 2026-12-04). Removes a prepared release that never went live; `warning` when a migration ran on it (the database keeps what it did) |
| `PUT /sites/{domain}/artifacts/{sha256}` | **artifact key** (`Authorization: Bearer jja_...`; no session, no API token) | offer a build to the site: the body is the `.tar.gz` (up to 256 MiB), `sha256` must be the SHA-256 of the body, `?branch=NAME` optionally tags it. Answers `201` with `{sha256,size,files,bytes,branch,state:"waiting"}`; `400` wrong hash or name, `401` bad, revoked or expired key, `403` key of another site, for another branch than the one it is pinned to, or used from an address outside its `allowed_sources`, `409` five builds already wait (a build older than 7 days is removed first), `413` too large, `422` the archive was refused (links, `..`, absolute names, too many files, not a gzip tar), `429` rate limit or another upload for this site is running (one at a time per site). A key that expires more than 30 days after it was made never auto-activates a build. Nothing is unpacked or run ([design](artifact-deploy-design.md)) |
| `GET /sites/{domain}/artifacts` | operator (`deployments:read`) | the builds waiting for this site (`artifacts`: `sha256`, `size`, `files`, `bytes`, `uploaded`, `key` (name of the key), `branch`; and `max_bytes`) and the opt-in **`auto`**: `{"enabled": bool, "branch": "main", "failures": 0, "reason": ""}` (`reason` is set when the brake switched it off; `auto_error: true` appears when the agent could not be asked). A token can read it, never change it |
| `PUT /sites/{domain}/artifacts/auto` | admin | fresh 2FA, never an API token or an artifact key (unit-tested only). `{"enabled": true, "branch": "main", "confirm": "example.com"}` turns **auto-activation** on for that one branch: a build uploaded with `?branch=main` then goes live by itself. `confirm` must be the site's domain; `branch` is required and valid. `{"enabled": false}` turns it off (a branch sent with it is ignored). Answers `200` with `{domain, enabled, branch}` (and a `warning` for a PHP site: only the switch happens, no migration runs); `400` a missing or invalid branch, a wrong `confirm`, or a site that takes no builds; `403 reauth_required` without a fresh code. Audited as `artifact.auto.set`. Three failed activations in a row switch it off by themselves |
| `DELETE /sites/{domain}/artifacts/{sha256}` | admin | discard a waiting build; no fresh 2FA; answers `{"sha256","result":"discarded"}` |
| `POST /sites/{domain}/artifacts/{sha256}/activate` | admin | unpack a waiting build into a new release and switch the site to it: a job with fresh 2FA (never an API token, never an artifact key); the old release is kept for `rollback`. Works for static sites, apps and PHP sites in release mode (artifact keys can be made for those). An optional body `{"prepare": true}` (a PHP site in release mode; phase 2, run on a real server with Nginx 2026-12-04) stops before the switch, as for a deploy |
| `GET`/`POST /sites/{domain}/artifact-keys`, `DELETE .../artifact-keys/{id}` | admin | list, make (`name`, `expires_days` default 90, 1 to 365, fresh 2FA; the key is returned once as `key`, with `id`, `prefix`, `domain`, `expires`) and revoke artifact keys (no fresh 2FA). The list is `keys`: `id`, `name`, `prefix`, `created_by`, `created`, `last_used`, `expires`, `active`, `branch`, `allowed_sources`. Optional on creation: `branch` (the one branch the key may auto-activate, fixed for its life; an upload without a branch is then that branch's, one for another branch is refused with 403) and `allowed_sources` (up to 16 addresses or CIDR ranges the key may be used from). A key with a `branch`, or made on a site that has auto-activation on, defaults to 30 days and is refused more (400). The list and the creation answer show `branch` and `allowed_sources` |
| `GET /sites/{domain}/previews` | operator (`deployments:read`) | the preview settings, whether this server can make previews (`caddy`, with a `caddy_note` that says why not), how many more app previews fit in memory (`app_room`), and this site's previews |
| `POST /sites/{domain}/previews` | admin | make or refresh the preview of a branch: `branch`, and optionally `sha256` of a waiting build (left out: the site's own Git repository). A job with fresh 2FA; the password of a new preview comes once as `secret` on the first read of the finished task by an administrator. Never from a token, a key or a webhook |
| `DELETE /sites/{domain}/previews/{preview}` | admin | remove one preview: a job with fresh 2FA |
| `POST /previews/config` | admin | `domain` (empty turns previews off, only when none exist), `max`, `days`; fresh 2FA; Caddy only |
| `GET`/`POST`/`DELETE /sites/{domain}/webhook` | operator (status), admin | turn on deploy-on-push (`POST` `{"provider":"github"\|"gitlab","repo","ref","dir"}`) or off; fresh 2FA for `POST` and `DELETE`; the secret is returned once |
| `POST /hooks/{domain}`, `POST /hooks/{server}/{domain}` | none | called by GitHub or GitLab; signed, see [webhooks.md](webhooks.md). The second form is for a site on another server. `GET /healthz` answers `ok` with no session and is not part of the API |
| `GET`/`PUT`/`DELETE /sites/{domain}/env[/{name}]`, `POST .../reveal` | admin | `GET` lists names and times only (values are never listed) and needs no fresh 2FA; `PUT` `{"value":"..."}`, `DELETE` and `POST .../{name}/reveal` need fresh 2FA |
| `GET /sites/{domain}/app`, `POST .../app/restart`, `GET .../app/logs` | operator, operator, admin | apps run as systemd services |
| `GET /sites/{domain}/files`, `POST .../files/{read,write,upload,mkdir,delete,rename,copy,chmod,zip,extract}`, `GET .../files/download` | admin | PHP and static sites, files up to 256 KB to edit; fresh 2FA except listing; a download needs fresh 2FA too. Bodies, all with `path` (a path inside the site): `write` `content` (text up to 256 KB) and `overwrite`; `upload` `data` (base64, up to 256 KB) and `overwrite`; `read`, `mkdir` nothing more; `delete` `recursive`; `rename`, `copy` `to` (the new path, required); `chmod` `mode` (three octal digits; nothing that every user can change); `zip` `path` (the zip's name) and `paths` (1 to 200 things to pack); `extract` `to` and `overwrite`. A field that does not belong to the operation is refused |
| `GET /sites/{domain}/sftp`, `POST /sites/{domain}/sftp`, `DELETE /sites/{domain}/sftp/{name}` | operator (list, token with `sites:read`), admin | SFTP-only accounts of a site ([sftp-design.md](sftp-design.md)); `POST` `{"name","add"}` (a public key line) or `{"name","remove"}` (a fingerprint): exactly one of `add` and `remove`; `name` 2 to 24 lower-case letters, digits or dashes, starting with a letter; an account is made with its first key. Changes need a fresh 2FA |
| `GET /databases`, `POST /databases`, `POST /databases/{engine}/{name}/password`, `POST /databases/{engine}/{name}/drop` | operator (**token** `databases:read`), admin, admin, admin | engine `postgresql`, `mariadb` or `mongodb`; create `{"engine","name"}` (name: 2 to 32 lowercase letters, digits or underscores, not reserved), a new password (no body, shown once) and drop `{"confirm":"<the database name>"}` need fresh 2FA. Adminer and staging copies are for the SQL engines only |
| `GET /backups` | operator | **token** `backups:read` |
| `POST /backups`, `POST /backups/{file}/verify`, `POST /backups/{file}/upload` | operator | session only, no fresh 2FA; runs as a job. Create takes `{"scope","engine","name"}`: `scope` `sites` (every site; no `engine` or `name`), `site` (`name` is the domain) or `database` (`engine` and the `name` of a database the panel made) |
| `DELETE /backups/{file}`, `POST /backups/key`, `POST /backups/{file}/restore` | admin | fresh 2FA |
| `GET /tuning`, `POST /tuning/{component}/apply` | viewer, admin | database tuning profiles; session only; apply needs fresh 2FA |
| `GET /firewall` | viewer | **token** `firewall:read` |
| `POST /firewall/rules`, `DELETE /firewall/rules/{id}`, `POST /firewall/enable`, `/disable` | admin | fresh 2FA. A rule is `{"proto":"tcp"\|"udp","port":1-65535,"source":""\|"203.0.113.0/24","label":"1 to 40 characters"}` (an empty source means anywhere). Changes revert after 90 s unless confirmed |
| `POST /firewall/confirm`, `/cancel` | admin | no fresh 2FA, no body: keep or undo the pending change |
| `GET`/`POST /webserver` | viewer, admin | which web server sites are written for; `POST` `{"id":"nginx"\|"apache"\|"caddy"}` needs fresh 2FA; session only |
| `GET /docker`, `GET /docker/images[?q=text]` (images on the server, or a Docker Hub search), `POST /docker/containers` `{"name","image","host_port","container_port","memory_mb","env"}` (name: lower case letters, digits, `-`, `_`; image from Docker Hub only; `host_port` 1024 to 65535; `container_port` needs a host port; `memory_mb` 64 to 8192; `env` a map of names to values), `POST /docker/containers/{name}/{op}` with `op` `start`, `stop`, `restart` or `remove` (no body), `GET .../logs` (the last 200 lines) | admin | containers created by the panel; listing, images and logs need no fresh 2FA, creating and the operations do |
| `GET /servers`, `POST /servers`, `DELETE /servers/{name}`, `POST /servers/select` | viewer, admin, admin, viewer | other servers; see [multi-server.md](multi-server.md). `POST` `{"name","addr","fingerprint"}` (the relay's address and the pinned certificate fingerprint; the panel connects once to check them); add and delete need fresh 2FA; `select` `{"name":"db2"}` (or `local`) is kept in the session. Sessions only |
| `GET /update`, `POST /update/apply`, `POST /update/rollback` | operator, admin, admin | **token** `update:read` for `GET`. `apply` `{"version":"v1.2.3"}` (a release tag, `vMAJOR.MINOR.PATCH`) and `rollback` need fresh 2FA |
| `GET /notifications`, `POST /notifications`, `POST /notifications/test` | admin | the webhook address is write-only. `POST` `{"url":"https://..."}` (a full https address of a public host; an empty `url` removes it) needs fresh 2FA; `test` sends a test message |
| `GET /security/permissions`, `/security/hardening`, `/security/crowdsec` | admin, operator, operator | read-only; **token** `security:read` for the last two |
| `GET /vip`, `POST /vip` | operator, admin | floating address for the entry server; fresh 2FA to change. `POST` `{"enabled","interface","address":"10.0.0.100/24","router_id":1-255,"role":"primary"\|"secondary","secret":"8 letters or digits"}` |
| `GET /panel/access` | operator | how the panel is reached (SSH tunnel, public, WireGuard, Tailscale) with the details of the active way; **token** `security:read`; read-only (see below) |
| `GET /panel/address`, `PUT /panel/address` | operator, admin | how the panel is reached and its certificate; `PUT` changes only the NAME of a panel that is already public (see below). Sessions only, never tokens |
| `GET /replication`, `POST /replication`, `POST /replication/promote`, `POST /replication/disable` | operator, admin | PostgreSQL replication between two servers; see [replication.md](replication.md). Fresh 2FA to change; setup runs as a job. `POST /replication` `{"primary","replica","primary_addr","replica_addr"}` (servers: `local` or a registered name; private addresses); `promote` and `disable` take no body and act on the selected server |
| `GET /replication/failover` | operator | assisted failover: `{configured, plan, state, evidence, assessment{verdict,summary,can_promote,blockers,notes}}`; looks at the primary from the replica's server, the panel's server and the primary's agent |
| `PUT /replication/failover` | admin | `{"enabled","primary","replica","primary_addr"}` (servers: `local` or a registered name; address private IPv4); fresh 2FA |
| `POST /replication/failover/promote` | admin | `{"confirm_primary_off":true}`; fresh 2FA; 409 with the state while anything still answers as the old primary |
| `GET /replication/mariadb` | operator | MariaDB replication on the managed server (`mdbrepl.status`): `{role, running, read_only, version, hostname, primary, io_running, sql_running, seconds_behind, last_io_error, last_sql_error, gtid_io_pos, gtid_slave_pos, all_applied, gtid_binlog_pos, replicas, copy_account}` |
| `POST /replication/mariadb` | admin | `{"primary","replica","primary_addr","replica_addr"}` (servers: `local` or a registered name; private IPv4 addresses); fresh 2FA; runs as a job (`mdbrepl.primary`, `mdbrepl.replica`, always `mdbrepl.cleanup`); the replication password is kept sealed in the panel's settings |
| `POST /replication/mariadb/disable` | admin | on a primary: removes the accounts, settings and TLS files; fresh 2FA |
| `POST /replication/mariadb/abandon` | admin | `{"confirm":"HOST-NAME"}` on the selected replica (`mdbrepl.abandon`): stops and forgets replication, removes the settings and TLS files, makes it writable and restarts MariaDB; it stays a standalone server with the data it has and is no longer a copy. Destructive for the replica's role. Fresh 2FA, the server's own host name typed (`hostname` in the status above); refused on a primary (400); the primary is never touched |
| `GET /replication/mariadb/failover` | operator | `{configured, servers, pair, evidence, assessment{verdict,summary,plan,can_promote,lag_known,needs_confirm_off,needs_typed_confirm,blockers,notes}}`; plan `fence` (the primary answers: made read-only first, the lag is known) or `down` (the lag is unknown) |
| `POST /replication/mariadb/promote` | admin | `{}` for the `fence` plan; `{"confirm_primary_off":true,"confirm_unknown_lag":"<replica server name>"}` for the `down` plan; fresh 2FA; 409 with the state when refused (and the old primary made writable again when the replica refused after a fence) |
| `POST /transfers` | admin | `{"from","to","domain"}` (two different registered servers, `local` for this one): copy a site to another server, runs as a job; fresh 2FA |
| `GET`/`POST /tokens`, `DELETE /tokens/{id}` | admin | session only; create needs fresh 2FA: `{"name","scopes","expires_days","sites"}` (name: 1 to 40 letters, digits, spaces, dots, dashes or underscores; at least one scope, each at most the creator's role; `expires_days` 1 to 365, default 90; `sites` 1 to 200 names; at most 50 active tokens per user, then `409`). The answer is `{"id","token","prefix","expires"}` with the token shown once. `GET` answers `tokens`: `id`, `name`, `prefix`, `owner`, `scopes`, `created`, `last_used`, `expires`, `active`, `sites`. `metrics:read` takes no other scope and no `sites` |
| `GET /users`, `POST /users`, `POST /users/{name}`, `POST /users/{name}/reset` | admin | fresh 2FA to change. `GET` answers `users`: `username`, `role`, `mfa`, `disabled`, `created`. Create `{"username","role":"viewer"\|"operator"\|"admin"}` answers `201` with `password` (one-time, must be changed), `otpauth`, `secret` and `recovery_codes`, shown once; `POST /users/{name}` `{"role","disabled"}` (not your own account; `409` for the last administrator); `reset` (no body) issues new credentials like create and ends the user's sessions and tokens |
| `GET /account/passkeys` | viewer | own passkeys (name, times, `usable` at the current address; never key material), `max` (5), `login` (passwordless on), `available` and a `reason` when the address cannot use passkeys |
| `POST /account/passkeys/register/options`, `POST /account/passkeys/register` | viewer | add a passkey: fresh 2FA for both calls and `{"password","name"}` for `options`; the second call sends `client_data`, `attestation`, `transports`. Up to five; 409 beyond that |
| `POST /account/passkeys/{id}/delete`, `POST /account/passkeys/login` | viewer | fresh 2FA and `{"password"}` to delete; `{"enabled":bool,"password"}` for passwordless sign-in (fresh 2FA and password only to turn it on) |
| `PUT /account/passkeys/policy` | admin | `{"refuse_synced":bool}`: refuse synced passkeys for passwordless sign-in; answers `{"refuse_synced"}`. A fresh 2FA is needed only to turn it **off**. See [passkeys.md](passkeys.md) |
| `GET /account` (also `passkeys` and `passkey_login`), `POST /account/password`, `/account/recovery`, `GET /account/sessions`, `DELETE /account/sessions/{id}`, `POST /account/sessions/revoke-others` | viewer | own account. `POST /account/password` `{"current","new"}`; `/account/recovery` needs fresh 2FA and answers new recovery codes |
| `GET /audit?limit=N&before=SEQ` | admin | session only. Newest first; `limit` 1 to 500 (default 100); `entries`: `seq`, `ts`, `actor`, `action`, `target`, `ip`, `result`; `next` (the `before` for the following page) is present when a full page came back |

Token scopes today: `system:read`, `services:read`, `services:write`, `components:read`, `sites:read`, `deployments:read`, `databases:read`, `backups:read`, `firewall:read`, `security:read`, `update:read`, and `metrics:read` (for a Prometheus scraper only: it takes no other scope and no site limit, and reaches only `GET /metrics/prometheus`; see [prometheus.md](prometheus.md)). The command line ([cli.md](cli.md)) and the MCP server ([mcp.md](mcp.md)) use this API.

`josjis export` and `josjis apply` ([iac.md](iac.md)) add no routes: they read `GET /sites`, `/sites/{domain}/tasks`, `/sites/{domain}/processes` and `/backups/schedule`, and change things only through the routes above, one call at a time.

Errors are `{"error": "message"}` (some add `"code"`, for example `reauth_required`). Unknown fields in a request body are refused.

**Removing a site.** `DELETE /sites/{domain}` with no body (or `{"delete_files": false}`) takes the site off the server (web server settings, services, scheduled tasks, processes, SFTP accounts, Redis user and instance, an uploaded certificate) and keeps its folder `/var/www/<domain>`, its system user and its logs; the answer is `{"domain", "result": "removed"}`. With `{"delete_files": true}` the agent then also deletes the parts below, and the answer lists each one under `files` as `deleted`, `nothing to delete` or `kept: <reason>`:

* `folder`: `/var/www/<domain>` with everything in it (code, uploads, releases, `shared/.env`). Deleted by file descriptor, never following a link; a folder that is itself a link is kept.
* `set_aside`: the folders set aside for the site in `/var/www` (`.quarantine-<domain>-<time>` of an incident restore, `.push-old-`, `.push-failed-` and `.push-undone-<domain>-<time>`, `.push-prev-<domain>`, `.restore-<domain>`, `.stage-<domain>`), matched by exact name.
* `user`: its system user (`p` and ten hexadecimal digits) and group, after its processes are ended; kept while any of its files are still there, so they never pass to a new user given the same ID.
* `logs`: its Nginx, Apache and Caddy log files, rotated ones included, matched by exact name.
* `page_cache`: `/var/cache/nginx/josjis/<domain>`.

Nothing is deleted while another site still uses the folder or the user. A part that fails never fails the removal (the site is already gone). Backups and databases are never deleted this way (`not_deleted` says so); the Let's Encrypt certificate is deleted by every site removal, with or without `delete_files` (see the certificate note above). The panel waits up to six minutes for a removal with `delete_files`. Run on a real server on 2026-12-04 with planted links, a hard link, a neighbour site and decoy log names: everything outside the site survived ([todo.md](todo.md)).

## Design notes (not all built)

The rest of this document is the original design, corrected where the built API differs. Parts that do **not** exist yet: request and response schemas in the OpenAPI document (it lists routes, roles and scopes), pagination of lists other than the audit log, `application/problem+json` errors, `Idempotency-Key`, per-token IP lists, rate-limit headers (a rate-limited caller gets `429` with `Retry-After`), approval requests for tokens (tokens simply cannot run sensitive actions). Scheduled tasks (`/sites/{domain}/tasks`), log endpoints (`/sites/{domain}/logs`, `.../tasks/{id}/log`, `.../processes/{id}/log`) and job events over SSE (`GET /jobs/{id}/events`) **are** built; they are in the table above.

## Principles

1. **One path.** The UI and the API use the same service layer, and both can only request actions from the agent's fixed list ([security.md](security.md)). The API has no more privileges than the UI.
2. **No new ports or processes.** The API runs in the same binary and listener as the panel, so it adds no footprint ([performance.md](performance.md)). Its reach is the same as the panel's: `127.0.0.1` or a private network.
3. **Narrowly scoped tokens.** A token only has the scopes it was granted, not full account access.
4. **Dangerous actions require a human.** Tokens cannot do 2FA, so sensitive actions must be approved in the UI.
5. **Everything is logged** in the audit log, with the actor (user or token) and IP address.
6. **Clear contract.** The OpenAPI specification is embedded in the binary.

## Basics

| Item | Rule |
|---|---|
| Base path | `/api/v1` |
| Format | JSON (`application/json`), UTF-8 |
| Specification | `GET /api/v1/openapi.json` (embedded in the binary) |
| Versioning | In the URL. A breaking change means `v2`; the old version stays live with an announced transition period |
| Time | RFC 3339, UTC |
| Pagination | Built only for the audit log and a site's activity: `?limit=N&before=SEQ` and a `next` value in the answer. Other lists are returned whole |
| Errors | Built: `{"error":"message"}` with an HTTP status, and sometimes `"code"`. Designed: RFC 9457 (`application/problem+json`) |
| Validation | Strict schemas. Unknown fields are rejected, no mass assignment, body size is limited |
| Idempotency | Designed, not built: `Idempotency-Key` is ignored |
| Long-running operations | Return `202 Accepted` with a job id (see Jobs) |

## Authentication

### API tokens

- Created in the UI (Settings, API tokens) or with `POST /tokens` by an administrator's session with a fresh second factor (never by a token).
- Sent as `Authorization: Bearer <token>`.
- Format: a recognizable prefix, an id, and a 256-bit random secret. Example shape: `jj_<id>_<secret>`.
- **The secret is shown only once.** Only its hash is stored on the server.
- Each token has: a name, scopes, an expiry, an optional list of sites it is limited to, and a last-used time. Its role is the creator's role, never more than operator. A list of allowed IPs is designed, not built.
- Can be revoked at any time, effective immediately.
- No token is valid forever: the default lifetime is 90 days and the longest is 365.

### UI sessions

UI sessions use a cookie and a CSRF token, not an API token. An API token cannot be used to create a UI session, and vice versa.

## Scopes

Scopes take the form `resource:action`. A token may only use scopes that do not exceed its creator's role. The scopes that exist are these (the design had others, such as `sites:write` or `deploy:write`; they were never built):

| Scope | Minimum role of the creator | Reaches |
|---|---|---|
| `system:read` | viewer | `GET /system`, `/metrics`, `/metrics/alerts`, `/traffic`, `/server/system`, `/openapi.json` |
| `services:read` / `services:write` | viewer / operator | `GET /services/{service}` / `POST /services/{service}/restart` |
| `components:read` | viewer | `GET /components`, `GET /php/{version}/extensions` |
| `sites:read` | viewer | the site reads marked **token** `sites:read` above |
| `deployments:read` | operator | `GET /sites/{domain}/deployments`, `/releases`, `/artifacts`, `/previews` |
| `databases:read` | operator | `GET /databases` |
| `backups:read` | operator | `GET /backups`, `/backups/remote`, `/backups/schedule` |
| `firewall:read` | viewer | `GET /firewall` |
| `security:read` | operator | `GET /security/hardening`, `/security/crowdsec`, `/server/ssh-keys`, `/panel/access` |
| `update:read` | operator | `GET /update`, `/os/updates`, `/os/unattended` |
| `metrics:read` | viewer | `GET /metrics/prometheus` only; takes no other scope and no site limit |

## Sensitive actions and approval

Actions that need a fresh second factor cannot be run by a token at all: tokens have no routes for them. (The design below, with `admin:*` and pending approvals, is not built.)

Original design: a token without `admin:*` receives `403`; a token with it would create a pending request that an administrator approves in the UI with 2FA.

## Limits

- Rate limits per token and per IP, with `RateLimit-*` headers in responses.
- Limits on request size and items per page.
- Repeated invalid token attempts temporarily block the IP.
- Responses never contain secrets (env var values, database passwords, other tokens).

## Jobs

Long-running operations (installs, deploys, backups, scans) return `202` with `{"job": "<id>"}`. Only one runs at a time.

| Method | Path | Purpose |
|---|---|---|
| GET | `/jobs/{id}` | `{"id","action","target","state","error","started","finished","result"}` where `state` is `running`, `ok` or `failed`; `error`, `finished` and `result` are absent until they apply; an administrator's first read of a finished task that left a one-time password adds `secret` |

`GET /jobs/{id}/events` is a server-sent event stream (`event: state`, the job as above, a message when it changes) that ends with the task. Planned: cancellation.

## Webhooks

- **Incoming**: built (`/hooks/{domain}`, see [webhooks.md](webhooks.md)).
- **Outgoing**: built as alerts to one webhook address (Settings > Notifications); not signed.

## Example

Read the server's facts with a token (create one in Settings > API tokens):

```bash
curl -sS http://127.0.0.1:PORT/api/v1/system -H "Authorization: Bearer $PANEL_TOKEN"
```

## Deliberately omitted

- **No "run shell command" endpoint.** It would violate the panel's core security principle.
- **No GraphQL**: heavier, and it widens the attack surface.
- **No tokens without an expiry** by default.
- **No reading secrets through the API** (env var values, database passwords).

## Open questions

- Whether tokens may be created without an IP restriction, or whether an IP restriction is mandatory for certain scopes.
- Approval lifetime for sensitive actions (for example 10 minutes).
- Whether `panelctl` connects over a local unix socket (authenticating by file permissions) or over HTTP like any other client.
- Compatibility policy: how long old API versions remain supported.

## Team access and site activity (feature F)

| Endpoint | Role | Notes |
|---|---|---|
| `GET /sites/{domain}/activity?before=&limit=` | operator | **token** `sites:read`. Audit entries about the site, newest first: `seq`, `ts`, `actor`, `action`, `text` (plain words), `result`. `limit` 1 to 200 (default 50); `before` a sequence number; `next` is the value for the following page |
| `GET /user-sites` | admin | `{"users": {"name": ["site", ...]}}` for every limited user |
| `PUT /users/{name}/sites` | admin | fresh 2FA. `{"sites": ["a.example"]}` limits a viewer or operator; `{"sites": null}` lifts the limit. Administrators cannot be limited (409) |
| `POST /tokens` | admin | also takes `"sites": ["a.example"]` (1 to 200 names): the token reaches only those sites. Set once; `GET /tokens` shows `sites` (null when not limited) |
| `GET /me` | | has `sites` only for a limited user |

A limited user or token gets 403 for every route outside its sites except its own account, `/me`, `/settings` and `/openapi.json`; see [threat-model.md](threat-model.md#team-access-and-per-site-activity-feature-f).
## Certificates (added by the certificates feature)

| Endpoint | Role | Notes |
|---|---|---|
| `GET /certificates` | operator | **token** `sites:read`. Every site's certificate: `source` (letsencrypt, custom, caddy), `status` (ok, expiring under 21 days, expired, missing, unreadable, managed, none), `names`, `uncovered`, `issuer`, `key_type`, `not_before`, `not_after`, `days_left`, `chain`, `wildcard`; and `cloudflare` (`configured`, `plugin`). Never a private key |
| `POST /sites/{domain}/certificate` | admin | fresh 2FA, session only. `{"cert":"PEM chain","key":"PEM key"}`: installs a certificate of your own (up to five certificates, site's own first; unencrypted RSA 2048 to 8192, ECDSA P-256/384/521 or Ed25519 key in PKCS #8, PKCS #1 or SEC 1). It must match the key, be valid now and cover the domain and every alias and redirect name. The key is never returned |
| `POST /sites/{domain}/certificate/letsencrypt` | admin | fresh 2FA. Back from an uploaded certificate to Let's Encrypt (Nginx, Apache: needs an existing one) or Caddy's own; deletes the uploaded key |
| `PUT /dns/cloudflare`, `DELETE /dns/cloudflare` | admin | fresh 2FA. `{"token":"..."}` saves a Cloudflare API token (Zone: DNS: Edit) for wildcard certificates; it is never shown again. Delete answers `wildcard_sites` that can no longer renew |
| `POST /sites/{domain}/tls` with `"method":"dns-cloudflare"` | admin | fresh 2FA; a job. A wildcard certificate for `domain` and `*.domain` (plus names the wildcard does not cover) through Cloudflare DNS. Needs the `certbot-dns-cloudflare` component and a saved token. `"method":"http"` (or none) is the usual HTTP validation |
## Access control per site

<!-- Section added by the access feature; see docs/access.md. -->

| Endpoint | Role | Notes |
|---|---|---|
| `GET /sites/{domain}/access` | viewer | **token** `sites:read`. The access rules of a site: protected path and user names (never passwords or hashes), address rule, rate limit, scanners, headers, canonical host, hotlink; also `rate_limit_available`, the fixed lists and whether the canonical redirect is active |
| `PUT /sites/{domain}/access` | admin | fresh 2FA. Replaces the whole policy: `{"auth":{"path":"/wp-admin","users":[{"name":"alice","password":"..."},{"name":"bob"}]},"ip":{"path":"","mode":"allow","list":["203.0.113.0/24"]},"rate_limit":10,"block_bots":true,"hsts":"1y","hsts_subdomains":false,"frame_options":"SAMEORIGIN","nosniff":true,"referrer_policy":"strict-origin-when-cross-origin","csp":"relaxed","canonical":"www","hotlink":true}`. A password only for a user that is new or changes it; `auth` or `ip` null (or an empty list) turns them off. `rate_limit` is Nginx only; `hsts` needs HTTPS on Nginx and Apache. Answers like the GET plus `needs_certificate` |
| `GET /sites/{domain}/filter` | viewer | **token** `sites:read`. The request filter: `mode` (`off`, `log`, `block`), `groups`, whether it is `active` on this web server, `modes` this server offers (`["off","block"]` on Caddy), `log_available`, `log_file`, `default_groups` for the site, `notes`, and `available_groups` (id, title, help, heuristic, default, available, rules) |
| `PUT /sites/{domain}/filter` | admin | fresh 2FA. `{"mode":"block","groups":["traversal","scanners-paths","methods","bad-bodies"]}`; `groups` left out takes the default set for the site; `{"mode":"off"}` turns it off. Group ids only, from the fixed list (`traversal`, `sqli`, `xss`, `scanners-paths`, `wordpress`, `methods`, `bad-bodies`); `log` is refused on Caddy. Answers like the GET |
## Performance tab of a site

See [site-performance.md](site-performance.md).

| Endpoint | Role | Notes |
|---|---|---|
| `GET /sites/{domain}/perf` | operator | **token** `sites:read`. php.ini settings, page cache, object cache and preset of a site, with the values each may take |
| `POST /sites/{domain}/phpini` | admin | fresh 2FA. Any of `display_errors` (on, off), `error_reporting` (production, all), `max_input_vars` (1000 to 100000), `max_input_time` (10 to 600), `session_gc_maxlifetime` (300 to 604800), `date_timezone` (built-in list), `opcache_enable` (on, off); left out keeps the value, `"default"` or 0 resets it |
| `POST /sites/{domain}/preset` | admin | fresh 2FA. `{"preset":"plain"}`; PHP sites: plain, wordpress, laravel, front-controller, nextcloud; static sites: plain, spa |
| `POST /sites/{domain}/cache`, `POST /sites/{domain}/cache/purge` | admin | fresh 2FA. `{"enabled":true,"ttl":600}` (60, 300, 600, 1800, 3600, 21600 or 86400 s); Nginx only |
| `POST /sites/{domain}/redis` | admin | fresh 2FA; runs as a job. `{"enabled":true}`: Redis object cache of a WordPress site, with a Redis user and password of its own |
| `GET /redis/instances`, `GET /sites/{domain}/redis/instance` | admin | the sites' own Redis instances: whether each runs and answers, its memory and `maxmemory`, and (for one site) the memory budget: `plan.fits`, `left_mb`, `min_mb`, `max_mb`, `warning`. No secret is in the answer |
| `POST /sites/{domain}/redis/instance` | admin | fresh 2FA; runs as a job. `{"enabled":true,"memory_mb":32,"force":false}` gives the site's object cache a Redis server of its own (the cache must be on; `memory_mb` 16 to 1024 and at most a quarter of the server's memory, default a thirty-second of it between 16 and 128; `force` overrides a failed memory check, not the size limit). `{"enabled":false}` puts the site back on the shared Redis and removes the instance |
| `POST /redis/secure` | admin | fresh 2FA; runs as a job. `{}`: locks the server's Redis down (ACL file, no anonymous access) and gives every site with the object cache on its own login |
## Processes, one-click apps and scheduled scans (feature E)

These routes are added from `internal/web/procs.go`, `apps.go` and `scans.go` (through `extraRoutes`). Details in [apps-and-processes.md](apps-and-processes.md).

| Endpoint | Role | Notes |
|---|---|---|
| `GET /sites/{domain}/processes` | operator | **token** `sites:read`. The site's processes with `state`, `sub`, `uptime` (seconds), `restarts`, `at_boot`; also `runtime` and `max` |
| `POST /sites/{domain}/processes` | admin | fresh 2FA. `{"id":"","name","script","args":[],"memory":256,"enabled":true}`; `id` empty creates, up to ten per site. `script` is a file of the site for its runtime (empty for a Go app); `memory` 64, 128, 256, 512 or 1024 |
| `POST /sites/{domain}/processes/{id}/{start,stop,restart}`, `DELETE /sites/{domain}/processes/{id}` | admin | delete needs fresh 2FA |
| `GET /sites/{domain}/processes/{id}/log?lines=` | admin | the last 1 to 500 lines (default 100) of its journal, at most 32 KB |
| `GET /apps` | viewer | **token** `sites:read`. The one-click apps and their pinned versions |
| `POST /sites/{domain}/apps` | admin | fresh 2FA; a job. `{"app":"joomla","title","admin_user","admin_password","admin_email"}` (or `"app":"nextcloud"`) into an empty PHP site on PHP 8.3+; `"app":"n8n"` for a reverse-proxy site (Docker; the user name, email and password become the n8n owner, the title is not used); the catalog says which releases are `pinned` |
| `GET /sites/{domain}/scan/schedule` | operator | **token** `sites:read`. `{"schedule":{"enabled","engine","every","day","time"},"last":{...}}` |
| `PUT /sites/{domain}/scan/schedule` | admin | `{"enabled":true,"engine":"clamav","every":"weekly","day":"Sun","time":"04:00"}`; engine `clamav` or `builtin`, every `daily` or `weekly`. Only for the server the panel runs on |
| `GET /sites/{domain}/sync` | operator | **token** `sites:read`. `{"plan":{"enabled","target","uploads","every_hours"},"servers":[...],"last":{"at","ok","verified","release","files","bytes","skipped","error"},"copy":{"current","releases":[...]}}`; `copy` is what the target says it holds. Only for the server the panel runs on |
| `PUT /sites/{domain}/sync` | admin | `{"enabled":true,"target":"db2","uploads":false,"every_hours":6}` (1, 6, 12 or 24); the target must be a registered server; fresh 2FA |
| `POST /sites/{domain}/sync/run` | admin | pushes now with the saved plan; runs as a job; fresh 2FA |
| `DELETE /sites/{domain}/sync/copy` | admin | deletes the target's copy (every release); fresh 2FA |

Sites (`POST /sites`) also take `"runtime":"python"` with `"entry":"module:callable"`. Webhook alerts gain `scan.found` and `scan.failed`, and later `service.down`, `service.healed` and `service.heal_failed` (auto-heal), and `redis.stuck` and `redis.unstuck` (the Redis watchdog: the agent action `redis.unstick`, operator role, run by the panel every minute as `scheduler`; it kills a runaway Lua script with `SCRIPT KILL` and has no API route of its own). Auto-activation of builds from CI adds `artifact.auto_activated`, `artifact.auto_waiting` (a build left waiting because another task was running) and `artifact.auto_off` (the brake after three failed activations); a failed activation is the usual `job.failed`. None carries a secret or the key. The same watchdog covers the sites' own Redis instances through the agent action `redis.instance.unstick` (see [site-performance.md](site-performance.md#a-redis-server-of-its-own-per-site-instances)); its alerts name the site.
Sites (`POST /sites`) also take `"runtime":"python"` with `"entry":"module:callable"`. Webhook alerts gain `scan.found` and `scan.failed`, and later `service.down`, `service.healed` and `service.heal_failed` (auto-heal), `sync.failed` and `sync.recovered` (site file sync, once per streak), `replication.primary_down` and `replication.primary_back` (assisted failover), and `redis.stuck` and `redis.unstuck` (the Redis watchdog: the agent action `redis.unstick`, operator role, run by the panel every minute as `scheduler`; it kills a runaway Lua script with `SCRIPT KILL` and has no API route of its own).
## Server health and operations

Routes of the Monitoring (`/monitoring`) and System (`/server`) pages, under `/api/v1`.

| Endpoint | Role | Notes |
|---|---|---|
| `GET /metrics?hours=1..336` | viewer | **token** `system:read`. One sample a minute kept 14 days, averaged into at most 300 points: `cpu`, `mem`, `disk` in tenths of a percent (CPU is load against all cores), `load` in hundredths, `rx`/`tx` in bytes per second (-1 unknown), `t` the start of each bucket, `step` its length in seconds |
| `GET /metrics/alerts`, `POST /metrics/alerts` | viewer, admin | **token** `system:read` for the read. `{"cpu_percent":90,"cpu_minutes":10,"mem_percent":90,"disk_percent":0}`; `cpu_percent` 10 to 1000, `cpu_minutes` 1 to 60 (required), `mem_percent` and `disk_percent` 10 to 99; 0 turns a threshold off. Sends `metric.cpu`, `metric.memory`, `metric.disk` |
| `GET /metrics/prometheus` | viewer | **token** `metrics:read` only: a browser session or any other token is refused. Prometheus text format 0.0.4; 404 until an administrator turns it on. See [prometheus.md](prometheus.md) |
| `GET /metrics/prometheus/settings`, `PUT /metrics/prometheus/settings` | admin | session only. `{"enabled":true}`; a fresh 2FA is needed only to turn it **on** |
| `GET /autoheal`, `PUT /autoheal`, `PUT /autoheal/pause` | operator, admin, admin | session only. Per-service auto-heal rules: `{"services":{"nginx":true}}`. `{"service":"nginx","paused":true}` puts a service in maintenance. See [autoheal.md](autoheal.md) |
| `GET /os/updates`, `POST /os/updates/check` | operator | **token** `update:read` for the read. Upgradable packages (`name`, `current`, `version`, `security`), `reboot_required`; check refreshes the package lists first and runs as a job |
| `POST /os/updates/apply` | admin | fresh 2FA; runs as a job. `{"security_only":true}` or all updates. Never reboots |
| `GET /os/unattended`, `POST /os/unattended` | operator, admin | **token** `update:read` for the read; the change needs a fresh 2FA and runs as a job. `{"enabled":true}` installs unattended-upgrades if needed and writes `20auto-upgrades` |
| `GET /server/system` | operator | **token** `system:read`. Host name, time zone and the known zones, swap in use, free disk |
| `POST /server/swap` | admin | fresh 2FA; runs as a job. `{"size_mb":1024}`: 256, 512, 1024, 2048, 4096 or 8192, or 0 to remove `/swapfile-josjis` |
| `POST /server/timezone`, `POST /server/hostname` | admin | fresh 2FA. `{"timezone":"Asia/Jakarta"}`, `{"hostname":"web1"}` |
| `GET /server/ssh-keys`, `POST /server/ssh-keys`, `POST /server/ssh-keys/remove` | operator, admin | **token** `security:read` for the read; changes need a fresh 2FA. `{"key":"ssh-ed25519 ..."}`; `{"fingerprint":"SHA256:...","confirm_last":false}` |

## Uptime monitoring and the status page

Routes of the Uptime page (`/uptime`) under `/api/v1`, added from `internal/web/uptime.go`. They are for the server the panel runs on; with another server selected they answer `409`. A user or token limited to some sites cannot use them. Details in [uptime.md](uptime.md).

| Endpoint | Role | Notes |
|---|---|---|
| `GET /uptime` | operator | **token** `sites:read`. `monitors` (the settings plus `status` `up`/`down`/`unknown`/`paused`, `since`, `last_run`, `last_ms`, `note`, `uptime` over 90 days or -1, `days` (90 points `{day,pct}`, -1 without data) and the last 100 `checks`, where a ping check also has `lost`), `page`, `incidents`, `limits`, and `ping` (`{"available","count","reason"}`: whether this system lets the panel send ICMP echo requests) |
| `POST /uptime/monitors` | admin | `{"name","type":"http"\|"tcp"\|"ping","source":"site"\|"host","host","scheme","port","path","expect_status","keyword","interval":1..60,"enabled","public","group","direct"}`. `host` is a lower-case DNS name, never an address; a `site` monitor must be one of this server's sites or aliases. A TCP check needs `port` and takes no scheme, path, status or keyword. A ping check takes none of `port`, `scheme`, `path`, `expect_status`, `keyword`, `direct`, and is refused (`400`, with the reason) when `ping.available` is false. Up to 30 monitors. Answers `{"monitor":{...,"id"}}` |
| `PUT /uptime/monitors/{id}` | admin | the same body; changing the target (host, type, port, scheme, path) starts the history over |
| `DELETE /uptime/monitors/{id}` | admin | removes the monitor and its history |
| `POST /uptime/monitors/{id}/check` | operator | runs a check now (at most once every 10 seconds per monitor; `429` otherwise) and records it. `{"id","check":{"t","ok","ms","code","err","lost"}}`, or `{"id","note"}` when the check could not be made (a site that is gone, ping not possible on this system) |
| `PUT /uptime/page` | admin | a fresh 2FA is needed only when `enabled` is true. `{"enabled":false,"title":"Service status","intro":""}`; the public page is off by default |
| `POST /uptime/incidents`, `PUT /uptime/incidents/{id}`, `DELETE /uptime/incidents/{id}` | admin | `{"title","body","status":"investigating"\|"identified"\|"monitoring"\|"resolved"}`; plain text, no `<` or `>`; up to 50 notes |

The public page is not an API route: `GET /status` (HTML) and `GET /status.json` need no session and answer `404` while the page is off. Webhook alerts gain `monitor.down` and `monitor.up`.

Review of 0.35.0: `PUT /account/passkeys/policy` with `refuse_synced: false`, `PUT /metrics/prometheus/settings` with `enabled: true` and `PUT /uptime/page` with `enabled: true` answer 403 `reauth_required` without a fresh second factor. Per-address limits and audit addresses follow the visitor behind a local proxy, see [security.md](security.md#behind-a-reverse-proxy-review-of-0350).


## Limits and codes added for a publicly reachable panel

* `POST /auth/login` and the other sign-in steps: a wrong credential counts against the account **and the source address** (an IPv6 address by its /64); `401` with the same message for every problem. `503` with `Retry-After: 5` means the server was busy checking other passwords (two at a time); nothing was checked and nothing was counted.
* `POST /account/password` counts a wrong current password like the other confirmations (`403`, then a lock and the end of the session) and revokes the user's API tokens on success; `POST /users/{name}/reset` revokes the user's tokens too. When many addresses together reach the account-wide lock, the account's API tokens are revoked (audit `token.revoke.all`).
* `POST /hooks/{domain}` reads at most 1 MiB (`413` above), checks the headers before the body, and allows four deliveries in flight (`503` with `Retry-After`).
* `/adminer/{token}/...` answers `410` from any address or browser other than the one that opened it.
* **Token scope `sites:read`** is broad: it reads the site list, access and error logs, activity, scheduled task logs, SFTP account names and process lists with their arguments. Treat a token that has it as able to read those.


## Panel access (private networks)

`GET /api/v1/panel/access` (operator or administrator session, or a token with `security:read`) says how the panel is reached. It only reads: the way is changed on the server (`sudo josjis access ...`, see [private-access.md](private-access.md)), never through the API. No key is ever in the answer. Only the details of the active way are present:

```json
{
  "mode": "wireguard",
  "listen": "10.88.0.1:23456",
  "port": 23456,
  "url": "http://10.88.0.1:23456",
  "summary": "Private network (WireGuard): reachable only from devices that have a WireGuard key of this server.",
  "panel_running": true,
  "wireguard": {
    "interface": "wg-josjis",
    "subnet": "10.88.0.0/24",
    "server_address": "10.88.0.1",
    "udp_port": 41234,
    "interface_up": true,
    "endpoint": "15.232.145.55",
    "clients": [
      {"name": "phone", "address": "10.88.0.2", "created": "2026-12-04T12:00:00Z", "last_handshake": "2026-12-04T12:31:08Z"}
    ]
  }
}
```

`mode` is `ssh`, `public`, `wireguard` or `tailscale`. `last_handshake` is empty for a device that never connected. For `tailscale` the object `tailscale` is `{"installed": true, "ip": "100.101.102.103", "dns_name": "panel-server.tailnet.ts.net", "status": "<first lines of tailscale status>"}`; for `public` the object `public` is the answer of `GET /panel/address` (below); for `ssh` there is no detail object and `url` is the loopback address to reach through the tunnel.

## Panel address (public mode)

The panel is private by default. When an administrator has turned the opt-in [public mode](public-mode.md) on, on the server, the panel is reached at its IP address or at a domain name, with a Let's Encrypt (or self-signed) certificate. These two routes show that and change the name. They are for browser sessions: an API token gets 401 or 403.

`GET /api/v1/panel/address` (operator or administrator; optional `?name=panel.example.com` to ask whether a candidate name points to this server, a DNS lookup):

```json
{
  "mode": "ip",
  "url": "https://15.232.145.55:23456",
  "name": "15.232.145.55",
  "ip": "15.232.145.55",
  "port": 23456,
  "certificate": {
    "kind": "letsencrypt",
    "for": "ip",
    "valid_until": "2026-12-10T12:00:00Z",
    "days_left": 5,
    "hours_left": 120,
    "renewal_due": false,
    "fingerprint_sha256": "4A:0E:...:BF"
  },
  "renewal": {
    "result": "ok",
    "last_attempt": "2026-12-08T03:30:00Z",
    "error": "",
    "timer_enabled": true,
    "note": ""
  },
  "candidate": {"name": "panel.example.com", "resolves_here": true, "reason": ""}
}
```

`mode` is `private` (then `url` and `name` are empty), `ip` or `domain`. `certificate.kind` is `letsencrypt`, `self-signed` or `none`; `for` is `ip`, `name` or empty. `renewal.result` is `ok`, `failed` or `never`; after a failed renewal `note` says that the old certificate stays in use until `valid_until` (or that it has expired). `candidate` is present only with `?name=`; when `resolves_here` is false, `reason` says why in words.

`PUT /api/v1/panel/address` (administrator session, a fresh second factor, never a token). Body `{"name": "panel.example.com", "confirm": "panel.example.com"}`: the new name typed twice. To go back to the IP address send `{"name": "", "confirm": "ip"}`. The panel must already be public: a private panel is refused (400), because making it public is done only on the server. A name that does not resolve to this server is refused with the reason. The certificate is obtained first (port 80 is used for a few seconds); if that fails nothing changes and the error says why. Answer:

```json
{"mode": "domain", "name": "panel.example.com", "url": "https://panel.example.com:23456", "certificate": "letsencrypt", "changed": true, "restart_in_seconds": 4}
```

The panel service restarts about 4 seconds after the answer is sent (the old address stops working then); open `url`. The call can take up to a few minutes while the certificate is issued. Audited as `panel.public.set_name`.
