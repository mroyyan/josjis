# What the installer shows

This page is produced by a test (`TestInstallerScreensDocumentIsCurrent` in cmd/josjis) from the real installer text and the real
messages of `josjis setup`, run against a pretend server, so it cannot drift from the code. The addresses, ports and
keys are made up for the example. To update it after a change: `UPDATE_SCREENS=1 go test ./cmd/josjis -run TestInstallerScreensDocumentIsCurrent`.

The menu is shown only when you run the installer on a terminal without `--access`. Give `--access ssh|wireguard|tailscale|public` to skip it (`josjis setup` takes the same `--access` for all but `ssh`, which needs nothing).
See [private-access.md](private-access.md) for what each choice means.

## The menu

Asked first, before anything is downloaded.

```text
How do you want to reach the panel?

PRIVATE: nothing is open to the internet, only you can reach the panel.

  1) SSH tunnel (recommended if you are unsure)
     Nothing to install. You open a secure tunnel from your computer with one ssh command
     whenever you want to use the panel.

  2) WireGuard (private network)
     For you if you want to open the panel from your phone and laptop without typing a command.
     Installs the small WireGuard program from your system; you get a QR code to scan with the
     free WireGuard app.

  3) Tailscale (private network)
     For you if you already use Tailscale, or want the easiest sign-in. You need a free Tailscale
     account and the Tailscale program on this server (the installer shows how).

PUBLIC: anyone on the internet can see the sign-in page.

  4) Public address
     The panel is reachable from anywhere at https://SERVER-IP:PORT. You must open port 80 and the
     panel's port in your cloud firewall, and every account needs two-factor authentication.
     Read docs/public-mode.md first.

Choose 1-4 [1]: 
```

## 1) SSH tunnel: the end message

Nothing is installed besides Josjis. The panel listens on this server only.

```text
Installed.

The panel is private: it listens on 127.0.0.1:23456 only (a random port, kept in /etc/josjis/panel.env) and
nothing outside this server can reach it until you choose how.

1. On this server, create the administrator and start the services:
     sudo -u josjis josjis init-admin --data /var/lib/josjis
     sudo systemctl enable --now josjis-agent josjis-panel

2. On your own computer, open a tunnel (leave it running):
     ssh -L 23456:127.0.0.1:23456 ubuntu@15.232.145.55
   then open this in your browser:
     http://127.0.0.1:23456
   (15.232.145.55 is this server's public address.)

Then sign in with the administrator and your authenticator app.

Do not want to type the tunnel command each time? Choose a private network instead, still closed to
the internet: sudo josjis access wireguard enable, or sudo josjis access tailscale enable
(docs/private-access.md). The opt-in public address is in docs/public-mode.md.
https://github.com/mroyyan/josjis/blob/main/docs/private-access.md
```

## Running the installer again

On a server that is already installed and has an administrator, the first-time steps are not shown again.

```text
Josjis 0.38.0 is installed here and an administrator exists: your settings and data are unchanged.
(The program and its unit files were refreshed. A running panel keeps the old version until it is
restarted: sudo systemctl restart josjis-agent josjis-panel)

How the panel is reached: sudo josjis access status   (listens on 127.0.0.1:23456, the SSH tunnel)
```

## 2) WireGuard: the end message

With `--client phone`. The key and QR code are shown once. The WireGuard program and the QR tool are installed from the distribution first if they are missing.

```text
Installed. Now the private network.

Private network 10.88.0.0/24 (this server is 10.88.0.1), UDP port 41234.

=====================================================================
  DEVICE "phone": SAVE THIS NOW. IT IS SHOWN ONLY THIS ONCE.
=====================================================================

[ a QR code made of block characters appears here ]

----- begin phone.conf -----
[Interface]
PrivateKey = AOAnwEegZ4CHYKdAxyDnAAfgJ8BHoGeAh2CnQMcg50A=
Address = 10.88.0.2/32

[Peer]
PublicKey = x6iRRylwl24mSe4bxo7CFRIn7OupwmAhsjJfWxVFLBg=
PresharedKey = B+AnwEegZ4CHYKdAxyDnAAfgJ8BHoGeAh2CnQMcg5wA=
Endpoint = 15.232.145.55:41234
AllowedIPs = 10.88.0.1/32
PersistentKeepalive = 25
----- end phone.conf -----

This is the key to the panel. Anyone who gets it can open the panel's private network.
It is NOT stored on this server, so it cannot be shown again. If it is lost or leaked:
  sudo josjis access wireguard remove-client phone
and add the device again.

How to use it (the WireGuard app is free, official download: https://www.wireguard.com/install/):
  * Phone or tablet: install the WireGuard app, tap "+", choose "Scan from QR code", scan the
    code above, give it a name and switch it on.
  * Computer: install WireGuard from https://www.wireguard.com/install/ . Copy the text between the two lines into a new file named
    phone.conf. In the app choose "Import tunnel(s) from file" (Windows, macOS) and pick it, then
    "Activate". On Linux: sudo wg-quick up ./phone.conf
When you are done, clear this screen (type: clear) so the key does not stay in the scrollback.

=====================================================================
  PRIVATE NETWORK (WIREGUARD) IS ON.  Panel address:  http://10.88.0.1:23456
=====================================================================
The panel can be reached only by a device that has a WireGuard key of this server, and only while
that device's WireGuard is switched on. The internet cannot reach it. The address is plain http on
purpose: everything between the device and this server is already encrypted by the tunnel.

What you do next:
  1. In your cloud provider's firewall (Lightsail: Networking, IPv4 Firewall; EC2: the security
     group) open ONLY  udp 41234  to everyone. Do not open any tcp port for the panel.
     The host firewall of this project is off: nothing to open here.
  2. On the device: switch the WireGuard tunnel on, then open http://10.88.0.1:23456 in the browser.
  3. Another device: sudo josjis access wireguard add-client NAME
     Lost or stolen device: sudo josjis access wireguard remove-client NAME (it stops working at once).
  4. See what is on: sudo josjis access status      Go back to private: sudo josjis access ssh enable

The panel is not running yet: sudo systemctl enable --now josjis-agent josjis-panel
```

## 3) Tailscale: when Tailscale is not installed

Josjis does not install Tailscale. Run from a terminal, it waits and goes on by itself once the program exists; run without a terminal, it stops with this message.

```text
Installed. Now the private network.

Tailscale is not installed on this server.

Tailscale is made by another company, so Josjis does not install it for you. Install it with
Tailscale's own instructions (pick your system; it is one command):

    https://tailscale.com/download/linux

Josjis checks every few seconds and goes on as soon as the "tailscale" program exists.

error: Tailscale is not installed. Install it from https://tailscale.com/download/linux, then run this again: sudo josjis access tailscale enable
```

## 3) Tailscale: sign-in and the end message

Tailscale is already installed here and this server is not yet signed in.

```text
Installed. Now the private network.


=====================================================================
  SIGN IN TO TAILSCALE
=====================================================================
Open this link on any device (your phone is fine), sign in, and approve this server:

    https://login.tailscale.com/a/0123456789abcdef

Josjis waits here (up to 10 minutes) and goes on as soon as you have approved it.
Signed in. This server's Tailscale address is 100.101.102.103.

=====================================================================
  PRIVATE NETWORK (TAILSCALE) IS ON.  Panel address:  http://100.101.102.103:23456
=====================================================================
The panel can be reached only from devices signed in to your Tailscale network. The internet cannot
reach it. The address is plain http on purpose: Tailscale encrypts everything between your device
and this server.

What you do next:
  1. On the device you browse from (computer or phone), install Tailscale and sign in with the SAME
     account: https://tailscale.com/download
  2. With Tailscale switched on, open  http://100.101.102.103:23456
     or by name: http://panel-server.tail1a2b3.ts.net:23456
  3. No firewall port needs opening: Tailscale finds its own way through. Do not open the panel's port.
  4. See what is on: sudo josjis access status      Go back to private: sudo josjis access ssh enable

The panel is not running yet: sudo systemctl enable --now josjis-agent josjis-panel
```

## 4) Public address: the end message

With `--access public --ip 15.232.145.55 --email owner@example.com`.

```text
Installed. Now the public mode.

Asking Let's Encrypt for a certificate for 15.232.145.55 (port 80 is free: Josjis listens there for a few seconds)...

=====================================================================
  THE PANEL IS NOW PUBLIC:  https://15.232.145.55:23456
=====================================================================
What is exposed: the panel's sign-in page and API, to the whole internet, on port 23456 (HTTPS
only). The control of this server is behind that login.

  * Two-factor authentication is mandatory: every account needs its authenticator code.
    Add a passkey too (Settings, see docs/passkeys.md) and use a long, unique password.
  * Keep the panel updated (Settings, Updates): it is now on the internet.
  * Wrong passwords are limited and locks are per source address; see docs/security.md,
    "Public exposure".
  * The host firewall of this project is off: nothing to open here.
  * Open tcp 23456 and tcp 80 in your cloud provider's firewall too (Lightsail firewall, EC2
    security group): it is not part of this server and was not touched. Port 80 is used for a few
    seconds by the certificate renewal.
  * Command line on this server: JOSJIS_URL=https://15.232.145.55:23456 josjis status
  * Go back to private: sudo josjis public disable
  * See the state at any time: josjis public status
  * The certificate is for the IP address, issued by Let's Encrypt for about 6 days and renewed
    automatically every day by josjis-cert-renew.timer (when less than 2 days remain). If a renewal fails the old
    certificate stays until it expires; `josjis public status` says so.
    By using it you accept Let's Encrypt's subscriber agreement.

The panel is not running, so nothing is exposed yet. Start it when the administrator exists:
  sudo -u josjis josjis init-admin --data /var/lib/josjis     (if you have not yet)
  sudo systemctl enable --now josjis-agent josjis-panel
```

