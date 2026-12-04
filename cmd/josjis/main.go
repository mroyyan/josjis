// Command josjis is the Josjis server panel: one binary with several modes.
//
//	josjis panel         web interface, runs as an unprivileged user
//	josjis agent         privileged helper, listens on a unix socket
//	josjis setup         install the binary and systemd units
//	josjis init-admin    create the first administrator on the server
//	josjis unlock-user   clear the failures and the lock of one account
//	josjis audit-verify  check an audit log for tampering
package main

import (
	"errors"
	"fmt"
	"josjis/internal/cli"
	"os"

	"josjis/internal/version"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "panel":
		err = runPanel(os.Args[2:])
	case "agent":
		err = runAgent(os.Args[2:])
	case "backup-decrypt":
		err = runBackupDecrypt(os.Args[2:])
	case "remote-put":
		err = runRemote("put", os.Args[2:])
	case "remote-test":
		err = runRemote("test", os.Args[2:])
	case "relay":
		err = runRelay(os.Args[2:])
	case "relay-info":
		err = runRelayInfo(os.Args[2:])
	case "relay-authorize":
		err = runRelayAuthorize(os.Args[2:])
	case "probe-tcp":
		err = runProbeTCP(os.Args[2:])
	case "rollback":
		err = runRollback(os.Args[2:])
	case "setup":
		err = runSetup(os.Args[2:])
	case "uninstall":
		err = runUninstall(os.Args[2:])
	case "public":
		err = runPublic(os.Args[2:])
	case "access":
		err = runAccessCmd(os.Args[2:])
	case "count-users":
		err = runCountUsers(os.Args[2:])
	case "init-admin":
		err = runInitAdmin(os.Args[2:])
	case "ssh-keys":
		err = runSSHKeys(os.Args[2:])
	case "unlock-user":
		err = runUnlockUser(os.Args[2:])
	case "audit-verify":
		err = runAuditVerify(os.Args[2:])
	case "version", "--version", "-v":
		fmt.Println("josjis", version.Current())
	case "help", "--help", "-h":
		usage()
		fmt.Fprint(os.Stderr, "\n"+cli.Usage)
	default:
		if !cli.Names[os.Args[1]] {
			usage()
			os.Exit(2)
		}
		err = runClient(os.Args[1:])
	}
	if err != nil {
		var ue usageError
		if errors.As(err, &ue) {
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(2)
		}
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

type usageError string

func (e usageError) Error() string { return string(e) }

func usage() {
	fmt.Fprint(os.Stderr, `Josjis server panel

Usage:
  josjis panel        [--listen 127.0.0.1:8888] [--data DIR] [--agent-socket PATH] [--allow-host HOST:PORT]...
                      [--tls-cert FILE --tls-key FILE]
  josjis agent        [--socket PATH] [--group NAME] [--panel-user NAME] [--audit FILE]
  josjis setup        [--access public|wireguard|tailscale] [--ip ADDRESS] [--email ADDRESS]
                      install the binary and systemd units (root); --access public (alias --public) also sets up the opt-in public mode
  josjis uninstall    [--keep-data | --purge-data]
                      remove Josjis from this server (root); your sites and the panel's data stay unless --purge-data (docs/uninstall.md)
  josjis public       enable [--ip ADDR | --domain NAME] [--email ADDRESS] [--skip-dns-check] | disable | status | renew
                      the opt-in public mode of the panel: HTTPS with Let's Encrypt (root, see docs/public-mode.md)
  josjis access       status [--json] | ssh enable | wireguard enable|add-client NAME|remove-client NAME|list|disable | tailscale enable|disable
                      how the panel is reached: SSH tunnel, a private network (WireGuard, Tailscale) or public (root, see docs/private-access.md)
  josjis relay        let another server's panel manage this one (off by default)
  josjis relay-info   show this server's fingerprint for pinning
  josjis relay-authorize  allow one panel to connect
  josjis login | logout | status | servers | sites | services | components | databases | backups | firewall | hardening | update | audit | users | api | export | apply | mcp
          replication | sync | artifacts | previews | releases
                      talk to a panel from the command line (see: josjis help)
  josjis rollback     go back to the previous program after an update (root)
  josjis backup-decrypt --key FILE --in FILE [--out FILE]
  josjis init-admin   [--data DIR] [--user NAME] [--no-qr]
  josjis ssh-keys allow [--minutes 10]
                      approve one SSH key change from the panel, on this server (root)
  josjis unlock-user  --user NAME [--data DIR]   clear the lock of an account (root or the josjis user)
  josjis audit-verify (--db FILE | --file FILE)
  josjis version
`)
}
