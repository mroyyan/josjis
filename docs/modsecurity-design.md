# ModSecurity with the OWASP Core Rule Set: design (not built)

Status: **design only, nothing here is built.** This note revisits the "Why not ModSecurity" table in [waf-design.md](waf-design.md) with what the distributions ship at the end of 2026, and describes how ModSecurity with the OWASP Core Rule Set (CRS) could be offered as an **opt-in next to the fixed request filter**, without free-text configuration ever reaching the web server. The fixed filter stays as it is and stays the default; this is a second, heavier layer for administrators who ask for it.

Short answer: **Apache on Debian 12 and 13 only, in phase 1.** Nginx on Debian 13 is possible from the distribution and is a candidate for phase 2 after measurement. Caddy is not supported. Ubuntu 24.04 is not supported (the packages are in `universe` and the rule set there has known, unfixed bypasses).

## 1. What exists, checked 2026-12-03

### Engines

| Engine | Status | Source |
|---|---|---|
| ModSecurity v2 (Apache module `mod_security2`) | Maintained. Trustwave ended its commercial support on 2024-07-01; OWASP took the project over in January 2024 and has released v2 and v3 versions since (for example the September 2024 releases). There is **no end-of-life for v2 from OWASP**; the "end of life" that is often quoted is Trustwave's. CRS calls v2 on Apache its reference engine. | [Trustwave EOL note](https://trustwave.com/en-us/resources/blogs/spiderlabs-blog/fare-thee-well-modsecurity-end-of-life-and-last-commercial-rules-update-for-june-2024), [modsecurity.org 2024-09](https://modsecurity.org/20240903/new-versions-2024-september/), [CRS: engines](https://coreruleset.org/20260511/migrating-crs-3-to-4-part-7-engines/) |
| ModSecurity v3 (`libmodsecurity3`) with the Nginx connector | Maintained by OWASP. F5 ended support for its own NGINX ModSecurity WAF module on 2024-03-31 (that was the commercial NGINX Plus module, not the open-source connector). CRS supports it "through the Nginx connector only" and warns that the connector "historically had gaps in SecLang support"; it recommends running the CRS test suite against the deployment. | [F5 EOL](https://www.f5.com/company/blog/nginx/f5-nginx-modsecurity-waf-transitioning-to-eol), [CRS: engines](https://coreruleset.org/20260511/migrating-crs-3-to-4-part-7-engines/) |
| Coraza (Go, OWASP) | Maintained, and the CRS project's recommended engine for new CRS 4 deployments. Not packaged in Debian or Ubuntu. Runs in Caddy only through the `coraza-caddy` plugin, which needs a custom Caddy binary (`xcaddy build --with github.com/corazawaf/coraza-caddy/v2`). | [OWASP Coraza](https://owasp.org/projects/coraza-web-application-firewall), [coraza-caddy](https://github.com/corazawaf/coraza-caddy) |
| Unsupported by CRS | Nginx with ModSecurity v2; Apache with ModSecurity v3. | [CRS: engines](https://coreruleset.org/20260511/migrating-crs-3-to-4-part-7-engines/) |

### Packages

| Package | Debian 12 (bookworm) | Debian 13 (trixie) | Ubuntu 24.04 (noble) |
|---|---|---|---|
| `libapache2-mod-security2` (v2) | 2.9.7-1+deb12u2, main | 2.9.11-1+deb13u1, main | 2.9.12-2build1, **universe** |
| `libmodsecurity3` / `libmodsecurity3t64` (v3) | 3.0.9-1+deb12u2, main | 3.0.14-1+deb13u2, main | 3.0.14-1build2, **universe**, no updates pocket |
| `libnginx-mod-http-modsecurity` (Nginx connector) | 1.0.3-1+b2, main | 1.0.3-2, main | 1.0.3-1build3, **universe** |
| `modsecurity-crs` | 3.3.4-1+deb12u3, main | 3.3.7-1+deb13u2, main | 3.3.5-2, **universe**, release pocket only |
| Coraza, coraza-caddy | not packaged | not packaged | not packaged |

Sources: [packages.debian.org](https://packages.debian.org/search?keywords=modsecurity&searchon=names&suite=all&section=all), [Launchpad modsecurity-crs](https://launchpad.net/ubuntu/+source/modsecurity-crs), [Launchpad modsecurity-apache](https://launchpad.net/ubuntu/+source/modsecurity-apache), [Launchpad libnginx-mod-http-modsecurity](https://launchpad.net/ubuntu/+source/libnginx-mod-http-modsecurity), [Launchpad modsecurity](https://launchpad.net/ubuntu/+source/modsecurity).

Corrections to the older note in [waf-design.md](waf-design.md): the Nginx connector **is** in Debian 12 and 13 `main` and in Ubuntu 24.04 `universe` (the old note said "not in every supported release"). The "30–60 MB per Nginx worker" figure there has no source I could find; it should be treated as unverified (see section 5).

### The rule set: CRS 3.3 only, and upstream has stopped supporting it

- **Every Debian and Ubuntu release, including Debian unstable, ships CRS 3.3.x.** CRS 4 is not packaged anywhere in the distributions.
- Upstream announced that **CRS 3.3.x support ends in Q3 2026** ([CRS, 2025-12-14](https://coreruleset.org/20251214/announcing-crs-4-lts-release-timeline-moving-forward-despite-sponsorship-challenges/)); CRS 4.25 is the first LTS of CRS 4 (one year of support plus six months overlap). So from now on the 3.3 branch in Debian lives on **Debian's security team backporting fixes**, not on upstream releases.
- Debian does backport: CVE-2026-21876 (a multipart charset bypass, fixed upstream in 3.3.8 and 4.22.0) was fixed in trixie by DSA-6105-1 (3.3.7-1+deb13u1); a later fix gave 3.3.7-1+deb13u2. The [Debian security tracker](https://security-tracker.debian.org/tracker/source-package/modsecurity-crs) also lists two 2026 CVEs as still open for bookworm and trixie at the time of writing.
- **Ubuntu 24.04 is worse**: `modsecurity-crs` 3.3.5-2 in `universe`, never updated since release; the [Ubuntu CVE tracker](https://ubuntu.com/security/cves?package=modsecurity-crs) shows CVE-2026-21876, CVE-2026-33691 and older CRS bypasses as "needs evaluation" for noble. Packages in `universe` are not covered by Ubuntu's standard security support (only by Ubuntu Pro's ESM-Apps, which Josjis does not assume).

How CRS gets updated on a Josjis server: like any other package, through `apt` (the panel's updates page and unattended security upgrades). Debian's layout makes an update take effect at the next Apache reload: `security2.conf` includes `/etc/modsecurity/*.conf` and then `/usr/share/modsecurity-crs/*.load`, and `owasp-crs.load` includes `/etc/modsecurity/crs/crs-setup.conf` and `/usr/share/modsecurity-crs/rules/*.conf` (read from the trixie sources). A rule change therefore reaches every site at once, unseen. Section 7 changes that.

## 2. Which engine on which web server

| Web server | Phase 1 | Later | Reason |
|---|---|---|---|
| **Apache** | **ModSecurity v2 + CRS 3.3 from Debian 12/13** | CRS 4 when Debian packages it | All from `main`, security-supported, the CRS reference engine, already tested against a real Apache in this project's filter tests. |
| **Nginx** | Not offered | Phase 2 candidate, Debian 13 only: `libnginx-mod-http-modsecurity` + `libmodsecurity3t64` | Packaged in `main`, so allowed by the rule. Held back because: CRS itself warns about connector gaps; reports of memory growth on every `nginx -s reload` with rules loaded (a Josjis site change reloads Nginx); one rules object per `modsecurity_rules_file` per server block, so per-site files would multiply memory by the number of sites; and no measurement yet. |
| **Caddy** | **Not supported** | Not planned | No WAF module in the distribution's `caddy` package. Coraza needs a custom Caddy binary built with `xcaddy` (or downloaded from Caddy's build service), which is neither the distribution's package nor a signed, pinned vendor repository: it is software Josjis would compile or fetch itself. That breaks rule 8 of [security.md](security.md) and the "components come only from the distribution" decision in [decisions.md](decisions.md). A Caddy site keeps the fixed filter only, and the panel says so. |
| OpenLiteSpeed | n/a | n/a | Not a Josjis component. |

| Distribution | Phase 1 |
|---|---|
| Debian 13 | Yes (Apache) |
| Debian 12 | Yes (Apache): same layout, CRS 3.3.4 with Debian's backports |
| **Ubuntu 24.04** | **No.** `universe`, CRS 3.3.5 with known unfixed bypasses. The component is shown as unavailable with that reason. See open question 2. |

Changing the web server: switching a server from Apache to Nginx or Caddy (`webserver.set`) turns ModSecurity off for every site, keeps the per-site settings stored, and the API's `notes` say so, the same way the filter's log mode is handled on Caddy.

## 3. Shape

### Component

A new component `modsecurity` (Kind tool), shown only when the active web server is Apache and the release is Debian 12 or 13. Packages: `libapache2-mod-security2` and `modsecurity-crs`, installed with the usual `--no-install-recommends`, through the existing component install (admin, fresh second factor, memory budget check). Installing it enables nothing for any site.

### Where Josjis writes, and what it never writes

All configuration is generated by the agent from typed settings. No rule text, rule id string, variable name, path or argument name typed by a person is ever written.

| File | Owner | Contents |
|---|---|---|
| `/etc/modsecurity/josjis-00-base.conf` | agent | Engine defaults: `SecRuleEngine Off` (global), `SecRequestBodyAccess On`, body limits (section 3.4), `SecResponseBodyAccess Off`, `SecTmpDir`/`SecDataDir` under `/var/cache/modsecurity`, audit log settings (section 6), and `Include` of the **active CRS snapshot** (section 7). Replaces Debian's `crs-setup.conf`, which is not included. |
| `/etc/modsecurity/josjis-10-sites.conf` | agent | Per-site tuning rules, keyed on `SERVER_NAME` (section 3.2). Rule ids in a Josjis range below 100000 (CRS owns 900000–999999). |
| each site's virtual host (`RenderApacheSite`) | agent | `SecRuleEngine DetectionOnly` or `On` when the site has ModSecurity on; per-site `SecRequestBodyLimit`; `SecAuditLog` to the site's file. Nothing when off. |
| `/usr/share/modsecurity-crs/owasp-crs.load` | **diverted** | `dpkg-divert --rename` to `owasp-crs.load.josjis` so that Debian's `IncludeOptional /usr/share/modsecurity-crs/*.load` no longer loads the packaged rules a second time. A divert is Debian's own mechanism for this, survives upgrades, and is removed when the component is removed. |

The agent refuses to enable the component if `/etc/modsecurity` contains `.conf` files it does not own (for example a hand-copied `modsecurity.conf`), and names them: a foreign file loaded before or after Josjis's could switch the engine on everywhere or remove rules silently.

### 3.1 Per-site settings (the closed set)

`Site.ModSec` is a sibling of `Site.Filter` and `Site.Access` (same reason as the filter: `site.access` replaces the whole access policy on every call). Nil is off.

| Field | Values | Default when turned on |
|---|---|---|
| `mode` | `detect` (log only) or `block` | `detect` |
| `paranoia` | `1` or `2` | `1` |
| `threshold` (inbound anomaly score) | one of `5`, `10`, `15`, `20` | `5` (CRS default: one critical match blocks) |
| `app` | `none` or one app exclusion package shipped in the active CRS snapshot: `wordpress`, `nextcloud`, `drupal`, `phpmyadmin`, `dokuwiki`, `phpbb`, `xenforo`, `cpanel` (only those whose `REQUEST-903.900x-*-EXCLUSION-RULES.conf` file exists in the snapshot are offered) | `wordpress` for WordPress sites, else `none` |
| `methods` | `standard` (GET HEAD POST OPTIONS) or `rest` (adds PUT PATCH DELETE) | `rest` for proxy, app and balance sites, `standard` otherwise (mirrors the filter's `methods` group) |
| `off_rules` | at most 20 six-digit CRS rule ids, each one present in the active snapshot and in a **removable** range | empty |

Paranoia levels 3 and 4 are refused: they need per-argument tuning that cannot be expressed as a closed list, and on a 512 MB server their cost is not justified. A threshold below 5 is meaningless (no single match scores more than 5) and above 20 is close to off; both are refused.

Removable ranges (`off_rules`): 911, 913, 920, 921, 930–934, 941–944. **Never removable**: 900–905 (setup, initialisation, common exceptions), 903xxxx (app exclusions), 949 and 959 (the blocking evaluation, which would turn the whole set off), 950–959, 980, and Josjis's own ids. The list of valid ids is read by the agent from the snapshot's rule files with a fixed pattern (`id:` followed by six digits) when the snapshot is made, and stored with it, so validation does not depend on the panel.

Not offered in phase 1: excluding a rule for one argument or one path (`SecRuleUpdateTargetById`, `ctl:ruleRemoveTargetById` with a path condition). These are the precise exclusions real deployments use, but they need argument names and paths from the administrator, which is free text reaching a rule. See open question 5.

### 3.2 How a per-site setting reaches the engine

CRS reads its knobs (`tx.paranoia_level`, `tx.inbound_anomaly_score_threshold`, `tx.crs_exclusions_<app>`, `tx.allowed_methods`) in phase 1, from rules that run in file order. Rules placed inside a `<VirtualHost>` run **after** the inherited server-level rules in the same phase, which is too late. Loading the rule set inside every virtual host would load it once per site (memory times the number of sites). So:

- The rule set is loaded once, at server level, from `josjis-00-base.conf`.
- `josjis-10-sites.conf` (included before it) has, per host name of a site (main domain and aliases, all validated by `validate.Domain`), one phase-1 rule: `SecRule SERVER_NAME "@streq <name>" "id:<n>,phase:1,pass,nolog,t:none,t:lowercase,setvar:tx.paranoia_level=<1|2>,setvar:tx.inbound_anomaly_score_threshold=<n>,setvar:tx.crs_exclusions_<app>=1,setvar:'tx.allowed_methods=<fixed string>',ctl:ruleRemoveById=<id>..."`. Every value comes from the closed table above.
- The engine mode (`SecRuleEngine`) is a **directive in the virtual host**, not a runtime `ctl:`, so it follows the virtual host Apache picked and cannot be changed by anything in the request.
- `SERVER_NAME` is used, not `REQUEST_HEADERS:Host`: with an absolute request target (`GET http://a.example/ HTTP/1.1` and `Host: b.example`) Apache picks the virtual host from the target, and a `Host`-keyed rule would apply site B's settings to site A. In ModSecurity v2 `SERVER_NAME` is Apache's `r->hostname`, the name used for the virtual host. **To be verified on a real Apache** (a test in section 9).
- A request whose name matches no rule runs with CRS defaults (paranoia 1, threshold 5, no exclusions, standard methods): the strictest offered setting. So any confusion can only make a request judged more strictly, not less.
- The certificate challenge path is exempt: a Josjis rule `SecRule REQUEST_FILENAME "@beginsWith /.well-known/acme-challenge/" "id:<n>,phase:1,pass,nolog,ctl:ruleEngine=Off"`.

### 3.3 Order against the fixed filter and the rest

The fixed filter (mod_rewrite `[F]` at translate-name) stays and runs independently; both can be on. ModSecurity phase 2 (request body) runs after translate-name, so a request the filter refuses never reaches the body rules. Server-level phase-1 rules may run before mod_rewrite; a request can then appear in both logs, which the panel shows as two entries. The address rules and passwords keep their own order. All of this is to be confirmed on a real Apache, as was done for the filter.

### 3.4 Request bodies

- `SecRequestBodyLimit` per virtual host = the site's PHP `post_max_size` (or the proxy's body limit) plus 1 MB, so ModSecurity never refuses an upload the site accepts.
- `SecRequestBodyNoFilesLimit` 1 MB (the default 128 KB refuses large WordPress block-editor saves, which are JSON and count as non-file body). See open question 6.
- `SecRequestBodyLimitAction Reject` (a padded body cannot slip past uninspected).
- `SecRequestBodyInMemoryLimit` 128 KB; larger bodies spool to `SecTmpDir`.
- `SecResponseBodyAccess Off`: the CRS response rules (950–959) mostly need it, and buffering every response costs memory a small server does not have. Leaks are the application's problem; this is said in the panel.

## 4. API and agent actions

All are closed, typed and strictly decoded like the rest of the registry ([security.md](security.md#agent-allowlist)). Turning protection down is a weakening, so every write is admin-only with a fresh second factor; API tokens cannot run them.

| Action | MinRole | Sensitive | Does |
|---|---|---|---|
| `modsec.status` | viewer | no | Installed or not, distribution supported or not, engine and CRS package versions, active and pending snapshot, last configuration test result, per-site summary (mode and blocked/detected counts for 24 h). |
| `site.modsec.get` | viewer (site-scoped) | no | The site's settings, the choices it may use (apps in the snapshot, removable ids that appeared in its log), notes (for example "Apache only"). |
| `site.modsec` | admin | **yes** | Set `mode`, `paranoia`, `threshold`, `app`, `methods`, `off_rules`, or turn off. Writes the files, runs `apache2ctl configtest` in the existing sandboxed `systemd-run`, reloads; puts the previous files back if either fails (the existing `applyFiles` path). |
| `site.modsec.log` | operator (site-scoped, like `site.logs`) | no | Parsed entries of the site's ModSecurity log (section 6). |
| `modsec.rules.promote` | admin | **yes** | Make the pending CRS snapshot active (test first, roll back on failure). |
| `modsec.rules.rollback` | admin | **yes** | Make the previous snapshot active again (kept until the next promote). Warns when the previous snapshot is older than a Debian security update. |
| `modsec.off` | admin | **yes** | Emergency switch: every site to off and the module disabled (`a2dismod security2`), per-site settings kept. One click from the Security page. |
| `modsec.check` | runs as the panel's `scheduler` actor (like `redis.unstick`) | no | Every 15 minutes and after any `apt` run started by the panel: configuration test with the active snapshot; detect a new CRS package version and make a pending snapshot; run the automatic fallback (section 7). Audited. |

Routes: `GET`/`PUT /api/v1/sites/{domain}/modsec`, `GET /api/v1/sites/{domain}/modsec/log`, `GET /api/v1/modsec`, `POST /api/v1/modsec/rules/promote|rollback`, `POST /api/v1/modsec/off`. `josjis export`/`apply` gets `modsec` later, under the same rules as the filter (it is not covered there yet either).

## 5. Memory and CPU

**There is no trustworthy published per-process memory figure** for ModSecurity v2 with CRS 3.3 on Apache, or for libmodsecurity3 on Nginx. What can be found:

- A 2020 benchmark of Nginx with ModSecurity v3 (3.1 experimental) and CRS 3.2, on a static response: about 107,000 requests/s without ModSecurity, about 26,800 with a light rule set and **about 810 with the full CRS**, latency 7.5 ms against 778 ms under load ([defanator/modsecurity-performance](https://github.com/defanator/modsecurity-performance/wiki)). That is the CPU cost of the rules when the response itself is free: per request it is in the order of a millisecond of CPU. Behind PHP, which takes tens to hundreds of milliseconds per WordPress page on a small server, the share is much smaller; for static files and cached pages it dominates.
- Anecdotal: one report of about 100 MB more RSS per Apache child with a vendor rule set (not CRS, not measured by PSS) ([Atomicorp forum](https://forums.atomicorp.com/viewtopic.php?p=26597)); one Coraza report of about 2 GB for 50 CRS instances, so roughly 40 MB per loaded copy of CRS in that engine ([coraza#975](https://www.github.com/corazawaf/coraza/issues/975)); reports of memory growing on each Nginx reload with rules loaded ([DirectAdmin forum](https://forum.directadmin.com/threads/help-needed-troubleshooting-fixing-memory-loss-issue.64336)).

Why Apache is the better fit for one loaded copy: the rule set is parsed in the Apache parent and shared copy-on-write with the children (event MPM, Debian's default, a few children). Per-site tuning through `SERVER_NAME` rules (section 3.2) keeps it at one copy however many sites there are. What grows per request is the transaction state and the buffered body (up to 128 KB in memory per concurrent request, then disk).

**Budget until measured:** the component gets an estimate of 40 MB in `tuning.Estimate` (to be replaced by the phase 0 measurement), so the existing install check counts it.

**On the 442 MB Debian 13 server** ([todo.md](todo.md#verified-on-a-real-server-lightsail-debian-13-442-mb-of-ram-2026-12-03)): with Nginx, PHP 8.4 and MariaDB it kept 252 MB available. Apache instead of Nginx costs about 20 MB more by the current estimates (30 against 10), leaving about 230 MB. A 40 MB ModSecurity would fit on paper. But: the numbers are estimates, a graceful reload briefly holds two configurations, and detection-only costs exactly as much as blocking (the rules still run). Honest statement for the panel on a Tiny-profile server: "It probably fits; it has not been measured on a server this small; watch the memory chart after turning it on." It stays the administrator's choice, with the install check as the guard. Phase 0 measures it before anything is built.

## 6. The log: where it goes and how the panel shows it

### On disk

- Per site, `SecAuditLog /var/log/apache2/josjis-<domain>.modsec.log` in the virtual host; `SecAuditEngine RelevantOnly`, `SecAuditLogType Serial`, `SecAuditLogFormat JSON` (Debian builds `mod_security2` against `libyajl`, so the JSON format should be there; **to confirm in phase 0**, fallback below).
- `SecAuditLogParts AHZ`: the audit header (time, client address, unique id, host, request line) and the rule messages. **Not** `B` (request headers: cookies, `Authorization`), not `C`/`I` (request body: login passwords), not `E`/`F` (response).
- The rule messages (`H`) still carry CRS's "Matched Data ... found within ARGS:pwd" excerpts, which can contain part of a password or a cookie. A Josjis phase-5 rule adds `sanitiseArg` for a fixed list of field names (`pwd`, `pass`, `password`, `passwd`, `user_pass`, `new_password`, `token`, `_wpnonce`) and `sanitiseRequestHeader:Cookie` and `Authorization`; the file is `0640 root:adm` like the other Apache logs; and the panel **never shows** the matched data (below).
- Rotation: Debian's own `apache2` logrotate rule covers `/var/log/apache2/*.log` (daily, 14 kept). A flood in detection mode can still grow a file within a day; the existing disk checks and alerts apply, and the panel shows the file size. See open question 7.

### In the panel (log injection)

Everything in the log after the timestamp can be chosen by the attacker (the target, the host name in an absolute target, the user agent, the matched data). So the agent, not the browser, turns lines into a small fixed structure, and the panel shows only that:

- The agent reads the tail (256 KB, like `site.logs`), splits on newlines, skips lines over 64 KB, decodes each line with `encoding/json` into a fixed Go struct (unknown fields ignored), and returns at most 200 entries.
- Per entry, only: time (parsed, else the entry is dropped); client address (`net.ParseIP`, else empty); method (one of a fixed list, else `OTHER`); path (at most 200 bytes, invalid UTF-8 and control characters replaced, shown with `textContent`, never as HTML); rule ids (six digits only, at most 10); total anomaly score (integer); result `blocked` or `detected`; host only if it equals one of the site's names, else the entry is dropped.
- Rule titles are **not** taken from the log. The panel names a rule by its id and Josjis's own table of CRS ranges (913 scanner, 920 protocol, 930 file inclusion, 932 command injection, 933 PHP, 941 cross-site scripting, 942 SQL injection, ...). The rule's own message text, the matched data and the user agent are never sent to the panel.
- If the JSON format turns out to be missing from the Debian build, the fallback is the error log's `ModSecurity:` lines, parsed with the same output struct and the same rules; the parser then anchors on the fixed `[id "NNNNNN"]` fields counted from the end, and the fuzz test (section 9) must pass on both formats before it ships.

## 7. Rule updates, staging and rollback

Risk: a CRS update (a Debian security update, installed unattended) that does not parse stops Apache at its next restart, taking every site down; one that parses but refuses real requests breaks sites that are in blocking mode, all at once and unseen.

Design: Josjis loads CRS from **its own snapshot** of the packaged rules, not from `/usr/share/modsecurity-crs` directly.

- When the component is installed, and whenever `modsec.check` sees a new `modsecurity-crs` package version, the agent copies `/usr/share/modsecurity-crs/rules` to `/var/lib/josjis-agent/crs/<package-version>/` (root-owned, 0644 files, 0755 folders, copied with the existing no-follow file operations), records the valid rule ids and the app exclusion files present, and runs `apache2ctl configtest` with a temporary base file that includes the new snapshot.
- **Update policy**, an administrator setting with two values:
  - `auto` (default): a new snapshot that passes the configuration test becomes active at once, so Debian's security fixes reach the sites without anyone acting. The previous snapshot is kept for one-click rollback. An alert (`modsec.rules.updated`) names both versions.
  - `hold`: the new snapshot stays pending, an alert asks for a review; `modsec.rules.promote` makes it active. While held, the panel shows "a security update of the rules is waiting" on the Security page.
- **Rollback**: `modsec.rules.rollback` makes the previous snapshot active. At most two snapshots are kept (a few MB).
- **Automatic fallback on a configuration failure only.** If the configuration test fails with the active snapshot (a broken update, a removed file, a foreign file in `/etc/modsecurity`), `modsec.check` first tries the previous snapshot; if that fails too, it disables the module (`a2dismod security2`), keeps every site's settings, reloads Apache, and sends an alert. Sites keep the fixed filter. Detection-only would not help here: a file that does not parse fails in both modes.
- **No automatic fallback on a spike of blocked requests.** It is tempting to switch blocking sites to detection-only when the block rate jumps after an update, but an attacker controls the block rate: sending attacks would switch protection off. A spike after an update only raises an alert (`modsec.spike`, with the top rule ids), and the administrator decides (roll back, or turn off one rule).
- **Staged enable for a site**: turning ModSecurity on always starts in `detect`; the panel offers `block` only after at least 24 hours in detection (it can be forced with the fresh code, with a warning), and shows what would have been refused in that time.

## 8. False positives: the workflow

1. Turn it on for one site: detection only, paranoia 1, threshold 5, the app package if the site is a known app.
2. Use the site normally for a day or more (admin pages, editor, uploads, the forms the visitors use). The panel's ModSecurity card lists "would have been refused" entries grouped by rule id, with the paths (escaped) and counts.
3. For each rule that fired on real use, in this order: choose the matching app package if not done; raise the threshold one step; turn off that one rule for this site (a button next to the entry; the id is checked against the removable ranges and the snapshot).
4. Switch to block. The card keeps showing refused requests; any refusal reported by a visitor is handled the same way.
5. Going back to detection or off is always one action (with the fresh code).

There is no "learning mode" that writes exclusions by itself: an attacker could teach it.

## 9. Tests

- **Validation**: every field outside its closed list is refused without side effects (joins `TestEveryActionRefusesHostileInputWithoutSideEffects` and `FuzzActionParams`); `off_rules` refuses unknown ids, ids outside the removable ranges, duplicates and more than 20; settings are refused on Nginx, Caddy and Ubuntu with a clear reason.
- **Rendering**: golden files for the base file, the sites file and the virtual host for every kind and preset, aliases, a site with ModSecurity off next to one with it on; checks that only constants and validated domains appear; unique rule ids; the challenge exemption present.
- **Apply and roll back**: a configuration test failure puts back the previous files (fake runner); the divert is created on install and removed on removal.
- **Snapshots**: copy with planted links and odd files in the source refused or skipped; id extraction from rule files; `auto` and `hold` policies; fallback order (previous snapshot, then module off) with a deliberately broken snapshot.
- **Log parser**: fuzzed with quotes, `[id "..."]` lookalikes in the path, newlines and `\r` in fields, ANSI escapes, invalid UTF-8, 1 MB lines, unknown JSON keys, duplicate keys, a host of another site; the output never contains anything outside the fixed struct, and the path is always at most 200 bytes.
- **Real Apache** (when `/usr/sbin/apache2` and `mod_security2` are installed, skipped otherwise, like the filter tests): the rendered virtual hosts for WordPress, Laravel, front-controller and static, each next to a twin with ModSecurity off; the filter's attack corpus is refused in block mode and logged in detection mode; the filter's legitimate WordPress corpus plus block-editor saves, media upload and admin-ajax is not refused at paranoia 1 with the `wordpress` package; the challenge path answers 200; an absolute request target with a foreign `Host` gets the target site's settings (`SERVER_NAME` check); the default virtual host has the engine off; a broken snapshot leaves Apache serving.
- **CRS regression tests**: the CRS project's `go-ftw` tests against the real Apache, run by hand in phase 0 and in CI only if the test files can be taken from the Debian source package (not fetched at test time).

## 10. Phased plan

**Phase 0: measure, no code shipped.** On the 442 MB Debian 13 server and a 1 GB Debian 12 server, with Apache, PHP-FPM, MariaDB and a WordPress site: PSS of the Apache parent and children (`smem`) with and without `mod_security2` + CRS 3.3 at paranoia 1 and 2; memory before and after 20 graceful reloads; latency and requests per second for the home page, a static file, `admin-ajax.php` and a REST call (`wrk`); the false-positive run of section 8 with and without the `wordpress` package; that `SecAuditLogFormat JSON` works in Debian's build; the `SERVER_NAME` behaviour. Result: real numbers in this document and in `tuning.Estimate`, and a go/no-go.

**Phase 1: Apache on Debian 12/13.** Component, divert, snapshots with `auto`/`hold`, per-site settings, the log card, alerts, rollback, the emergency off, the fallback on configuration failure, docs (access.md, security.md, threat-model.md, components.md).

**Phase 2 (maybe): Nginx on Debian 13.** Only if phase 0-style measurements on Nginx show no growth per reload worth worrying about and the CRS tests pass with the packaged connector. One rule set at `http` level, per-site tuning by the same `SERVER_NAME` rules, `modsecurity on|off` per server block.

**Not planned**: Caddy (needs a custom binary), Ubuntu 24.04 (unless open question 2 is answered otherwise), paranoia 3–4, free-text rules or exclusions, CRS 4 before a distribution packages it.

## 11. What the threat model gains and loses

- Gains: inspection of request bodies and headers, which the fixed filter never does; a maintained, much larger rule set with an anomaly score instead of single patterns.
- Loses: more C code parsing hostile input inside the Apache process (ModSecurity v2 has had memory-safety CVEs; it runs with Apache's privileges, not root); a new log file that can hold fragments of what visitors typed; a new way for a bad update to take sites down (mitigated by snapshots and the fallback, not removed).
- Unchanged: no free text reaches the web server; a compromised panel can only choose among the closed values above, so the worst it can do is turn the protection off or to detection, as it can already turn the filter off.

## 12. Open questions (with recommended answers)

1. **Apache only in phase 1?** Recommended: **yes.** Nginx's packaged connector is allowed by the rules but has known gaps and reload-memory reports; measure before offering it.
2. **Ubuntu 24.04?** Recommended: **not offered.** The packages are in `universe` with known unfixed CRS bypasses. Revisit for Ubuntu 26.04 if the packages move to `main`, or offer with a hard warning only if the server has Ubuntu Pro ESM-Apps enabled (detectable, but it adds a code path for a paid service).
3. **CRS 3.3 after upstream's end of support (Q3 2026)?** Recommended: **accept it, say it plainly** ("rules maintained by Debian's security team; upstream has moved to CRS 4"), and do not fetch CRS 4 from GitHub, which would break the installation rule. Revisit when Debian packages CRS 4.
4. **Rule update policy default: `auto` or `hold`?** Recommended: **`auto`** with the previous snapshot kept for rollback and an alert on every change. Security fixes then arrive without anyone acting; a bad update costs one click.
5. **Per-argument or per-path exclusions?** Recommended: **not in phase 1.** If asked for later, allow only an argument name matching `^[A-Za-z0-9_\-\[\]]{1,64}$` for one removable rule id, with a cap per site; never a path or regex.
6. **Request body limit for non-file bodies: 1 MB fixed, or a closed list (128 KB, 1 MB, 8 MB)?** Recommended: **1 MB fixed** in phase 1; widen to a list if a real site needs it.
7. **Audit log size cap beyond Debian's daily rotation?** Recommended: **no Josjis logrotate file in phase 1**; show the file size on the card and rely on the disk alerts. Add a `maxsize` rule only if phase 0 shows a detection-mode flood can fill a disk within a day.
8. **Offer it on a Tiny (< 512 MB) server at all?** Recommended: **yes, with the install check and a warning**, not a refusal; the administrator chose it, and the budget check already refuses when the estimate does not fit.
9. **Paranoia level 2 in the UI?** Recommended: **yes**, behind a note that it needs the false-positive workflow; never 3 or 4.
10. **Block only after 24 hours of detection?** Recommended: **yes as the default path**, with "switch to block now" allowed after the fresh code and a warning.
