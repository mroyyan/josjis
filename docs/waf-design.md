# Web application firewall (design, not built yet)

The roadmap asks for "a WAF preset (a small set of rules in front of PHP)". Nothing is shipped yet, because there is no stock mechanism that is safe, light and the same on all three web servers Josjis supports, and a homemade rule list would be a false promise.

## What was looked at

| Option | Where it comes from | Why not now |
|---|---|---|
| ModSecurity with the OWASP Core Rule Set | Debian/Ubuntu packages: `libapache2-mod-security2` (Apache) and `modsecurity-crs`; for Nginx a `libnginx-mod-http-modsecurity` package (which releases carry it is still to be checked) | Apache and Nginx only (no Caddy module in the distributions). The CRS at paranoia level 1 still blocks real WordPress admin requests (the block editor, some plugins' AJAX), so it needs per-site exclusions, which are exactly the free-text configuration Josjis refuses. Memory: about 30–60 MB per Nginx worker with the CRS loaded, too much for the 512 MB target. |
| Coraza (Caddy) | A Caddy plugin; not in the distribution's `caddy` package | Would mean building or downloading a third-party Caddy binary, against the rule that components come from the distribution's repositories. |
| CrowdSec AppSec | The `crowdsec` package from the distribution is 1.4.x; the AppSec component needs 1.5.4+ from CrowdSec's own repository | Third-party repository and a newer agent; the bouncers for Nginx/Caddy that speak AppSec are not in the distributions either. |
| A small built-in rule list (block `../`, `<script` in query strings, known scanner user agents) | Josjis itself | Easy to bypass and easy to break sites with; it would look like protection without being it. The roadmap's per-site rate limits and user-agent block list (section A) give the honest part of this. |

## A design that could ship

1. **Nginx and Apache only**, with the distribution's ModSecurity module and `modsecurity-crs` package, installed as a component (`waf`) with its memory shown.
2. **Per site, three modes** from a closed list: off, detect only (log), block. Default off.
3. **CRS paranoia level 1** and the CRS's own WordPress exclusions (a CRS plugin in 4.x; whether the distribution package carries it is still to be checked) switched on automatically for WordPress sites. No free-text rules and no rule ids typed by a person; turning off a rule that misfires is a choice from the rules that actually fired for that site (read from the audit log), recorded by id.
4. **Detect-only first**: the panel shows what would have been blocked for a few days before offering "block".
5. The audit log (`/var/log/modsec_audit.log`) is rotated and read like the per-site logs, with a viewer on the site's page.

Before shipping: measure memory with the CRS on the 512 MB test VM, run the WordPress admin, WooCommerce checkout and the REST API through it at paranoia level 1, and check the Debian 12, Debian 13 and Ubuntu 24.04 package versions. Caddy sites would show "not available on Caddy".
