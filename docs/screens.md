# Design screens

> This is the original design plan. The running panel has been redesigned since: tiles, tables, dialogs, and paging instead of the 40 screens below (the colours, the fonts and the idea are the same). The navigation the panel has today is in the next section; the rest of this page is the plan and is kept for the reasons behind it.

## Navigation today

- **Top menu**: Dashboard, Sites, Databases, Docker, Security, Components, Backups, Logs, Settings. The logo and the name are at the left. At the right, a server menu (a radio list of the servers you manage, and "Manage servers…") and a round avatar with Account and Sign out. The header stays at the top while a page scrolls.
- **A website** opens as a page with tabs: Overview, Deployments, Environment, Files, WordPress (PHP sites) and Protection. "Add website" and "Add database" are dialogs.
- **Security** has Firewall, Hardening and Agent permissions as tabs next to the title; **Settings** has General, API tokens, Account, Updates and Notifications.
- **Servers** is reached from the server menu. Pages change without reloading, and a long list is shown in pages.
- Anything that changes something asks for a fresh authenticator code in a dialog.

The UI design lives in a canvas artifact: https://claude.ai/artifact/FwuBjNBXgBQSsHpczp7qct

- **Page 1**: SSH vault app (light and dark).
- **Page 2 ("Server panel")**: server panel, light version, 40 screens.
- **Page 3 ("Server panel · Dark")**: server panel, dark version, the same 40 screens.

Style: colorful bento tiles (lime, lilac, peach, sky) on a cream background, large typography (Bricolage Grotesque, DM Sans, DM Mono), a black pill-shaped top menu. Light and dark versions are available.

## Designed screens

| # | Screen | Related feature |
|---|---|---|
| 1 | Dashboard | Dashboard |
| 2 | Websites | Websites |
| 3 | Firewall and SSH | Security |
| 4 | Add component | Component catalog with estimated RAM (replaces "One-click apps") |
| 5 | Databases | Databases |
| 6 | File manager | File manager |
| 7 | Docker containers | Docker |
| 8 | Tasks and backups | Scheduled tasks and backups |
| 9 | Logs | Logs |
| 10 | Panel settings | Users and access, audit log |
| 11 | Sign in | Login with 2FA |
| 12 | Add website | Add website |
| 13 | First-run setup | Wizard to choose web server, runtime, database, with RAM budget and tuning profile |
| 14 | Deploy from Git | Connect repo, read-only deploy key, runtime detection, build command |
| 15 | Deployments | Live build log, deploy stages, release list and rollback |
| 16 | Environment variables | Encrypted env vars per app, masked values |
| 17 | Components and tuning | Installed components, RAM cost, configuration diff before applying |
| 18 | Hardening check | Server hardening score and checklist |
| 19 | Agent permissions | List of actions the agent may perform |
| 20 | API tokens | Create and revoke tokens, scopes, expiry, IP restriction |
| 21 | Approvals | Pending requests from the API, approved with 2FA |
| 22 | Empty dashboard | Freshly installed panel: no components yet, prompt to start setup |
| 23 | Setup step 1 | How to access the panel (SSH tunnel, WireGuard, Tailscale, Headscale) and 2FA setup |
| 24 | Setup step 3 | Choose a tuning profile and see what will be written |
| 25 | Setup step 4 | Installation progress and log |
| 26 | Confirm dangerous action | Delete confirmation by typing the name and a 2FA code |
| 27 | New database | Create database and user, password shown once |
| 28 | New task | Create a cron job with schedule, user, and time limit |
| 29 | Restore backup | Choose a restore point, safety snapshot, 2FA |
| 30 | Settings: PHP-FPM | Version tabs (8.4, 8.3), memory and upload limits, opcache, extensions, pending changes column |
| 31 | Settings: Nginx | Workers, compression, request limits, HTTP/3, hide version |
| 32 | Settings: PostgreSQL | Memory, connections, extensions, slow query log, localhost-only access |
| 33 | Settings: MySQL | InnoDB, connections, slow query log, charset |
| 34 | Settings: Redis | Memory limit, eviction, persistence, password |
| 35 | Settings: Node.js and Go | Default version, package manager, per-app memory limit, restart policy |
| 36 | Settings: Docker | data-root, log limits, live-restore, userns-remap, cleanup |
| 37 | Settings: CrowdSec | Detection scenarios, ban duration, bouncers, whitelist |
| 38 | Install PHP | Choose one or more versions (8.4, 8.3, 8.2, 8.1 which is EOL) and extensions |
| 39 | Install Node.js | Choose versions (24, 22 LTS, 20, 18 EOL) and package manager |
| 40 | Install MongoDB | Choose a version and safe initial settings |

**Page 3** contains the dark version of all panel screens (numbers 1 to 40), with the same navigation flow.

Screens 30 to 40 are built from a single themed layout (`PanelKit` and `PanelInstallKit`) that is reused, so the light and dark versions always stay consistent.

Change notes: Add website is now two steps (screen 12, then 14), the top menus are linked together as a clickable prototype, and the product name on all screens is Josjis.

## Navigation flow

- **Top menu**: Dashboard, Sites, Databases, Files, Docker, Security, Components, Tasks, Logs, Settings. A round button at the top right for Sign out.
- **Sub-tabs**:
  - Sites: Websites, Deployments, Environment.
  - Security: Firewall, Hardening, Agent permissions.
  - Settings: General, API tokens, Approvals.
- **Website list**: the domain name opens Deployments, the settings icon opens Environment, the folder icon opens Files.
- **Add website**: Sites, Add website step 1, step 2 (Git), then Deployments.
- **Components**: Components, Add component (catalog).
- **Databases**: Databases, New database. The Delete button opens a confirmation with name and 2FA.
- **Tasks and backups**: Tasks, New task, or Restore backup.
- **Getting started**: Sign in, the "Start setup" link, wizard step 1 (access and 2FA), 2 (components), 3 (tuning), 4 (installation), then Dashboard. Steps 2 and 3 have a Back button.
- **Empty panel**: Empty dashboard, Start setup (step 2).
- Actions that need 2FA in place (Reveal env var, Approve) stay on the same screen, with no separate dialog.

Example scenarios: the wizard screens show a new 512 MB server. The other screens show a running server (8 GB, with many components installed).

## Screens still to add

| Screen | Purpose |
|---|---|
| Mobile view | Panel for narrow screens |
| Error and loading states | Failed build, service down, empty lists, skeletons |
| Advanced screens | Website and SSL details, user list and invitations, change password |

## Changes to existing screens

- **Firewall and SSH** screen: the IP protection card uses CrowdSec, plus a new status for panel access over a private network.
- **Dashboard** screen: the services card already uses CrowdSec. Its list will later need to follow the components the user actually chose, not a fixed list.
- **Firewall and SSH** screen: the CrowdSec label has been applied.

## Companion app: SSH vault

Page 1 of the canvas holds the design of a vault app for storing SSH accounts (light and dark). This is a separate project. A possible idea: the vault stores access to the user's panels and servers.
