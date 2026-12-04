# Development

For people who want to build, test or change Josjis. If you only want to run it, the [README](../README.md) is the place to start.

## Build from source

Requires Linux and Go. The right Go toolchain is downloaded automatically.

```sh
go build -o josjis ./cmd/josjis

./josjis init-admin --data ./.dev-data        # create the first admin (prompts for a password)
./josjis panel --data ./.dev-data             # listens on 127.0.0.1:8888
```

To try the agent without root (development only):

```sh
./josjis agent --allow-non-root --panel-user "$(whoami)" \
  --socket ./.dev-data/agent.sock --audit ./.dev-data/agent-audit.log
./josjis panel --data ./.dev-data --agent-socket ./.dev-data/agent.sock
```

Verify an audit log at any time:

```sh
./josjis audit-verify --db ./.dev-data/panel.db
./josjis audit-verify --file ./.dev-data/agent-audit.log
```

## Tests and checks

```sh
make test     # go vet + go test -race
make vuln     # govulncheck
make ui       # regenerate the web UI from design/source (Node 20+, tools/build.mjs)
make ui-check # build it twice, check the output is identical
make e2e      # opt-in browser tests against a running panel (tools/e2e/README.md)
node tools/e2e/readme-shots.mjs   # retake docs/img/*.png from a panel with sample data (same JJ_* variables as make e2e)
make fuzz     # short fuzz run on the input validators
```

Tested end to end on Debian 13 in a 512 MB VM ([how](testing.md)). Release binaries are built in CI for linux/amd64 and linux/arm64 with SHA-256 checksums and a signed build provenance attestation ([how to verify](verifying-releases.md)). Hardened systemd units are in [`deploy/systemd`](../deploy/systemd).

## Layout

```
cmd/josjis/       the one binary: panel, agent, relay, setup, init-admin, audit-verify, rollback
internal/
  actions/        the agent's action list and parameter validation
  agent/          agent server, unix socket, peer credentials
  auth/           argon2id, TOTP, recovery codes
  audit/          hash-chained log
  web/            HTTP server and API (the pages are in web/static)
  relay/          mutual-TLS link between servers
  remote/         the panel's side of managing other servers
  notify/         webhook alerts
  ...
tools/            the web UI build: tools/build.mjs runs uibuild, fonts and livepages; tools/src (scripts and styles)
tools/e2e/        opt-in end-to-end tests (Chrome over DevTools, no dependencies)
deploy/systemd/   sandboxed unit files
docs/             design notes and decisions
```

## Where to read next

[Architecture](architecture.md) · [Security model](security.md) · [Threat model](threat-model.md) · [Decisions](decisions.md) · [Roadmap](roadmap.md) · [Versioning](versioning.md) · [API](api.md)
