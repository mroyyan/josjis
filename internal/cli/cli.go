// Package cli is the command line client: `josjis status`, `josjis sites` and
// the rest talk to a panel over its HTTP API, the same way a browser does.
package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"josjis/internal/panelclient"
)

// Env is everything the commands need from the outside, so tests can supply it.
type Env struct {
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
	Getenv func(string) string
	// ReadSecret reads a password without echo; it must refuse non-terminals.
	ReadSecret func(prompt string) (string, error)
	// Interactive says whether a person is at the keyboard.
	Interactive bool
}

// DefaultURL is where a panel listens unless told otherwise (an install from before the port
// was chosen at random, and any machine where the panel's own file cannot be read).
const DefaultURL = "http://127.0.0.1:8888"

// panelEnvFile is where setup writes the panel's listen address on a fresh install.
var panelEnvFile = "/etc/josjis/panel.env"

// DefaultPanelURL is the address of the panel on this machine: the port in the panel's own
// environment file if there is one, else DefaultURL. In the opt-in public mode (the panel
// listens on all addresses with TLS) it is the public origin, because the panel answers only
// there.
func DefaultPanelURL() string {
	b, err := os.ReadFile(panelEnvFile)
	if err != nil {
		return DefaultURL
	}
	for _, line := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "JOSJIS_EXTRA="); ok {
			f := strings.Fields(v)
			for i, w := range f {
				if w == "--public-origin" && i+1 < len(f) && strings.HasPrefix(f[i+1], "https://") {
					return f[i+1]
				}
			}
		}
	}
	for _, line := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "JOSJIS_LISTEN="); ok {
			if h, port, ok := strings.Cut(strings.TrimSpace(v), ":"); ok && h == "127.0.0.1" {
				if n, err := strconv.Atoi(port); err == nil && n >= 1024 && n <= 65535 {
					return "http://127.0.0.1:" + port
				}
			}
		}
	}
	return DefaultURL
}

// Names lists the client commands, so the main program knows which words are ours.
var Names = map[string]bool{
	"login": true, "logout": true, "status": true, "sites": true, "services": true, "components": true,
	"servers": true, "replication": true, "sync": true, "databases": true, "backups": true, "firewall": true, "hardening": true, "update": true, "audit": true,
	"users": true, "api": true, "mcp": true, "export": true, "apply": true, "artifacts": true, "previews": true, "releases": true,
}

// Usage is the help text for the client commands.
const Usage = `Talk to a panel (default http://127.0.0.1:8888, or JOSJIS_URL / --url):
  josjis login [--user NAME]        sign in with your password and authenticator code
  josjis logout                     forget the saved session
  josjis replication                PostgreSQL replication: "setup --primary local --replica NAME --primary-addr IP --replica-addr IP",
                                    "promote --yes" or "disable --yes" (act on the selected server; see "servers select");
                                    "failover" shows the primary seen from several places, "failover set --primary local
                                    --replica NAME --primary-addr IP [--off]" watches it, "failover promote --confirm-primary-off"
                                    promotes the replica after fencing checks
  josjis replication mariadb        MariaDB replication on the selected server: "mariadb setup --primary local --replica NAME
                                    --primary-addr IP --replica-addr IP", "mariadb failover" (evidence, verdict, plan),
                                    "mariadb promote" (fences a running primary first) or, when the primary is gone,
                                    "mariadb promote --confirm-primary-off --accept-lag REPLICA-NAME", "mariadb disable --yes",
                                    "mariadb abandon --yes --confirm HOST-NAME" (a replica that cannot be promoted or disabled: turns replication off, keeps its data)
  josjis sync SITE                 copy of a site on another server: "sync set SITE --to NAME --every HOURS [--uploads] [--off]",
                                    "sync run SITE", "sync drop SITE --yes" (deletes the other server's copy)
  josjis artifacts SITE             builds from CI waiting for a site; "artifacts upload SITE FILE.tar.gz [--branch B]" (an artifact key from
                                    JOSJIS_ARTIFACT_KEY or --key-file, no sign-in), "activate SITE SHA256" (asks for a code), "discard SITE SHA256",
                                    "keys SITE", "key-new SITE --name N [--days D]", "key-revoke SITE ID",
                                    "auto SITE" (shows), "auto SITE --on --branch B --yes" or "--off" (builds tagged with that branch go live by themselves)
  josjis previews SITE              per-branch previews (Caddy only): "previews create SITE BRANCH [--artifact SHA256]", "previews remove SITE PREVIEW",
                                    "previews config --preview-domain preview.example.com [--max N] [--days N]" or "config --off"
  josjis releases SITE              release mode of a PHP site and its releases; "releases on SITE [--preset laravel|front-controller|plain]
                                    [--web-dir public|root] [--link PATH]... [--health-path /up]" (a new or empty site; asks for a code),
                                    "releases off SITE" (before the first release), "releases rollback SITE ID" (code only),
                                    "releases prepare SITE --artifact SHA256 | --repo URL --ref BRANCH" (not switched),
                                    "releases run SITE COMMAND --release ID | --live [--backup-db mariadb:NAME]" (one command of the
                                    preset's list; a migration backs the database up first), "releases switch SITE ID", "releases discard SITE ID"
  josjis servers                    other servers this panel manages; "servers select NAME" switches (local = this one)
  josjis status                     server facts and the panel version
  josjis sites                      list websites
  josjis services NAME              state of a service; "services restart NAME" restarts it
  josjis components                 list components; "components install [--force] ID" or "remove ID"
  josjis databases                  list databases the panel made
  josjis backups                    list backups; "backups create [sites]" makes one
  josjis firewall                   firewall state and rules
  josjis hardening                  the read-only hardening checklist
  josjis update                     "update check" or "update apply" (needs a code)
  josjis audit [-n 20]              the latest audit entries (administrators)
  josjis users                      the panel's accounts (administrators)
  josjis api METHOD PATH [JSON]     any API call; JSON may be - to read stdin
  josjis export [--out josjis.json] the sites and settings as a JSON file, without secrets
  josjis apply [--file josjis.json] show what the file would change; --dry-run=false does it
                                    (--prune --yes also deletes what the file's "managed" list owns)
  josjis mcp [--allow-write]        an MCP server on stdin/stdout for AI assistants

Sign-in: "josjis login" keeps a private session file (30 min idle, 12 h at most).
For scripts, set JOSJIS_TOKEN to an API token (Settings > API tokens): it can read
and restart services but never runs anything that needs an authenticator code.
Add --json to print the raw answer.
`

type opts struct {
	url, tokenFile                             string
	json, insecure                             bool
	force                                      bool
	yes                                        bool
	primary, replica, primaryAddr, replicaAddr string
	to                                         string
	every                                      int
	uploads, off, confirmOff                   bool
	acceptLag, confirm                         string
	keyFile, branch, name                      string
	days, max                                  int
	previewDomain, artifact                    string
	preset, webDir, healthPath                 string
	links                                      []string
	release, backupDB, repo, ref               string
	live, prepare, on                          bool
}

func (o *opts) register(fs *flag.FlagSet) {
	fs.StringVar(&o.url, "url", "", "panel address (default $JOSJIS_URL or "+DefaultURL+")")
	fs.StringVar(&o.tokenFile, "token-file", "", "file holding an API token (or set JOSJIS_TOKEN)")
	fs.BoolVar(&o.json, "json", false, "print the raw JSON answer")
	fs.BoolVar(&o.force, "force", false, "install even when the memory check says the server is too small")
	fs.BoolVar(&o.yes, "yes", false, "confirm a step that cannot be undone")
	fs.StringVar(&o.primary, "primary", "local", "replication: the server that keeps the data (local or a name from `josjis servers`)")
	fs.StringVar(&o.replica, "replica", "", "replication: the server that receives a copy")
	fs.StringVar(&o.primaryAddr, "primary-addr", "", "replication: the primary's private address")
	fs.StringVar(&o.replicaAddr, "replica-addr", "", "replication: the replica's private address")
	fs.StringVar(&o.to, "to", "", "sync: the server that receives the copy (a name from `josjis servers`)")
	fs.IntVar(&o.every, "every", 24, "sync: how often, in hours (1, 6, 12 or 24)")
	fs.BoolVar(&o.uploads, "uploads", false, "sync: include the uploads folders")
	fs.BoolVar(&o.off, "off", false, "turn the schedule off (sync set, replication failover set), or auto-activation off (artifacts auto)")
	fs.BoolVar(&o.confirmOff, "confirm-primary-off", false, "failover promote: you have made sure the old primary is switched off or cut off")
	fs.StringVar(&o.acceptLag, "accept-lag", "", "mariadb promote: the replica's server name, typed, to accept that the lost primary's last writes may be lost")
	fs.StringVar(&o.confirm, "confirm", "", "mariadb abandon: the selected server's own host name, typed (shown by josjis replication mariadb)")
	fs.StringVar(&o.keyFile, "key-file", "", "artifacts upload: file holding an artifact key (or set JOSJIS_ARTIFACT_KEY)")
	fs.StringVar(&o.branch, "branch", "", "artifacts upload: the branch the build was made from")
	fs.StringVar(&o.name, "name", "", "artifacts key-new: a name for the key")
	fs.IntVar(&o.days, "days", 0, "artifacts key-new: days until the key expires (default 90)")
	fs.StringVar(&o.previewDomain, "preview-domain", "", "previews config: the name whose subdomains point at this server (for example preview.example.com)")
	fs.IntVar(&o.max, "max", 0, "previews config: most previews at once (1 to 10, default 3)")
	fs.StringVar(&o.artifact, "artifact", "", "previews create: build the preview from this waiting artifact (its SHA-256)")
	fs.StringVar(&o.preset, "preset", "", "releases on: plain, laravel or front-controller")
	fs.StringVar(&o.webDir, "web-dir", "", "releases on: the web folder of a release, public or root")
	fs.Func("link", "releases on: a persistent path linked from data/ besides the preset's own (repeat for more, at most 5)", func(v string) error {
		o.links = append(o.links, v)
		return nil
	})
	fs.StringVar(&o.healthPath, "health-path", "", "releases on: the path the check after a switch asks for (for example /up)")
	fs.StringVar(&o.release, "release", "", "releases run: the prepared release to run the command on")
	fs.BoolVar(&o.live, "live", false, "releases run: run the command on the live release")
	fs.StringVar(&o.backupDB, "backup-db", "", "releases run: for a migration, the database the site uses, backed up first (mariadb:NAME or postgresql:NAME)")
	fs.StringVar(&o.repo, "repo", "", "releases prepare: the repository to download (https://... or git@host:owner/name.git)")
	fs.StringVar(&o.ref, "ref", "", "releases prepare: the branch or tag to download")
	fs.BoolVar(&o.prepare, "prepare", false, "artifacts activate: prepare the release only (a PHP site in release mode); switch to it later")
	fs.BoolVar(&o.on, "on", false, "artifacts auto: let a build tagged with --branch go live by itself (needs --yes and a code)")
	fs.BoolVar(&o.insecure, "insecure", false, "allow plain http to a public address (not recommended)")
}

func (e *Env) token(o *opts) (string, error) {
	if o.tokenFile != "" {
		b, err := os.ReadFile(o.tokenFile)
		if err != nil {
			return "", err
		}
		return strings.TrimSpace(string(b)), nil
	}
	return strings.TrimSpace(e.Getenv("JOSJIS_TOKEN")), nil
}

func (e *Env) prompt(what string) (string, error) {
	if !e.Interactive {
		return "", errors.New("this needs " + strings.ToLower(what) + ", but no terminal is available to ask for it")
	}
	fmt.Fprintf(e.Stderr, "%s: ", what)
	line, err := bufio.NewReader(e.Stdin).ReadString('\n')
	if err != nil && line == "" {
		return "", err
	}
	return strings.TrimSpace(line), nil
}

// client builds a signed-in client from the flags, the environment and the saved session.
func (e *Env) client(o *opts) (*panelclient.Client, error) {
	base := o.url
	if base == "" {
		base = e.Getenv("JOSJIS_URL")
	}
	tok, err := e.token(o)
	if err != nil {
		return nil, err
	}
	if base == "" && tok == "" {
		base = panelclient.SavedBase()
	}
	if base == "" {
		base = DefaultPanelURL()
	}
	c, err := panelclient.New(base, tok, o.insecure)
	if err != nil {
		return nil, err
	}
	c.Prompt = e.prompt
	if tok == "" && !c.LoadSession() {
		return nil, errors.New("not signed in: run `josjis login`, or set JOSJIS_TOKEN to an API token")
	}
	return c, nil
}

// Run executes one client command.
func Run(ctx context.Context, e Env, args []string) error {
	if len(args) == 0 {
		fmt.Fprint(e.Stderr, Usage)
		return errors.New("no command given")
	}
	cmd, rest := args[0], args[1:]
	switch cmd {
	case "login":
		return e.login(ctx, rest)
	case "logout":
		return e.logout(rest)
	case "mcp":
		return e.mcp(ctx, rest)
	case "export":
		return e.export(ctx, rest)
	case "apply":
		return e.apply(ctx, rest)
	}
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fs.SetOutput(e.Stderr)
	var o opts
	o.register(fs)
	n := fs.Int("n", 20, "how many entries")
	if err := fs.Parse(reorder(rest)); err != nil {
		return err
	}
	pos := fs.Args()
	if cmd == "artifacts" && len(pos) > 0 && pos[0] == "upload" {
		return e.artifactUpload(ctx, &o, pos) // an artifact key, not a sign-in
	}
	c, err := e.client(&o)
	if err != nil {
		return err
	}
	err = e.dispatch(ctx, c, &o, cmd, pos, *n)
	if serr := c.SaveIfChanged(); err == nil {
		err = serr
	}
	return err
}

func (e *Env) dispatch(ctx context.Context, c *panelclient.Client, o *opts, cmd string, pos []string, n int) error {
	switch cmd {
	case "servers":
		return e.servers(ctx, c, o, pos)
	case "replication":
		return e.replication(ctx, c, o, pos)
	case "sync":
		return e.siteSync(ctx, c, o, pos)
	case "artifacts":
		return e.artifacts(ctx, c, o, pos)
	case "previews":
		return e.previews(ctx, c, o, pos)
	case "releases":
		return e.releases(ctx, c, o, pos)
	case "status":
		return e.status(ctx, c, o)
	case "sites":
		return e.sites(ctx, c, o)
	case "services":
		return e.services(ctx, c, o, pos)
	case "components":
		return e.components(ctx, c, o, pos)
	case "databases":
		return e.list(ctx, c, o, "/api/v1/databases", "databases", []string{"engine", "name", "user"})
	case "backups":
		return e.backups(ctx, c, o, pos)
	case "firewall":
		return e.firewall(ctx, c, o)
	case "hardening":
		return e.hardening(ctx, c, o)
	case "update":
		return e.update(ctx, c, o, pos)
	case "audit":
		return e.audit(ctx, c, o, n)
	case "users":
		return e.list(ctx, c, o, "/api/v1/users", "users", []string{"username", "role", "mfa", "disabled"})
	case "api":
		return e.api(ctx, c, o, pos)
	}
	return fmt.Errorf("unknown command %q", cmd)
}

// isValueFlag tells the flags that take a value, so reorder keeps the value with its flag.
func isValueFlag(a string) bool {
	switch strings.TrimLeft(a, "-") {
	case "primary", "replica", "primary-addr", "replica-addr", "to", "every", "key-file", "branch", "name", "days", "max", "preview-domain", "artifact", "accept-lag", "confirm",
		"preset", "web-dir", "link", "health-path", "release", "backup-db", "repo", "ref":
		return true
	}
	return false
}

// reorder lets flags come after the words (josjis audit -n 5 or josjis sites --json).
func reorder(args []string) []string {
	var flags, words []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if strings.HasPrefix(a, "-") && a != "-" {
			flags = append(flags, a)
			if (a == "-n" || a == "--n" || a == "-url" || a == "--url" || a == "--token-file" || a == "-token-file" || isValueFlag(a)) && i+1 < len(args) {
				i++
				flags = append(flags, args[i])
			}
		} else {
			words = append(words, a)
		}
	}
	return append(flags, words...)
}

func (e *Env) printJSON(v any) error {
	enc := json.NewEncoder(e.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func (e *Env) login(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("login", flag.ContinueOnError)
	fs.SetOutput(e.Stderr)
	var o opts
	o.register(fs)
	user := fs.String("user", "owner", "account name")
	if err := fs.Parse(args); err != nil {
		return err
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
	if !e.Interactive {
		return errors.New("login needs a terminal: the password and the code are never read from arguments, files or pipes")
	}
	pw, err := e.ReadSecret("Password: ")
	if err != nil {
		return err
	}
	code, err := e.prompt("Authenticator code")
	if err != nil {
		return err
	}
	if err := c.Login(ctx, *user, pw, code); err != nil {
		return err
	}
	if err := c.SaveSession(); err != nil {
		return err
	}
	fmt.Fprintln(e.Stdout, "Signed in to", c.Base)
	return nil
}

func (e *Env) logout(args []string) error {
	_ = args
	if err := panelclient.ForgetSession(); err != nil {
		return err
	}
	fmt.Fprintln(e.Stdout, "Signed out on this computer. (The session on the panel ends by itself; use the Account page to end it now.)")
	return nil
}

func table(w io.Writer, rows [][]string) {
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	for _, r := range rows {
		fmt.Fprintln(tw, strings.Join(r, "\t"))
	}
	_ = tw.Flush()
}

func str(v any) string {
	switch x := v.(type) {
	case nil:
		return "-"
	case string:
		return x
	case float64:
		if x == float64(int64(x)) {
			return fmt.Sprint(int64(x))
		}
		return fmt.Sprint(x)
	}
	return fmt.Sprint(v)
}

// get fetches a JSON object.
func get(ctx context.Context, c *panelclient.Client, path string) (map[string]any, error) {
	var out map[string]any
	if err := c.Do(ctx, "GET", path, nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (e *Env) status(ctx context.Context, c *panelclient.Client, o *opts) error {
	sys, err := get(ctx, c, "/api/v1/system")
	if err != nil {
		return err
	}
	set, _ := get(ctx, c, "/api/v1/settings")
	if o.json {
		return e.printJSON(map[string]any{"system": sys, "panel": set})
	}
	rows := [][]string{{"Host", str(sys["hostname"])}}
	if s, ok := sys["uptime_seconds"].(float64); ok {
		rows = append(rows, []string{"Uptime", (time.Duration(s) * time.Second).Round(time.Minute).String()})
	}
	if l, ok := sys["load"].([]any); ok && len(l) == 3 {
		rows = append(rows, []string{"Load", fmt.Sprintf("%s %s %s", str(l[0]), str(l[1]), str(l[2]))})
	}
	if t, ok := sys["mem_total_kb"].(float64); ok {
		a, _ := sys["mem_available_kb"].(float64)
		rows = append(rows, []string{"Memory", fmt.Sprintf("%d MB used of %d MB", int64(t-a)/1024, int64(t)/1024)})
	}
	if v, ok := set["version"]; ok {
		rows = append(rows, []string{"Panel", "v" + str(v)})
	}
	table(e.Stdout, rows)
	return nil
}

func (e *Env) list(ctx context.Context, c *panelclient.Client, o *opts, path, key string, cols []string) error {
	out, err := get(ctx, c, path)
	if err != nil {
		return err
	}
	if o.json {
		return e.printJSON(out)
	}
	items, _ := out[key].([]any)
	if len(items) == 0 {
		fmt.Fprintln(e.Stdout, "(none)")
		return nil
	}
	rows := [][]string{upper(cols)}
	for _, it := range items {
		m, _ := it.(map[string]any)
		var r []string
		for _, col := range cols {
			r = append(r, str(m[col]))
		}
		rows = append(rows, r)
	}
	table(e.Stdout, rows)
	return nil
}

func upper(s []string) []string {
	o := make([]string, len(s))
	for i, x := range s {
		o[i] = strings.ToUpper(x)
	}
	return o
}

func (e *Env) sites(ctx context.Context, c *panelclient.Client, o *opts) error {
	return e.list(ctx, c, o, "/api/v1/sites", "sites", []string{"domain", "kind", "port", "tls"})
}

func segment(s string) string { return url.PathEscape(s) }

func (e *Env) services(ctx context.Context, c *panelclient.Client, o *opts, pos []string) error {
	var out map[string]any
	switch {
	case len(pos) == 1:
		if err := c.Do(ctx, "GET", "/api/v1/services/"+segment(pos[0]), nil, &out); err != nil {
			return err
		}
	case len(pos) == 2 && pos[0] == "restart":
		if err := c.Do(ctx, "POST", "/api/v1/services/"+segment(pos[1])+"/restart", map[string]any{}, &out); err != nil {
			return err
		}
	default:
		return errors.New("usage: josjis services NAME | josjis services restart NAME")
	}
	if o.json {
		return e.printJSON(out)
	}
	if st, ok := out["state"]; ok {
		fmt.Fprintf(e.Stdout, "%s: %s\n", str(out["service"]), str(st))
	} else {
		fmt.Fprintf(e.Stdout, "%s: %s\n", str(out["service"]), str(out["result"]))
	}
	return nil
}

// job waits for a background task the panel started.
func (e *Env) job(ctx context.Context, c *panelclient.Client, o *opts, method, path string, body any) error {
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
	res, err := c.WaitJob(ctx, started.Job, nil)
	if err != nil {
		return err
	}
	if o.json {
		var v any
		_ = json.Unmarshal(res, &v)
		return e.printJSON(v)
	}
	fmt.Fprintln(e.Stdout, "Done.")
	return nil
}

func (e *Env) components(ctx context.Context, c *panelclient.Client, o *opts, pos []string) error {
	if len(pos) == 2 && (pos[0] == "install" || pos[0] == "remove") {
		body := map[string]any{}
		if o.force && pos[0] == "install" {
			body["force"] = true
		}
		return e.job(ctx, c, o, "POST", "/api/v1/components/"+segment(pos[1])+"/"+pos[0], body)
	}
	if len(pos) != 0 {
		return errors.New("usage: josjis components | josjis components install [--force] ID | josjis components remove ID")
	}
	return e.list(ctx, c, o, "/api/v1/components", "components", []string{"id", "kind", "installed", "version", "ram_mb"})
}

func (e *Env) backups(ctx context.Context, c *panelclient.Client, o *opts, pos []string) error {
	if len(pos) >= 1 && pos[0] == "create" {
		scope := "sites"
		if len(pos) > 1 {
			scope = pos[1]
		}
		if scope != "sites" {
			return errors.New("usage: josjis backups create [sites]  (database backups: use `josjis api POST /api/v1/backups`)")
		}
		return e.job(ctx, c, o, "POST", "/api/v1/backups", map[string]string{"scope": "sites"})
	}
	return e.list(ctx, c, o, "/api/v1/backups", "backups", []string{"file", "scope", "created", "size"})
}

func (e *Env) firewall(ctx context.Context, c *panelclient.Client, o *opts) error {
	out, err := get(ctx, c, "/api/v1/firewall")
	if err != nil {
		return err
	}
	if o.json {
		return e.printJSON(out)
	}
	fmt.Fprintf(e.Stdout, "Installed: %s   Enabled: %s\n", str(out["installed"]), str(out["enabled"]))
	rules, _ := out["rules"].([]any)
	rows := [][]string{{"PORT", "PROTO", "FROM", "LABEL"}}
	for _, r := range rules {
		m, _ := r.(map[string]any)
		src := str(m["source"])
		if src == "-" || src == "" {
			src = "anywhere"
		}
		rows = append(rows, []string{str(m["port"]), str(m["proto"]), src, str(m["label"])})
	}
	if len(rows) > 1 {
		table(e.Stdout, rows)
	}
	return nil
}

func (e *Env) hardening(ctx context.Context, c *panelclient.Client, o *opts) error {
	out, err := get(ctx, c, "/api/v1/security/hardening")
	if err != nil {
		return err
	}
	if o.json {
		return e.printJSON(out)
	}
	checks, _ := out["checks"].([]any)
	mark := map[string]string{"ok": "PASS", "warn": "FIX ", "info": "TIP "}
	for _, ch := range checks {
		m, _ := ch.(map[string]any)
		fmt.Fprintf(e.Stdout, "%s  %s\n      %s\n", mark[str(m["status"])], str(m["title"]), str(m["detail"]))
	}
	return nil
}

func (e *Env) update(ctx context.Context, c *panelclient.Client, o *opts, pos []string) error {
	switch {
	case len(pos) == 1 && pos[0] == "check":
		out, err := get(ctx, c, "/api/v1/update")
		if err != nil {
			return err
		}
		if o.json {
			return e.printJSON(out)
		}
		fmt.Fprintf(e.Stdout, "Installed v%s, latest v%s", str(out["current"]), str(out["latest"]))
		if out["newer"] == true {
			fmt.Fprint(e.Stdout, " (an update is available: josjis update apply)")
		}
		fmt.Fprintln(e.Stdout)
		return nil
	case len(pos) == 1 && pos[0] == "apply":
		var st map[string]any
		if err := c.Do(ctx, "GET", "/api/v1/update", nil, &st); err != nil {
			return err
		}
		if st["newer"] != true {
			fmt.Fprintln(e.Stdout, "Already on the latest version.")
			return nil
		}
		return e.job(ctx, c, o, "POST", "/api/v1/update/apply", map[string]string{"version": "v" + str(st["latest"])})
	}
	return errors.New("usage: josjis update check | josjis update apply")
}

func (e *Env) audit(ctx context.Context, c *panelclient.Client, o *opts, n int) error {
	out, err := get(ctx, c, "/api/v1/audit")
	if err != nil {
		return err
	}
	if o.json {
		return e.printJSON(out)
	}
	entries, _ := out["entries"].([]any)
	if n > 0 && len(entries) > n {
		entries = entries[:n]
	}
	rows := [][]string{{"TIME", "ACTOR", "ACTION", "TARGET", "RESULT"}}
	for _, it := range entries {
		m, _ := it.(map[string]any)
		ts := "-"
		if f, ok := m["ts"].(float64); ok {
			ts = time.Unix(int64(f), 0).Format("2006-01-02 15:04:05")
		}
		rows = append(rows, []string{ts, str(m["actor"]), str(m["action"]), str(m["target"]), str(m["result"])})
	}
	table(e.Stdout, rows)
	return nil
}

// api is the escape hatch: any call, printed as JSON.
func (e *Env) api(ctx context.Context, c *panelclient.Client, o *opts, pos []string) error {
	if len(pos) < 2 || len(pos) > 3 {
		return errors.New("usage: josjis api METHOD /api/v1/PATH [JSON | -]")
	}
	method := strings.ToUpper(pos[0])
	switch method {
	case "GET", "POST", "PUT", "DELETE":
	default:
		return errors.New("the method must be GET, POST, PUT or DELETE")
	}
	if !strings.HasPrefix(pos[1], "/api/v1/") || strings.ContainsAny(pos[1], " \r\n\\") || strings.Contains(pos[1], "..") {
		return errors.New("the path must start with /api/v1/")
	}
	var body any
	if len(pos) == 3 {
		raw := pos[2]
		if raw == "-" {
			b, err := io.ReadAll(io.LimitReader(e.Stdin, 1<<20))
			if err != nil {
				return err
			}
			raw = string(b)
		}
		if err := json.Unmarshal([]byte(raw), &body); err != nil {
			return errors.New("the body is not valid JSON")
		}
	}
	var out any
	if err := c.Do(ctx, method, pos[1], body, &out); err != nil {
		return err
	}
	// A background task is followed to its end.
	if m, ok := out.(map[string]any); ok {
		if id, ok := m["job"].(string); ok && len(m) == 1 {
			fmt.Fprintln(e.Stderr, "Working...")
			res, err := c.WaitJob(ctx, id, nil)
			if err != nil {
				return err
			}
			var v any
			_ = json.Unmarshal(res, &v)
			return e.printJSON(v)
		}
	}
	return e.printJSON(out)
}

// SortedKeys is a small helper for stable output.
func SortedKeys(m map[string]any) []string {
	k := make([]string, 0, len(m))
	for x := range m {
		k = append(k, x)
	}
	sort.Strings(k)
	return k
}

// servers lists the servers this panel manages, or selects one. The choice is
// kept in the saved session, like the browser keeps it, so later commands act
// on that server until you select "local" again. An API token always acts on
// the panel's own server.
func (e *Env) servers(ctx context.Context, c *panelclient.Client, o *opts, pos []string) error {
	if len(pos) == 2 && pos[0] == "select" {
		var out any
		if err := c.Do(ctx, "POST", "/api/v1/servers/select", map[string]string{"name": pos[1]}, &out); err != nil {
			return err
		}
		fmt.Fprintln(e.Stdout, "Now managing", pos[1])
		return nil
	}
	if len(pos) != 0 {
		return errors.New("usage: josjis servers | josjis servers select NAME   (use \"local\" for this panel's own server)")
	}
	var out struct {
		Selected string `json:"selected"`
		Servers  []struct {
			Name string `json:"name"`
			Addr string `json:"addr"`
		} `json:"servers"`
	}
	if err := c.Do(ctx, "GET", "/api/v1/servers", nil, &out); err != nil {
		return err
	}
	if o.json {
		return e.printJSON(out)
	}
	rows := [][]string{{"NAME", "ADDRESS", "SELECTED"}, {"local", "this server", mark(out.Selected == "local" || out.Selected == "")}}
	for _, s := range out.Servers {
		rows = append(rows, []string{s.Name, s.Addr, mark(out.Selected == s.Name)})
	}
	table(e.Stdout, rows)
	return nil
}

func mark(b bool) string {
	if b {
		return "yes"
	}
	return ""
}

// replication shows PostgreSQL replication on the selected server, or sets it
// up, promotes a replica or turns it off. Setting up changes two servers and
// needs a fresh code; promote and disable need --yes as well.
func (e *Env) replication(ctx context.Context, c *panelclient.Client, o *opts, pos []string) error {
	usage := errors.New("usage: josjis replication | replication setup --primary local --replica NAME --primary-addr IP --replica-addr IP | replication promote --yes | replication disable --yes")
	if len(pos) == 0 {
		var out map[string]any
		if err := c.Do(ctx, "GET", "/api/v1/replication", nil, &out); err != nil {
			return err
		}
		if o.json {
			return e.printJSON(out)
		}
		fmt.Fprintf(e.Stdout, "Role      %s\nVersion   %s\nRunning   %s\n", str(out["role"]), str(out["version"]), str(out["running"]))
		if v, ok := out["receiver"]; ok {
			fmt.Fprintf(e.Stdout, "Primary   %s (%s)\nBacklog   %s bytes\nLast change %s s ago\n", str(out["primary"]), str(v), str(out["backlog_bytes"]), str(out["last_change_seconds"]))
		}
		if reps, ok := out["replicas"].([]any); ok {
			for _, r := range reps {
				if m, ok := r.(map[string]any); ok {
					fmt.Fprintf(e.Stdout, "Replica   %s  %s  lag %s bytes\n", str(m["address"]), str(m["state"]), str(m["lag_bytes"]))
				}
			}
		}
		return nil
	}
	if len(pos) >= 1 && pos[0] == "failover" {
		return e.failover(ctx, c, o, pos[1:])
	}
	if len(pos) >= 1 && pos[0] == "mariadb" {
		return e.mariaReplication(ctx, c, o, pos[1:])
	}
	if len(pos) != 1 {
		return usage
	}
	switch pos[0] {
	case "setup":
		if o.replica == "" || o.primaryAddr == "" || o.replicaAddr == "" {
			return usage
		}
		return e.job(ctx, c, o, "POST", "/api/v1/replication", map[string]string{"primary": o.primary, "replica": o.replica, "primary_addr": o.primaryAddr, "replica_addr": o.replicaAddr})
	case "promote":
		if !o.yes {
			return errors.New("promote makes this server a writable primary and cannot be undone; run it again with --yes")
		}
		var out any
		if err := c.Do(ctx, "POST", "/api/v1/replication/promote", map[string]string{}, &out); err != nil {
			return err
		}
		return e.printJSON(out)
	case "disable":
		if !o.yes {
			return errors.New("disable removes the replication user, slot and access from this primary; run it again with --yes")
		}
		var out any
		if err := c.Do(ctx, "POST", "/api/v1/replication/disable", map[string]string{}, &out); err != nil {
			return err
		}
		return e.printJSON(out)
	}
	return usage
}

func onOff(b bool) string {
	if b {
		return "on"
	}
	return "off"
}

// failover shows the assisted-failover view of the PostgreSQL primary, sets
// which two servers are watched, or promotes the replica after the panel's
// fencing checks. Nothing here promotes by itself.
func (e *Env) failover(ctx context.Context, c *panelclient.Client, o *opts, pos []string) error {
	usage := errors.New("usage: josjis replication failover | failover set --primary local --replica NAME --primary-addr IP [--off] | failover promote --confirm-primary-off")
	const path = "/api/v1/replication/failover"
	switch {
	case len(pos) == 0:
		var out map[string]any
		if err := c.Do(ctx, "GET", path, nil, &out); err != nil {
			return err
		}
		if o.json {
			return e.printJSON(out)
		}
		if out["configured"] != true {
			fmt.Fprintln(e.Stdout, "Not set up. Use: josjis replication failover set --primary local --replica NAME --primary-addr IP")
			return nil
		}
		plan, _ := out["plan"].(map[string]any)
		fmt.Fprintf(e.Stdout, "Watching  %s -> %s (primary at %s)  alerts %s\n", str(plan["primary"]), str(plan["replica"]), str(plan["primary_addr"]), onOff(plan["enabled"] == true))
		if a, ok := out["assessment"].(map[string]any); ok {
			fmt.Fprintf(e.Stdout, "Verdict   %s\n%s\n", str(a["verdict"]), str(a["summary"]))
			if ev, ok := out["evidence"].(map[string]any); ok {
				for _, k := range []string{"replica_probe", "panel_probe"} {
					if m, ok := ev[k].(map[string]any); ok {
						fmt.Fprintf(e.Stdout, "Probe     from %s: answered %s %s\n", str(m["from"]), str(m["answered"]), str(m["reason"]))
					}
				}
			}
			if bl, ok := a["blockers"].([]any); ok && a["can_promote"] != true {
				for _, b := range bl {
					fmt.Fprintf(e.Stdout, "Blocked   %s\n", str(b))
				}
			}
			if ns, ok := a["notes"].([]any); ok {
				for _, n := range ns {
					fmt.Fprintf(e.Stdout, "Note      %s\n", str(n))
				}
			}
			fmt.Fprintf(e.Stdout, "Can promote now: %s\n", str(a["can_promote"]))
		}
		return nil
	case len(pos) == 1 && pos[0] == "set":
		if o.replica == "" || o.primaryAddr == "" {
			return usage
		}
		var out any
		if err := c.Do(ctx, "PUT", path, map[string]any{"enabled": !o.off, "primary": o.primary, "replica": o.replica, "primary_addr": o.primaryAddr}, &out); err != nil {
			return err
		}
		return e.printJSON(out)
	case len(pos) == 1 && pos[0] == "promote":
		if !o.confirmOff {
			return errors.New("promote only works when the old primary is switched off or cut off from everything that writes to it; once you have made sure of that, run it again with --confirm-primary-off")
		}
		var out any
		if err := c.Do(ctx, "POST", path+"/promote", map[string]any{"confirm_primary_off": true}, &out); err != nil {
			return err
		}
		return e.printJSON(out)
	}
	return usage
}

// mariaReplication shows MariaDB replication on the selected server, sets up a
// pair, shows the promote evidence, runs the assisted promote or turns
// replication off. A promote with unknown lag needs both confirmations.
func (e *Env) mariaReplication(ctx context.Context, c *panelclient.Client, o *opts, pos []string) error {
	usage := errors.New("usage: josjis replication mariadb | mariadb setup --primary local --replica NAME --primary-addr IP --replica-addr IP | mariadb failover | mariadb promote [--confirm-primary-off --accept-lag REPLICA] | mariadb disable --yes | mariadb abandon --yes --confirm HOST-NAME")
	const base = "/api/v1/replication/mariadb"
	switch {
	case len(pos) == 0:
		var out map[string]any
		if err := c.Do(ctx, "GET", base, nil, &out); err != nil {
			return err
		}
		if o.json {
			return e.printJSON(out)
		}
		fmt.Fprintf(e.Stdout, "Host      %s\nRole      %s\nVersion   %s\nRunning   %s\nRead-only %s\n", str(out["hostname"]), str(out["role"]), str(out["version"]), str(out["running"]), str(out["read_only"]))
		if out["role"] == "replica" {
			fmt.Fprintf(e.Stdout, "Primary   %s\nThreads   I/O %s, SQL %s\nBehind    %s s\nGTID      received %s, applied %s (all applied: %s)\n",
				str(out["primary"]), str(out["io_running"]), str(out["sql_running"]), str(out["seconds_behind"]), str(out["gtid_io_pos"]), str(out["gtid_slave_pos"]), str(out["all_applied"]))
			for _, k := range []string{"last_io_error", "last_sql_error"} {
				if v, ok := out[k]; ok {
					fmt.Fprintf(e.Stdout, "Error     %s\n", str(v))
				}
			}
		}
		if out["role"] == "primary" {
			fmt.Fprintf(e.Stdout, "GTID      %s\n", str(out["gtid_binlog_pos"]))
			if reps, ok := out["replicas"].([]any); ok {
				for _, r := range reps {
					fmt.Fprintf(e.Stdout, "Replica   %s\n", str(r))
				}
			}
			if out["copy_account"] == true {
				fmt.Fprintln(e.Stdout, "Note      the copy account josjis_copy is still there; disable or set up again to remove it")
			}
		}
		return nil
	case len(pos) == 1 && pos[0] == "setup":
		if o.replica == "" || o.primaryAddr == "" || o.replicaAddr == "" {
			return usage
		}
		return e.job(ctx, c, o, "POST", base, map[string]string{"primary": o.primary, "replica": o.replica, "primary_addr": o.primaryAddr, "replica_addr": o.replicaAddr})
	case len(pos) == 1 && pos[0] == "failover":
		var out map[string]any
		if err := c.Do(ctx, "GET", base+"/failover", nil, &out); err != nil {
			return err
		}
		if o.json {
			return e.printJSON(out)
		}
		if out["configured"] != true {
			fmt.Fprintln(e.Stdout, "Not set up. Use: josjis replication mariadb setup --primary local --replica NAME --primary-addr IP --replica-addr IP")
			return nil
		}
		pair, _ := out["pair"].(map[string]any)
		fmt.Fprintf(e.Stdout, "Pair      %s -> %s (primary at %s)\n", str(pair["primary"]), str(pair["replica"]), str(pair["primary_addr"]))
		if n, ok := out["note"]; ok {
			fmt.Fprintf(e.Stdout, "Note      %s\n", str(n))
		}
		if a, ok := out["assessment"].(map[string]any); ok {
			fmt.Fprintf(e.Stdout, "Verdict   %s\n%s\nPlan      %s (lag known: %s)\n", str(a["verdict"]), str(a["summary"]), str(a["plan"]), str(a["lag_known"]))
			if bl, ok := a["blockers"].([]any); ok && a["can_promote"] != true {
				for _, b := range bl {
					fmt.Fprintf(e.Stdout, "Blocked   %s\n", str(b))
				}
			}
			if ns, ok := a["notes"].([]any); ok {
				for _, n := range ns {
					fmt.Fprintf(e.Stdout, "Note      %s\n", str(n))
				}
			}
			fmt.Fprintf(e.Stdout, "Can promote now: %s\n", str(a["can_promote"]))
		}
		return nil
	case len(pos) == 1 && pos[0] == "promote":
		if o.acceptLag != "" && !o.confirmOff {
			return errors.New("--accept-lag is for a primary that is gone; add --confirm-primary-off once you have made sure it is off")
		}
		var out any
		if err := c.Do(ctx, "POST", base+"/promote", map[string]any{"confirm_primary_off": o.confirmOff, "confirm_unknown_lag": o.acceptLag}, &out); err != nil {
			return err
		}
		return e.printJSON(out)
	case len(pos) == 1 && pos[0] == "disable":
		if !o.yes {
			return errors.New("disable removes the replication accounts, settings and TLS files from this primary; run it again with --yes")
		}
		var out any
		if err := c.Do(ctx, "POST", base+"/disable", map[string]string{}, &out); err != nil {
			return err
		}
		return e.printJSON(out)
	case len(pos) == 1 && pos[0] == "abandon":
		if !o.yes || o.confirm == "" {
			return errors.New("abandon takes the selected REPLICA out of replication for good: it stays a standalone, writable server with the data it has and is no longer a copy of the primary (the primary is never touched, and a primary is refused). Run it again with --yes --confirm HOST-NAME, the name that josjis replication mariadb shows as Host")
		}
		var out any
		if err := c.Do(ctx, "POST", base+"/abandon", map[string]string{"confirm": o.confirm}, &out); err != nil {
			return err
		}
		return e.printJSON(out)
	}
	return usage
}

// siteSync shows, sets, runs and drops the one-way copy of a site on another server.
func (e *Env) siteSync(ctx context.Context, c *panelclient.Client, o *opts, pos []string) error {
	usage := errors.New("usage: josjis sync SITE | sync set SITE --to SERVER --every HOURS [--uploads] [--off] | sync run SITE | sync drop SITE --yes")
	switch {
	case len(pos) == 1 && pos[0] != "set" && pos[0] != "run" && pos[0] != "drop":
		var out map[string]any
		if err := c.Do(ctx, "GET", "/api/v1/sites/"+segment(pos[0])+"/sync", nil, &out); err != nil {
			return err
		}
		if o.json {
			return e.printJSON(out)
		}
		plan, _ := out["plan"].(map[string]any)
		if t, _ := plan["target"].(string); t == "" {
			fmt.Fprintln(e.Stdout, "No sync set. Use: josjis sync set SITE --to SERVER --every 24")
			return nil
		}
		fmt.Fprintf(e.Stdout, "Target    %s  every %s h  uploads %s  schedule %s\n", str(plan["target"]), str(plan["every_hours"]), str(plan["uploads"]), onOff(plan["enabled"] == true))
		if l, ok := out["last"].(map[string]any); ok {
			at, _ := l["at"].(float64)
			fmt.Fprintf(e.Stdout, "Last run  %s  ok %s  release %s  files %s  verified %s %s\n", time.Unix(int64(at), 0).Format(time.RFC3339), str(l["ok"]), str(l["release"]), str(l["files"]), str(l["verified"]), str(l["error"]))
		}
		if cp, ok := out["copy"].(map[string]any); ok {
			fmt.Fprintf(e.Stdout, "On target current %s\n", str(cp["current"]))
			if rs, ok := cp["releases"].([]any); ok {
				for _, r := range rs {
					if m, ok := r.(map[string]any); ok {
						// The agent's list says "count", not "files".
						line := fmt.Sprintf("  %s  %s files  %s bytes", str(m["id"]), str(m["count"]), str(m["bytes"]))
						if live, ok := m["live"].(string); ok && live != "" {
							line += "  served " + live
						}
						fmt.Fprintln(e.Stdout, line)
					}
				}
			}
		}
		return nil
	case len(pos) == 2 && pos[0] == "set":
		if o.to == "" {
			return usage
		}
		var out any
		if err := c.Do(ctx, "PUT", "/api/v1/sites/"+segment(pos[1])+"/sync", map[string]any{"enabled": !o.off, "target": o.to, "uploads": o.uploads, "every_hours": o.every}, &out); err != nil {
			return err
		}
		return e.printJSON(out)
	case len(pos) == 2 && pos[0] == "run":
		return e.job(ctx, c, o, "POST", "/api/v1/sites/"+segment(pos[1])+"/sync/run", map[string]string{})
	case len(pos) == 2 && pos[0] == "drop":
		if !o.yes {
			return errors.New("drop deletes the other server's copy of this site, every release; run it again with --yes")
		}
		var out any
		if err := c.Do(ctx, "DELETE", "/api/v1/sites/"+segment(pos[1])+"/sync/copy", nil, &out); err != nil {
			return err
		}
		return e.printJSON(out)
	}
	return usage
}
