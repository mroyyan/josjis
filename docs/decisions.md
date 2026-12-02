# Decisions

## Decided

| Decision | Rationale |
|---|---|
| Open source, personal project, not for sale | Focus on its own goals; open code builds trust |
| Self-hosted, the panel is installed on the user's server | Data and credentials never pass through third parties |
| Panel is empty on install, the user chooses components | Clean server, small attack surface |
| Security takes priority over features | The panel has root access, so it is a target |
| Panel access through a private network (Tailscale first) | The panel port is not visible from the internet |
| CrowdSec for IP protection | Community blocklists, agent and bouncer architecture |
| Driver architecture per category | Add components without changing the core |
| Go, one binary with two modes (panel and agent) | Static binary, lightweight, easy to audit |
| Static pages built from the designs, small vanilla JS on the JSON API, embedded | No framework or third-party script, one API for UI and tokens, strict CSP without inline code, no Node on the server |
| Pure-Go SQLite for panel data | No database server, binary stays static |
| First access through an SSH tunnel, panel on `127.0.0.1` | No extra software, not visible from the internet |
| No default components: everything is chosen by the user | Matches the empty-panel concept |
| Components come only from the distribution's own repositories | Signed and patched by the distribution. So no MongoDB or OpenLiteSpeed (neither is packaged there) |
| An install that would not fit in memory is refused unless forced | A kernel out-of-memory kill takes the database down; a refusal costs nothing. Measured on 256 and 512 MB servers |
| Installed services are tuned to the server's RAM | The panel must never feel heavy |
| JSON REST API in the same binary and listener | No new process or port, no added footprint |
| UI and API share the same service layer and agent action list | The API has no more privileges than the UI |
| Tokens cannot run sensitive actions at all (an approval workflow was designed, not built) | Tokens cannot do 2FA |
| No shell command endpoint and no GraphQL | Reduces the attack surface |

## Undecided

### 1. How apps run: native or container

Not a panel decision, but a per-app user choice. What remains to be decided is whether the first runtime driver (Go) supports both from the start or native first. Native is lighter, containers are better isolated.

### 2. Optional private network

An interface not locked to a single provider is already decided. Still open: which component gets its driver written first (WireGuard, Tailscale, or Headscale).

### 3. Tuning profile thresholds

The RAM limits for the Tiny, Small, Medium, and Large profiles in [performance.md](performance.md) are preliminary and need adjusting based on measurements.

### 4. How components are installed

From the distro's official package repo and the project's official repo, with signature verification. The supported distros still need to be decided (Ubuntu LTS and Debian first).

### 5. PHP support

PHP has no build step. The deploy model needs to be decided (file sync, `composer install`, one FPM pool per website).

### 6. Panel data storage

Local SQLite. A backup plan and data-key encryption are needed.

### 7. License

GNU AGPL-3.0. It is OSI-approved open source, allows commercial hosting of apps on the panel, and requires modified versions that are distributed or run as a network service to publish their source.

### 8. Name

The project name is decided: **Josjis** (Josjis Server Panel). The SSH vault app on page 1 of the design is named Josjis Vault.

### 9. Several PHP versions

Debian 13 packages only PHP 8.4, so side-by-side versions (8.1, 8.2, 8.3, 8.5) need a repository from outside the distribution: sury.org on Debian, the ondrej PPA on Ubuntu. That breaks the rule that components come only from the distribution (see Decided), because those packages are installed as root and signed by a third party. Options: (a) only what the distribution packages, with a version chosen per site; (b) an explicit "enable the PHP versions repository" step that explains the risk, asks for a fresh code and pins the signing key's fingerprint in the program. Undecided; on the [roadmap](roadmap.md).
