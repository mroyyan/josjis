# Uptime monitoring and the status page

The **Uptime** page (side menu, **Observe**, then **Uptime**; address `/uptime`) checks your sites and services from the panel on a schedule, keeps the results, alerts you when something stops answering, and can feed an optional public status page. Nothing runs until you add a monitor.

## Monitors

A monitor is one check, set by an administrator (operators and administrators can read, and operators can also press **Check now**; viewers cannot).

| Field | Meaning |
|---|---|
| Name | Up to 60 characters, no control characters or `<` `>`. Shown on the status page when the monitor is public |
| Check | **Web address**: a GET request; **TCP port**: a connection is opened and closed (no data is sent, no banner is read); or **Ping**: three ICMP echo requests (see [Ping](#ping-icmp-echo)) |
| Target | **A website on this server** (its domain or an alias, from the agent's site list) or **a public host name** you type. Always a lower-case DNS name, never an address, never with a port or path in it |
| Scheme, port, path | HTTP only (a TCP check has a port and nothing else, a ping has none of them). Port empty means 80 or 443. The path starts with `/` and may use letters, digits and `. _ ~ ! $ & ' ( ) * + , ; = : @ % / ? -`, up to 200 characters |
| Expected status | Empty: any 2xx or 3xx counts as up. Or one exact code (100 to 599); with a 3xx code redirects are not followed |
| Must contain | Optional text (up to 100 characters) that has to appear in the first 64 KB of the page |
| How often | 1, 2, 5, 10, 15, 30 or 60 minutes |
| Group, Public | The group heading on the status page, and whether the monitor appears there |
| Checking | On, or paused (a paused monitor is not checked and not shown publicly) |

Up to 30 monitors. A new monitor is checked within a minute.

**When is it down?** After two checks in a row fail (a ping check fails when all three echo requests are lost); it is up again after one check that passes. Each change sends one alert to the webhook under Settings, Notifications: `monitor.down` (with the monitor's name, its address and the reason) and `monitor.up` (with how long it was down). The notifier holds back the same event for the same monitor for five minutes, so a flapping monitor cannot flood the channel. The first successful check of a new monitor says nothing.

**What is kept.** In the panel's settings: for each monitor the last 100 checks (time, result, milliseconds, status code, reason, and for a ping the number of lost echo requests) and a count of passed and total checks for each of the last 90 days (UTC). The uptime percentage is passed checks divided by all checks; the time the panel itself was not running is not counted either way, so it never shows as downtime. Changing a monitor's target (host, type, port, scheme or path) starts its history over; renaming does not. Deleting a monitor deletes its history.

**A site that was removed** from this server is not reported as down: its checks are skipped and the page says why. The same happens while the agent cannot tell which sites exist.

### What a check will and will not connect to

Checks are made from the panel, so an address typed into a form must never become a way to reach the server's own network. See [security.md](security.md#uptime-monitoring-and-the-public-status-page) for the full list. In short: the name is resolved and **every** answer must be a public address (not loopback, private, link-local, the metadata address, carrier-grade NAT, multicast, reserved); the connection is then made to one of those addresses and checked again as the socket opens; redirects (at most three) go through the same checks; nothing is sent but a plain GET with no cookie or credentials; the response is read only for the optional text, at most 64 KB; one check takes at most 10 seconds.

Consequence: a site of this server whose domain points to a private address (for example a name that resolves only inside your network) **cannot** be monitored from here, and a name that resolves to this server's own public address can be, if the server can reach its own public address (some providers do not allow that; the check then reports a timeout).

**Connect: "This server directly"** (web checks of a site of this server only). The check goes to this machine on port 80 or 443 with the site name as the host name and TLS name, so a certificate is still verified like a visitor would, but DNS is not used. Use it for a site whose DNS does not point here yet, or that is only reachable inside your network, or on a provider that cannot reach its own public address. Any other port, and a redirect to another port, is refused, so the setting cannot be used to probe other services on the server. It is not offered for TCP checks or public host names.

### Ping (ICMP echo)

A ping check resolves the name like the other checks (every answer must be a public address, see above), then sends **3 echo requests** to one of those addresses, at least half a second apart, and waits **2 seconds** for each reply. Nothing about this can be set: not the count, the wait, the size (16 random bytes) nor the address family. The result:

* **passed** when at least one reply came back. The time shown is the mean round trip of the replies, and the history says how many of the three were lost (`lost 1/3`);
* **failed** ("no reply to any of the echo requests") when all three were lost; two such checks in a row make the monitor **down** and send `monitor.down`, as for any other check. A name that does not resolve, or an address that cannot be sent to at all (for example IPv6 on a server without IPv6; the next address of the name is tried first), fails too.

A ping can target one of this server's sites or a public host name, never an address, and is not offered with "This server directly" (that would only ping this machine). Many hosts and cloud firewalls drop ICMP: a host that never answers a ping can still be up, so prefer a web or TCP check when the service has one.

**How the panel pings without privileges.** It does not use raw sockets and does not run `ping`. Linux has *ICMP datagram sockets* (`socket(AF_INET, SOCK_DGRAM, IPPROTO_ICMP)` and the IPv6 twin) for unprivileged programs: such a socket can only send echo requests and receive the replies the kernel matches to it, it cannot forge headers, read other traffic or send other ICMP types. The kernel allows them to the groups in `net.ipv4.ping_group_range` (the same setting covers IPv6). systemd (243 and newer) sets that range to every group in its default sysctl file, which Debian and Ubuntu ship (it is `0 2147483647` on a stock Debian 13), so it normally works as installed. The panel's unit needs nothing new: `RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX` already covers these sockets, `socket(2)` is in `@system-service`, it keeps no capability (`CapabilityBoundingSet=` is empty), and it shares the host's network namespace, where the setting is read. The agent is not involved and has no ping action.

**When the system does not allow it** (`cat /proc/sys/net/ipv4/ping_group_range` shows `1 0`, or a range that leaves out the `josjis` group), the panel says so: the type is not offered for new monitors, the API answers `400` with the reason, and an existing ping monitor is not checked and shows a note instead of failing (no `monitor.down`). To allow it, as root: `sysctl -w net.ipv4.ping_group_range="0 2147483647"` and the same line in a file under `/etc/sysctl.d/`, or a range that contains only the `josjis` group's id. Josjis does not change this setting itself.

## The public status page

Off by default. On the Uptime page, turn it **On**, choose a title and an introduction, mark monitors **Public**, and write notes. The page is served at `/status` (and the same data as JSON at `/status.json`) without sign-in. It shows:

* an overall line: all systems operational, some systems are down, major outage (or "No status yet");
* the incident notes that are open, and those resolved in the last 14 days;
* the public monitors in their groups: the name you chose, **Operational** / **Outage** / **Checking**, 90 daily bars (green 99.9% and up, amber from 95%, red below, grey without data) and the 90-day uptime.

It never shows a host name, address, port, path, keyword, error text, response time or check history; only the display names and groups you typed. Incident notes are written by hand (title, status `investigating`, `identified`, `monitoring` or `resolved`, and up to 1000 characters of plain text); do not put internal details in them, because they are public once the page is on.

### Publishing it

The panel listens on a private address on purpose, and refuses requests whose `Host` is not on its list, so turning the page on does not by itself make it reachable from the internet. To publish **only** this page, do what [webhooks.md](webhooks.md) describes for `/hooks/`: put a reverse proxy in front that exposes only `/status` (and `/status.json`), and add that host name to the panel with `--allow-host`.

```
# Caddy, on the same server
status.example.com {
	@page path /status /status.json
	handle @page {
		reverse_proxy 127.0.0.1:PORT
	}
	respond 404
}
```

Sign-in, the API and every other page stay private only because the proxy passes nothing else: the panel accepts any path for a host name on its list, so keep the proxy's path list exactly as above and never forward the whole site.

The proxy must pass the visitor's address in `X-Forwarded-For` (Caddy does) so that the per-address rate limit (120 requests a minute, burst 60) tells visitors apart; the panel uses the last entry of that header (the address the proxy saw), and only for requests that come from this machine. If the proxy itself sits behind a CDN or another proxy, the last entry is the CDN's address and every visitor would share one bucket: start the panel with `--trusted-proxy-hops N`, where N is the number of proxies between the visitor and the panel (default 1; a CDN plus a local proxy is 2). The visitor is then the N-th entry from the right, the entries to its right having been added by your own proxies. N must be from 1 to 10. If the header has fewer entries than N, or the entry is not an address, the request is counted in a shared `proxied-unknown` bucket (never in the bucket of the SSH tunnel). The same rule now applies to every per-address limit of the panel, see [security.md](security.md#behind-a-reverse-proxy-review-of-0350). Several `X-Forwarded-For` header lines are read as one list. The page refreshes itself every minute, is rendered at most once every five seconds whatever the traffic, and carries `Cache-Control: no-store` and a Content-Security-Policy that allows nothing from outside (no script, no images, no fonts, no frames). If you put a CDN in front, it should be set not to cache it either.

Turn the page off and it answers `404` again at once.

## Limits and things not built

* Checks run from the server they monitor. An outage of this server (or of its network) is not seen from outside; for that use a service elsewhere, or monitor this server from a second Josjis server.
* Ping needs ICMP datagram sockets (Linux, `net.ipv4.ping_group_range`); there is no fallback through the agent or a raw socket. No maintenance windows, no e-mail or SMS subscribers, no per-incident links to monitors; the overall line comes only from the monitors.
* Uptime and incident data are kept in the panel's database (settings `uptime.config` and `uptime.state`, about 10 KB per monitor) and are included in nothing else.
