# Auto-heal

Auto-heal restarts a managed service that stopped. It is **off by default**, and an administrator turns it on **per service** (the System page, Auto-heal card).

## What it does

Once a minute the panel looks at each service whose rule is on and whose component is installed. If systemd reports it `failed` or `inactive`:

1. It sends the `service.down` alert (once per outage).
2. It calls the agent's existing `service.restart` as the `scheduler` user with the operator role. The agent's own checks apply: the service must be in the agent's fixed list.
3. It waits a few seconds and looks again. If the service is active, it sends `service.healed` and starts over.
4. If not, it tries again after a growing pause: the second attempt at least 2 minutes after the first, the third at least 5 minutes after the second. That is at most **3 attempts in 15 minutes**.
5. After the third attempt it **stops** for that service and sends `service.heal_failed`. It tries again only after the service has been seen running (by hand or by itself), which ends the outage. Turning the rule off and on again also starts over.

`activating`, `deactivating` and `unknown` states are not a verdict and are left alone, so a service that is still starting is not restarted.

## Maintenance (Pause)

An administrator can press **Pause** for a service in the Auto-heal card. A paused service is skipped completely (no alert, no restart) until it is **resumed** (the same button) or **started again from the panel** (the restart action on the services route clears the pause). The pause is stored with the panel's settings, so it survives a panel restart, and it is independent of the on/off rule. Pausing and resuming are audit entries `autoheal.pause` and `autoheal.resume`. While a component install or removal job is running, **every** service is skipped, because packages stop and start services on purpose; checks resume with the next minute after the job ends.

The panel has no separate "stop service" button today (a service is stopped from a shell, or removed through Components, which is a job and so is covered), so press Pause before stopping a service by hand.

## Which services

A closed list taken from the component catalog: the web servers (`nginx`, `caddy`, `apache`), databases and Redis (`mariadb`, `postgresql`, `redis`), every PHP-FPM version (`php8.x-fpm`) and `crowdsec`. Docker, Keepalived and the CrowdSec bouncer are not on the list, and fail2ban is not a Josjis component (CrowdSec is). A service whose component is not installed is not touched, and a stored rule for any other name is ignored.

It never edits configuration, never installs or removes anything, never runs a command of its own, and never restarts anything outside the list.

## Audit and alerts

Every attempt is written to the audit log as `autoheal.restart` by actor `scheduler` (target the service, result `ok` or `failed`, detail "attempt n of 3"); giving up is `autoheal.giveup`; switching a rule is `autoheal.set` by the administrator. The agent records the `service.restart` call as well.

Alerts go to the webhook under Notifications: `service.down` (held back for 15 minutes per service), `service.healed` and `service.heal_failed`.

## Limits and cautions

- A service you stop on purpose will be started again while its rule is on, unless you put it in maintenance first (below).
- A service that is installed but never enabled shows as `inactive`; leave its rule off.
- It heals this server only. It does nothing for servers added under Servers.
- Restarting cannot fix a broken configuration: after three failures the alert is the point, and the service's logs are where to look.

## API

`GET /api/v1/autoheal` (operator, session) lists the services with `installed`, `enabled`, and what the scheduler has seen (`state`, `down`, `gave_up`, `attempts`, `last_attempt`, `last_result`). `PUT /api/v1/autoheal/pause` (administrator, session) takes `{"service":"nginx","paused":true}`; rows also carry `paused`, and the list has `job_running`. `PUT /api/v1/autoheal` (administrator, session) takes `{"services":{"nginx":true}}`; a name outside the list is a 400 and only `true` entries are kept. API tokens do not reach either route.
