# systemd units

Sandboxed units for the agent and the panel. A starting point for testing in a VM, not an installer.

```sh
sudo useradd --system --home-dir /var/lib/josjis --shell /usr/sbin/nologin josjis
sudo install -m 0755 josjis /usr/local/bin/josjis
sudo install -m 0644 josjis-agent.service josjis-panel.service /etc/systemd/system/
sudo systemctl daemon-reload

sudo -u josjis /usr/local/bin/josjis init-admin --data /var/lib/josjis
sudo systemctl enable --now josjis-agent josjis-panel
```

The panel listens on `127.0.0.1` only. From your machine:

```sh
ssh -L PORT:127.0.0.1:PORT you@server   # PORT: see /etc/josjis/panel.env (8888 on an install from before the port was chosen at random)
```

Then open `http://127.0.0.1:PORT`.

The panel unit passes `$JOSJIS_EXTRA` (unbraced, so it is empty and dropped when unset) to the panel. `josjis public enable` writes the flags of the opt-in public mode there, in `/etc/josjis/panel.env`; see [docs/public-mode.md](../../docs/public-mode.md).

Check the sandbox:

```sh
systemd-analyze security josjis-agent.service
systemd-analyze security josjis-panel.service
```

These units have not been verified on a real server yet. Test in a throwaway VM and adjust `SystemCallFilter` or `CapabilityBoundingSet` if an action fails.

To stop the newest agent audit entries from being deleted silently:

```sh
sudo chattr +a /var/lib/josjis-agent/audit.log
```
