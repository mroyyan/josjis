# Sites as a file: `josjis export` and `josjis apply`

One JSON file (`josjis.json`) describes the websites of a server and the settings that belong to them. `josjis export` writes it from a running panel; `josjis apply` shows what a file would change and, when told to, makes the changes. Keep the file in Git, review it, apply it to a fresh server.

It adds no new API routes and no new power. Both commands use the panel API the same way `josjis api` does ([cli.md](cli.md)), with the sign-in you already have, one call at a time.

```sh
josjis export                       # writes josjis.json (refuses to overwrite; --overwrite replaces)
josjis export --out -               # prints it
josjis apply                        # DRY RUN: prints the plan, changes nothing
josjis apply --dry-run=false        # makes the changes, stops at the first error
josjis apply --prune --dry-run=false --yes   # also deletes what the file's "managed" list owns
```

## What is in the file

* **Sites**: domain, kind (`static`, `php`, `proxy`, `app`, `balance`), port, runtime and entry, upstreams, load-balancing settings, PHP version, memory, upload size and time limit, isolation, egress, aliases and redirects, the app preset, the page cache and its TTL.
* **Access policy**: HTTP basic authentication with user **names only**, address allow/deny lists, rate limit, scanner blocking, security headers, canonical host and hotlink protection.
* **Scheduled tasks** and **long-running processes** of each site, matched by name.
* **Backup schedule**: on or off and the time.
* `managed`: the sites, tasks and processes the export wrote (see Pruning).

Not in the file, because the panel API has nothing to read or write them yet, or because they are secrets: SFTP accounts and WAF filter groups (not in the API in this version), `php.ini` values, certificates and their keys, environment variable values, database passwords, deploy keys, webhook secrets, backup storage settings and keys, API tokens, users. An exported file never contains a password, a password hash, a key or a token, and `apply` refuses a file that has a field for one: unknown fields are an error.

Example:

```json
{
  "josjis_iac": 1,
  "notice": "Exported by josjis. Secrets are NOT included ...",
  "managed": {"sites": ["example.com"], "tasks": ["example.com/nightly"], "processes": []},
  "sites": [
    {
      "domain": "example.com", "kind": "php", "php_version": "8.3", "php_memory": 256,
      "aliases": ["www.example.com"], "preset": "wordpress", "page_cache": true, "cache_ttl": 600,
      "access": {"auth": {"users": [{"name": "staging"}]}, "hsts": "1y"},
      "tasks": [{"name": "nightly", "kind": "php", "script": "cron.php", "schedule": {"every": "daily", "hour": 3}, "enabled": true}]
    }
  ],
  "backups": {"schedule": {"enabled": true, "time": "03:00"}}
}
```

A site you do not list is not touched (see Pruning).

## Absent key or empty value

For a site that already exists, **a key that is not in the file is not touched**, and **an explicit empty value means "set it to none"**. This applies to `port`, `runtime`, `entry`, `upstreams`, `lb`, `health_path`, `weights`, `isolation`, `allow_exec`, `egress`, `php_version`, `php_memory`, `php_upload`, `php_time`, `aliases`, `redirects`, `preset`, `page_cache`, `cache_ttl`, `access`, `tasks` and `processes`. Only `domain` and `kind` are required. `null` is refused: it is neither of the two.

```json
{"domain": "example.com", "kind": "php"}                       // changes nothing else on the server
{"domain": "example.com", "kind": "php", "aliases": []}        // removes the aliases, leaves access, tasks, ... alone
{"domain": "example.com", "kind": "php", "access": {}}         // removes the password, address rules and limits (needs --yes)
{"domain": "example.com", "kind": "php", "tasks": []}          // no tasks; deleting the existing ones still needs --prune and the managed list
```

Inside a key that is present, the value is the whole truth: `"access": {"hsts": "1y"}` also clears the users, address rules and limit. For a site that does not exist yet, a missing key simply means the default. `josjis export` writes every key of every site, so an exported file keeps meaning "make the server look like this" and applying it straight back says "Nothing to do"; files exported by older versions (they have all keys too) work unchanged.

When a file leaves out a key that the server has set (for example a hand-written minimal file for a site with a password), the plan says so with a line such as `= untouched example.com: access, tasks`. Nothing is printed for a key that the server has not set.

## The plan

`apply` reads the server with `GET` calls, compares, and prints one line per change:

```
+ create-site shop.example.com
~ update-options example.com
      php_memory: 128 -> 256
~ set-hosts example.com
      aliases: www.example.com -> www.example.com,m.example.com
! update-access example.com
      auth.users: (none) -> carol
      owner: password users carol are new and passwords are never read from a file; add them in the panel ...
= keep site old.example.com (on the server, not in the file; ...)

Dry run: 3 change(s) would be made, 1 need the owner in the panel. Nothing was changed.
```

`+` creates, `~` updates, `-` deletes, `!` is a step only the owner can do, `=` is left alone. The plan never prints request bodies.

## Safety rules

* **Dry run is the default.** Nothing is changed unless you pass `--dry-run=false`. A dry run makes only `GET` calls.
* **Removing protection needs `--yes`.** An `"access"` that is written but empty or smaller than the live policy would remove a password, address rules or a rate limit. The plan marks those steps and `apply --dry-run=false` refuses to go on without `--yes`. A site whose file has no `access` key keeps its policy.
* **A create shows everything it does.** The plan lists the port, upstreams (an upstream on this server itself or a private network is marked `(!)`), and for a new task or process its script, arguments, schedule and memory.
* **The exported file is private** (mode 0600). Arguments of tasks and processes are copied as typed, so keep secrets out of them.
* **Never deletes unless `--prune`**, and `--prune` needs `--yes` as well. Prune deletes only things that are named in the file's `managed` list **and** are missing from `sites` (or from that site's `tasks` and `processes`). Things on the server that were never in `managed` are listed as kept, never deleted. Without a `managed` list `--prune` is refused. To retire a site: remove it from `sites` and leave it in `managed`. Deleting a site removes it from the web server and the panel; take a backup first.
* **Same permissions as the sign-in.** Every call goes through the normal API, so the role, the audit log and the rate limits all apply. Calls run one at a time and **the first error stops the run**; the steps after it are reported as `not run`. There is no rollback: run `apply` again after fixing the cause, it only does what is still different.
* **Fresh 2FA stays human.** Almost every change here (creating a site, options, hosts, access, tasks, processes) needs an administrator with a recently confirmed authenticator code. With a **session** (`josjis login`) the client asks for the code at the terminal, as it does for any command. With an **API token** (`JOSJIS_TOKEN`) nothing is attempted: a token is never more than an operator and cannot confirm a code, so every change is listed as `owner` and left for the panel or for a run after `josjis login`. Tokens are fine for `export` and for dry runs.
* **Passwords are not in files.** New users of a password-protected site are a step for the owner: add them in the panel, then apply again for the rest. A change to the kind, port, runtime, entry or upstreams of an existing site is also an owner step (the API cannot change them).
* **Strict input.** The file is limited to 1 MB and must be one JSON document. Unknown fields, bad domains, scripts or arguments with anything but plain path characters, out-of-range numbers and duplicate names are refused before the panel is contacted. Nothing from the file is run in a shell: values only become fields of API requests, which the agent validates again.
* **No secrets in output**, and error text from the panel is shortened and stripped of control characters.

## Tokens and scopes

`export` and `apply --dry-run` read `/sites`, `/sites/{domain}/tasks`, `/sites/{domain}/processes` and `/backups/schedule`, which a token with `sites:read` and `backups:read` can reach. A token without `backups:read` makes the export fail at the schedule; use a session or add the scope.

## Manual test

1. `josjis export --out josjis.json` and read the file: no hashes, no passwords, a `notice`, a `managed` list.
2. `josjis apply`: "Nothing to do".
3. Edit `php_memory` of a site, `josjis apply` (dry run, shows the change), then `josjis login` and `josjis apply --dry-run=false` (asks for the authenticator code).
4. Remove a site from `sites` only: `apply` lists it as `keep`; with `--prune --dry-run=false --yes` it is deleted.
