# Access control per site

The Access tab of a website (`/sites/{domain}/access`) decides who can open the site and how browsers should treat it. Every change asks for the second factor, is checked by the web server before it goes live, and is undone if the web server rejects it. The certificate challenge path `/.well-known/acme-challenge/` is exempt from every rule, so certificates keep renewing.

Nothing here is free text: values are chosen from fixed lists or checked against strict patterns before the agent writes them into a configuration file.

## Password protection

HTTP basic authentication for the whole site or one path prefix (`/wp-admin` protects `/wp-admin` and everything under it, not `/wp-admins`). Up to 10 users; a name is 1 to 32 characters `a-z 0-9 . _ -`, starting with a letter or digit. A password is 12 to 72 bytes without control characters (bcrypt reads only the first 72 bytes, and the web servers check the bcrypt hash themselves, so a longer password is refused rather than silently cut).

- The agent hashes each password with bcrypt (cost 9: the web server checks the hash on every request of a protected site, and cost 12 took about 330 ms of CPU each on a small server). Only the hash is stored (in the agent's site list, readable by root). Passwords are never returned, logged, audited or put on a command line; hashes never leave the agent: `site.list` and `site.access.get` show user names only.
- Nginx reads `/etc/nginx/josjis-auth/<domain>.htpasswd`, Apache `/etc/apache2/josjis-auth/<domain>.htpasswd`: owner root, group of the web server (`www-data`), mode 0640, folder 0750. The files are rewritten from the site list whenever the configuration is applied, and removed with the site.
- Caddy gets the hash inline in a `basicauth` block (base64 of the bcrypt hash, accepted by every Caddy 2 release).
- To change the users the whole list is sent: a user without a password keeps their hash, a user with one gets a new hash, a user that is left out is removed. An empty list turns protection off.

## Allowed and refused addresses

One rule per site, for the whole site or one path prefix, with up to 30 IPv4 or IPv6 addresses or CIDR ranges (parsed with `net/netip`, stored in canonical form; zones and IPv4-mapped IPv6 addresses are refused).

- **Only listed addresses** (`allow`): every other address gets 403.
- **Refuse listed addresses** (`deny`): only the listed ones get 403.
- With password protection too, **both** are required where both apply: an address that is refused gets 403 even with a valid password, and an allowed address still has to sign in. Nginx refuses the address before asking for the password (no `satisfy any`); Apache uses two `<LocationMatch>` sections with `AuthMerging And`; Caddy refuses the address after the password.
- The address is the one the web server sees. Behind a proxy or CDN that is the proxy's address.

## Traffic

- **Rate limit** (Nginx only): 1 to 100 requests per second per client address, with a fixed burst of 20 (`limit_req ... burst=20 nodelay`, status 429). The zone (`limit_req_zone`, 1 MB) is written at the top of the site's own file in `/etc/nginx/conf.d/`, which Nginx includes in the `http` block, beside the site's `server` blocks. Apache has no stock per-request limiter (`mod_ratelimit` limits bandwidth) and Caddy has none either, so the panel says "not available" instead of faking it.
- **Block known attack tools**: a case-insensitive match of the User-Agent against a fixed list (sqlmap, nikto, masscan, zgrab, nmap, nuclei, dirbuster, gobuster, wfuzz, acunetix, netsparker, havij) answers 403. Tools that lie about their name are not caught.

## Security headers

Chosen from fixed values: HSTS (off, 6 months, 1 year, with `includeSubDomains` as a separate switch; Nginx and Apache need HTTPS on the site first, and the header is sent only from the HTTPS server), X-Frame-Options (SAMEORIGIN or DENY), `X-Content-Type-Options: nosniff`, Referrer-Policy (one of the seven standard values) and a Content-Security-Policy preset:

| Preset | Policy |
|---|---|
| strict | `default-src 'self'; img-src 'self' data:; object-src 'none'; base-uri 'self'; form-action 'self'; frame-ancestors 'self'` |
| relaxed | `default-src 'self' https: data: 'unsafe-inline' 'unsafe-eval'; object-src 'none'; base-uri 'self'; frame-ancestors 'self'` |
| upgrade | `upgrade-insecure-requests` |

## Main address (canonical host)

`www` or `bare`. It uses the site's domain names:

- If the domain already is the chosen form (`example.com` with `bare`), the other form (`www.example.com`) is added as a redirect name, which the existing redirect machinery sends to the domain with a 301.
- Otherwise (`example.com` with `www`), `www.example.com` is added as an alias and requests for `example.com` are sent to it with a 301. On Nginx and Apache with HTTPS this starts only once the certificate covers the alias (renew it from the Overview page); until then nothing is redirected, so the two names cannot loop.
- A name the other way round (www already an alias when `bare` is chosen, or a redirect when `www` is chosen) or owned by another site is refused. While the main address is set, its name cannot be removed on the Overview page. Turning it off keeps the name.

## Hotlink protection

Images (png, jpg, jpeg, gif, webp, avif, svg, bmp, ico) requested with a Referer that is not the site's domain or one of its aliases get 403. Requests without a Referer are allowed (direct visits, privacy tools).

## Request filter

A card on the Access tab refuses requests that look like attacks with 403, before the password, the address rules and the page cache. It is a small list of rules built into Josjis, not a web application firewall: you switch groups on or off and pick a mode; no pattern is ever typed. The full rule list and how it is written for each web server are in [waf-design.md](waf-design.md).

| Group | On by default | What it refuses |
|---|---|---|
| Path traversal | yes | `../` and its encoded forms, overlong UTF-8, `%00` |
| Scanner paths | yes | `/.env`, `/.git` and other secret dotfiles, `wp-config.php` copies, `/phpmyadmin` and similar, `/vendor/phpunit`, and on PHP sites `debug.log`, backups and archives (`.sql .zip .tar.gz .bak ~` ...) and project files at the top of the site |
| Request methods (PHP and static sites) | yes, except the Laravel and front-controller presets | anything but GET, HEAD, POST, OPTIONS. WordPress keeps working (it sends PUT and DELETE as POST); an API that needs PUT/PATCH/DELETE or WebDAV must leave it off |
| Oversized requests | yes | addresses over 4096 bytes, more than 256 query parameters |
| SQL injection | no (heuristic) | typical injection in the query string: UNION SELECT with a value, `information_schema`, `sleep(5)`, `' or 1=1` ... A search for those exact phrases is refused too |
| Cross-site scripting | no (heuristic) | `<script`, `<iframe`, `<svg`, `javascript:`, `onerror=` after a space or quote, `document.cookie` in the query string |
| WordPress (PHP sites) | no | `/?author=1` user enumeration on the home page, the REST users list without a login cookie, direct requests to `wp-includes`/`wp-admin/includes` files WordPress says to block, plugin and theme readme files, `/readme.html`, `/license.txt`, `/xmlrpc.php` (Jetpack and the mobile apps need it) |

Modes:

- **Block**: matching requests get 403. Matches are also written to `/var/log/nginx/josjis-<domain>.filter.log` or `/var/log/apache2/josjis-<domain>.filter.log`, with the rule that matched.
- **Log only** (Nginx and Apache): matches are written to that log and the requests go through. Turn it on for a few days before blocking.
- **Off**.

On Caddy only off and block exist (Caddy cannot log a match without changing the request), and Caddy checks a site's password before the filter: a filtered request without the password gets 401, with it 403. Caddy has no page cache.

The certificate challenge path is never filtered, an offline site gets no filter, and a change the web server rejects is undone. POST bodies and headers other than the cookie are not inspected.

## An offline site

A site taken offline after an incident keeps its rules but none are written while it is offline; they come back with it.
