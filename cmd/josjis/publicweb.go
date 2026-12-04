package main

// The Let's Encrypt check (http-01) needs port 80, now and at every renewal (an address
// certificate lives about 6 days). Almost every real server already runs nginx, Apache or Caddy
// there. Josjis does not stop it. It opens a tiny listener on a free port of 127.0.0.1 that
// answers only the one challenge path, adds a small block of its own to the web server that
// matches only the panel's address or name on port 80 and passes only /.well-known/acme-challenge/
// to that listener, tests the configuration, reloads (never restarts), and removes the block and
// reloads again when the check is over, also on an error. A leftover block (the run was killed) is
// removed at the next run. If that cannot be done safely, stopping the web server for the seconds
// of the check is the last resort and needs a typed yes or --allow-stop-webserver. See
// docs/public-mode.md ("When a web server already uses port 80").

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"josjis/internal/pubcert"
)

const (
	acmePrefix     = "josjis-acme-"
	nginxConfDir   = "/etc/nginx/conf.d"
	apacheSitesDir = "/etc/apache2/sites-enabled"
	caddyfile      = "/etc/caddy/Caddyfile"
	caddyCandidate = "/etc/caddy/Caddyfile.josjis-acme-new"
	acmeBegin      = "# JOSJIS-ACME-BEGIN (temporary: Josjis removes this block after the Let's Encrypt check; safe to delete)"
	acmeEnd        = "# JOSJIS-ACME-END"
	acmeURLPath    = "/.well-known/acme-challenge/"
)

// The web servers Josjis manages, by the id of the project's own drivers.
var webUnits = map[string]string{"nginx": "nginx.service", "apache": "apache2.service", "caddy": "caddy.service"}

var webLabels = map[string]string{"nginx": "nginx", "apache": "Apache", "caddy": "Caddy"}

// port80Owner says who listens on port 80: "none", "nginx", "apache", "caddy" or "unknown". The
// second result is the first line `ss` printed, for messages.
func (e publicEnv) port80Owner() (string, string) {
	if e.Port80Free() == nil {
		return "none", ""
	}
	out, err := e.Output("ss", "-H", "-ltnp", "sport = :80")
	if err != nil || strings.TrimSpace(out) == "" {
		return "unknown", ""
	}
	line := strings.TrimSpace(strings.Split(strings.TrimSpace(out), "\n")[0])
	names := ssProcessNames(out)
	if len(names) == 0 {
		return "unknown", line
	}
	owner := ""
	for _, n := range names {
		var id string
		switch n {
		case "nginx":
			id = "nginx"
		case "apache2", "httpd":
			id = "apache"
		case "caddy":
			id = "caddy"
		default:
			return "unknown", line // anything else on port 80 (a proxy, a container): do not guess
		}
		if owner != "" && owner != id {
			return "unknown", line
		}
		owner = id
	}
	return owner, line
}

var ssUsersRe = regexp.MustCompile(`\("([^"]+)",pid=`)

func ssProcessNames(out string) []string {
	var names []string
	for _, m := range ssUsersRe.FindAllStringSubmatch(out, -1) {
		names = append(names, m[1])
	}
	return names
}

// stopPolicy says whether the web server may be stopped for the seconds of the check as the last
// resort: Allow when the owner said so (--allow-stop-webserver, recorded in public.json), Ask when
// a person can be asked to type yes.
type stopPolicy struct{ Allow, Ask bool }

func (p stopPolicy) any() bool { return p.Allow || p.Ask }

// issueCert gets a certificate for id from Let's Encrypt, working with whatever is on port 80.
func (e publicEnv) issueCert(ctx context.Context, id, email string, pol stopPolicy) (*pubcert.Result, error) {
	e.recoverACME()
	req := pubcert.Request{Identifier: id, Email: email}
	owner, line := e.port80Owner()
	switch owner {
	case "none":
		e.say("Asking Let's Encrypt for a certificate for %s (port 80 is free: Josjis listens there for a few seconds)...\n", id)
		return e.Issue(ctx, req, e.standalone())
	case "unknown":
		who := ""
		if line != "" {
			who = "\n  " + line
		}
		return nil, fmt.Errorf("port 80 is in use by something Josjis does not manage%s\nLet's Encrypt checks the address through port 80. Josjis can work next to nginx, Apache and Caddy (it adds a small block for a few seconds and removes it), but not next to this. Nothing was touched. Stop what listens there for a minute, or choose the self-signed certificate", who)
	}
	label := webLabels[owner]
	e.say("%s is on port 80: it stays running.\n", label)
	pc := &proxyChallenge{e: e, server: owner, id: id}
	res, err := e.Issue(ctx, req, pc)
	if err == nil && !pc.presented {
		e.say("No new validation was needed: Let's Encrypt still trusts the earlier one, so %s was not touched.\n", label)
	}
	if err == nil || !pc.setupFailed {
		return res, err
	}
	// The block could not be used. Nothing was changed (it was taken out again).
	e.say("\nThe temporary %s block could not be used: %v\n%s was left as it was.\n", label, pc.setupErr, label)
	if !pol.any() {
		return nil, fmt.Errorf("%v\nTo get the certificate anyway, Josjis can stop %s for the few seconds of the check and start it again: the sites it serves are down for that time. Run again with --allow-stop-webserver to allow that (for renewals too; it is recorded in /etc/josjis/public.json), or choose the self-signed certificate", pc.setupErr, label)
	}
	if !pol.Allow {
		e.say("\nLast resort: stop %s for the seconds of the check (about 10 to 30 s) and start it again. Every site on this server is down for that time, and the same happens at every renewal if you agree to it for good (--allow-stop-webserver).\n", label)
		if strings.TrimSpace(e.ask("Type yes to stop and restart "+label+" now, anything else to refuse: ")) != "yes" {
			return nil, fmt.Errorf("%v\n%s was not stopped", pc.setupErr, label)
		}
	}
	sc := &stopChallenge{e: e, server: owner, inner: e.standalone()}
	res, err = e.Issue(ctx, req, sc)
	if sc.startErr != nil {
		e.say("WARNING: %s did not start again: %v\nStart it now: sudo systemctl start %s\n", label, sc.startErr, webUnits[owner])
		if err == nil {
			err = fmt.Errorf("%s could not be started again after the check: %v (the certificate was obtained)", label, sc.startErr)
		}
	}
	return res, err
}

// standalone is the listener for a port 80 that nobody uses.
func (e publicEnv) standalone() pubcert.ChallengeServer {
	if e.Standalone != nil {
		return e.Standalone()
	}
	return &pubcert.HTTPChallenge{}
}

// stopChallenge stops the web server while the challenge is answered by the standalone listener
// on port 80, and starts it again at the end, whatever happened.
type stopChallenge struct {
	e        publicEnv
	server   string
	inner    pubcert.ChallengeServer
	startErr error
}

func (s *stopChallenge) Present(path, body string) (func(), error) {
	unit := webUnits[s.server]
	if err := s.e.Run("systemctl", "stop", unit); err != nil {
		_ = s.e.Run("systemctl", "start", unit)
		return nil, fmt.Errorf("stopping %s: %w", webLabels[s.server], err)
	}
	stopInner, err := s.inner.Present(path, body)
	if err != nil {
		s.startErr = s.e.Run("systemctl", "start", unit)
		return nil, err
	}
	return func() {
		stopInner()
		s.startErr = s.e.Run("systemctl", "start", unit)
	}, nil
}

// proxyChallenge answers the challenge on a free loopback port and has the running web server pass
// the challenge path of the panel's own name to it.
type proxyChallenge struct {
	e      publicEnv
	server string
	id     string
	inner  *pubcert.HTTPChallenge
	// setupFailed is set when the block could not be put in place; nothing is left behind then.
	setupFailed bool
	setupErr    error
	// presented is set when Let's Encrypt actually asked for a validation (it may reuse an earlier one).
	presented bool
}

func (p *proxyChallenge) fail(err error) (func(), error) {
	p.setupFailed, p.setupErr = true, err
	return nil, err
}

func (p *proxyChallenge) Present(path, body string) (func(), error) {
	e := p.e
	p.presented = true
	e.say("Let's Encrypt asks for a validation: Josjis adds a small temporary block for %s that passes only the check to a private listener, tests the configuration, reloads %s, and removes the block afterwards.\n", p.id, webLabels[p.server])
	if !validACMEName(p.id) {
		return p.fail(fmt.Errorf("%q is not a name this block can be written for", p.id))
	}
	p.inner = &pubcert.HTTPChallenge{Addr: "127.0.0.1:0"}
	stopInner, err := p.inner.Present(path, body)
	if err != nil {
		return p.fail(err)
	}
	host, port, err := net.SplitHostPort(p.inner.Bound())
	if err != nil || host != "127.0.0.1" {
		stopInner()
		return p.fail(fmt.Errorf("the private listener is not on the loopback address (%s)", p.inner.Bound()))
	}
	hook, err := e.installBlock(p.server, p.id, port)
	if err != nil {
		stopInner()
		return p.fail(err)
	}
	cleanup := func() {
		stopInner()
		if err := hook.remove(); err != nil {
			e.say("WARNING: the temporary block could not be removed from %s: %v\nJosjis removes it at the next run; or delete it by hand (%s).\n", webLabels[p.server], err, hook.where)
		}
	}
	// Ask through port 80 like the certificate authority does, before bothering it.
	if e.Probe != nil {
		// A reload is asynchronous: for a moment the old workers, which do not know the block, still
		// answer. Ask again for a few seconds before deciding that the block does not work.
		var got string
		var perr error
		for try := 0; try < probeTries; try++ {
			if try > 0 {
				if e.Sleep != nil {
					e.Sleep(probeWait)
				} else {
					time.Sleep(probeWait)
				}
			}
			got, perr = e.Probe(p.id, path)
			if perr == nil && got == body {
				break
			}
		}
		if perr != nil || got != body {
			cleanup()
			if perr == nil {
				perr = errors.New("the answer on port 80 was not the challenge (another server of the same name answers there?)")
			}
			return p.fail(fmt.Errorf("port 80 of this server does not pass the challenge to Josjis: %v", perr))
		}
	}
	return cleanup, nil
}

// probeTries and probeWait: how long the own check waits for a web server that has been told to reload.
const (
	probeTries = 8
	probeWait  = 500 * time.Millisecond
)

// validACMEName accepts what an IP address or a DNS name can contain, so a name cannot carry
// anything into a configuration file.
func validACMEName(id string) bool {
	if _, err := netip.ParseAddr(id); err == nil {
		return true
	}
	return validDomain(id) == nil && regexp.MustCompile(`^[a-z0-9.-]+$`).MatchString(id)
}

func isIPv6(id string) bool {
	a, err := netip.ParseAddr(id)
	return err == nil && a.Is6()
}

// hostToken is how the name appears in a Host header and in a server name.
func hostToken(id string) string {
	if isIPv6(id) {
		return "[" + id + "]"
	}
	return id
}

func fileToken(id string) string { return strings.NewReplacer(":", "-", ".", "-").Replace(id) }

// installed is a block put in place; remove takes it out again and reloads.
type installed struct {
	where  string
	remove func() error
}

// nginxBlock is the whole file. Only this name on port 80, only the challenge path.
func nginxBlock(id, port string) string {
	var b strings.Builder
	b.WriteString("# Josjis: temporary block for the Let's Encrypt check. Josjis removes it right after the check.\n")
	b.WriteString("# It matches only the name below on port 80 and passes only the challenge path to a private listener.\n")
	b.WriteString("server {\n")
	if !isIPv6(id) {
		b.WriteString("\tlisten 80;\n")
	}
	if isIPv6(id) || !isIPLiteral(id) {
		b.WriteString("\tlisten [::]:80;\n")
	}
	fmt.Fprintf(&b, "\tserver_name %s;\n", nginxName(id))
	b.WriteString("\taccess_log off;\n")
	fmt.Fprintf(&b, "\tlocation ^~ %s {\n\t\tproxy_pass http://127.0.0.1:%s;\n\t}\n", acmeURLPath, port)
	b.WriteString("\tlocation / {\n\t\treturn 404;\n\t}\n}\n")
	return b.String()
}

func isIPLiteral(id string) bool { _, err := netip.ParseAddr(id); return err == nil }

func nginxName(id string) string {
	if isIPv6(id) {
		return `"[` + id + `]"`
	}
	return id
}

// apacheBlock: a name-based virtual host for the one name. Every other path is a 404.
func apacheBlock(id, port string) string {
	var b strings.Builder
	b.WriteString("# Josjis: temporary block for the Let's Encrypt check. Josjis removes it right after the check.\n")
	b.WriteString("# It matches only the name below on port 80 and passes only the challenge path to a private listener.\n")
	b.WriteString("<VirtualHost *:80>\n")
	fmt.Fprintf(&b, "\tServerName %s\n", hostToken(id))
	b.WriteString("\tProxyRequests Off\n")
	fmt.Fprintf(&b, "\tRedirectMatch 404 \"^(?!%s)\"\n", regexp.QuoteMeta(acmeURLPath))
	fmt.Fprintf(&b, "\tProxyPass \"%s\" \"http://127.0.0.1:%s%s\"\n", acmeURLPath, port, acmeURLPath)
	b.WriteString("</VirtualHost>\n")
	return b.String()
}

// caddyBlock is appended to the Caddyfile between two marker lines.
func caddyBlock(id, port string) string {
	var b strings.Builder
	b.WriteString(acmeBegin + "\n")
	fmt.Fprintf(&b, "http://%s {\n", hostToken(id))
	fmt.Fprintf(&b, "\thandle %s* {\n\t\treverse_proxy 127.0.0.1:%s\n\t}\n", acmeURLPath, port)
	b.WriteString("\thandle {\n\t\trespond 404\n\t}\n}\n")
	b.WriteString(acmeEnd + "\n")
	return b.String()
}

func (e publicEnv) reload(server string) error {
	return e.Run("systemctl", "reload", webUnits[server])
}

func (e publicEnv) readFile(p string) (string, error) {
	b, err := os.ReadFile(e.path(p))
	return string(b), err
}

// installBlock puts the block of the web server in place: write, test, check that it cannot shadow
// anything, reload. On any failure the files are as they were before and nothing is reloaded that
// was not in a tested state.
func (e publicEnv) installBlock(server, id, port string) (*installed, error) {
	switch server {
	case "nginx":
		return e.installNginx(id, port)
	case "apache":
		return e.installApache(id, port)
	case "caddy":
		return e.installCaddy(id, port)
	}
	return nil, fmt.Errorf("no way to work next to %q", server)
}

// fileBlock handles the two servers that take one file per block (nginx, Apache).
func (e publicEnv) fileBlock(server, file, text string, test func() error, analyse func() error) (*installed, error) {
	full := e.path(file)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return nil, err
	}
	if err := writeAtomic(full, []byte(text), 0o644); err != nil {
		return nil, err
	}
	reloaded := false
	remove := func() error {
		if err := os.Remove(full); err != nil && !os.IsNotExist(err) {
			return err
		}
		if reloaded {
			if err := e.reload(server); err != nil {
				return fmt.Errorf("reloading %s after removing the block: %w", webLabels[server], err)
			}
		}
		return nil
	}
	undo := func(err error) (*installed, error) {
		if rerr := remove(); rerr != nil {
			err = fmt.Errorf("%v (and: %v)", err, rerr)
		}
		return nil, err
	}
	if err := test(); err != nil {
		return undo(fmt.Errorf("%s rejected the configuration with the block: %v", webLabels[server], err))
	}
	if err := analyse(); err != nil {
		return undo(err)
	}
	if err := e.reload(server); err != nil {
		reloaded = true // the half-reloaded state is put right by the second reload
		return undo(fmt.Errorf("%s could not reload with the block: %v", webLabels[server], err))
	}
	reloaded = true
	return &installed{where: full, remove: remove}, nil
}

// ---------------------------------------------------------------- nginx

func (e publicEnv) installNginx(id, port string) (*installed, error) {
	file := nginxConfDir + "/zz-" + acmePrefix + fileToken(id) + ".conf"
	test := func() error { return e.Run("nginx", "-t") }
	analyse := func() error {
		dump, err := e.Output("nginx", "-T")
		if err != nil {
			return fmt.Errorf("could not read the nginx configuration: %v", err)
		}
		return nginxSafe(dump, e.path(file), file, id)
	}
	if !fileExists(e.path("/etc/nginx")) {
		return nil, errors.New("/etc/nginx is not there")
	}
	return e.fileBlock("nginx", file, nginxBlock(id, port), test, analyse)
}

type nginxServerBlock struct {
	file    string
	listens []string // as written, e.g. "80", "[::]:80 default_server"
	names   []string
}

func (b nginxServerBlock) onPort80() (on, def bool) {
	for _, l := range b.listens {
		f := strings.Fields(l)
		if len(f) == 0 {
			continue
		}
		addr := f[0]
		port := addr
		if i := strings.LastIndex(addr, ":"); i >= 0 && !strings.HasSuffix(addr, "]") {
			port = addr[i+1:]
		}
		if port != "80" {
			continue
		}
		on = true
		for _, x := range f[1:] {
			if x == "default_server" || x == "default" {
				def = true
			}
		}
	}
	return
}

// parseNginxServers reads the output of `nginx -T`: the server blocks, with the file each one is
// in (the dump marks files with "# configuration file PATH:").
func parseNginxServers(dump string) []nginxServerBlock {
	type tok struct{ file, s string }
	var toks []tok
	cur := ""
	for _, line := range strings.Split(dump, "\n") {
		if strings.HasPrefix(line, "# configuration file ") {
			cur = strings.TrimSuffix(strings.TrimPrefix(line, "# configuration file "), ":")
			continue
		}
		if i := strings.Index(line, "#"); i >= 0 {
			line = line[:i]
		}
		var w strings.Builder
		flush := func() {
			if w.Len() > 0 {
				toks = append(toks, tok{cur, w.String()})
				w.Reset()
			}
		}
		for _, r := range line {
			switch r {
			case ' ', '\t', '\r':
				flush()
			case ';', '{', '}':
				flush()
				toks = append(toks, tok{cur, string(r)})
			default:
				w.WriteRune(r)
			}
		}
		flush()
	}
	var out []nginxServerBlock
	var stmt []string
	var stack []string // the name of each open block
	var cs *nginxServerBlock
	csDepth := 0
	for _, t := range toks {
		switch t.s {
		case ";":
			if cs != nil && len(stack) == csDepth && len(stmt) > 0 {
				switch stmt[0] {
				case "listen":
					cs.listens = append(cs.listens, strings.Join(stmt[1:], " "))
				case "server_name":
					for _, n := range stmt[1:] {
						cs.names = append(cs.names, strings.ToLower(strings.Trim(n, `"`)))
					}
				}
			}
			stmt = nil
		case "{":
			name := ""
			if len(stmt) > 0 {
				name = stmt[0]
			}
			stack = append(stack, name)
			if name == "server" && len(stmt) == 1 && cs == nil {
				cs = &nginxServerBlock{file: t.file}
				csDepth = len(stack)
			}
			stmt = nil
		case "}":
			if len(stack) > 0 {
				if cs != nil && len(stack) == csDepth {
					out = append(out, *cs)
					cs = nil
				}
				stack = stack[:len(stack)-1]
			}
			stmt = nil
		default:
			stmt = append(stmt, t.s)
		}
	}
	return out
}

// nginxSafe checks, on the dump of the configuration that already contains the block (in the file
// at ours), that the block neither clashes with another server of the same name on port 80 nor
// would become the default server of port 80 (the first one without an explicit default_server).
func nginxSafe(dump, ourPath, ourLabel, id string) error {
	servers := parseNginxServers(dump)
	var others []nginxServerBlock
	foundOurs := false
	hostLower := strings.ToLower(hostToken(id))
	for _, s := range servers {
		if s.file == ourPath || s.file == ourLabel {
			foundOurs = true
			continue
		}
		others = append(others, s)
	}
	if !foundOurs {
		return errors.New("the block does not show in the nginx configuration (is conf.d included?)")
	}
	hasDefault, firstIsOurs := false, true
	seen := false
	for _, s := range servers {
		on, def := s.onPort80()
		if !on {
			continue
		}
		ours := s.file == ourPath || s.file == ourLabel
		if def && !ours {
			hasDefault = true
		}
		if !ours {
			seen = true
			for _, n := range s.names {
				if n == hostLower || n == strings.ToLower(id) {
					return fmt.Errorf("another nginx server (%s) already answers to %s on port 80", s.file, id)
				}
			}
		} else if seen {
			firstIsOurs = false
		}
	}
	// If ours is the first server on port 80 and nothing is marked default, nginx would send every
	// other name to it.
	anyOther := false
	for _, s := range others {
		if on, _ := s.onPort80(); on {
			anyOther = true
		}
	}
	if anyOther && !hasDefault && firstIsOurs {
		return errors.New("the block would come first on port 80 and become nginx's default server for other names")
	}
	return nil
}

// ---------------------------------------------------------------- Apache

func (e publicEnv) installApache(id, port string) (*installed, error) {
	for _, m := range []string{"proxy", "proxy_http"} {
		if !fileExists(e.path("/etc/apache2/mods-enabled/" + m + ".load")) {
			return nil, fmt.Errorf("the Apache module %s is not enabled (Josjis does not enable modules or restart Apache for this)", m)
		}
	}
	file := apacheSitesDir + "/zz-" + acmePrefix + fileToken(id) + ".conf"
	ctl := "apache2ctl"
	if e.LookPath != nil {
		if _, err := e.LookPath("apache2ctl"); err != nil {
			if _, err2 := e.LookPath("apachectl"); err2 == nil {
				ctl = "apachectl"
			}
		}
	}
	test := func() error { return e.Run(ctl, "configtest") }
	analyse := func() error {
		out, err := e.Output(ctl, "-S")
		if err != nil {
			return fmt.Errorf("could not read the Apache virtual hosts: %v", err)
		}
		return apacheSafe(out, e.path(file), file, id)
	}
	return e.fileBlock("apache", file, apacheBlock(id, port), test, analyse)
}

var apacheVhostRe = regexp.MustCompile(`^\s*port (\d+) namevhost (\S+) \((.+):\d+\)`)
var apacheDefaultRe = regexp.MustCompile(`^\s*default server (\S+) \((.+):\d+\)`)
var apacheAliasRe = regexp.MustCompile(`^\s*alias (\S+)`)
var apacheHeadRe = regexp.MustCompile(`^(\S+):(\d+)\s`)

// apacheSafe reads `apachectl -S` (made with the block in place): no other virtual host of port 80
// may have the name, and the block must not be the default server of a port-80 address.
func apacheSafe(out, ourPath, ourLabel, id string) error {
	ours := func(f string) bool { return f == ourPath || f == ourLabel }
	port := ""
	lastOnPort80 := false
	seenOurs := false
	for _, line := range strings.Split(out, "\n") {
		if m := apacheHeadRe.FindStringSubmatch(line); m != nil {
			port = m[2]
			lastOnPort80 = false
			continue
		}
		if m := apacheDefaultRe.FindStringSubmatch(line); m != nil && port == "80" {
			if ours(m[2]) {
				return errors.New("the block would be Apache's default virtual host on port 80 and answer other names")
			}
			continue
		}
		if m := apacheVhostRe.FindStringSubmatch(line); m != nil {
			lastOnPort80 = m[1] == "80" && !ours(m[3])
			if ours(m[3]) {
				seenOurs = true
			}
			if lastOnPort80 && strings.EqualFold(m[2], id) {
				return fmt.Errorf("another Apache virtual host (%s) already answers to %s on port 80", m[3], id)
			}
			continue
		}
		if m := apacheAliasRe.FindStringSubmatch(line); m != nil && lastOnPort80 && strings.EqualFold(m[1], id) {
			return fmt.Errorf("another Apache virtual host already has the alias %s on port 80", id)
		}
	}
	if !seenOurs {
		return errors.New("the block does not show among the Apache virtual hosts")
	}
	return nil
}

// ---------------------------------------------------------------- Caddy

func (e publicEnv) installCaddy(id, port string) (*installed, error) {
	orig, err := e.readFile(caddyfile)
	if err != nil {
		return nil, fmt.Errorf("the Caddyfile cannot be read (%v): a JSON configuration is not handled", err)
	}
	base, _ := stripACMEBlock(orig)
	if err := caddySafe(base, id); err != nil {
		return nil, err
	}
	text := base
	if text != "" && !strings.HasSuffix(text, "\n") {
		text += "\n"
	}
	text += "\n" + caddyBlock(id, port)
	cand := e.path(caddyCandidate)
	if err := writeAtomic(cand, []byte(text), 0o644); err != nil {
		return nil, err
	}
	err = e.Run("caddy", "validate", "--adapter", "caddyfile", "--config", caddyCandidate)
	_ = os.Remove(cand)
	if err != nil {
		return nil, fmt.Errorf("Caddy rejected the configuration with the block: %v", err)
	}
	if err := writeAtomic(e.path(caddyfile), []byte(text), 0o644); err != nil {
		return nil, err
	}
	remove := func() error { return e.removeCaddyBlock() }
	if err := e.reload("caddy"); err != nil {
		rerr := remove()
		if rerr != nil {
			return nil, fmt.Errorf("Caddy could not reload with the block: %v (and: %v)", err, rerr)
		}
		return nil, fmt.Errorf("Caddy could not reload with the block: %v", err)
	}
	return &installed{where: caddyfile, remove: remove}, nil
}

// removeCaddyBlock takes the marked block out of the current Caddyfile (whatever else changed in
// it meanwhile stays) and reloads.
func (e publicEnv) removeCaddyBlock() error {
	cur, err := e.readFile(caddyfile)
	if err != nil {
		return err
	}
	clean, found := stripACMEBlock(cur)
	if !found {
		return nil
	}
	if err := writeAtomic(e.path(caddyfile), []byte(clean), 0o644); err != nil {
		return err
	}
	if err := e.reload("caddy"); err != nil {
		return fmt.Errorf("reloading Caddy after removing the block: %w", err)
	}
	return nil
}

// stripACMEBlock removes the marked block (and the blank line before it that Josjis added).
func stripACMEBlock(s string) (string, bool) {
	i := strings.Index(s, acmeBegin)
	if i < 0 {
		return s, false
	}
	j := strings.Index(s[i:], acmeEnd)
	if j < 0 {
		return strings.TrimRight(s[:i], "\n") + "\n", true
	}
	end := i + j + len(acmeEnd)
	if end < len(s) && s[end] == '\n' {
		end++
	}
	return strings.TrimRight(s[:i], "\n") + "\n" + s[end:], true
}

// caddySafe: no site of the Caddyfile may already be written for this name.
func caddySafe(text, id string) error {
	depth := 0
	want := strings.ToLower(id)
	for _, line := range strings.Split(text, "\n") {
		t := strings.TrimSpace(line)
		if i := strings.Index(t, "#"); i >= 0 {
			t = strings.TrimSpace(t[:i])
		}
		if depth == 0 && strings.HasSuffix(t, "{") {
			for _, a := range strings.FieldsFunc(strings.TrimSuffix(t, "{"), func(r rune) bool { return r == ',' || r == ' ' || r == '\t' }) {
				a = strings.ToLower(a)
				a = strings.TrimPrefix(strings.TrimPrefix(a, "https://"), "http://")
				if i := strings.LastIndex(a, ":"); i >= 0 && !strings.HasSuffix(a, "]") && !strings.Contains(a[:i], ":") {
					a = a[:i]
				}
				if a == want || a == "["+want+"]" {
					return fmt.Errorf("the Caddyfile already has a site for %s", id)
				}
			}
		}
		depth += strings.Count(t, "{") - strings.Count(t, "}")
		if depth < 0 {
			depth = 0
		}
	}
	return nil
}

// ---------------------------------------------------------------- leftovers

// recoverACME removes a block a killed run left behind, and reloads that web server (after its
// own test). It is called at the start of every issuing and renewal.
func (e publicEnv) recoverACME() {
	for _, d := range []struct{ server, dir string }{{"nginx", nginxConfDir}, {"apache", apacheSitesDir}} {
		matches, _ := filepath.Glob(filepath.Join(e.path(d.dir), "*"+acmePrefix+"*.conf"))
		removed := false
		for _, m := range matches {
			if err := os.Remove(m); err == nil {
				removed = true
				e.say("Removed a leftover temporary block of an earlier run: %s\n", m)
			}
		}
		if removed {
			e.afterRecovery(d.server)
		}
	}
	if cur, err := e.readFile(caddyfile); err == nil && strings.Contains(cur, acmeBegin) {
		clean, _ := stripACMEBlock(cur)
		if writeAtomic(e.path(caddyfile), []byte(clean), 0o644) == nil {
			e.say("Removed a leftover temporary block of an earlier run from %s\n", caddyfile)
			e.afterRecovery("caddy")
		}
	}
}

func (e publicEnv) afterRecovery(server string) {
	var terr error
	switch server {
	case "nginx":
		terr = e.Run("nginx", "-t")
	case "apache":
		terr = e.Run("apache2ctl", "configtest")
	case "caddy":
		terr = e.Run("caddy", "validate", "--adapter", "caddyfile", "--config", caddyfile)
	}
	if terr != nil {
		e.say("WARNING: %s does not accept its configuration (%v); it was not reloaded. The temporary block is gone; look at the configuration.\n", webLabels[server], terr)
		return
	}
	if err := e.reload(server); err != nil {
		e.say("WARNING: %s could not reload after the leftover block was removed: %v\n", webLabels[server], err)
	}
}
