# Public mode (opt-in)

By default the panel is **private**: it listens on `127.0.0.1` only, on a random port, and you reach it through an SSH tunnel or a private network such as Tailscale. That is the safest way and it stays the default.

Public mode is the official, supported way to open the panel to the internet when you really want that: a domain name, HTTPS with a free Let's Encrypt certificate, on the panel's own port. It is off until you turn it on, and one command turns it off again.

## What it exposes

* The panel's **sign-in page and API**, to everyone on the internet, at `https://YOUR-DOMAIN:PORT`. `PORT` is the random port the install chose (it is in `/etc/josjis/panel.env`). The panel is HTTPS only on that port; plain http is not served.
* Behind the login is the control of the server: sites, databases, files, the firewall, backups. A weak login is the whole risk.
* Nothing else changes. No other port is opened by Josjis, and no other service is touched. Port 80 is used only by certbot, briefly, to get and renew the certificate.

What protects it: every account needs a password **and** an authenticator code (two-factor is mandatory, there is no way to turn it off), passkeys are supported, failures are limited and locked per account and source address, the panel caps its connections, and the certificate is reloaded without a restart. The details, and what is still your job, are in [security](security.md#public-exposure-of-the-panel-review-of-2026-12-04) and the [threat model](threat-model.md#public-exposure).

## Prerequisites

1. **A domain name that points to this server.** An `A` record for, say, `panel.example.com` with this server's public IPv4 address. No DNS of your own? A name like `15-232-145-55.sslip.io` resolves to the address in its label (`15.232.145.55`) and needs no setup.
2. **An administrator already exists.** Run `sudo -u josjis josjis init-admin --data /var/lib/josjis` first. The panel has no web page that creates the first account, so a public panel without an account would simply be unusable; the command refuses to go on without one (during `setup --public` the services are not running yet, so it goes on and tells you to create the administrator before the first start).
3. **Port 80 is free** while the certificate is obtained, and open from the internet at renewal time (about every 60 days). If another web server listens on port 80, the command stops and says so; it never stops or changes other services. If this server's host firewall (Josjis Firewall page) is on, it must allow tcp 80.
4. **A Debian or Ubuntu server** (certbot is installed with `apt` when it is missing). On another system, install certbot from your distribution first.
5. **The cloud firewall** (Lightsail firewall, EC2 security group, or similar) must allow tcp 80 and the panel port. That firewall is not part of the server and the command cannot change it.

## Step by step

New install:

```sh
sudo sh install.sh --public --domain panel.example.com --email you@example.com
sudo -u josjis josjis init-admin --data /var/lib/josjis
sudo systemctl enable --now josjis-agent josjis-panel
```

Existing install (after `init-admin`):

```sh
sudo josjis public enable --domain panel.example.com --email you@example.com
```

`josjis setup --public --domain D [--email E]` does the same inside `setup`. The options:

| Option | Meaning |
| --- | --- |
| `--domain NAME` | The name the panel is reached at. Required. Lower case; no address, no wildcard, no port. |
| `--email ADDRESS` | Let's Encrypt sends expiry and problem mails there. Optional: without it the account is registered with `--register-unsafely-without-email` and you get **no mails**; renewal is still automatic. |
| `--skip-dns-check` | Do not check that the name points to this server. Loud warning; only for cases you understand. |
| `--public-ip ADDRESS` | An address of this server that is not visible on its network interfaces (a 1:1 NAT, as on some clouds). Repeatable. |

What the command does, in order, and stops at the first problem (a repeated run changes nothing that is already right):

1. Checks that an administrator exists.
2. Checks DNS: every address of the name must be an address of this server. Local interface addresses count. If none match, it asks `checkip.amazonaws.com` (a plain HTTPS request that says nothing about you) which address this server is seen from, which is how a cloud server with only a private address passes. Otherwise it refuses and tells you what it found and what to fix.
3. Installs certbot from the distribution if it is missing.
4. Makes sure port 80 is free, then obtains a certificate with certbot's standalone authenticator. An existing certificate for the name with more than 30 days left is reused, so repeated runs do not use up Let's Encrypt's rate limits.
5. Copies the certificate and key to `/etc/josjis/tls/` (folder `root:josjis` `0750`, key `0640` `root:josjis`) and installs a renewal hook (`/etc/letsencrypt/renewal-hooks/deploy/josjis-panel`) that does the same after each renewal for this name and does nothing else. The panel loads the new pair by itself within a minute.
6. Writes `/etc/josjis/panel.env` (the same random port as before):

   ```
   JOSJIS_LISTEN=0.0.0.0:PORT
   JOSJIS_EXTRA=--allow-public --tls-cert /etc/josjis/tls/fullchain.pem --tls-key /etc/josjis/tls/privkey.pem --public-origin https://DOMAIN:PORT --allow-host DOMAIN:PORT
   ```

   The panel unit passes `$JOSJIS_EXTRA` to the panel; on an install without that variable it is simply empty. An older unit is refreshed first.
7. Opens **only the panel port** in the host firewall, and only if the firewall of Josjis is already on (it never turns one on). Port 80 is not opened for you.
8. Restarts the panel if it is running and the settings changed, then prints a banner.

Then remember the **cloud firewall**: allow tcp 80 and the panel port.

## Check, and go back

```sh
josjis public status        # mode, URL, certificate expiry, firewall, renewal timer
sudo josjis public disable  # back to loopback only
```

`disable` writes `JOSJIS_LISTEN=127.0.0.1:PORT` without the extra flags, closes the panel port in the host firewall (the rule it added), and restarts the panel. The certificate and the certbot renewal stay; remove them with `sudo certbot delete --cert-name DOMAIN` if you want them gone. Close the port in the cloud firewall too. Run `public enable` again at any time; the port stays the same.

On the server itself, the command line client finds the public address by itself (`josjis status` works); from elsewhere use `--url https://DOMAIN:PORT`.

## Behind a reverse proxy

Public mode serves TLS itself and does not need a proxy. If you put one in front anyway, do not use public mode: keep the panel on loopback or a private address, let the proxy end TLS, and pass `--public-origin`, `--allow-host` and `--trusted-proxy ADDR` (so the panel believes `X-Forwarded-For` only from your proxy; any other peer cannot choose the address the limits and the audit log see). The proxy must not log `/adminer/` paths. See [security](security.md).

## FAQ

**I cannot reach the panel.**
Start with the private way, which always works from your computer:
`ssh -L PORT:127.0.0.1:PORT USER@SERVER-IP`, then open `http://127.0.0.1:PORT`. `PORT` is printed at the end of the install and is in `/etc/josjis/panel.env`; `josjis public status` shows the current mode. If the panel is not running: `sudo systemctl status josjis-panel` and `journalctl -u josjis-panel`. In public mode, check in this order: the name still points to the server (`dig +short DOMAIN`), the **cloud firewall** allows the panel port, the host firewall allows it (`josjis public status`), you use `https://` and the port (not 443), and the certificate is valid (`josjis public status`). A browser warning about the certificate means you used the address instead of the name.

**The command says port 80 is in use.**
Something listens on port 80 (the message names it). Stop it for a minute, run the command again, start it again. Renewals need port 80 free too; if you run a web server there, renew with `sudo certbot renew --pre-hook "systemctl stop nginx" --post-hook "systemctl start nginx"` (adapt the name) or keep your own certificate setup and use the proxy case above.

**It says the name does not point to this server.**
Fix the `A` record and wait for it to spread (minutes to an hour), then run again. If the record is right and this server has a private address only, the check asks the internet for the public one; if that fails (no outbound access), pass `--public-ip ADDRESS`.

**Do I need an email address?**
No. Without one Let's Encrypt cannot warn you before a certificate expires. Check `josjis public status` now and then, or give an address.

**Can I use my own certificate?**
Not through this command. The panel accepts `--tls-cert` and `--tls-key` in `JOSJIS_EXTRA` yourself (it reloads them when the files change), but then you maintain the setup.

**Is port 443 possible?**
No: the panel keeps its own random port, so it is not the first thing scanned and it never competes with a web server.

**What if I forget my authenticator?**
Use a recovery code. On the server, `sudo -u josjis josjis unlock-user --user NAME` clears a lock.

Not yet tested on a real server: this mode was built with unit tests and fakes; see the [changelog](../CHANGELOG.md) for what has been run for real.
