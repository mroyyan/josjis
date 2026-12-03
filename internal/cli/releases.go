package cli

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"josjis/internal/panelclient"
)

// Release mode of a PHP site (docs/php-deploy-design.md, phase 1).
//
//	josjis releases SITE                         the settings and the releases
//	josjis releases on SITE [--preset P] [--web-dir public|root] [--link PATH]... [--health-path /up]
//	josjis releases off SITE                     only before the first release
//	josjis releases rollback SITE ID             code only; the database stays as it is
//
// Builds are offered and activated with "josjis artifacts"; nothing runs on the
// server as part of a deploy.

const releasesUsage = "usage: josjis releases SITE | releases on SITE [--preset plain|laravel|front-controller] [--web-dir public|root] [--link PATH]... [--health-path /PATH] | releases off SITE | releases rollback SITE ID"

func (e *Env) releases(ctx context.Context, c *panelclient.Client, o *opts, pos []string) error {
	switch {
	case len(pos) == 1 && pos[0] != "on" && pos[0] != "off" && pos[0] != "rollback":
		var info, list map[string]any
		if err := c.Do(ctx, "GET", "/api/v1/sites/"+segment(pos[0])+"/releases", nil, &info); err != nil {
			return err
		}
		if err := c.Do(ctx, "GET", "/api/v1/sites/"+segment(pos[0])+"/deployments", nil, &list); err != nil {
			return err
		}
		if o.json {
			return e.printJSON(map[string]any{"settings": info, "deployments": list})
		}
		if info["releases"] != true {
			if info["can_enable"] == true {
				fmt.Fprintf(e.Stdout, "Release mode is off. This site is empty, so it can be turned on: josjis releases on %s --preset laravel\n", pos[0])
			} else {
				fmt.Fprintf(e.Stdout, "Release mode is off and cannot be turned on: %s\n", str(info["why_not"]))
			}
			return nil
		}
		web := str(info["web_dir"])
		if web == "" {
			web = "(the release itself)"
		}
		links := []string{}
		if l, ok := info["links"].([]any); ok {
			for _, x := range l {
				links = append(links, str(x))
			}
		}
		fmt.Fprintf(e.Stdout, "Release mode on  preset %s  web folder %s  health path %s\nPersistent paths (linked from data/): %s\n",
			str(info["preset"]), web, orDash(str(info["health_path"])), strings.Join(links, " "))
		rows := [][]string{{"RELEASE", "LIVE", "FROM"}}
		rl, _ := list["releases"].([]any)
		for _, it := range rl {
			m, _ := it.(map[string]any)
			from := str(m["ref"])
			if a := str(m["artifact"]); a != "" && a != "-" {
				from = "build " + a[:min(12, len(a))]
			}
			live := ""
			if m["live"] == true {
				live = "live"
			}
			rows = append(rows, []string{str(m["id"]), live, orDash(from)})
		}
		table(e.Stdout, rows)
		if list["current_differs"] == true {
			fmt.Fprintln(e.Stdout, "Note: current/ does not point at the live release; the next deploy or rollback puts it right.")
		}
		return nil
	case len(pos) == 2 && pos[0] == "on":
		body := map[string]any{"enabled": true}
		if o.preset != "" {
			body["preset"] = o.preset
		}
		switch o.webDir {
		case "":
		case "public":
			body["web_dir"] = "public"
		case "root", ".":
			body["web_dir"] = ""
		default:
			return errors.New("--web-dir is public or root")
		}
		if o.links != nil {
			body["links"] = o.links
		}
		if o.healthPath != "" {
			body["health_path"] = o.healthPath
		}
		var out map[string]any
		if err := c.Do(ctx, "POST", "/api/v1/sites/"+segment(pos[1])+"/releases", body, &out); err != nil {
			return err
		}
		if o.json {
			return e.printJSON(out)
		}
		fmt.Fprintf(e.Stdout, "Release mode is on for %s. Offer a build with an artifact key (josjis artifacts upload) or deploy a branch with vendor/ committed.\n", pos[1])
		if w := str(out["warning"]); w != "" && w != "-" {
			fmt.Fprintln(e.Stdout, "Warning: "+w)
		}
		return nil
	case len(pos) == 2 && pos[0] == "off":
		var out any
		if err := c.Do(ctx, "POST", "/api/v1/sites/"+segment(pos[1])+"/releases", map[string]any{"enabled": false}, &out); err != nil {
			return err
		}
		return e.printJSON(out)
	case len(pos) == 3 && pos[0] == "rollback":
		var out map[string]any
		if err := c.Do(ctx, "POST", "/api/v1/sites/"+segment(pos[1])+"/rollback", map[string]string{"release": pos[2]}, &out); err != nil {
			return err
		}
		if o.json {
			return e.printJSON(out)
		}
		fmt.Fprintf(e.Stdout, "Release %s is live. Code only: the database is not rolled back.\n", pos[2])
		if w := str(out["warning"]); w != "" && w != "-" {
			fmt.Fprintln(e.Stdout, "Warning: "+w)
		}
		return nil
	}
	return errors.New(releasesUsage)
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
