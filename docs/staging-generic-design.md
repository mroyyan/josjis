# Staging for every kind of site (build steps 1 to 5 are built)

Staging for WordPress is described in [staging-design.md](staging-design.md): `wp.clone` makes the copy and `wp.push` puts it back, using WP-CLI and WordPress's tables. This document extends the same idea to **static, PHP (not WordPress) and app sites**: a staging copy of the **files, the environment and the database**, and a push of any of the three back to live.

**Status.** Build steps 1 to 4 below are built and unit-tested against fakes (the in-memory file system and runners of `internal/actions/stage_test.go` and `stagepush_test.go`), run on real servers for static sites, PHP with MariaDB and PostgreSQL (see [todo.md](todo.md)); Go, Node.js and Python app sites are unit-tested only. Step 5 (**schema only**) is built as an **additive** push (see "Schema only, as built" below) and ran on a real server for MariaDB 11.8 and PostgreSQL 17. "As built" at the end lists where the code differs from the design text above it.

Proxy and balance sites own no files and no data (they only point somewhere), so they have no staging.

## What a copy holds

| Part | How it is copied | What is changed in the copy |
|---|---|---|
| **Files** | The live `public/` (or the app's release) is read as the site's own user in a sandboxed unit and unpacked as root into the new site, like `wp.clone` does today. | Nothing, except what the kind needs (below). |
| **Environment** | Every variable of the live site (`env.go`) is copied. | A variable marked **live-only** is not copied (the staging site gets no value for it), or gets a replacement you type. A variable whose value contains the live domain is shown in the plan, so you decide. |
| **Database** | One MariaDB or PostgreSQL database that you name is dumped and loaded into a **new** database with its own user and password. | The new connection details are written into the staging environment, never the live ones. |

Because only WordPress records which database a site uses (in `wp-config.php`), a generic site names its database when it is paired: `site.stage` takes `{"live": "...", "database": "name"}`. The panel checks that the database exists and that the site's environment or files are the only thing that mentions it; it never guesses.

## By kind

- **static**: files only. The copy is a new static site with its own domain.
- **php**: files, environment, database. PHP version, memory and isolation are copied. The page cache is off and a `noindex` header is added.
- **app** (Python, Node, Go): files (the current release), environment, database, and the **process definition** (command, arguments, port). The copy gets a **new port** and its own process, so both run side by side. Tasks (scheduled jobs) are copied **switched off**, so staging does not send the live emails or charge the live customers.

Everything that could reach the outside world as live is off or replaced in a copy: scheduled tasks stay off, outgoing mail is blocked (egress `smtp`), the copy is hidden from search engines (`X-Robots-Tag: noindex`, and `Disallow` for crawlers on a static site), and it is protected by a password by default, shown once when the copy is made.

## The pair, and the push

The pair is recorded the same way as for WordPress (`Site.StagingOf` on the staging site); removing either site forgets it. A push goes from the staging site to its live site and can carry **any combination of files, environment and database**:

- **Files**: the new tree is swapped in with two renames, after a backup of the live files, as in `wp.push`. For an app the release is swapped and the process restarted.
- **Environment**: only variables you tick are written to live. Variables that exist on live only are kept. The panel never pushes a variable marked live-only, and never one whose value is the staging database's connection.
- **Database**: the push **replaces** the live database with the staging one. Because the panel cannot know which tables are safe to overwrite, there are two modes:
  - **replace everything** (the staging data wins; for a site where staging is the source of truth), and
  - **schema only**: the staging structure is applied to live and the live rows stay (the common case for an app whose staging holds test data). It uses a dump of the staging schema compared with live, shown as a list of statements you confirm.
  Both modes take an encrypted backup of the live database first and roll back if the load fails.

The live site is in maintenance mode (a static `503` page served by the web server) from the first change to the last, and the whole push is **one job with one rollback**, the same as `wp.push`: any failure after the backup puts files, environment and database back.

## Apps: the same release is promoted, not copied

An app (Go, Node.js, Python) is already deployed as releases (`releases/<id>`, with `current` pointing at the live one, five kept). So a staging copy of an app is the **same release run as a second site** with its own domain, user, port and process, and a push of an app is a **promotion**: the release that was tested on staging becomes `current` on live (one symlink change and a restart). Nothing is rebuilt, so what runs on live is exactly what was tested. New code is deployed to staging with the ordinary deploy first. This replaces the file copy described above for apps.

## Rollback

- **Automatic**, if the push fails or the new process is not healthy: files, environment and database are put back from the backup taken at the start (no new data has arrived yet).
- **By hand, after a push** (Staging tab, "Undo the last push"), with a choice:
  1. **Code and environment only**: the symlink and the variables go back; the live database stays as it is. Fast, and no data is lost.
  2. **Code, environment and database**: the live database is restored from the backup taken before the push. Data written after the push is lost, and the dialog says how long ago that backup is. It needs a fresh authenticator code and typing the site's name. Only offered when the push replaced the database.
- The backup taken before a push is marked "pre-push" and kept for at least a few days, whatever the normal retention is, so it cannot be cleaned up before it is needed.
- A database rollback cannot merge old and new data. Migrations that old and new code can both run on (add a column first, remove it later) are the application's business; the panel only recommends them.

## Permissions and checks

- `site.stage` (the copy) and `site.push` (the push) are **Admin**, **Sensitive** (a fresh authenticator code), background jobs with their own timeouts, and appear in `permissionDocs`.
- Nothing from the live site runs in the panel or the agent: files are read in the sandboxed unit as the site's user, the database dump is piped as root through the local socket, and the environment is handled as data.
- Neither site may be isolated (incident), both must be of the same kind and runtime, and the database engine must match.
- A push is refused if the staging site's database is the live one (the copy checks this when the pair is recorded).

## What it adds

| New | Notes |
|---|---|
| Actions `site.stage`, `site.push`, `site.pairs`, `site.link` | `site.link` records a pair for copies made by hand. `wp.*` stay as they are and are used for WordPress, because WP-CLI handles serialised data and the address change that a generic copy cannot. |
| API | `POST /api/v1/sites/{live}/stage`, `POST /api/v1/sites/{staging}/push`, `GET /api/v1/stage/pairs`. |
| UI | A "Staging" tab on the site page (behind "More"): make a copy, see the pair, choose what to push, review the plan, type the live domain to confirm. |
| `josjis apply` | Not included: a staging copy is made on demand, not described in the file. |

## Not covered

- Data written on live after the copy is lost when the database is replaced; use schema only, or push files and environment only.
- An app whose database holds addresses of its own domain (links, absolute URLs) needs its own fix-up; the panel does not rewrite arbitrary data.
- The schema-only push only **adds** (tables, columns, indexes, keys and constraints); everything else it refuses, see below.
- Per-branch previews are built on top of this copy, see [artifact-deploy-design.md](artifact-deploy-design.md#as-built-per-branch-previews).

## Build order

1. `site.stage` for static and PHP (files, environment, no database) with the UI tab and tests. **Built.**
2. Environment handling (live-only variables, replacements) and the push of files and environment. **Built.**
3. Database copy and the **replace everything** push, with the backup and rollback. **Built** (MariaDB and PostgreSQL), with the manual undo.
4. App processes and ports (the promotion). **Built.**
5. **Schema only** push. **Built** (additive only, see below), unit-tested against fakes.

Each step is shippable on its own and is to be checked on a real server (a throwaway PHP site with MariaDB, and a Python app with PostgreSQL). That check has not been done.

## As built

Where the code makes a choice the text above left open, or differs from it:

**Who holds what.** The environment lives sealed in the panel's database; the agent only writes `shared/.env`. So the panel does the environment part and the agent the rest. For a copy the panel decrypts the live variables, drops those marked live-only (or substitutes the replacement the caller typed) and hands the agent the result (`site.stage`, `vars`); the agent writes the copy's `.env`, and its answer carries the final variables, which the panel seals and stores for the new site. For a push the panel sends the **complete** live environment as it should be after the push (live variables with the ticked staging ones over them) and the list of ticked names; the agent writes it, and after success the panel records the ticked ones. The live variables as they were are kept (sealed, in the panel's settings table) so an undo can put the panel's record back with the agent's file (the agent keeps the old file at `/var/lib/josjis-agent/stage-env/<live>.prev`, mode 0600).

**The pair.** Besides `Site.StagingOf`, the staging site's record holds `stage_db` (engine, live and staging database, the variables that hold the connection) and `stage_live_only` (names never pushed). The live site's record holds `last_push` (what the last push changed, the backups taken, where the old files are) and `maintenance`. `site.remove` clears all of them for the site that is removed and for every site that pointed at it. A site is never part of two roles: a live site cannot itself be a copy, and only static, PHP (not WordPress, which keeps `wp.*`) and app sites of the same kind and runtime can be paired. `site.link` records a pair made by hand, with the database pair and the connection variables.

**The database is named by the caller and so are the variables.** `site.stage` takes `database {engine, name}` (a database the panel created) and `db_vars` (any of `name`, `user`, `password`, `url`: the names of the environment variables that hold the live connection). Nothing is guessed: the copy's connection is written into exactly those variables (`url` is rewritten as `scheme://user:password@host/db?query`, keeping host, port and query), at least one must be named, and the copy is **refused** if another variable still mentions the live database name or holds the live password, or if the copied PHP files contain the live password (checked in the root-only tree before it is handed to the site). Those variables are the "database variables": a push never takes them, nor any value that mentions the staging database. A PHP site whose connection lives only in its files can be copied without a database, not with one.

**Live-only variables** can still have a value on the copy (the replacement) and stay live-only: a push never takes them back.

**The copy.** PHP: the live `public/` is read by `tar` as the live site's own user in the sandboxed unit (`siteTarArgv`), unpacked as root into `/var/www/.stage-<copy>` (root only), links stripped, checked for the live database password, then given to the copy's user and swapped in for the placeholder `public/`. Static and app: the whole release folder `current` points at is copied (by root's `tar`, the release folders are root's and the site cannot write there) into a new release of the copy, with a new id and the same record of where it came from, and `current` points at it. PHP version, memory, upload and time limits, `php.ini` choices, isolation and `allow_exec` are copied; the page cache and Redis cache are off; a network limit of `strict` or `off` is kept and anything else becomes `smtp`; a static site has none. An app gets the next free port after the live one and is started (a failure to start is reported, not rolled back). Tasks (PHP) and processes (PHP and app) are copied with new ids, **switched off**, and never started. A static copy gets a `robots.txt` that disallows everything; a push never copies `robots.txt` (the live one stays). Every copy sends `X-Robots-Tag: noindex, nofollow` (`SiteAccess.NoIndex`, kept when the Access tab saves) and gets the user `staging` with a random password unless `unprotected` is set; the agent returns the password in the task's answer and the panel moves it out of the result: **the administrator who started the task reads it once** (`GET /api/v1/jobs/{id}` shows `secret` on the first read of the finished task and never again, never in the event stream or to an operator). Anything that fails after the new site exists removes the site, its folders, its database, its tasks and processes.

**The push.** One job (55 minutes), under the same lock as backups and restores. Checks first (nothing changes until the backups exist): the recorded pair, same kind and runtime, neither isolated nor WordPress, the live site not already in maintenance mode, the database pair known to the panel, MariaDB databases holding **tables only**, free space. Then, in order: encrypted backups of the live files (a site backup) and, when the database is replaced, of the live database, both marked `pre-push` (below), and the push **refuses** if either cannot be made or marked; new files prepared beside the live ones; maintenance mode on (only when the database is replaced or PHP files are swapped); the live paths named in `keep` copied into the new PHP tree; the database emptied and filled from the staging one; the environment written; the swap; the finish; maintenance off. Any failure puts everything back in reverse: files (the old tree is renamed back; if that is impossible the files backup is restored), the release link, the environment file, the database (emptied and restored from the backup taken first) and maintenance mode. If the rollback itself fails the live site is left in maintenance mode and the error names the backups to restore.

- **PHP files**: the staging `public/` replaces the live one with two renames. `keep` (up to ten paths of `public/`, plain characters only) leaves chosen live paths in place: they are left out of the staging tar and the live ones are copied across. Staging's `.josjis-*` files are never copied.
- **Static and app**: the staging **release** is copied into a new live release (a new id, the same bytes) and `current` is switched with one symlink change, which is atomic, so no maintenance page is needed unless the database is replaced. An app is then restarted (and its enabled processes, which read the code when they start), and the push waits for the service to be `active` and the port to answer HTTP with anything below 500 (a throwaway unit as an unprivileged user runs `curl` to the loopback port; up to eight tries, two seconds apart); otherwise the push is rolled back and the old release started again.
- **Database, replace everything**: MariaDB: every table is dropped, then a `mariadb-dump --single-transaction --quick --skip-triggers` of the staging database is loaded, signed in as a throwaway MariaDB user with rights on the live database only (never root). PostgreSQL: everything the live role owns is dropped (`DROP OWNED BY`), then a `pg_dump --no-owner --no-acl` of the staging database is loaded in one transaction by `psql` running as a dynamic unprivileged user, signed in as a throwaway role that is only a member of the live role, whose first statement is `SET ROLE <live role>`, so everything belongs to the live role and nothing in the dump can become the superuser. Both go through the SQL guard (`internal/actions/sqlguard.go`). A MariaDB database with a view, trigger or routine is refused for both the copy and the push: those objects carry the database user that made them. PostgreSQL extensions that need a superuser fail the load (and are rolled back).

**Backups marked pre-push.** The files and database backups of a push are listed in `/var/backups/josjis/.pre-push.json` (name to expiry, 7 days). `prune` never removes a marked backup before its time and does not count it against the normal retention; `backup.list` shows `pre_push`. After the week the mark is dropped and the backup is an ordinary one. An administrator can still delete one by hand.

**Undo** (`site.push.undo`, `POST /api/v1/sites/{live}/push/undo`). Fresh code. Code and environment: the previous PHP tree (kept after a successful push at `/var/www/.push-prev-<live>`, taken from the site's user, root's) is renamed back and handed to the live user, and the tree that was live after the push is kept at `/var/www/.push-undone-<live>-<time>` (only the newest is kept); if the kept tree is gone the files backup is restored. Static and app: `current` points at the previous release again (refused if the site was deployed after the push, or the release was pruned) and an app is restarted and checked. The environment file is put back from the kept copy, and the panel's record from its snapshot. **With the database** (only when the push replaced it or changed its structure): also needs the typed live domain (`confirm`); first a backup of what is on the live database now (marked pre-push), then the live database is emptied and restored from the backup taken before the push. The UI says how old that backup is.

**The journal, and a push left half done.** Before its first change on the live site the push records itself on the live site's `last_push` as unfinished (`in_progress`, with the backups it took and the previous finished push under `previous`), and before each further change it writes down what it is about to touch: the new PHP tree (`new_dir`), where the live tree goes (`old_dir`, `swapped`), the new release (`new_rel`, `link_flipped`), `maint_on`, `db_touched`, `env_written` (the old environment is kept in `/var/lib/josjis-agent/stage-env/<live>.journal` until the push finishes, so the copy kept by the last finished push is not overwritten), `restart_tried` and, once every step succeeded, `finishing`. A clean rollback makes the previous finished push the last push again. A push that dies with the agent (a power cut), or whose own rollback fails, leaves the journal and possibly the 503 page: the next push is refused; "Undo the last push" puts back exactly what the journal names (files from the set-aside tree or the backup, the release link, the environment, the database from the pre-push backup), restarts an app, and switches maintenance off only when all of that worked. When the database was touched it may be half loaded, so the undo requires the database option and the typed domain; without it the undo is refused and maintenance stays on. An undo never reaches back to an older push while a newer one is unfinished. If the push had reached `finishing` (its set-aside tree may already have replaced the older push's kept tree), the older push cannot be undone afterwards and the undo says so. Removing the staging copy keeps the live site's last push and journal.

**Routes.** `POST /api/v1/sites/{live}/stage`, `POST /api/v1/sites/{staging}/push`, `POST /api/v1/sites/{live}/push/undo`, `POST /api/v1/sites/{staging}/stage/link`, `GET /api/v1/stage/pairs`, `GET /api/v1/sites/{domain}/stage/plan` (what the Staging tab shows: variable names and states, never values) and `GET /api/v1/sites/{staging}/push/schema` (the schema-only plan). All but the three GETs are admin with a fresh code; the pairs list is for operators; the two plans are for administrators.

**Not built or not done.**

- No switch turns `noindex` off on a copy that is later unlinked (the Access tab keeps it; remove the site or edit the agent's record).
- The tab shows for every PHP site, including WordPress ones, which are refused with a pointer to the WordPress tab.
- A copy does not take the live site's aliases, redirects, filter rules, security headers or IP rules (only the password and `noindex`); an app's `data/` folder is not copied.
- Not run on a real server: apps (Go, Node.js, Python), the maintenance page on all three web servers and the app health check. Static sites, PHP with MariaDB and PostgreSQL (`DROP OWNED BY`, `SET ROLE`, a `--clean` restore, the sandboxed `tar`) did run.

## Schema only, as built (step 5)

**The rule: it only adds.** A schema-only push compares the structure of the staging database with the live one and applies the differences that **add** something: new tables (created empty), new columns on existing tables, new indexes, keys and constraints. It never drops, renames or changes anything, so no live row is removed or rewritten by the push itself. Any other difference makes the whole push **refused** before anything changes, with a list of what differs; the way forward is to make the change on live by hand (or with the application's own migrations), or to use replace everything.

Refused (each is named in the plan):

- a table, column, index, key or constraint that is on live only (staging dropped or renamed it);
- a column, index, key or constraint that exists on both with a different definition (a type, length, nullability, default or collation change; a changed index);
- MariaDB: different table options (engine, character set, row format, comment; `AUTO_INCREMENT` is ignored); a view, trigger, routine or sequence in either database (as for every push);
- PostgreSQL: any difference in schemas, views, materialized views, standalone sequences, functions and procedures (by body), enum, domain and range types, triggers or extensions; partitioned tables; a new column that needs its own sequence, an identity or a generated value; a new `NOT NULL` column without a default on an existing table (PostgreSQL refuses it on a table that has rows; it would work only on an empty one, which the plan does not count on). MariaDB fills such a column with the type's implicit default, so it is not refused there;
- any definition that holds a `;` or a line break (the statements are built from the catalog, so each one must stay one statement);
- names that are not plain words (`A-Z a-z 0-9 _`), and a plan of more than 500 changes.

Not compared: comments, grants, row-level security policies, statistics, storage parameters, the order of columns (MariaDB adds a column `AFTER` its staging neighbour; PostgreSQL adds it at the end).

**How the statements are made.** Nothing is typed by the caller; the statements come from the two databases, read as root (MariaDB) or the `postgres` user (PostgreSQL) in the same sandboxed units as the dumps:

- MariaDB: `mariadb-dump --no-data --compact --skip-triggers` of both databases. Each `CREATE TABLE` is cut into its column, key and option lines (the server writes each on one line); a line of any other shape refuses the push. A new table is created from its staging `CREATE TABLE` (without `AUTO_INCREMENT=`), a new column with `ALTER TABLE ... ADD COLUMN <its line> AFTER ...`, a new key or constraint with `ALTER TABLE ... ADD <its line>`.
- PostgreSQL: one catalog query per database (`search_path` set to `pg_catalog`, so every name comes out schema-qualified), returned as JSON. New tables come from `pg_dump --schema-only --no-owner --no-acl --strict-names --table="schema"."table"` of the staging database (their sequences, defaults, keys and indexes with them); a new column is `ALTER TABLE ONLY ... ADD COLUMN "c" <format_type> [COLLATE] [DEFAULT <pg_get_expr>] [NOT NULL]`; new indexes use `pg_get_indexdef`, new constraints `ADD CONSTRAINT "k" <pg_get_constraintdef>`.

Order: new columns, then new tables (MariaDB with foreign key checks off only for the `CREATE TABLE` statements), then new indexes, keys and constraints.

**Confirming what runs.** `site.push.plan` (read only, administrator, `GET /api/v1/sites/{staging}/push/schema`) returns the list of changes, the refusals, the full SQL and a token (the SHA-256 of that SQL). The Staging tab shows them; a push with `database: "schema"` must carry that `schema_token`. The push builds the plan again after taking its locks and refuses if the token differs ("the schemas changed since the plan was shown"), so what runs is exactly what was shown.

**The load and the way back.** The SQL is loaded by the same hardened loader as every other load (`dbimport.go`: never a superuser, the database's own role or a throwaway user limited to it, the SQL guard in front). Everything else is the replace-everything push: the encrypted backup of the live database first, marked pre-push; maintenance mode while the structure changes; the journal marks `db_touched` before the load; any failure (an `ADD COLUMN ... NOT NULL` on a table with rows, a new unique key that the live rows break, a foreign key they do not meet) empties the live database and restores the backup (MariaDB DDL is not transactional; PostgreSQL's single transaction usually leaves nothing to restore, and the restore runs anyway). The error then carries the database's own reason, cut down by `dbErrorText`: the first `ERROR` line of the client's standard error only (never `DETAIL`, `LINE` or `CONTEXT`, which quote rows and statements), without psql's file and line prefix, the load's password taken out, any quoted text that is not a plain name replaced by `...`, printable ASCII, at most 160 characters. Other loads (replace everything, restores) keep the general message, since their statements carry rows. `last_push.db_mode` is `schema`; "Undo the last push" with the database restores the backup taken before the push, exactly as for replace everything: rows written on live since the push are lost, which the dialog says.

**Trust.** The statements carry text from the staging database (definitions, defaults, index expressions). That is the same trust as replace everything (staging is trusted by live), with the guard and the restricted session as the walls; the `;` and line-break rule and the one-statement-per-change construction keep a definition from carrying a second statement into a push whose promise is to keep live data.
