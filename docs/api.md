# API

The panel exposes a JSON REST API for everything that can be done through the UI. The goal is automation (CI, scripts, your own tooling) without opening a shortcut around the security rules.

## What is implemented today

The rest of this document is the design. These endpoints exist now, under `/api/v1`. Bearer tokens (`Authorization: Bearer jj_...`) reach only the routes marked **token**; everything else needs a browser session. A token is never more than an operator, can never run an action that needs a second factor, and every change made with one is audited first.

| Endpoint | Role | Notes |
|---|---|---|
| `GET /system` | viewer | **token** `system:read` |
| `GET /services/{service}`, `POST /services/{service}/restart` | viewer, operator | **token** `services:read`, `services:write` |
| `GET /components` | viewer | **token** `components:read` |
| `POST /components/{id}/install`, `/remove` | admin | second factor, runs as a job |
| `GET /jobs/{id}` | admin | state of a background task |
| `GET /sites` | viewer | **token** `sites:read` |
| `POST /sites`, `DELETE /sites/{domain}` | admin | second factor |
| `GET /sites/{domain}/deployments` | operator | releases, which one is live |
| `POST /sites/{domain}/deploy`, `/rollback`, `/deploy-key` | admin | second factor; deploy runs as a job |
| `GET /sites/{domain}/env`, `PUT`/`DELETE /sites/{domain}/env/{name}`, `POST .../reveal` | admin | second factor; values are never listed |
| `POST /sites/{domain}/options`, `/codemode`, `/isolate`, `/unisolate`, `/rotate` | admin | second factor; isolation, shell functions, network limits, read-only code |
| `POST /sites/{domain}/wordpress/verify`, `/wordpress/plugins`, `/scan` | operator | reports, run as tasks; no second factor |
| `POST /sites/{domain}/wordpress/update`, `POST /backups/{file}/restore`, `POST /sites/{domain}/tls` | admin | second factor; tasks |
| `GET/POST /webserver` | viewer, admin | which web server sites are written for |
| `GET /databases`, `POST /databases`, `POST /databases/{engine}/{name}/drop` | operator, admin | create and drop need a second factor |
| `GET`/`POST /tokens`, `DELETE /tokens/{id}` | admin | session only, create needs a second factor |
| `GET /users`, `GET /audit`, `GET /settings`, `GET /me` | admin, admin, viewer, viewer | session only |
| `POST /auth/login`, `/totp`, `/recovery`, `/reauth`, `/logout` | | sign-in and second-factor confirmation |

## Principles

1. **One path.** The UI and the API use the same service layer, and both can only request actions from the agent's fixed list ([security.md](security.md)). The API has no more privileges than the UI.
2. **No new ports or processes.** The API runs in the same binary and listener as the panel, so it adds no footprint ([performance.md](performance.md)). Its reach is the same as the panel's: `127.0.0.1` or a private network.
3. **Narrowly scoped tokens.** A token only has the scopes it was granted, not full account access.
4. **Dangerous actions require a human.** Tokens cannot do 2FA, so sensitive actions must be approved in the UI.
5. **Everything is logged** in the audit log, with the actor (user or token) and IP address.
6. **Clear contract.** The OpenAPI specification is embedded in the binary.

## Basics

| Item | Rule |
|---|---|
| Base path | `/api/v1` |
| Format | JSON (`application/json`), UTF-8 |
| Specification | `GET /api/v1/openapi.json` (embedded in the binary) |
| Versioning | In the URL. A breaking change means `v2`; the old version stays live with an announced transition period |
| Time | RFC 3339, UTC |
| Pagination | Cursor-based: `?limit=50&cursor=...` |
| Errors | RFC 9457 (`application/problem+json`): `type`, `title`, `status`, `detail`, `instance` |
| Validation | Strict schemas. Unknown fields are rejected, no mass assignment, body size is limited |
| Idempotency | `POST` supports the `Idempotency-Key` header |
| Long-running operations | Return `202 Accepted` with a job id (see Jobs) |

## Authentication

### API tokens

- Created in the UI (Settings, API tokens) or through the API by an Admin.
- Sent as `Authorization: Bearer <token>`.
- Format: a recognizable prefix, an id, and a 256-bit random secret. Example shape: `jj_<id>_<secret>`.
- **The secret is shown only once.** Only its hash is stored on the server.
- Each token has: a name, scopes, a maximum role, an expiry, an optional list of allowed IPs, and a last-used time.
- Can be revoked at any time, effective immediately.
- No token is valid forever by default. The default lifetime is 90 days.

### UI sessions

UI sessions use a cookie and a CSRF token, not an API token. An API token cannot be used to create a UI session, and vice versa.

## Scopes

Scopes take the form `resource:action`. A token may only use scopes that do not exceed its creator's role.

| Scope | Allows |
|---|---|
| `system:read` | Metrics, service status, server info |
| `sites:read` | View websites and their status |
| `sites:write` | Create and modify websites |
| `deploy:write` | Trigger deploys, rollbacks, and manage env vars |
| `db:read` / `db:write` | View and manage databases |
| `backup:read` / `backup:write` | View and create backups |
| `tasks:write` | Manage cron jobs |
| `logs:read` | Read logs |
| `audit:read` | Read the audit log |
| `admin:*` | Sensitive actions only (see below). Not granted by default |

For example, a CI token only needs `deploy:write` and `sites:read`.

## Sensitive actions and approval

Actions that require 2FA re-confirmation in the UI cannot simply be run by a token:

- `vhost.delete`, `db.delete`, firewall changes, `component.install`, `user.create`, and similar actions in [security.md](security.md).
- A token without `admin:*` receives `403` for these actions.
- A token with `admin:*` creates a **pending request** (`202`, status `pending_approval`). The action runs only after an Admin approves it in the UI with 2FA. Requests expire after a short time.
- Approvals and rejections are recorded in the audit log.

## Limits

- Rate limits per token and per IP, with `RateLimit-*` headers in responses.
- Limits on request size and items per page.
- Repeated invalid token attempts temporarily block the IP.
- Responses never contain secrets (env var values, database passwords, other tokens).

## Resources

Endpoint summary. The full list is in the OpenAPI specification.

### System and components

| Method | Path | Purpose | Scope |
|---|---|---|---|
| GET | `/system` | Server info, tuning profile | `system:read` |
| GET | `/system/metrics` | CPU, RAM, disk, network | `system:read` |
| GET | `/components` | Available and installed components | `system:read` |
| POST | `/components/{id}/install` | Install a component (sensitive) | `admin:*` |
| GET | `/services` | Service status | `system:read` |
| POST | `/services/{id}/restart` | Restart a service | `sites:write` |

### Websites and deploys

| Method | Path | Purpose | Scope |
|---|---|---|---|
| GET | `/sites` | List websites | `sites:read` |
| POST | `/sites` | Create a website | `sites:write` |
| GET | `/sites/{id}` | Website details | `sites:read` |
| PATCH | `/sites/{id}` | Update settings | `sites:write` |
| DELETE | `/sites/{id}` | Delete a website (sensitive) | `admin:*` |
| POST | `/sites/{id}/deployments` | Start a deploy | `deploy:write` |
| GET | `/sites/{id}/deployments` | Deploy history | `sites:read` |
| POST | `/sites/{id}/rollback` | Roll back to the previous release | `deploy:write` |
| GET | `/sites/{id}/env` | List env var names (no values) | `deploy:write` |
| PUT | `/sites/{id}/env/{name}` | Set an env var (value is write-only) | `deploy:write` |

### Databases and backups

| Method | Path | Purpose | Scope |
|---|---|---|---|
| GET | `/databases` | List databases | `db:read` |
| POST | `/databases` | Create a database and user | `db:write` |
| DELETE | `/databases/{id}` | Delete a database (sensitive) | `admin:*` |
| POST | `/databases/{id}/backups` | Back up now | `backup:write` |
| GET | `/backups` | List backups | `backup:read` |
| POST | `/backups/{id}/restore` | Restore (sensitive) | `admin:*` |

### Tasks, logs, audit

| Method | Path | Purpose | Scope |
|---|---|---|---|
| GET / POST | `/tasks` | List or create cron jobs | `tasks:write` |
| POST | `/tasks/{id}/run` | Run now | `tasks:write` |
| GET | `/logs/{source}` | Read a log (from the tail, paginated) | `logs:read` |
| GET | `/audit` | Audit log | `audit:read` |

### Administration

| Method | Path | Purpose | Scope |
|---|---|---|---|
| GET / POST | `/tokens` | List or create tokens | `admin:*` |
| DELETE | `/tokens/{id}` | Revoke a token | `admin:*` |
| GET / POST | `/users` | List or create users | `admin:*` |
| POST | `/users/{name}`, `/users/{name}/reset` | Change role or disabled state; reset sign-in | `admin:*` |
| GET | `/account`, `/account/sessions` | Own details and sessions | session only |
| POST / DELETE | `/account/password`, `/account/recovery`, `/account/sessions/...` | Change password, new recovery codes, end sessions | session only |
| GET | `/approvals` | Requests awaiting approval | `admin:*` |
| GET | `/security/permissions` | Every action the agent can run, with role and description | session only (admin) |
| GET | `/security/hardening` | Read-only hardening checklist | session only (operator) |
| GET / POST | `/update`, `/update/apply`, `/update/rollback` | Check for, install or undo an update | session only (check: operator; others: admin, fresh 2FA) |
| GET / POST | `/notifications`, `/notifications/test` | Webhook for alerts (the address is write-only) | session only (admin) |
| GET / POST / DELETE | `/sites/{domain}/webhook` | Status, turn on (returns the secret once) or off | session only (status: operator; others: admin, fresh 2FA) |
| POST | `/hooks/{domain}` | Receives a GitHub or GitLab push (no session; signed) | signature |
| GET / POST | `/sites/{domain}/files`, `/files/{read,write,upload,mkdir,delete,rename}` | File manager (PHP sites, files up to 256 KB) | session only (admin, fresh 2FA except listing) |
| GET / POST | `/docker`, `/docker/containers`, `/docker/containers/{name}/{start,stop,restart,remove}`, `/docker/containers/{name}/logs` | Containers created by the panel | session only (admin, fresh 2FA) |
| GET / POST / DELETE | `/servers`, `/servers/{name}`, POST `/servers/select` | Other servers this panel manages | session only (list, select: viewer; add, remove: admin, fresh 2FA) |
| POST | `/sites/{domain}/wpcron` | WordPress cron from a systemd timer | session only (admin) |

## Jobs

Long-running operations (deploy, backup, component installation) return `202` with a job id.

| Method | Path | Purpose |
|---|---|---|
| GET | `/jobs/{id}` | Status: `queued`, `running`, `succeeded`, `failed`, `pending_approval` |
| GET | `/jobs/{id}/events` | Log and progress stream via Server-Sent Events |
| POST | `/jobs/{id}/cancel` | Cancel if possible |

## Webhooks

- **Incoming**: a dedicated endpoint for Git webhooks (`/hooks/git/{site}`), verified with an HMAC signature. Does not use API tokens.
- **Outgoing** (later): the panel sends events (deploy succeeded or failed, backup failed, security alerts) to a user-configured URL, with an HMAC signature.

## Example

Deploy from CI:

```bash
curl -sS -X POST "http://127.0.0.1:8888/api/v1/sites/shop/deployments" \
  -H "Authorization: Bearer $PANEL_TOKEN" \
  -H "Idempotency-Key: $(uuidgen)" \
  -H "Content-Type: application/json" \
  -d '{"ref": "main"}'
```

Response:

```json
{
  "job": { "id": "job_01J...", "status": "queued" },
  "links": { "events": "/api/v1/jobs/job_01J.../events" }
}
```

## Clients and SDKs

- The OpenAPI specification allows generating clients for any language.
- A small CLI (`panelctl`, another mode of the same binary) talks to the same API. It adds no dependencies.

## Deliberately omitted

- **No "run shell command" endpoint.** It would violate the panel's core security principle.
- **No GraphQL**: heavier, and it widens the attack surface.
- **No tokens without an expiry** by default.
- **No reading secrets through the API** (env var values, database passwords).

## Open questions

- Whether tokens may be created without an IP restriction, or whether an IP restriction is mandatory for certain scopes.
- Approval lifetime for sensitive actions (for example 10 minutes).
- Whether `panelctl` connects over a local unix socket (authenticating by file permissions) or over HTTP like any other client.
- Compatibility policy: how long old API versions remain supported.
