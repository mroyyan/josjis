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
//	josjis artifacts keys SITE | key-new SITE --name N [--days D] | key-revoke SITE ID

const artifactUsage = "usage: josjis artifacts SITE | artifacts upload SITE FILE.tar.gz [--branch NAME] [--key-file FILE] | artifacts activate SITE SHA256 [--prepare] | artifacts discard SITE SHA256 | artifacts keys SITE | artifacts key-new SITE --name NAME [--days N] | artifacts key-revoke SITE ID"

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
		base = DefaultURL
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
	fmt.Fprintf(e.Stdout, "Waiting for an administrator to activate it: sha256 %s\n", sha)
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
