# Several servers, one panel

One panel can manage other servers, and a site can share its traffic between servers. Both are off until you set them up.

## Managing another server

The root agent never listens on the network. A small **relay** does, as the unprivileged `josjis` user, and only for panels you authorize. The relay hands each request to the local agent over its usual unix socket, so the agent's checks (roles, second factor, strict parameters, audit log) run on that server exactly as for a local panel.

Trust is by pinning, like SSH host keys: each side stores the other's certificate fingerprint. There is no certificate authority.

On the **other server** (call it `web2`), after installing JosJis and starting its agent:

```sh
sudo -u josjis josjis relay-info                       # shows its fingerprint
sudo systemctl edit josjis-relay   # set the private address, see below
sudo systemctl enable --now josjis-relay
```

In the editor that `systemctl edit` opens, put the address this server shares with the others (use a drop-in, not the unit file: `josjis setup` and updates rewrite the unit file):

```
[Service]
ExecStart=
ExecStart=/usr/local/bin/josjis relay --listen 10.0.0.3:7443 --data /var/lib/josjis-relay --agent-socket /run/josjis/agent.sock
```

In the **panel**, open Servers (click the server name at the top right). Copy "This panel's fingerprint", then on `web2`:

```sh
sudo -u josjis josjis relay-authorize <panel fingerprint> main-panel
```

Back in the panel, add the server with its name, address and the fingerprint from `relay-info`, and confirm with a code. The panel connects first; nothing is saved unless the pinned certificate matches and this panel is authorized there. **Manage** switches every page to that server.

Revoke a panel by deleting its line in `/var/lib/josjis-relay/authorized`; it takes effect at once. The relay only listens on private addresses (loopback, private ranges, Tailscale, WireGuard) unless you pass `--allow-public`.

### What this trusts

The relay passes the panel's claims about the signed-in user and role to the agent, just as the local socket does. So a panel you authorize has full control of that server, and a compromised panel is a compromised fleet. Authorize only panels you run, keep the relay on a private network, and keep the servers' clocks in sync (sensitive actions require a second-factor confirmation within 5 minutes).

### Limits today

* Panel-side data is stored by site name, not by server: environment variables, webhooks and API tokens do not distinguish two servers that have a site with the same name. Use different site names per server for now.
* Updates, backups and every other action run on the server you have selected.
* The relay is a transport only. It does not copy sites, files or databases between servers.

## Sharing traffic between servers

Add a site of kind **Balance servers**: give it two to eight `address:port` upstreams and choose how to share:

| Mode | What happens |
|---|---|
| Round robin | Requests take turns. |
| Least busy | The server with the fewest active requests gets the next one. |
| Failover | The first server gets everything; the others only take over when it is down. |

Caddy checks each server every 10 seconds (`/` by default) and stops using one that fails twice; Nginx and Apache stop using a server after failed attempts and retry it later. A request that hits a dead server is retried on another, and a server that comes back is used again within about a minute.

Things you must provide:

* The backends must be reachable from the server that runs the web server, usually over a private network. An app that listens on `127.0.0.1` is not reachable from another machine; make it listen on its private address, and open that port to the entry server in the firewall.
* The same app and data on every server. JosJis does not replicate files or databases. Stateless apps and sites that use one shared database are the good fit.

### What this does not do

The entry server is still one machine: if it dies, the site is down. To survive that, point DNS at two entry servers (each with the same balanced site), or put a floating IP in front. Automatic failover of the entry server itself is not built.
