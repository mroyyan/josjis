package actions

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"josjis/internal/validate"
)

// The panel's public address. These two actions only read the state of the public mode and change
// the NAME of a panel that is already public (at its IP address or at a domain). They never turn a
// private panel public: that is done on the server with `sudo josjis public enable`.
//
// The agent has no network and cannot bind port 80, so the work (a DNS check, the certificate
// from Let's Encrypt, the files) is done by `josjis public ...` in a throwaway root unit, as
// other actions do. The panel service is restarted by a timer a few seconds later, so the answer
// reaches the browser first.

const publicTimeout = 240 * time.Second

func publicHelperArgv(args ...string) []string {
	argv := []string{"--quiet", "--pipe", "--wait", "--collect", "--property=TimeoutStartSec=230", binPath, "public"}
	return append(argv, args...)
}

type panelPublicParams struct {
	Name    string `json:"name"`
	Confirm string `json:"confirm"`
}

func panelPublicTarget(raw json.RawMessage) string {
	var p panelPublicParams
	if json.Unmarshal(raw, &p) != nil {
		return "invalid"
	}
	if p.Name == "" {
		return "ip"
	}
	if validate.Domain(p.Name) != nil {
		return "invalid"
	}
	return p.Name
}

// PanelPublicStatus reports how the panel is reached and the state of its certificate.
var PanelPublicStatus = &Def{
	Name: "panel.public.status", MinRole: RoleOperator, Timeout: 60 * time.Second,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p panelPublicParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		args := []string{"status", "--json"}
		if p.Name != "" {
			if validate.Domain(p.Name) != nil || strings.ToLower(p.Name) != p.Name || p.Confirm != "" {
				return nil, invalid("give a domain name in lower case")
			}
			args = append(args, "--check-name", p.Name)
		}
		out, err := env.Run.Run(ctx, systemdRun, publicHelperArgv(args...)...)
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the state of the public mode could not be read"}
		}
		var v json.RawMessage
		if json.Unmarshal(out, &v) != nil {
			return nil, &Error{Code: CodeFailed, Message: "the state of the public mode could not be read"}
		}
		return v, nil
	},
}

// PanelAccessStatus reports how the panel is reached: ssh, public, wireguard or tailscale, with the
// details of the active one. It only reads; the way is changed on the server (josjis access ...).
var PanelAccessStatus = &Def{
	Name: "panel.access.status", MinRole: RoleOperator, Timeout: 60 * time.Second,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var none struct{}
		if err := Decode(raw, &none); err != nil {
			return nil, err
		}
		argv := []string{"--quiet", "--pipe", "--wait", "--collect", "--property=TimeoutStartSec=50", binPath, "access", "status", "--json"}
		out, err := env.Run.Run(ctx, systemdRun, argv...)
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "how the panel is reached could not be read"}
		}
		var v json.RawMessage
		if json.Unmarshal(out, &v) != nil {
			return nil, &Error{Code: CodeFailed, Message: "how the panel is reached could not be read"}
		}
		return v, nil
	},
}

type setNameAnswer struct {
	OK      bool   `json:"ok"`
	Error   string `json:"error"`
	Changed bool   `json:"changed"`
	Mode    string `json:"mode"`
	Name    string `json:"name"`
	URL     string `json:"url"`
	Cert    string `json:"certificate"`
}

// PanelPublicSetName changes the name of a public panel: to a domain, or back to the IP address
// (name empty, confirm "ip"). The new name must resolve to this server, the certificate is
// obtained first, and only then are the settings switched; on any failure nothing changes.
var PanelPublicSetName = &Def{
	Name: "panel.public.set_name", MinRole: RoleAdmin, Sensitive: true, Timeout: publicTimeout, Target: panelPublicTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p panelPublicParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		back := p.Name == ""
		if back {
			if p.Confirm != "ip" {
				return nil, invalid("to go back to the IP address, type ip as the confirmation")
			}
		} else {
			if validate.Domain(p.Name) != nil || strings.ToLower(p.Name) != p.Name {
				return nil, invalid("the name must be a domain name in lower case, such as panel.example.com")
			}
			if p.Confirm != p.Name {
				return nil, invalid("type the new name again to confirm it")
			}
		}
		// The panel must already be public: this never makes a private panel public.
		out, err := env.Run.Run(ctx, systemdRun, publicHelperArgv("status", "--json")...)
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the state of the public mode could not be read"}
		}
		var st struct {
			Mode string `json:"mode"`
		}
		if json.Unmarshal(out, &st) != nil || (st.Mode != "ip" && st.Mode != "domain") {
			return nil, invalid("the panel is private: this only changes the name of a panel that is already public. Turn the public mode on from the server (sudo josjis public enable)")
		}
		args := []string{"set-name"}
		if back {
			args = append(args, "--ip")
		} else {
			args = append(args, "--name", p.Name)
		}
		out, err = env.Run.Run(ctx, systemdRun, publicHelperArgv(args...)...)
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the name could not be changed; nothing was changed"}
		}
		var ans setNameAnswer
		if json.Unmarshal(out, &ans) != nil {
			return nil, &Error{Code: CodeFailed, Message: "the name could not be changed; nothing was changed"}
		}
		if !ans.OK {
			return nil, invalid("%s", ans.Error)
		}
		restart := 0
		if ans.Changed {
			// A few seconds from now, from a timer, so this answer is sent first.
			if _, err := env.Run.Run(ctx, systemdRun, "--quiet", "--no-block", "--collect", "--on-active=4s", "--unit=josjis-panel-address-restart",
				systemctl, "restart", "josjis-panel.service"); err != nil {
				return nil, &Error{Code: CodeFailed, Message: "the new name is set, but the restart could not be scheduled: restart josjis-panel yourself (sudo systemctl restart josjis-panel)"}
			}
			restart = 4
		}
		return map[string]any{"mode": ans.Mode, "name": ans.Name, "url": ans.URL, "certificate": ans.Cert, "changed": ans.Changed, "restart_in_seconds": restart}, nil
	},
}

func init() {
	RegisterDefs(PanelPublicStatus, PanelPublicSetName, PanelAccessStatus)
	permissionDocs["panel.public.status"] = permissionInfo{EffectRead, "Reads how the panel is reached (private, at the server's IP address, or at a domain name), its address, the kind and expiry of its certificate, the last renewal result, and whether a candidate name points to this server (a DNS lookup)."}
	permissionDocs["panel.access.status"] = permissionInfo{EffectRead, "Reads how the panel is reached (an SSH tunnel, the public address, a WireGuard private network or Tailscale): the address it listens on, the address to open, and for WireGuard the device names with their last connection time, for Tailscale the status text and address. It never shows a key and never changes the way: that is done on the server."}
	permissionDocs["panel.public.set_name"] = permissionInfo{EffectChange, "Changes the name of a panel that is already public, to a domain name that points to this server, or back to its IP address. Only the name: it never turns a private panel public. It gets a certificate from Let's Encrypt for the new name first (port 80 is used for a few seconds) and changes nothing if that fails; then it rewrites the panel's address settings and restarts the panel a few seconds after answering."}
}
