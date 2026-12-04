package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
	"time"

	"josjis/internal/panelclient"
)

// Builds made in CI (docs/deploy-git.md, "Deploying a build from CI").
//
//	josjis artifacts upload SITE FILE.tar.gz [--branch B]   uses an artifact key; no sign-in
//	josjis artifacts SITE                                   builds waiting for this site
//	josjis artifacts activate SITE SHA256                   needs a session and a code
//	josjis artifacts discard SITE SHA256
//	josjis artifacts keys SITE | key-new SITE --name N [--days D] [--branch B] | key-revoke SITE ID
//	josjis artifacts auto SITE                              whether a tagged build goes live by itself
//	josjis artifacts auto SITE --on --branch B --yes        turn that on (a code is asked for)
//	josjis artifacts auto SITE --off                        turn it off

const artifactUsage = "usage: josjis artifacts SITE | artifacts upload SITE FILE.tar.gz [--branch NAME] [--key-file FILE] | artifacts activate SITE SHA256 [--prepare] | artifacts discard SITE SHA256 | artifacts keys SITE | artifacts key-new SITE --name NAME [--days N] [--branch NAME] | artifacts key-revoke SITE ID | artifacts auto SITE [--on --branch NAME --yes | --off]"

// artifactKey reads the artifact key from a file or the environment, never from
// an argument, where ps would show it.
func (e *Env) artifactKey(o *opts) (string, error) {
	if o.keyFile != "" {
		b, err := os.ReadFile(o.keyFile)
		if err != nil {
			return "", err
		}
		return strings.TrimSpace(string(b)), nil
	}
	return strings.TrimSpace(e.Getenv("JOSJIS_ARTIFACT_KEY")), nil
}

// artifactUpload offers a build to the panel with an artifact key. It needs no
// sign-in, and nothing but the key: the panel can do nothing else with it.
func (e *Env) artifactUpload(ctx context.Context, o *opts, pos []string) error {
	if len(pos) != 3 {
		return errors.New(artifactUsage)
	}
	key, err := e.artifactKey(o)
	if err != nil {
		return err
	}
	if !strings.HasPrefix(key, "jja_") {
		return errors.New("set JOSJIS_ARTIFACT_KEY (or --key-file) to an artifact key, which starts with jja_; an API token will not do")
	}
	base := o.url
	if base == "" {
		base = e.Getenv("JOSJIS_URL")
	}
	if base == "" {
		base = DefaultPanelURL()
	}
	c, err := panelclient.New(base, "", o.insecure)
	if err != nil {
		return err
	}
	f, err := os.Open(pos[2])
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return errors.New("give a regular .tar.gz file")
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	sha := hex.EncodeToString(h.Sum(nil))
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	path := "/api/v1/sites/" + segment(pos[1]) + "/artifacts/" + sha
	if o.branch != "" {
		path += "?branch=" + url.QueryEscape(o.branch)
	}
	fmt.Fprintf(e.Stderr, "Uploading %s (%d bytes, sha256 %s)...\n", pos[2], st.Size(), sha)
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	out, err := c.Upload(ctx, path, key, f, st.Size())
	if err != nil {
		return err
	}
	if o.json {
		_, err := e.Stdout.Write(out)
		return err
	}
	fmt.Fprintf(e.Stdout, "Stored, sha256 %s. It waits for an administrator to activate it, unless the site has auto-activation turned on for this build's branch: then it goes live by itself.\n", sha)
	return nil
}

func (e *Env) artifacts(ctx context.Context, c *panelclient.Client, o *opts, pos []string) error {
	switch {
	case len(pos) == 1 && pos[0] != "keys":
		var out map[string]any
		if err := c.Do(ctx, "GET", "/api/v1/sites/"+segment(pos[0])+"/artifacts", nil, &out); err != nil {
			return err
		}
		if o.json {
			return e.printJSON(out)
		}
		e.printAuto(out)
		rows := [][]string{{"SHA256", "UPLOADED", "SIZE", "FILES", "KEY", "BRANCH"}}
		list, _ := out["artifacts"].([]any)
		for _, it := range list {
			m, _ := it.(map[string]any)
			up := "-"
			if f, ok := m["uploaded"].(float64); ok {
				up = time.Unix(int64(f), 0).Format("2006-01-02 15:04")
			}
			rows = append(rows, []string{str(m["sha256"]), up, str(m["size"]), str(m["files"]), str(m["key"]), str(m["branch"])})
		}
		if len(list) == 0 {
			fmt.Fprintln(e.Stdout, "No builds are waiting.")
			return nil
		}
		table(e.Stdout, rows)
		return nil
	case len(pos) == 2 && pos[0] == "auto":
		return e.artifactAuto(ctx, c, o, pos[1])
	case len(pos) == 3 && pos[0] == "activate":
		body := map[string]any{}
		if o.prepare {
			body["prepare"] = true
		}
		return e.job(ctx, c, o, "POST", "/api/v1/sites/"+segment(pos[1])+"/artifacts/"+segment(pos[2])+"/activate", body)
	case len(pos) == 3 && pos[0] == "discard":
		var out any
		if err := c.Do(ctx, "DELETE", "/api/v1/sites/"+segment(pos[1])+"/artifacts/"+segment(pos[2]), nil, &out); err != nil {
			return err
		}
		return e.printJSON(out)
	case len(pos) == 2 && pos[0] == "keys":
		var out map[string]any
		if err := c.Do(ctx, "GET", "/api/v1/sites/"+segment(pos[1])+"/artifact-keys", nil, &out); err != nil {
			return err
		}
		if o.json {
			return e.printJSON(out)
		}
		rows := [][]string{{"ID", "NAME", "PREFIX", "ACTIVE", "EXPIRES", "LAST USED"}}
		list, _ := out["keys"].([]any)
		for _, it := range list {
			m, _ := it.(map[string]any)
			rows = append(rows, []string{str(m["id"]), str(m["name"]), str(m["prefix"]), str(m["active"]), unixDay(m["expires"]), unixDay(m["last_used"])})
		}
		table(e.Stdout, rows)
		return nil
	case len(pos) == 2 && pos[0] == "key-new":
		if o.name == "" {
			return errors.New(artifactUsage)
		}
		var out map[string]any
		body := map[string]any{"name": o.name}
		if o.days > 0 {
			body["expires_days"] = o.days
		}
		if o.branch != "" {
			body["branch"] = o.branch // the one branch this key may auto-activate, fixed for its life
		}
		if err := c.Do(ctx, "POST", "/api/v1/sites/"+segment(pos[1])+"/artifact-keys", body, &out); err != nil {
			return err
		}
		if o.json {
			return e.printJSON(out)
		}
		fmt.Fprintf(e.Stdout, "Artifact key (shown once; store it as a CI secret):\n%s\nIt can only offer builds to %s. An administrator still activates them.\n", str(out["key"]), pos[1])
		return nil
	case len(pos) == 3 && pos[0] == "key-revoke":
		var out any
		if err := c.Do(ctx, "DELETE", "/api/v1/sites/"+segment(pos[1])+"/artifact-keys/"+segment(pos[2]), nil, &out); err != nil {
			return err
		}
		return e.printJSON(out)
	}
	return errors.New(artifactUsage)
}

func unixDay(v any) string {
	f, ok := v.(float64)
	if !ok || f == 0 {
		return "-"
	}
	return time.Unix(int64(f), 0).Format("2006-01-02")
}

// printAuto says whether builds go live by themselves, from the artifact list's "auto".
func (e *Env) printAuto(out map[string]any) {
	a, _ := out["auto"].(map[string]any)
	if a == nil {
		return
	}
	if on, _ := a["enabled"].(bool); on {
		fmt.Fprintf(e.Stdout, "Auto-activation: ON for branch %s (a build uploaded with that branch goes live by itself)\n", str(a["branch"]))
	} else {
		fmt.Fprintln(e.Stdout, "Auto-activation: off (an administrator activates each build)")
		if r, _ := a["reason"].(string); r != "" {
			fmt.Fprintf(e.Stdout, "  It was %s.\n", r)
		}
	}
	if f, _ := a["failures"].(float64); f > 0 {
		fmt.Fprintf(e.Stdout, "  Failed activations in a row: %d\n", int(f))
	}
}

const autoWarning = `Auto-activation lets whoever holds an artifact key for this site change what it serves, with no one in the loop:
a build uploaded with the branch tag goes live by itself. Only builds tagged with exactly that branch do; a failed
build is put back; three failures in a row switch it off. A PHP site in release mode is only switched: no migration
runs. Keep the key as a CI secret that only the protected branch can read.`

// artifactAuto shows, turns on (one branch, typed confirmation, a fresh code) or off the opt-in.
func (e *Env) artifactAuto(ctx context.Context, c *panelclient.Client, o *opts, site string) error {
	path := "/api/v1/sites/" + segment(site) + "/artifacts/auto"
	switch {
	case o.on && o.off:
		return errors.New("choose --on or --off, not both")
	case o.on:
		if o.branch == "" {
			return errors.New("--on needs --branch NAME: only builds uploaded with that branch go live by themselves")
		}
		if o.confirm != "" && o.confirm != site {
			return errors.New("--confirm must be the site's domain")
		}
		if !o.yes && o.confirm == "" {
			fmt.Fprintln(e.Stderr, autoWarning)
			return errors.New("add --yes to confirm (or --confirm " + site + ")")
		}
		var out map[string]any
		if err := c.Do(ctx, "PUT", path, map[string]any{"enabled": true, "branch": o.branch, "confirm": site}, &out); err != nil {
			return err
		}
		if o.json {
			return e.printJSON(out)
		}
		fmt.Fprintf(e.Stdout, "Auto-activation is ON for %s, branch %s.\n", site, o.branch)
		if w, _ := out["warning"].(string); w != "" {
			fmt.Fprintln(e.Stdout, "Note: "+w)
		}
		return nil
	case o.off:
		var out map[string]any
		if err := c.Do(ctx, "PUT", path, map[string]any{"enabled": false}, &out); err != nil {
			return err
		}
		if o.json {
			return e.printJSON(out)
		}
		fmt.Fprintf(e.Stdout, "Auto-activation is off for %s.\n", site)
		return nil
	}
	var out map[string]any
	if err := c.Do(ctx, "GET", "/api/v1/sites/"+segment(site)+"/artifacts", nil, &out); err != nil {
		return err
	}
	if o.json {
		return e.printJSON(out["auto"])
	}
	e.printAuto(out)
	return nil
}
