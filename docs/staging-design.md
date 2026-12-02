# Staging push to live (design, not built yet)

`wp.clone` with `staging: true` already makes a staging copy of a WordPress site: files, a new database with its own password and keys, every address changed to the staging domain, and the copy hidden from search engines. This note is the design for the way back, `wp.push`: put the staging site's work onto the live site. It is not shipped in this release because it could not yet be built and tested with the same rigour as `wp.clone` (it replaces a live site's database, so a mistake loses real orders, comments and sign-ups).

## Action

`wp.push` — Admin, fresh second factor, timeout 45 minutes, a background job. Parameters: `domain` (the live site), `from` (the staging site), `parts` (`files`, `database` or both). Both must be WordPress sites the panel made, with databases named the way the panel names them (`wpDBName`), on this server; the staging site must have been made by `wp.clone` from this live site (recorded in the site list as `staging_of`, a new field written by `wp.clone`), so a push cannot point one unrelated site at another.

## Steps

1. **Backup first.** `backup.create` of the live site's files and of its database, with the existing machinery (encrypted, verified). The push stops if either fails. The two backup file names are kept for the rollback and returned to the caller.
2. **Maintenance mode.** Write `public/.maintenance` (WordPress's own mechanism: a PHP file with `$upgrading = time();`) owned by root, so visitors get the 503 "briefly unavailable" page and nothing writes to the database during the swap. Cron and the site's processes are stopped for the duration (the timer and the `josjis-proc-*` units of the live site).
3. **Database.** Dump the staging database with `mariadb-dump --single-transaction` into a new database `wpXXXXXXXX_new` (created like `createDatabase`, owned by the live site's database user), then in that copy run WP-CLI `search-replace` from the staging URLs to the live URLs (both `https://` and `http://`, and the bare host, `--all-tables --skip-columns=guid`, exactly as `wp.clone` does in the other direction), as the live site's user in its sandbox. Then swap with `RENAME TABLE live.t TO old.t, new.t TO live.t, …` in one statement per table set, which MariaDB does atomically, keeping the old tables in `wpXXXXXXXX_old` until the end. Table names come from `SHOW TABLES` of the panel's own database and are checked against `^[A-Za-z0-9_]{1,64}$` before they are used in a statement.
4. **Files.** Copy the staging `public/` tree into a new folder beside the live one (`rsync` is not in the allowed programs; use the same tar pipe as the backup restore, with `--no-same-owner`, links stripped), excluding `wp-config.php` and `.josjis-readonly`, keep the live `wp-config.php` (database name, password, keys and salts of the live site stay), then swap the folders with two renames. The live code mode (read-only or writable) is applied again.
5. **Leave maintenance**, start cron and processes, flush caches (`wp cache flush`, `wp rewrite flush`).
6. Drop `wpXXXXXXXX_old` and the old folder only after step 5 succeeded.

## Rollback

Any failure before step 6 undoes in reverse: rename the old tables back, rename the old folder back, remove maintenance mode, restart cron and processes. If the undo itself fails, the backup taken in step 1 is restored with `backup.restore`, and the job reports the backup names. The push never deletes the old tables or folder before the new ones are live and answered a health request (`GET /` on loopback with the site's host name returns a status below 500).

## Limits that must be stated in the UI

- Everything written on the live site since the staging copy was made (orders, comments, users, form entries) is **replaced** when the database is pushed. A files-only push avoids that; a selective table push (only posts and options) is a possible later step and is not designed here.
- Plugins that store absolute paths or serialized URLs in their own formats may need their own fix-up; `search-replace` handles PHP-serialized data.
- Disk space: a push needs room for one more copy of the site's files and database; it checks free space first and refuses otherwise.

## Tests it needs before shipping

Fake runner tests like `wpclone_test.go`: the backup is taken first and a failed backup stops everything; every failure point (dump, search-replace, rename, file copy, health check) rolls back to the exact previous state; `wp-config.php` is never overwritten; table names with odd characters are refused; the staging site must be the clone of the live site; and it runs as the site's user in its sandbox. Then a real run on the test servers with WooCommerce data.
