# MCP server

`josjis mcp` is a [Model Context Protocol](https://modelcontextprotocol.io) server on standard input and output, so an AI assistant can look at your server. It talks to the panel with an API token, so it can never do more than a token can.

`PORT` is your panel's port (`/etc/josjis/panel.env`; reach it through your tunnel or private address).

```sh
JOSJIS_URL=http://127.0.0.1:PORT JOSJIS_TOKEN=jj_... josjis mcp
```

Example for a client that starts servers from a config file:

```json
{
  "mcpServers": {
    "josjis": {
      "command": "josjis",
      "args": ["mcp"],
      "env": { "JOSJIS_URL": "http://127.0.0.1:PORT", "JOSJIS_TOKEN": "jj_..." }
    }
  }
}
```

## Tools

Read only (token scopes in brackets): `server_status` [system:read], `list_sites` [sites:read], `service_status` [services:read], `list_components` [components:read], `list_databases` [databases:read], `list_backups` [backups:read], `firewall_status` [firewall:read], `hardening_check` and `crowdsec_status` [security:read], `check_for_update` [update:read], `site_deployments` [deployments:read].

With `--allow-write`: `restart_service` [services:write], which briefly interrupts one managed service.

There is no tool to run a command, install, delete, change the firewall, read a secret or do anything that needs an authenticator code. Those are not left out by accident: a token cannot do them, and the server does not try.

## How it stays safe

* **Least privilege by token.** Make a token with only the scopes you want the assistant to have. Read scopes are enough for everything except `restart_service`.
* **No write tools by default.** They are not even listed without `--allow-write`, and a call to one is refused before any request is made.
* **Arguments are checked.** Service names and domains are validated, anything not declared in a tool's schema is refused, and values are escaped in URLs, so an argument cannot point a request somewhere else.
* **Results are data.** The server's text (site names, log lines, hardening advice) is returned for the assistant to read; the server's `instructions` tell the client not to treat it as instructions. Treat a site or file name from an untrusted source the way you would treat any text an attacker could write.
* **Bounded.** One message per line up to 1 MB; answers are cut at 64 KB; batches are refused.
* **Plain http only to your own machine or network**, as for the command line.

Protocol: JSON-RPC 2.0 messages, protocol versions 2024-11-05, 2025-03-26 and 2025-06-18; `initialize`, `ping`, `tools/list` and `tools/call`.
