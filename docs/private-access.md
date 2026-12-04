# Reaching the panel through a private network

Josjis keeps its control panel **closed to the internet**. You choose how you get in. Three ways keep it closed; a fourth ([public mode](public-mode.md)) opens the sign-in page to everyone and is for people who know why they want that.

| Choice | In one line | Who should pick it |
|---|---|---|
| **SSH tunnel** | One `ssh` command on your computer opens a private path to the panel. Nothing to install. | Most people, and anyone unsure. It already works. |
| **WireGuard** | Your server and your devices form a small private network. Scan a QR code once, then switch the tunnel on when you need the panel. | You want the panel on your phone and laptop without typing a command. You are happy to open one UDP port. |
| **Tailscale** | The same idea, run by Tailscale's free service. Sign in on the server and on your device. | You already use Tailscale, or you want the easiest sign-in and no firewall port. You accept a third-party account. |

In all three the panel listens on a private address only (`127.0.0.1` for the tunnel, `10.88.0.1` for WireGuard, your `100.x.y.z` Tailscale address). The internet cannot reach it. The address starts with `http://` on purpose: inside an SSH tunnel, a WireGuard tunnel or Tailscale the traffic is already encrypted end to end, and a certificate would only add warnings. (A passkey needs `https://`, so on these addresses sign in with the authenticator code.)

**Status:** WireGuard and Tailscale are built and unit-tested with fakes. Neither has been run on a real server yet; the SSH tunnel is what the real-server tests used.

The installer asks (see [What the installer shows](installer-screens.md) for the exact screens), or you choose by hand:

```
sudo sh install.sh --access wireguard --client phone
sudo sh install.sh --access tailscale
sudo josjis access wireguard enable      # on a server that is already installed
sudo josjis access tailscale enable
sudo josjis access ssh enable            # back to the tunnel
sudo josjis setup --access wireguard     # what the installer runs for you (also --access tailscale|public)
sudo josjis access status
```

Only one way is on at a time. Running one of the `enable` commands later **switches cleanly**: the previous way's address, firewall rule, systemd drop-in and key files are removed first, and if the new way cannot start (for example the kernel has no WireGuard) the old one is left as it was. Changing the way is done on the server only, never from the panel (the panel can show the current way: Settings, or `GET /api/v1/panel/access`).

## SSH tunnel

Nothing to install. After the install, on your computer:

```
ssh -L 23456:127.0.0.1:23456 ubuntu@SERVER-IP
```

(the installer prints this line with your real port and user), leave it running, and open `http://127.0.0.1:23456`. Close the window and the panel is unreachable again.

## WireGuard

### Set it up

```
sudo josjis access wireguard enable --client phone
```

(or `sudo sh install.sh --access wireguard --client phone` for a new server; without `--client` the first device is called `first-device`). What happens, and what you see:

1. If WireGuard is missing, Josjis installs `wireguard-tools` (and `qrencode`, for the QR code) from **your distribution** with `apt` and nothing else. If the server's kernel has no WireGuard (some container servers), it stops and tells you before changing anything; use the SSH tunnel or Tailscale.
2. It makes a private network `10.88.0.0/24` (this server is `10.88.0.1`); if something on the server already uses those addresses it takes the next free `10.x` network. Existing network interfaces are never touched. `--subnet 10.77.5.0/24` picks one yourself.
3. It picks a random free **UDP** port (never WireGuard's usual 51820), writes the server key to `/etc/wireguard` (root only), starts the interface `wg-josjis` and sets the panel to listen on `10.88.0.1` on its usual port.
4. If this project's host firewall is on, it opens only that UDP port.
5. It makes the key for your first device and shows it **once**: a QR code and the same thing as text, with a warning in plain words.

The key is the key to the panel. It is **not stored on the server** (only the device's public part is), so it cannot be shown again; if you lose it or it leaks, remove that device and add it again. Clear the screen afterwards (`clear`).

### Put it on your devices

- **Phone or tablet:** install the free WireGuard app (App Store, Google Play), tap **+**, **Scan from QR code**, scan the code on the screen, name it, switch it on.
- **Computer:** install WireGuard from <https://www.wireguard.com/install/>. Copy the text between the two lines (`----- begin phone.conf -----` and `----- end ...`) into a new file called `phone.conf`. In the app: **Import tunnel(s) from file**, then **Activate**. On Linux: `sudo wg-quick up ./phone.conf`.

Only the panel's address goes through the tunnel; the rest of your device's traffic is not touched.

### Open the port in your cloud firewall

This server's own firewall is handled, but your cloud provider has its own, which Josjis cannot reach. Open **only the UDP port shown** to everyone (Lightsail: *Networking*, *IPv4 Firewall*, *Add rule*, Custom, UDP; EC2: the security group, an inbound rule, Custom UDP). Do **not** open any TCP port for the panel. A UDP port that has no matching key does not answer at all.

### Then

Switch the tunnel on and open `http://10.88.0.1:PORT` (the exact address is printed). Create the administrator and start the services if you have not yet:

```
sudo -u josjis josjis init-admin --data /var/lib/josjis
sudo systemctl enable --now josjis-agent josjis-panel
```

### More devices, lost devices, going back

```
sudo josjis access wireguard add-client laptop   # a fresh key and QR code for another device
sudo josjis access wireguard list                # names, addresses, last connection
sudo josjis access wireguard remove-client phone # that device stops working at once
sudo josjis access wireguard disable             # the interface, all keys and the firewall rule are removed
```

`disable` leaves nothing secret behind: the interface, `/etc/wireguard/wg-josjis.*`, every device's access and the firewall rule are gone (the WireGuard program stays installed). The panel goes back to the SSH tunnel. Enabling again later gives every device a new key. Close the UDP port in the cloud firewall too.

What stays on the server while it is on: `/etc/josjis/access.json` (root only; the devices' public keys and their preshared keys) and `/etc/wireguard/wg-josjis.conf` and `.key` (root only; the server's key). No device's private key.

## Tailscale

Tailscale is made by another company, so **Josjis does not install it for you** and adds no repository to your system. Josjis could not check the signing key of Tailscale's package repository against two independent official sources, so it does not build one in (see [decisions](decisions.md)). It shows you Tailscale's own instructions instead.

```
sudo josjis access tailscale enable
```

1. If Tailscale is missing, Josjis prints <https://tailscale.com/download/linux> (one command for your system) and, on a terminal, waits up to 10 minutes and carries on by itself when the `tailscale` program exists. Without a terminal it stops and tells you to run it again.
2. It starts the Tailscale service and signs this server in. You see a link: **open it on any device, sign in, approve this server.** Josjis waits for the address (up to 10 minutes). If you have an auth key, `sudo TS_AUTHKEY=tskey-... josjis access tailscale enable` signs in without a link; the key goes to Tailscale through a root-only file that is deleted at once, never on a command line or in a log.
3. The panel now listens on this server's Tailscale address (`100.x.y.z`) and, if Tailscale gives one, its name.
4. **On the device you browse from, install Tailscale and sign in with the same account**, switch it on, and open `http://100.x.y.z:PORT` (printed).

No firewall port needs opening, here or in the cloud: Tailscale finds its own way through. `sudo josjis access tailscale disable` puts the panel back to the tunnel; it does **not** uninstall Tailscale or sign the server out (remove the server in your Tailscale account yourself if you want it gone).

## What it looks like when something is wrong: "cannot reach the panel"

First, on the server: `sudo josjis access status`. It says which way is on, the address to open, whether the panel runs, and for WireGuard whether the interface is up and when each device last connected.

| You see | Try |
|---|---|
| Panel: not running | `sudo systemctl enable --now josjis-agent josjis-panel`, then `journalctl -u josjis-panel -n 30`. |
| SSH tunnel: "connection refused" in the browser | The tunnel command must stay running in its own window, with the real port from the install message. |
| WireGuard: the app says connected but nothing loads | Is the address `http://10.88.0.1:PORT` (not https, not your server's public address)? Is the tunnel switched on? |
| WireGuard: the device never connects ("never connected" in `status`) | The cloud firewall: the **UDP** port must be open to everyone. A TCP rule does not help. Check the Endpoint line in the device file is the server's public address (if it said `SERVER-IP`, replace it). |
| WireGuard: the interface shows DOWN | `sudo systemctl restart wg-quick@wg-josjis` and `journalctl -u wg-quick@wg-josjis`. |
| Tailscale: "timed out" at the link | Run `sudo josjis access tailscale enable` again and finish the link in time; or `sudo tailscale up` yourself first. |
| Tailscale: the address does not open | Tailscale must be switched on, on the device, signed in to the same account. `tailscale status` on the server should list the device. |
| Nothing works | `sudo josjis access ssh enable` goes back to the tunnel, which needs only SSH. |

Passkeys do not work on these `http://` addresses (browsers allow them on `https://` and on `localhost` only); sign in with the authenticator code. If you need passkeys, use the SSH tunnel (`localhost`) or the [public mode](public-mode.md).

## Which should I choose?

- Unsure, or one person on one computer: **SSH tunnel**.
- Several devices, you want a QR code and no third party: **WireGuard**.
- You already use Tailscale, or you cannot open a UDP port (some company networks, a provider that gives you no firewall control): **Tailscale**.
- A team that all need the panel from anywhere: Tailscale (invite them to your network) or the [public mode](public-mode.md) with two-factor authentication.

How the choice is protected is in [security.md](security.md#private-network-access); the exact screens are in [installer-screens.md](installer-screens.md).
