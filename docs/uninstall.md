# Removing Josjis

```
sudo josjis uninstall                 # take Josjis off the server, keep the panel's data (the default)
sudo josjis uninstall --purge-data    # also delete the panel's own data (you type the host name to confirm)
```

Run it as root. If Josjis is not installed it says so and does nothing. Running it again after it finished is harmless.

## What it removes

In this order:

1. It stops and disables `josjis-panel`, `josjis-agent`, `josjis-relay`, `josjis-firewall`, `josjis-egress` and the certificate renewal timer.
2. It switches the access mode off, as `sudo josjis access ssh enable` does: the WireGuard interface (`wg-josjis`) and its key files, the private-network drop-in of the panel unit, the public mode's renewal timer and its firewall rule, a leftover temporary port 80 block of the web server. Tailscale itself and the `wireguard-tools` / `qrencode` packages stay installed.
3. It deletes the unit files, the drop-in folder, the program (`/usr/local/bin/josjis`, also `.prev`) and the settings folder `/etc/josjis` (`panel.env`, `access.json`, the public mode's certificate and files).

At the end it prints what it removed and what it left.

## What it keeps

By default:

* `/var/lib/josjis` (the panel's database and the master key that unlocks the secrets stored in it), `/var/lib/josjis-agent` (audit log, firewall files), `/var/lib/josjis-relay`, `/var/backups/josjis` (the panel's backups), and the `josjis` user that owns them.

Always, with or without `--purge-data`: everything the panel made for your sites.

* Sites in `/var/www`, their web server configuration (nginx, Apache, Caddy), databases, certificates (`/etc/josjis-certs`), PHP pools, cron and job units (`/etc/systemd/system/josjis-*` other than Josjis' own), SFTP accounts (`/var/lib/josjis-sftp`), Docker containers, Redis instances (`/etc/josjis-redis`) and helper tools (`/usr/local/bin/josjis-*`).
* nginx, Apache, Caddy, MariaDB, PostgreSQL, PHP and whatever else was installed through the panel. They keep running and keep serving the sites. Josjis never removes a site or a database.
* The firewall rules Josjis loaded (the `josjis` and `josjis_egress` tables) stay active until the next restart of the server, because stopping their units does not unload them. After that they are gone, so check that you have your own firewall. To remove them now: `sudo nft delete table inet josjis` and `sudo nft delete table inet josjis_egress`.
* A port you opened in your cloud provider's firewall (the panel's port, the WireGuard UDP port): close it there yourself.

## `--purge-data`

Deletes `/var/lib/josjis`, `/var/lib/josjis-agent`, `/var/lib/josjis-relay`, `/var/backups/josjis` and removes the `josjis` user. It prints this first and asks you to type the host name of the server; without a terminal it refuses. The panel's accounts, API keys, settings, audit log and backups are lost for good, and so is the master key: encrypted backups and stored secrets cannot be read afterwards. Back up what you need first. Sites and their data stay.

## The same by hand

If the program is gone already (for example after a `--keep-data` run) or you prefer to do it yourself:

```
sudo josjis access ssh enable                 # only while the program still exists: switches WireGuard / public / Tailscale access off
sudo systemctl disable --now josjis-panel josjis-relay josjis-agent josjis-firewall josjis-egress josjis-cert-renew.timer
sudo rm -f /etc/systemd/system/josjis-panel.service /etc/systemd/system/josjis-agent.service \
  /etc/systemd/system/josjis-relay.service /etc/systemd/system/josjis-firewall.service \
  /etc/systemd/system/josjis-egress.service /etc/systemd/system/josjis-cert-renew.service \
  /etc/systemd/system/josjis-cert-renew.timer
sudo rm -rf /etc/systemd/system/josjis-panel.service.d /etc/josjis
sudo rm -f /usr/local/bin/josjis /usr/local/bin/josjis.prev
sudo systemctl daemon-reload
# without the program, WireGuard is switched off by hand:
sudo systemctl disable --now wg-quick@wg-josjis; sudo rm -f /etc/wireguard/wg-josjis.conf
# only if you want the panel's own data gone as well:
sudo rm -rf /var/lib/josjis /var/lib/josjis-agent /var/lib/josjis-relay /var/backups/josjis
sudo userdel josjis
```

Do not delete `/var/lib/josjis-sftp`, `/var/www`, `/etc/josjis-certs`, `/etc/josjis-redis` or the `josjis-*` units of your sites unless you want those sites gone.
