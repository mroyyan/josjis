# Prometheus endpoint

Josjis can serve its health numbers to a Prometheus server (or anything that reads the Prometheus text format). It is **off by default** and needs its own read-only token.

## Turning it on

1. Monitoring page, Prometheus card: an administrator turns the endpoint on. (Or `PUT /api/v1/metrics/prometheus/settings` with `{"enabled":true}` from a session.)
2. Tokens page: create a token with the single scope `metrics:read`. It needs a fresh second factor like any token. A `metrics:read` token cannot be combined with another scope or with a site limit.
3. Point the scraper at the panel, with the token as a bearer token:

```yaml
scrape_configs:
  - job_name: josjis
    metrics_path: /api/v1/metrics/prometheus
    scheme: https            # the panel is normally reached through an SSH tunnel or a private network
    authorization:
      type: Bearer
      credentials_file: /etc/prometheus/josjis.token
    static_configs:
      - targets: ["panel.example.net:8888"]
```

The panel only accepts requests whose Host header it serves (see [security.md](security.md)); scrape through the address you already use for the panel.

## What it answers

`GET /api/v1/metrics/prometheus` returns `text/plain; version=0.0.4` (text exposition format). The answer is cached for 15 seconds, so a short scrape interval does not become a stream of agent calls; scrape every 30 or 60 seconds.

| Metric | Type | Meaning |
|---|---|---|
| `josjis_agent_up` | gauge | 1 if the agent answered during the scrape. When 0, the agent based series below are missing |
| `josjis_cpu_cores` | gauge | Number of cores |
| `josjis_load1`, `josjis_load5`, `josjis_load15` | gauge | Load averages |
| `josjis_cpu_load_ratio` | gauge | 1-minute load divided by cores (the figure the CPU alert uses) |
| `josjis_memory_total_bytes`, `josjis_memory_available_bytes`, `josjis_memory_used_ratio` | gauge | Memory |
| `josjis_disk_total_bytes`, `josjis_disk_used_bytes`, `josjis_disk_used_ratio` | gauge | The disk holding `/` |
| `josjis_network_receive_bytes_total`, `josjis_network_transmit_bytes_total` | counter | Bytes over all interfaces except loopback since boot |
| `josjis_uptime_seconds` | gauge | Seconds since boot |
| `josjis_sites` | gauge | Number of sites |
| `josjis_certificate_days_left{site}` | gauge | Days until a site's certificate expires (negative once expired); sites without a certificate are left out |
| `josjis_alert_firing{alert="cpu"\|"memory"\|"disk"}` | gauge | 1 while a resource alert from the Monitoring page is raised. Appears after the first sample of the panel's sampler |
| `josjis_service_up{service}` | gauge | 1 if a managed service (installed web server, PHP-FPM version, database, Redis, CrowdSec, Docker, Keepalived) is active, 0 if stopped or failed |

Examples of alert rules: `josjis_certificate_days_left < 14`, `josjis_service_up == 0`, `josjis_alert_firing == 1`, `josjis_agent_up == 0`.

## What it never does

- It is not reachable with a browser session or with any other token, and a `metrics:read` token reaches no other route. Every other route answers it 401 or 403.
- Anything wrong with the token (unknown, revoked, expired, owner disabled) is a plain 401, counted against the sign-in attempt budget like other bad tokens.
- It reports only numbers and the names an administrator already sees on the Certificates and Components pages (site domains as the `site` label, service names). No secrets, paths, log lines, users or addresses.
- While it is switched off, a valid token gets 404.
