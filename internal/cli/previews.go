package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"josjis/internal/panelclient"
)

// Per-branch previews (Caddy only): see docs/artifact-deploy-design.md.
//
//	josjis previews SITE                                  the settings and this site's previews
//	josjis previews create SITE BRANCH [--artifact SHA]   a preview from a waiting build or the site's own repository
//	josjis previews remove SITE PREVIEW
//	josjis previews config --preview-domain D [--max N] [--days N] | config --off

const previewUsage = "usage: josjis previews SITE | previews create SITE BRANCH [--artifact SHA256] | previews remove SITE PREVIEW | previews config --preview-domain DOMAIN [--max N] [--days N] | previews config --off"

func (e *Env) previews(ctx context.Context, c *panelclient.Client, o *opts, pos []string) error {
	switch {
	case len(pos) == 1 && pos[0] != "config":
		var out map[string]any
		if err := c.Do(ctx, "GET", "/api/v1/sites/"+segment(pos[0])+"/previews", nil, &out); err != nil {
			return err
		}
		if o.json {
			return e.printJSON(out)
		}
		if out["caddy"] == false {
			fmt.Fprintln(e.Stdout, str(out["caddy_note"]))
			return nil
		}
		if out["configured"] != true {
			fmt.Fprintln(e.Stdout, "Previews are not set up. Use: josjis previews config --preview-domain preview.example.com")
			return nil
		}
		fmt.Fprintf(e.Stdout, "Preview domain %s  at most %s at once  each lives %s days  room for %s app previews in memory\n", str(out["domain"]), str(out["max"]), str(out["days"]), str(out["app_room"]))
		rows := [][]string{{"PREVIEW", "BRANCH", "SOURCE", "EXPIRES"}}
		list, _ := out["previews"].([]any)
		for _, it := range list {
			m, _ := it.(map[string]any)
			rows = append(rows, []string{str(m["domain"]), str(m["branch"]), str(m["source"]), unixDay(m["expires"])})
		}
		table(e.Stdout, rows)
		return nil
	case len(pos) == 3 && pos[0] == "create":
		body := map[string]string{"branch": pos[2]}
		if o.artifact != "" {
			body["sha256"] = o.artifact
		}
		var started struct {
			Job string `json:"job"`
		}
		if err := c.Do(ctx, "POST", "/api/v1/sites/"+segment(pos[1])+"/previews", body, &started); err != nil {
			return err
		}
		if started.Job == "" {
			return errors.New("the panel did not start a task")
		}
		fmt.Fprintln(e.Stderr, "Working...")
		res, secret, err := c.WaitJobSecret(ctx, started.Job, nil)
		if err != nil {
			return err
		}
		if o.json {
			var v any
			_ = json.Unmarshal(res, &v)
			return e.printJSON(v)
		}
		var r map[string]any
		_ = json.Unmarshal(res, &r)
		fmt.Fprintf(e.Stdout, "Preview %s (expires %s)\n", str(r["url"]), unixDay(r["expires"]))
		var sec map[string]string
		if json.Unmarshal(secret, &sec) == nil && sec["password"] != "" {
			fmt.Fprintf(e.Stdout, "User %s  password %s  (shown once)\n", sec["user"], sec["password"])
		}
		return nil
	case len(pos) == 3 && pos[0] == "remove":
		return e.job(ctx, c, o, "DELETE", "/api/v1/sites/"+segment(pos[1])+"/previews/"+segment(pos[2]), nil)
	case len(pos) == 1 && pos[0] == "config":
		body := map[string]any{"domain": o.previewDomain}
		if o.off {
			body["domain"] = ""
		} else if o.previewDomain == "" {
			return errors.New(previewUsage)
		}
		if o.max > 0 {
			body["max"] = o.max
		}
		if o.days > 0 {
			body["days"] = o.days
		}
		var out any
		if err := c.Do(ctx, "POST", "/api/v1/previews/config", body, &out); err != nil {
			return err
		}
		return e.printJSON(out)
	}
	return errors.New(previewUsage)
}
