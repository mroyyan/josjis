# Processes, Python apps, one-click apps and scheduled scans

## Processes (workers and queues)

A PHP site or an app can keep up to ten long-running processes, on its Processes tab (`/sites/{domain}/processes`). A process is:

- for a PHP site, a `.php` file of the site run with the site's PHP version;
- for a Node.js app, a `.js`, `.mjs` or `.cjs` file of the current release run with Node.js;
- for a Python app, a `.py` file of the current release run with `python3`;
- for a Go app, the app itself (`current/app`) with other arguments;

plus up to five plain-word arguments, a memory limit (64 MB to 1 GB) and whether it runs (and starts at boot). The script path may use letters, digits and `. _ - /` only, because it becomes a word of a systemd unit; arguments use the same characters as scheduled tasks.

Each process is a systemd service `josjis-proc-<id>` that runs as the site's own user with the sandbox of the site's scheduled tasks (PHP) or of its app service (apps): no privileges, a read-only system, only the site's own folder visible under `/var/www`, the panel's and agent's data hidden. It restarts five seconds after a failure (at most ten times in five minutes), and `SocketBindDeny=any` stops it from listening on any network address: a worker connects out, it never serves. The site's outgoing-network policy applies, because it is keyed on the user.

Start, stop and restart are on the page, with the state, how long it has run, how many times systemd restarted it, and the last lines of its journal. When the site is isolated or its PHP is removed, its processes are stopped and switched off (start them again once the site is back). When the site's PHP version changes, they are rewritten and restarted on the new version. When the site is removed, they go with it.

## Python apps

A new app runtime next to Go and Node.js. The site's entry is `module:callable` (for example `app.wsgi:application`, which is `app/wsgi.py` or `app/wsgi/__init__.py` and the name `application`), and the service runs the distribution's Gunicorn: `python3 -m gunicorn --bind 127.0.0.1:<port> --workers 2 --timeout 60 <entry>` from the current release, in the same sandbox as Go and Node.js apps (`MemoryDenyWriteExecute=yes`). Install **Python** from Components first (Debian/Ubuntu packages `python3` and `gunicorn`).

Dependencies: only what the distribution packages (`python3-flask`, `python3-django`, ... installed by an administrator outside the panel). Josjis does not create a virtualenv or run `pip install -r requirements.txt` during a deploy: that downloads and runs code from PyPI as part of every deploy, which the deploy sandbox is not designed for. A deploy checks that the entry module exists in the release.

## One-click apps

**Joomla 6.2.2**, into an empty PHP site on PHP 8.3 or newer (site Overview, "Install Joomla"). The release is `Joomla_6.2.2-Stable-Full_Package.tar.gz` from Joomla's GitHub releases; Joomla publishes its SHA-256 there, the download was checked against it, and its SHA-512 is in the program. The install:

1. downloads it in a sandbox without privileges (https only, also on redirects) and checks the SHA-512 while reading it back;
2. unpacks it with no network, removes links, and moves it to a staging folder beside the public one, which the web server does not serve;
3. creates a database and a user with a random password;
4. runs Joomla's own command-line installer (`installation/joomla.php install`) as the site's user in its sandbox, with the admin account chosen in the panel; the admin and database passwords are its answers on standard input, never on a command line;
5. removes the `installation` folder (Joomla does too), points the configuration at the public folder, makes `configuration.php` readable by the site only, and only then swaps the staging folder in.

So the web installer is never reachable and the first visitor cannot claim the site. Any failure removes the staged files and the database; the placeholder page stays.

**Not shipped:**

- **Nextcloud** (35.0.3 checked: `nextcloud-35.0.3.tar.bz2`, SHA-512 `d2dd90ba…82ae9f` matched the published `.sha512`). Its `occ maintenance:install` can take the passwords on standard input the same way, but Nextcloud needs web server rules Josjis does not write yet: `remote.php`/WebDAV and `.well-known` routes, and on Nginx blocking direct access to `lib/`, `3rdparty/` and `config/`. Without the per-app rewrite presets on the roadmap (section B) it would install but its sync clients would not work on Nginx. The archive is also bzip2, which needs the `bzip2` program.
- **Drupal** (11.4.x): its installer cannot set the admin account without Drush (installed with Composer), so the site would wait for the first visitor to claim it.
- A read-only code mode for Joomla: the WordPress one keeps `wp-content/uploads` writable and is not right for Joomla's folders.

## Scheduled malware scans

On a site's Protection page: on or off, ClamAV or the built-in scanner, daily or weekly, and the time. The schedule and the last result (time, scanner, how many suspicious files, the first twenty, or the error) are kept in the panel's settings. The panel runs due scans one at a time, as the `scheduler` user with the operator role, through the agent's `site.scan` (so ClamAV runs in its sandbox with no network and a 2 GB memory cap, and the memory guard stays: under about 1.2 GB free the agent refuses ClamAV). Without ClamAV, or with too little free memory, the built-in scanner runs instead and the result says so. A scan that is due runs within six hours of its time, so a restart of the panel does not skip it. When something is found the webhook gets `scan.found`; when the scan fails, `scan.failed`. Schedules are for the sites of the server the panel runs on.
