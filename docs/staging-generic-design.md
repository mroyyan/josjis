# Staging for every kind of site (design, not built)

Today staging exists only for WordPress ([staging-design.md](staging-design.md)): `wp.clone` makes the copy and `wp.push` puts it back, using WP-CLI and WordPress's tables. This document extends the same idea to **static, PHP, and app sites**: a staging copy of the **files, the environment and the database**, and a push of any of the three back to live.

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
- PostgreSQL schema comparison covers tables, columns, indexes and constraints, not extensions or roles.
- Per-branch previews are a separate item in the [roadmap](roadmap.md).

## Build order

1. `site.stage` for static and PHP (files, environment, no database) with the UI tab and tests.
2. Environment handling (live-only variables, replacements) and the push of files and environment.
3. Database copy and the **replace everything** push, with the backup and rollback.
4. App processes and ports.
5. **Schema only** push.

Each step is shippable on its own and is checked on a real server (a throwaway PHP site with MariaDB, and a Python app with PostgreSQL).
