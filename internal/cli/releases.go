package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"josjis/internal/panelclient"
)

// Release mode of a PHP site (docs/php-deploy-design.md, phase 1).
//
//	josjis releases SITE                         the settings and the releases
//	josjis releases on SITE [--preset P] [--web-dir public|root] [--link PATH]... [--health-path /up]
//	josjis releases off SITE                     only before the first release
//	josjis releases rollback SITE ID             code only; the database stays as it is
//	josjis releases prepare SITE --artifact SHA | --repo URL --ref BRANCH   (phase 2: not switched)
//	josjis releases run SITE COMMAND --release ID | --live [--backup-db mariadb:NAME]
//	josjis releases switch SITE ID
//	josjis releases discard SITE ID
//
// Builds are offered and activated with "josjis artifacts"; nothing runs on the
// server as part of a deploy. A release command is a separate step an
// administrator takes with a code: one id of the preset's fixed list.

const releasesUsage = "usage: josjis releases SITE | releases on SITE [--preset plain|laravel|front-controller] [--web-dir public|root] [--link PATH]... [--health-path /PATH] | releases off SITE | releases rollback SITE ID | releases prepare SITE --artifact SHA256 | --repo URL --ref BRANCH | releases run SITE COMMAND --release ID | --live [--backup-db ENGINE:NAME] | releases switch SITE ID | releases discard SITE ID"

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
			switch {
			case m["live"] == true:
				live = "live"
			case m["expired"] == true:
				live = "prepared, expired"
			case m["prepared"] == true:
				live = "prepared"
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
	case len(pos) == 2 && pos[0] == "prepare":
		site := segment(pos[1])
		switch {
		case o.artifact != "" && o.repo == "" && o.ref == "":
			return e.releaseJob(ctx, c, o, "POST", "/api/v1/sites/"+site+"/artifacts/"+segment(o.artifact)+"/activate", map[string]any{"prepare": true})
		case o.artifact == "" && o.repo != "" && o.ref != "":
			return e.releaseJob(ctx, c, o, "POST", "/api/v1/sites/"+site+"/deploy", map[string]any{"repo": o.repo, "ref": o.ref, "prepare": true})
		}
		return errors.New("releases prepare SITE needs --artifact SHA256, or --repo URL and --ref BRANCH")
	case len(pos) == 3 && pos[0] == "switch":
		return e.releaseJob(ctx, c, o, "POST", "/api/v1/sites/"+segment(pos[1])+"/releases/"+segment(pos[2])+"/switch", map[string]any{})
	case len(pos) == 3 && pos[0] == "discard":
		var out map[string]any
		if err := c.Do(ctx, "DELETE", "/api/v1/sites/"+segment(pos[1])+"/releases/"+segment(pos[2]), nil, &out); err != nil {
			return err
		}
		if o.json {
			return e.printJSON(out)
		}
		fmt.Fprintf(e.Stdout, "Release %s was discarded.\n", pos[2])
		if w := str(out["warning"]); w != "" && w != "-" {
			fmt.Fprintln(e.Stdout, "Warning: "+w)
		}
		return nil
	case len(pos) == 3 && pos[0] == "run":
		return e.releaseRun(ctx, c, o, pos[1], pos[2])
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

// releaseJob starts a task and says what it did: a prepared release's name,
// or the release that went live and the checks.
func (e *Env) releaseJob(ctx context.Context, c *panelclient.Client, o *opts, method, path string, body any) error {
	var started struct {
		Job string `json:"job"`
	}
	if err := c.Do(ctx, method, path, body, &started); err != nil {
		return err
	}
	if started.Job == "" {
		return errors.New("the panel did not start a task")
	}
	fmt.Fprintln(e.Stderr, "Working...")
	raw, err := c.WaitJob(ctx, started.Job, nil)
	if err != nil {
		return err
	}
	var res map[string]any
	_ = json.Unmarshal(raw, &res)
	if o.json {
		return e.printJSON(res)
	}
	switch str(res["result"]) {
	case "prepared":
		fmt.Fprintf(e.Stdout, "Release %s is prepared, not live. Run its commands (josjis releases run SITE COMMAND --release %s), then switch to it (josjis releases switch SITE %s).\n", str(res["release"]), str(res["release"]), str(res["release"]))
	case "live":
		fmt.Fprintf(e.Stdout, "Release %s is live.\n", str(res["release"]))
	default:
		fmt.Fprintln(e.Stdout, "Done.")
	}
	for _, k := range []string{"precheck", "health"} {
		if h, ok := res[k].(map[string]any); ok {
			if n := str(h["note"]); n != "" && n != "-" {
				fmt.Fprintf(e.Stdout, "Check %s the switch: %s\n", map[string]string{"precheck": "before", "health": "after"}[k], n)
			}
		}
	}
	if w := str(res["warning"]); w != "" && w != "-" {
		fmt.Fprintln(e.Stdout, "Warning: "+w)
	}
	return nil
}

// releaseRun runs one command of the preset's list and prints its output,
// whether it succeeded or not.
func (e *Env) releaseRun(ctx context.Context, c *panelclient.Client, o *opts, site, command string) error {
	id := o.release
	if o.live == (id != "") {
		return errors.New("releases run SITE COMMAND needs --release ID (a prepared release) or --live")
	}
	body := map[string]any{"command": command}
	if o.live {
		var info map[string]any
		if err := c.Do(ctx, "GET", "/api/v1/sites/"+segment(site)+"/releases", nil, &info); err != nil {
			return err
		}
		id = str(info["release"])
		if id == "" || id == "-" {
			return errors.New("the site has no live release yet")
		}
		body["live"] = true
	}
	if o.backupDB != "" {
		engine, name, ok := strings.Cut(o.backupDB, ":")
		if !ok || name == "" {
			return errors.New("--backup-db is ENGINE:NAME, for example mariadb:shop")
		}
		body["backup_database"] = map[string]string{"engine": engine, "name": name}
	}
	var started struct {
		Job string `json:"job"`
	}
	if err := c.Do(ctx, "POST", "/api/v1/sites/"+segment(site)+"/releases/"+segment(id)+"/run", body, &started); err != nil {
		return err
	}
	if started.Job == "" {
		return errors.New("the panel did not start a task")
	}
	fmt.Fprintln(e.Stderr, "Running (the panel waits for it; a migration takes a backup first)...")
	for {
		var j struct {
			State  string          `json:"state"`
			Error  string          `json:"error"`
			Result json.RawMessage `json:"result"`
		}
		if err := c.Do(ctx, "GET", "/api/v1/jobs/"+segment(started.Job), nil, &j); err != nil {
			return err
		}
		if j.State == "running" {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(2 * time.Second):
			}
			continue
		}
		var res map[string]any
		_ = json.Unmarshal(j.Result, &res)
		if o.json {
			if err := e.printJSON(map[string]any{"state": j.State, "error": j.Error, "result": res}); err != nil {
				return err
			}
		} else if res != nil {
			if b := str(res["backup"]); b != "" && b != "-" {
				fmt.Fprintf(e.Stdout, "Backup taken first: %s\n", b)
			}
			fmt.Fprintf(e.Stdout, "%s on release %s, exit code %v\n%s\n", str(res["runs"]), id, res["exit_code"], str(res["output"]))
			if n := str(res["note"]); n != "" && n != "-" {
				fmt.Fprintln(e.Stdout, "Note: "+n)
			}
		}
		if j.State != "ok" {
			if j.Error == "" {
				j.Error = "the task failed"
			}
			return errors.New(j.Error)
		}
		return nil
	}
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
