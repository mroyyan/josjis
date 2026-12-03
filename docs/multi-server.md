# Several servers, one panel

One panel can manage other servers, and a site can share its traffic between servers. Both are off until you set them up.

## Managing another server

The root agent never listens on the network. A small **relay** does, as the unprivileged `josjis` user, and only for panels you authorize. The relay hands each request to the local agent over its usual unix socket, so the agent's checks (strict parameters, the closed list of actions, its audit log, and the role and second-factor time the panel states) run on that server exactly as for a local panel. The role and the second-factor time are the panel's word: an authorized panel that is compromised is an administrator with a fresh code on every server it is authorized on.

Trust is by pinning, like SSH host keys: each side stores the other's certificate fingerprint. There is no certificate authority.

On the **other server** (call it `web2`), after installing Josjis and starting its agent:

```sh
sudo -u josjis josjis relay-info                       # shows its fingerprint
sudo systemctl edit josjis-relay   # set the private address, see below
sudo systemctl enable --now josjis-relay
```

In the editor that `systemctl edit` opens, put the address this server shares with the others (use a drop-in, not the unit file: `josjis setup` and updates rewrite the unit file):

```
[Service]
ExecStart=
ExecStart=/usr/local/bin/josjis relay --listen 10.0.0.3:7443 --data /var/lib/josjis-relay --agent-socket /run/josjis/agent.sock
```

In the **panel**, open **Remote servers** in the side menu (the server name at the top right switches between the servers you manage). Copy "This panel's fingerprint", then on `web2`:

```sh
sudo -u josjis josjis relay-authorize <panel fingerprint> main-panel
```

Back in the panel, add the server with its name, address and the fingerprint from `relay-info`, and confirm with a code. The panel connects first; nothing is saved unless the pinned certificate matches and this panel is authorized there. **Manage** switches every page to that server.

Revoke a panel by deleting its line in `/var/lib/josjis-relay/authorized`; it takes effect at once. The relay only listens on private addresses (loopback, private ranges, Tailscale, WireGuard) unless you pass `--allow-public`.

Tried between two Debian 13 servers on one private network (2026-12-03): the relay on the private address through a drop-in, the panel added the server only with the right fingerprint (a wrong one was refused and nothing was saved), pages and actions ran on the other server, and emptying `authorized` made the very next call fail ("the agent is not reachable"; the relay's journal logs each refused handshake) until the line was put back.

What the other server's audit log shows: an action from a managed panel is recorded by that server's agent like a local one (the user, the action, the target and the browser's address as the panel saw it). It does not say that it came through the relay or from which panel; the relay logs only refused connections.

### What this trusts

The relay passes the panel's claims about the signed-in user and role to the agent, just as the local socket does. So a panel you authorize has full control of that server, and a compromised panel is a compromised fleet. Authorize only panels you run, keep the relay on a private network, and keep the servers' clocks in sync (sensitive actions require a second-factor confirmation within 5 minutes).

### Limits today

* Updates, backups and every other action run on the server you have selected.
* The relay is a transport only. Copying a site to another server is a separate action (see above); to keep a site's files in step afterwards, use **site file sync** below.
* API tokens belong to the panel, not to a server.

## Sharing traffic between servers

Add a site of kind **Balance servers**: give it two to eight `address:port` upstreams and choose how to share:

| Mode | What happens |
|---|---|
| Round robin | Requests take turns. |
| Least busy | The server with the fewest active requests gets the next one. |
| Failover | The first server gets everything; the others only take over when it is down. |

Give a server a bigger share by writing a number after its address (`10.0.0.2:3000 3`; 1 to 100, default 1). Weights work with Nginx and Apache and with round robin or least busy; Caddy shares evenly, so a site with weights is refused while Caddy is the web server.

Caddy checks each server every 10 seconds (`/` by default) and stops using one that fails twice; Nginx and Apache stop using a server after failed attempts and retry it later. A request that hits a dead server is retried on another, and a server that comes back is used again within about a minute.

Things you must provide:

* The backends must be reachable from the server that runs the web server, usually over a private network. An app that listens on `127.0.0.1` is not reachable from another machine; make it listen on its private address, and open that port to the entry server in the firewall.
* The same app and data on every server. Josjis can keep a site's files in step ([site file sync](#keeping-a-sites-files-in-sync-one-way)) and a PostgreSQL database ([replication.md](replication.md)), but it does not make either writable in two places. Stateless apps and sites that use one shared database are the good fit.

## Keeping the entry server reachable (floating address)

A balanced site is only as available as the server that runs the web server. To remove that single point, two servers share one **floating address** with Keepalived (VRRP): the primary holds the address, and when its web server stops the secondary takes it over within about ten seconds; when the primary recovers it takes the address back.

1. Install Keepalived from Components on both servers, and run the same web server on both with the same site.
2. On the Remote servers page, in each server's view (use **Manage** to switch), turn on the floating address with the same address (for example `10.0.0.100/24`), router id and shared secret; one server as primary, the other as secondary. The Generate button makes a secret.
3. Point DNS at the floating address.

Tried on two Debian 13 servers on one network: the primary held the address, stopped nginx moved it to the secondary (requests answered by the other server), restarting nginx moved it back, and turning it off released it. The panel configured the second server through its relay.

Limits: both servers must be on one network segment that carries VRRP (many cloud providers do not allow it; use their floating IP feature instead), the address is IPv4, the VRRP password is Keepalived's own 8-character one (so keep the segment private), and the health check only asks whether the web server process runs, not whether sites answer.

## Copying a site to another server

On the Remote servers page, **Copy a site** moves a PHP or static site from one server to another. The source packs the site's folder (and, for a WordPress site made by Josjis, its MariaDB database) into a temporary file; the panel carries it between the two agents in 192 KB pieces; the target checks a SHA-256 of each part, creates the site from scratch, unpacks the files (links are removed, as in a restore), creates the database with a **new** password and fixes `wp-config.php` to use it. The packs are deleted on both sides, also after a failure.

* It never replaces a site that exists on the target, and it leaves the original untouched. Point DNS at the new server yourself when you are ready.
* The target needs the same components (web server, PHP, and MariaDB for WordPress). Large sites work but are slow: each part is limited to 1 GiB compressed.
* The pack is not encrypted on disk while it exists (it is a root-only file, removed afterwards), and it travels over the mutual-TLS link. Both agents ask for a fresh second factor to pack and to import, so the whole copy should finish within five minutes of confirming.
* Only WordPress sites that Josjis installed (database name chosen by Josjis) are moved with their database; others are refused so nothing is half moved.

Tried between two Debian 13 servers: a WordPress site with a post-install upload arrived intact and served the same page, its database had its own password, a second copy was refused, and no pack was left behind.

### What this does not do

It copies once. For files that follow the original, see the next section; for a database, [replication.md](replication.md).

## Keeping a site's files in sync (one way)

A PHP, static or app site can be pushed to a managed server on a schedule or by hand, so a second server holds a recent, checked copy of its files. It is one way: this server is the source, the other keeps a read-only copy. Nothing written there is ever sent back.

On the site's **Overview** page, under *Copy to another server*, choose the server, how often (every hour, 6, 12 or 24 hours) and whether to include uploads (`public/wp-content/uploads` and `public/uploads`; off by default because they can be large), save, and press *Copy now* to try it. Saving and *Copy now* ask for your authenticator code, because they send a site's files to another machine. From the command line:

```sh
josjis sync set blog.example.com --to db2 --every 6 [--uploads]
josjis sync run blog.example.com
josjis sync blog.example.com          # plan, last run, what the other server holds
josjis sync drop blog.example.com --yes   # delete the other server's copy
```

How it works, and why it is safe to leave running:

* **Read as the site.** The files are packed by the same code as a backup: for a PHP or app site the tar is made by the site's own user in a sandboxed unit that sees only that folder, read only. Root never walks a tree the site can rearrange. The panel checks every member and hashes every file on the way.
* **Carried by the panel**, in 192 KB pieces over the same authenticated relay as a site copy; the target checks a SHA-256 of the whole pack first.
* **Unpacked by the target with its own code.** Absolute names, `..`, names over 4096 bytes and the same file twice are refused (the whole pack is refused, nothing is written); links, devices and pipes are not created; there are limits of 200,000 files and 8 GiB unpacked (and 1 GiB compressed); every write goes through `os.Root`, so nothing can land outside the release folder, whatever the archive says. The target also checks the free disk space first.
* **Only sites the target accepted.** The target takes copies only of domains an administrator accepted there (`sitesync.accept`, a fresh code; the panel must call it when a sync is set up) or that already have a copy there; deleting the copy stops accepting. Each side keeps at most six packs waiting, sweeps packs nobody wrote for a day, keeps 1 GiB free on every write, and stops making a pack at 1 GiB.
* **A versioned, read-only copy.** Each sync becomes a new release under `/var/lib/josjis-agent/sitesync/<site>/releases/<time>`, owned by root in a folder only root can enter. The site's own user, if the target even has one, cannot write it, and the web server does not serve it. A `current` link moves to the new release only after verification; the newest three releases are kept.
* **Verified.** The source computes a digest over every file's path and SHA-256. After unpacking, the target hashes what is on disk and compares. A release that does not match is deleted and the copy stays as it was; the result says *Verified* only when it matched.
* **Audited.** Each setting change, run and deletion is in the audit log (`sitesync.schedule`, `sitesync.run`, `sitesync.drop`). Scheduled runs happen as `scheduler` with the operator role and are not audit entries per run; the last result and a `sync.failed` or `sync.recovered` alert (one per streak) are kept instead.

Using the copy after a loss is a manual step, as root on the target, because the copy sits in a folder only root can enter (the panel's file manager works inside sites and cannot reach it). Create the site on the target from the panel, then copy the files in and give them to the site's user. For a PHP site:

```sh
D=/var/www/blog.example.com
sudo cp -a /var/lib/josjis-agent/sitesync/blog.example.com/current/public/. $D/public/
sudo chown -R $(stat -c %U $D):www-data $D/public
sudo find $D/public -type d -exec chmod 750 {} + ; sudo find $D/public -type f -exec chmod 640 {} +
```

Then change DNS. The copy is not served by itself. For a static or app site the copy holds the site's whole folder, every kept release side by side, but not the `current` link that chose one; each release in the list says which one the site served ("the site served releases/…", `live` in `josjis sync` and the API), so copy that release's files.

Limits: only the sites of the server the panel runs on can be pushed from; databases are not part of it (a WordPress database needs its own replication or the backup); symbolic and hard links inside the site are not copied (the run says how many were skipped); the schedule is "every N hours" from the last attempt, a failed run is retried after 30 minutes; one sync runs at a time per panel; the target needs disk space for three releases. Older releases are not checked again after they were verified: a change made to them on the target is not noticed (the next sync is a fresh, verified release and does not reuse them).

Tried between two Debian 13 servers (2026-12-03): a static site and a PHP site with an uploads folder and one link. Saving the plan asked the target to accept the site; the scheduler made the first copy within half a minute (as `scheduler`, without a code); every file's SHA-256 on the target matched the source; a byte changed in the target's copy plus a change at the source gave a new, verified release with the source's content; five runs kept three releases; the link was counted as skipped; no pack was left on either side; and the PHP copy, restored by hand as above into a new site on the target, was served. Not tried there: a pack of hundreds of megabytes and a full disk on the target.
