# Public mode (opt-in)

By default the panel is **private**: it listens on `127.0.0.1` only, on a random port, and you reach it through an SSH tunnel or a private network (WireGuard or Tailscale, see [private-access.md](private-access.md)). That is the safest way and it stays the default. Only one way is on at a time: `sudo josjis access wireguard enable` (or `tailscale`, or `ssh`) switches the public mode off cleanly, and `sudo josjis public enable` switches a private network off.

Public mode is the official, supported way to open the panel to the internet when you really want that: **the server's public IP address**, HTTPS with a free Let's Encrypt certificate for that address, on the panel's own port. A domain name can be added later. It is off until you turn it on, and one command turns it off again.

## What it exposes

* The panel's **sign-in page and API**, to everyone on the internet, at `https://SERVER-IP:PORT`. `PORT` is the random port the install chose (it is in `/etc/josjis/panel.env`). The panel is HTTPS only on that port; plain http is not served.
* Behind the login is the control of the server: sites, databases, files, the firewall, backups. A weak login is the whole risk.
* Nothing else changes. No other port is opened by Josjis, and no other service is touched. Port 80 is used only for a few seconds, to prove to Let's Encrypt that the address is yours: by a tiny listener of Josjis if nothing uses port 80, or, next to nginx, Apache or Caddy, through a temporary block in that web server (see "When a web server already uses port 80").

What protects it: every account needs a password **and** an authenticator code (two-factor is mandatory, there is no way to turn it off), passkeys are supported, failures are limited and locked per account and source address, the panel caps its connections, and the certificate is reloaded without a restart. The details, and what is still your job, are in [security](security.md#public-exposure-of-the-panel-review-of-2026-12-04) and the [threat model](threat-model.md#public-exposure).

## Prerequisites

1. **An administrator already exists.** Run `sudo -u josjis josjis init-admin --data /var/lib/josjis` first. The panel has no web page that creates the first account, so a public panel without an account would simply be unusable; the command refuses to go on without one (during `setup --access public` the services are not running yet, so it goes on and tells you to create the administrator before the first start).
2. **Port 80 is open from the internet** while the certificate is obtained and at each renewal. It may be free, or used by nginx, Apache or Caddy (see "When a web server already uses port 80"). If something else listens there, the command stops and says what; it never stops or changes other services. If this server's host firewall (the Josjis Firewall page) is on, it must allow tcp 80.
3. **The cloud firewall** (Lightsail firewall, EC2 security group, or similar) must allow **tcp 80 and the panel port**. That firewall is not part of the server and Josjis cannot change it.
4. A public IPv4 (or IPv6) address on the server. A cloud server often has only a private address on its network interface; Josjis finds the public one as described below and asks you to confirm it.

No certbot and no other software is needed: Josjis speaks the certificate protocol (ACME) itself.

## Step by step

New install, interactive: run `sudo sh install.sh`, choose **public address** in the menu, and answer the question about the address. Or in one line:

```sh
sudo sh install.sh --access public --ip 15.232.145.55 --email you@example.com
sudo -u josjis josjis init-admin --data /var/lib/josjis
sudo systemctl enable --now josjis-agent josjis-panel
```

Existing install (after `init-admin`):

```sh
sudo josjis public enable --ip 15.232.145.55 --email you@example.com
```

`josjis setup --access public [--ip A] [--email E]` does the same inside `setup` (`--public` is an alias; the installer passes it on for `install.sh --access public`). The options:

| Option | Meaning |
| --- | --- |
| `--ip ADDRESS` | The server's public address (alias `--public-ip`). Without it Josjis detects and asks (see below); with nobody to ask, it is required. Private and reserved addresses (10.x, 192.168.x, 127.x, 100.64.x, ...) are refused. |
| `--email ADDRESS` | Let's Encrypt sends expiry and problem mails there. Optional: without it you get no mails; renewal is still automatic. |
| `--allow-ip-lookup` | Let Josjis ask `checkip.amazonaws.com` for the address without asking you first (for unattended runs). |
| `--self-signed` | Use a self-signed certificate right away (see below). |
| `--fallback-self-signed` | If Let's Encrypt cannot be used, take a self-signed certificate without asking. |
| `--allow-stop-webserver` | Last resort when nginx, Apache or Caddy is on port 80 and the temporary block cannot be used: allow stopping it for the seconds of the check, now and at every renewal. Recorded in `/etc/josjis/public.json`. The sites it serves are down for that time. |
| `--domain NAME` | Operators only, on `public enable`: publish at a name instead of the address (see below). |
| `--skip-dns-check` | With `--domain`: do not check that the name points here. Loud warning. |

### How the address is found

Josjis never guesses silently. In this order, and it always shows what it found and lets you correct it:

1. the address you gave with `--ip`;
2. the cloud provider's metadata service (`169.254.169.254`, the token method IMDSv2, 2 second timeout): this works on AWS EC2 and Lightsail, where the network card only has the private address;
3. an address on the server's own network interface;
4. only if you answer **yes** to the question, one HTTPS request to `checkip.amazonaws.com`, which sees nothing but the address the request comes from. Without a person to ask, this happens only with `--allow-ip-lookup`.

Without a person to ask, a detected address is not used unless you pass it with `--ip`: a wrong address is easy to publish and hard to notice.

### What the command does

In order, stopping at the first problem (a repeated run changes nothing that is already right):

1. Checks that an administrator exists.
2. Finds and confirms the address.
3. Makes sure port 80 is open in the host firewall if that is on and looks at who listens on it (next section), then gets a certificate from Let's Encrypt: an ACME order for the **IP address** with the `shortlived` profile, proved over http-01 by a tiny temporary listener that answers only `/.well-known/acme-challenge/<token>` and closes right after (on port 80 itself if it is free, otherwise on a loopback port behind the web server's temporary block). The ACME account key is kept in `/etc/josjis/tls/acme-account.key` (mode 0600, root only).
4. Copies the certificate and key to `/etc/josjis/tls/fullchain.pem` and `privkey.pem` (folder `root:josjis` 0750, key 0640 `root:josjis`). The panel loads a changed pair by itself within a minute.
5. Writes `/etc/josjis/panel.env` (the same random port as before):

   ```
   JOSJIS_LISTEN=0.0.0.0:PORT
   JOSJIS_EXTRA=--allow-public --tls-cert /etc/josjis/tls/fullchain.pem --tls-key /etc/josjis/tls/privkey.pem --public-origin https://ADDRESS:PORT --allow-host ADDRESS:PORT
   ```

   The panel unit passes `$JOSJIS_EXTRA` to the panel; on an install without that variable it is simply empty. An older unit is refreshed first.
6. Records the mode in `/etc/josjis/public.json` and enables the renewal timer.
7. Opens **only the panel port** in the host firewall, and only if the firewall of Josjis is already on (it never turns one on). Port 80 is not opened for you.
8. Restarts the panel if it is running and the settings changed, then prints a banner.

## When a web server already uses port 80

Most servers already run nginx, Apache or Caddy on port 80, and Let's Encrypt must reach port 80 at enable time and at every renewal (an address certificate lives about 6 days). Josjis does **not** stop that web server. It looks at who listens on port 80 (`ss`) and chooses:

1. **Nothing on port 80**: the tiny listener of Josjis binds port 80 for a few seconds, as before.
2. **nginx, Apache or Caddy on port 80** (the ones Josjis manages): the check is answered by a tiny listener on a **free port of 127.0.0.1** (never on a public address) that answers only `GET /.well-known/acme-challenge/<token>` of the current order. Josjis adds a small block of its own to the running web server for the seconds of the check. The block matches **only the panel's address or name on port 80** (a `Host` equal to it) and passes **only** `/.well-known/acme-challenge/` to the loopback listener; every other path on that name is a 404, and other sites and the default server are not touched. Then:
   * the web server's own test runs **before** the reload (`nginx -t`, `apache2ctl configtest`, `caddy validate`); nothing is reloaded that failed the test;
   * the web server is **reloaded, never restarted**;
   * Josjis asks port 80 itself for the challenge (with the panel's name as `Host`) and goes on only if it gets the right answer;
   * afterwards the block is removed and the web server reloaded again, **also after an error**. If the run is killed before that, the leftover block is removed (and the server tested and reloaded) at the next `public enable` or `public renew`.
3. **Something else on port 80** (HAProxy, a container, an unknown program, or `ss` cannot say): nothing is touched and the command says so; use the self-signed certificate or free the port.

What the block looks like (nginx; the port is chosen at random each time):

```nginx
server {
	listen 80;
	server_name 15.232.145.55;
	access_log off;
	location ^~ /.well-known/acme-challenge/ {
		proxy_pass http://127.0.0.1:PORT;
	}
	location / {
		return 404;
	}
}
```

| Web server | Where the block lives | Test | Needs |
| --- | --- | --- | --- |
| nginx | `/etc/nginx/conf.d/zz-josjis-acme-<name>.conf` | `nginx -t` | nothing |
| Apache | `/etc/apache2/sites-enabled/zz-josjis-acme-<name>.conf` (a virtual host for that `ServerName`) | `apache2ctl configtest` | `proxy` and `proxy_http` already enabled (Josjis does not enable modules or restart Apache) |
| Caddy | a block between `# JOSJIS-ACME-BEGIN` and `# JOSJIS-ACME-END` lines at the end of `/etc/caddy/Caddyfile` (the project writes that file whole, so an import line would be lost) | `caddy validate` | a Caddyfile (not a JSON configuration) |

The file names start with `zz-` so the block comes **after** the real sites: in nginx and Apache the first server of port 80 is the default for unknown names, and the block must not become that. Josjis checks it on the configuration the web server reports (`nginx -T`, `apache2ctl -S`): if the block would be the default server, or another server already answers to the same address or name on port 80 (a clash), the block is not used.

**If the block cannot be used** (the test fails, a clash, a missing module, the reload fails, the self-check fails), everything is put back and the next fallback applies:

* **Stopping the web server for the seconds of the check, only with consent.** On a terminal Josjis explains that every site on that server is down for roughly 10 to 30 seconds and asks you to type `yes` (a plain `y` does not count). Without a terminal it refuses unless you passed **`--allow-stop-webserver`** to `public enable` (or `setup --access public`, or `install.sh`). That flag is written to `/etc/josjis/public.json` (`allow_stop_webserver`), and **only then** may the renewal timer stop the web server the same way, with nobody asked. Running `public enable` again without the flag clears it. The web server is started again whatever happens, and a failure to start it is printed with the command to run.
* Otherwise the self-signed certificate (see below) and a message in plain words.

A validation failure at Let's Encrypt itself (port 80 closed in the cloud firewall, a wrong address) is not a reason to stop anything: the block was in place and the failure is reported as it is. Renewal (`josjis public renew`, the timer) uses the same logic non-interactively and never stops a web server unless the flag was recorded.

The host firewall rule for port 80 is as before: it is only checked, never opened for you.

## Certificate lifetimes and renewal

* A certificate for an **IP address** is short-lived: Let's Encrypt issues it for about **6 days (160 hours)**. A systemd timer, `josjis-cert-renew.timer`, runs **daily** and renews when **less than 2 days** remain, so there are two or three tries; each run tries up to three times. Port 80 must be open for a few seconds each time (the same method as at enable time is used, without asking anything).
* A certificate for a **name** lives longer (about 90 days) and is renewed when **less than 30 days** remain.
* If a renewal fails, the **old certificate stays in use until it expires**, the failure is logged (`journalctl -u josjis-cert-renew`) and `josjis public status` says so, with the date. If it is not fixed before the certificate expires, browsers refuse the panel. `sudo josjis public renew` retries by hand; if it cannot be fixed, `sudo josjis public disable` goes back to the private panel and the SSH tunnel. `sudo josjis public renew --force` renews at once even when the certificate is not due (for a test; Let's Encrypt limits duplicate orders).
* Short-lived certificates need the server's clock to be right and port 80 to stay reachable. If you cannot keep port 80 reachable, use the private access instead, or a domain with the normal profile and a longer lifetime (the same port 80 is still needed at renewal).

By using the public mode you accept Let's Encrypt's subscriber agreement.

## When a trusted certificate is not possible: self-signed

If Let's Encrypt cannot be used (port 80 used by something Josjis does not manage or closed, no outbound access, a rate limit), the command says why and **offers a self-signed certificate** for the address (`--self-signed` chooses it directly, `--fallback-self-signed` takes it when needed). It prints the certificate's **SHA-256 fingerprint** in the terminal.

What your browser then says ("Your connection is not private", "unknown issuer") is expected: the traffic is still encrypted, but no authority vouches that the address is really yours. Open the certificate details in the browser and compare the fingerprint with the one printed: if they match, you are talking to this server and can accept it. If they differ, someone may be between you and the server: do not continue. A self-signed certificate is made for one year; run `public enable` again later (when port 80 works) to get a trusted one.

## A domain name instead (later)

The installer asks only about the address. When you have a name that points to this server, switch to it in **Settings** (the panel address section; administrator, fresh authenticator code, the new name typed twice) or on the server:

```sh
sudo josjis public enable --domain panel.example.com --email you@example.com
```

The name must resolve to this server (every address it points to must be one of the server's; the command says what is wrong otherwise). The certificate is obtained first, with the normal Let's Encrypt profile; only if that works are the panel's settings switched, so the old address keeps working until the new one is ready, and on a failure nothing changes. The panel restarts a few seconds after the answer. In Settings you can also go back to the IP address. These changes only ever change the **name** of a panel that is already public; they cannot turn a private panel public. API: [`GET` and `PUT /api/v1/panel/address`](api.md#panel-address-public-mode).

## Check, and go back

```sh
josjis public status        # mode, URL, certificate kind and expiry, last renewal, firewall, timer
sudo josjis public renew    # renew now (only if due)
sudo josjis public disable  # back to loopback only
```

`disable` writes `JOSJIS_LISTEN=127.0.0.1:PORT` without the extra flags, closes the panel port in the host firewall (the rule it added), stops the renewal timer and restarts the panel. The certificate files stay in `/etc/josjis/tls` (but are no longer renewed). Close the port in the cloud firewall too. Run `public enable` again at any time; the port stays the same.

On the server itself, the command line client finds the public address by itself (`josjis status` works); from elsewhere use `--url https://ADDRESS:PORT`. With a self-signed certificate the command line client needs the certificate to be trusted; use the tunnel from the server instead.

## Behind a reverse proxy

Public mode serves TLS itself and does not need a proxy. If you put one in front anyway, do not use public mode: keep the panel on loopback or a private address, let the proxy end TLS, and pass `--public-origin`, `--allow-host` and `--trusted-proxy ADDR` (so the panel believes `X-Forwarded-For` only from your proxy; any other peer cannot choose the address the limits and the audit log see). The proxy must not log `/adminer/` paths. See [security](security.md).

## FAQ

**I cannot reach the panel.**
If the panel is private (the default), use the tunnel from your computer:
`ssh -L PORT:127.0.0.1:PORT USER@SERVER-IP`, then open `http://127.0.0.1:PORT`. If you turned the public mode on and cannot reach it, log in to the server with ssh and run `josjis public status`; `sudo josjis public disable` always brings you back to the tunnel. `PORT` is printed at the end of the install and is in `/etc/josjis/panel.env`; `josjis public status` shows the current mode. If the panel is not running: `sudo systemctl status josjis-panel` and `journalctl -u josjis-panel`. In public mode, check in this order: the **cloud firewall** allows the panel port, the host firewall allows it (`josjis public status`), you use `https://` and the port (not 443), and the certificate is valid and was not replaced (`josjis public status`). A browser warning means a self-signed certificate (compare the fingerprint) or an expired one.

**The command says port 80 is in use by something Josjis does not manage.**
Something other than nginx, Apache or Caddy listens on port 80 (the message names it; a proxy, a container). Stop it for a minute, run the command again, start it again; renewals need the same (the daily timer tries again the next day, and the old certificate stays until it expires). Or choose a self-signed certificate.

**The command says the temporary block could not be used.**
Read the reason it prints (a clash with a site of the same name, a missing Apache module, a configuration the web server rejects). Nothing was left changed. You can allow the last resort, `--allow-stop-webserver`, or choose a self-signed certificate.

**The address was not found, or is wrong.**
Pass it with `--ip A.B.C.D` (your provider's console shows it). A private address is refused.

**Do I need an email address?**
No. Without one Let's Encrypt cannot warn you before a certificate expires. Check `josjis public status` now and then, or give an address.

**Can I use my own certificate?**
Not through this command. The panel accepts `--tls-cert` and `--tls-key` in `JOSJIS_EXTRA` yourself (it reloads them when the files change), but then you maintain the setup.

**Is port 443 possible?**
No: the panel keeps its own random port, so it is not the first thing scanned and it never competes with a web server.

**What if I forget my authenticator?**
Use a recovery code. On the server, `sudo -u josjis josjis unlock-user --user NAME` clears a lock.

**What ran on a real server** (AWS Lightsail, by IP address, 2026-12-04): a certificate issued by Let's Encrypt for the IP address, the secure headers and cookies, sign-in with two-factor, a renewal with a forced issuance (`renew --force`), the certificate reloaded without a restart, and the temporary block next to a running nginx. **Not run on a real server:** the Apache and Caddy variants of the port 80 block, setting a domain name from Settings (`panel/address`), the `curl | sudo sh` install end to end, and the browser view of the Settings card. See [todo.md](todo.md) and the [changelog](../CHANGELOG.md).
