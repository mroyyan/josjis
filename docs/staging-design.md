# Staging push to live

`wp.clone` with `staging: true` makes a staging copy of a WordPress site: files, a new database with its own password and keys, every address changed to the staging domain, and the copy hidden from search engines. `wp.push` is the way back: it puts the staging site's files, its database or both on the live site. This note describes what is built (`internal/actions/wppush.go`) and why it differs from the first design.

## Pairs

A push goes from a staging site to the one live site it is recorded as a copy of: `Site.StagingOf` (`staging_of` in the site list) on the staging site. It is written by:

- `wp.clone` with `staging: true` (a plain copy is an independent site and is not recorded);
- `wp.link` (Admin, fresh second factor, `POST /api/v1/sites/{staging}/wp/link` with `{"live":"…"}`), for staging copies made before pairs were recorded. It refuses unless both are WordPress sites the panel manages (PHP sites with WordPress whose database is the one the panel created, `wpDBName`), the live site is not the staging site, and the live site is not itself recorded as the staging copy of this one. `{"live":""}` forgets the pair.

Removing either site forgets the pair (`site.remove` clears `staging_of` of every site that pointed at the removed one), so a new site with an old name never inherits a pair. `wp.pairs` (Operator, `GET /api/v1/wp/pairs`) lists the pairs. The push request names only the staging site; the live site always comes from the record, so a push cannot be aimed at an unrelated site.

## Action

`wp.push` — Admin, fresh second factor, timeout 55 minutes, a background job: `POST /api/v1/sites/{staging}/wp/push` with `{"scope":"both","uploads":false,"skip_users":true}`.

- `scope`: `files`, `database` or `both`.
- `uploads` (files only): push `wp-content/uploads` too. Off: the live site's uploads are kept and the staging ones are not copied. On: the staging uploads replace the live ones (files only on live are lost from the site; they stay in the backup).
- `skip_users` (database only): the staging `users` and `usermeta` tables are not copied, so live accounts and passwords stay. Posts written on staging by a user that does not exist on live keep that user's id. A choice of more table groups (WooCommerce orders) is not offered: with the classic order storage, orders are posts and cannot be kept apart from content, so offering it would promise more than it does.

## Checks before anything changes

The staging site is recorded and both are WordPress sites the panel manages; neither is isolated; both use the same table prefix (read from `wp-config.php`, `^[A-Za-z0-9_]{1,32}$`); MariaDB and the command line PHP are installed and the pinned WP-CLI is in place; no backup, restore, copy or push is running (the push holds `backupMu` for its whole run and refuses at once if it is taken); the live site's `home`, `siteurl` and `blog_public` are read and checked (`^https?://host[:port][/path]$`, `0`/`1`) so they can be put back; the live database's tables are listed and every name matches `^[A-Za-z0-9_]{1,64}$`; and the free space under `/var/www` is at least the live site's files and database (the backup) plus the staging files and database (whichever are pushed) plus 256 MB.

## Steps, in one job

1. **Backup.** An encrypted backup of the live site's folder and one of its database, with the backup machinery (`createBackupLocked`). Both names are returned (and named in any error). If either fails, nothing has changed.
2. **New files** (files, while the live site is still up). A tar stream of the staging `public/`, created by the staging site's own user in a throwaway sandboxed unit (`NoNewPrivileges`, `ProtectSystem=strict`, no network, `/var/www` replaced by an empty read-only folder with only that site's folder bound read-only), is unpacked as root into `/var/www/.push-<live>` (root only, 0700) with `--no-same-owner --no-same-permissions`, then links are stripped. Never copied: `wp-config.php`, `.maintenance`, `.josjis-*` (the read-only marker and panel temporaries), `wp-content/object-cache.php` (it belongs to the live site's own cache settings), `wp-content/mu-plugins/josjis-login.php`, `wp-content/cache`, and `wp-content/uploads` unless `uploads`.
3. **Maintenance mode.** WordPress's own `.maintenance` file is written into the live `public/` as root through the race-safe site file handle (the same as the one-click login helper), which works for read-only code too. If the site was already in maintenance mode, it is left so at the end.
4. **Live files kept** (files). A second tar stream, made the same way by the live site's user, copies the live `wp-config.php`, object cache drop-in, panel login helper and (without `uploads`) uploads into the new tree; then `.maintenance` is added to it. The tree is still root's alone, so the modes are set before the site's user can touch it, with fd-based `chmod -R`/`chown -R` (`handTree`): writable code gives everything to the site's user and the web server's group; read-only code keeps it root's (0755/0644), gives `wp-config.php` to root and the site's group (0640), hands `uploads`, `cache` and `upgrade` to the site's user, and writes the read-only marker.
5. **Database** (database). `mariadb-dump --single-transaction --quick --skip-triggers` (no routines) of the staging database (with `--ignore-table` for the users tables when asked) is piped into the live database as root through the local socket (`mariadb --binary-mode`); afterwards `information_schema` must show no trigger, routine or view in the live schema whose definer is not the live database user, otherwise the push fails and is rolled back (a staging view of another user is refused before anything changes); no password is on any command line. Each table in the dump is dropped and recreated; tables only the live site has stay.
6. **Addresses.** WP-CLI as the live site's user in its sandbox: `search-replace //staging //live` and the JSON-escaped form, `--all-tables --skip-columns=guid` (serialized data is handled by WP-CLI), then `option update` of the live `home`, `siteurl` and `blog_public` read before (the staging copy is hidden from search engines; the live site must not become so).
7. **Swap** (files). Two renames: live `public/` to `/var/www/.push-old-<live>-<time>`, the new tree to `public/`.
8. **Finish.** `wp core update-db` (a no-op when the database is current), `wp cache flush`, and the page cache is emptied if the site has it on.
9. **Leave maintenance mode**, then the old files are taken from the site's user (fd-based) and removed. If that fails they stay and the result says where.

## Rollback

Any failure after the backup undoes in reverse: the swapped folders are renamed back (the old tree is exactly the previous site); if that is impossible the files backup is restored with `restoreSiteTree`; the new tree is removed; tables created by the push are dropped and the database backup is restored; maintenance mode is switched off. The error says which step failed and names the two backups. If the rollback itself fails, the site is left in maintenance mode and the error says which backups to restore. The staging site is only read in every case.

Differences from the first design: the database is imported straight into the live database during maintenance mode instead of into a side database swapped with `RENAME TABLE`, because WP-CLI (which does the serialized-safe address change) can only reach the database named in the site's `wp-config.php` and the live database user has no rights on another one; the verified backup taken first is the rollback, and tables the push added are dropped before it is restored, so the result is the exact previous state. Only `public/` is swapped, not the whole site folder, so logs and the site's other folders are untouched.

## Limits

- Everything written on the live site since the staging copy was made (orders, comments, users unless kept, form entries) is replaced when the database is pushed. A files-only push avoids that.
- The live site is in maintenance mode from step 3 to step 9, including the database import and the copy of the live uploads.
- WP-CLI runs with its usual 5 minute limit per command; `search-replace` on a very large database may need longer and then the push is rolled back.
- Plugins that store absolute paths or addresses in their own encodings may need their own fix-up.
- The staging and live trees are read by `tar --create` run as the source site's own user in a sandboxed unit that sees only that site's folder: a site's code that wins a race (a folder swapped for a link while tar walks) can only make tar read what the site could already read. Root only extracts, into a root-only folder, and everything unpacked is checked for links before use. The same holds for site backups, `wp.snapshot`, `transfer.pack` and the file side of `wp.clone` (docs/security.md, "Reading a site's files"); the copy that `wp.clone` makes is unpacked as root into `/var/www/.restore-<target>` before it is swapped in. `wp-config.php` is read through the race-safe site file handle, which refuses links and pipes.
