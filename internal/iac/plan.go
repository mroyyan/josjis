package iac

import (
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"reflect"
	"sort"
	"strings"
)

// Step is one change. Steps with Method set are one API call each; a step
// with Manual set cannot be done by this tool and is left to the owner.
type Step struct {
	Op     string   // create-site, update-site, delete-site, save-task, ...
	Target string   // a domain, or domain/name
	Detail []string // what changes
	Method string
	Path   string
	Body   any
	// Delete marks a removal (only ever planned with --prune).
	Delete bool
	// Manual says why the owner must do this in the panel.
	Manual string
	// Weakens marks a step that removes a protection (a password, address rules, a rate limit); it needs --yes.
	Weakens bool
}

// Plan is what apply would do.
type Plan struct {
	Steps []Step
	// Kept lists things that exist on the server, are not in the file and are
	// left alone (not managed, or --prune not given).
	Kept []string
	// Untouched lists, per existing site, the settings the file did not mention
	// and the server has set: they are left as they are.
	Untouched []string
	Warnings  []string
}

// Empty says there is nothing to do.
func (p *Plan) Empty() bool { return len(p.Steps) == 0 }

type builder struct {
	steps []Step
}

func (b *builder) add(s Step) { b.steps = append(b.steps, s) }

type changes []string

func (c *changes) set(name string, old, new any) {
	if !reflect.DeepEqual(old, new) {
		*c = append(*c, fmt.Sprintf("%s: %s -> %s", name, show(old), show(new)))
	}
}

func show(v any) string {
	switch x := v.(type) {
	case string:
		if x == "" {
			return "(default)"
		}
		return clip(x)
	case []string:
		if len(x) == 0 {
			return "(none)"
		}
		out := make([]string, len(x))
		for i := range x {
			out[i] = clip(x[i])
		}
		return strings.Join(out, ",")
	}
	return clip(fmt.Sprint(v))
}

// BuildPlan compares the file with the live state. Nothing is deleted unless
// prune is true, and then only what the file's managed set lists.
func BuildPlan(f *File, l *Live, prune bool) *Plan {
	p := &Plan{Warnings: append([]string(nil), l.Warnings...)}
	b := &builder{}
	managed := map[string]bool{}
	if f.Managed != nil {
		for _, d := range f.Managed.Sites {
			managed["site:"+d] = true
		}
		for _, k := range f.Managed.Tasks {
			managed["task:"+k] = true
		}
		for _, k := range f.Managed.Processes {
			managed["proc:"+k] = true
		}
	}

	if f.Backups != nil && f.Backups.Schedule != nil && *f.Backups.Schedule != l.Schedule {
		var c changes
		c.set("enabled", l.Schedule.Enabled, f.Backups.Schedule.Enabled)
		c.set("time", l.Schedule.Time, f.Backups.Schedule.Time)
		b.add(Step{Op: "set-backup-schedule", Target: "backups", Detail: c, Method: "PUT", Path: "/api/v1/backups/schedule", Body: f.Backups.Schedule})
	}

	desired := map[string]bool{}
	for _, ds := range f.Sites {
		desired[ds.Domain] = true
		curRaw, exists := l.Sites[ds.Domain]
		if exists {
			// A key the file left out is not touched: it takes the live value.
			if u := untouched(ds, curRaw.normalize()); len(u) > 0 {
				p.Untouched = append(p.Untouched, ds.Domain+": "+strings.Join(u, ", "))
			}
			ds = ds.overlay(curRaw)
		}
		want := ds.normalize()
		cur := curRaw.normalize()
		d := url.PathEscape(ds.Domain)
		if !exists {
			body := map[string]any{"domain": ds.Domain, "kind": ds.Kind, "port": ds.Port}
			setIf(body, "runtime", ds.Runtime)
			setIf(body, "entry", ds.Entry)
			if len(ds.Upstreams) > 0 {
				body["upstreams"] = ds.Upstreams
			}
			setIf(body, "lb", ds.LB)
			setIf(body, "health_path", ds.HealthPath)
			if len(ds.Weights) > 0 {
				body["weights"] = ds.Weights
			}
			setIf(body, "php_version", want.PHPVersion)
			b.add(Step{Op: "create-site", Target: ds.Domain, Detail: createSiteDetail(ds, want), Method: "POST", Path: "/api/v1/sites", Body: body})
			// What the new site starts with: its identity and the PHP version.
			cur = Site{Domain: ds.Domain, Kind: ds.Kind, Port: ds.Port, Runtime: ds.Runtime, Entry: ds.Entry, Upstreams: ds.Upstreams,
				LB: ds.LB, HealthPath: ds.HealthPath, Weights: ds.Weights, PHPVersion: want.PHPVersion}.normalize()
		} else {
			var c changes
			c.set("kind", cur.Kind, want.Kind)
			c.set("port", cur.Port, want.Port)
			c.set("runtime", cur.Runtime, want.Runtime)
			c.set("entry", cur.Entry, want.Entry)
			c.set("upstreams", cur.Upstreams, want.Upstreams)
			c.set("lb", cur.LB, want.LB)
			c.set("health_path", cur.HealthPath, want.HealthPath)
			c.set("weights", cur.Weights, want.Weights)
			if len(c) > 0 {
				b.add(Step{Op: "change-site-identity", Target: ds.Domain, Detail: c,
					Manual: "the kind, port, runtime, entry and upstreams of an existing site cannot be changed through the API; change it in the panel (or remove and add the site again)"})
			}
		}

		// php_* and isolation
		var c changes
		c.set("isolation", cur.Isolation, want.Isolation)
		c.set("allow_exec", cur.AllowExec, want.AllowExec)
		c.set("egress", cur.Egress, want.Egress)
		c.set("php_version", cur.PHPVersion, want.PHPVersion)
		c.set("php_memory", cur.PHPMemory, want.PHPMemory)
		c.set("php_upload", cur.PHPUpload, want.PHPUpload)
		c.set("php_time", cur.PHPTime, want.PHPTime)
		if len(c) > 0 {
			ver := ds.PHPVersion
			if want.PHPVersion == "" && cur.PHPVersion != "" {
				ver = "default"
			}
			b.add(Step{Op: "update-options", Target: ds.Domain, Detail: c, Method: "POST", Path: "/api/v1/sites/" + d + "/options",
				Body: map[string]any{"isolation": ds.Isolation, "allow_exec": ds.AllowExec, "egress": ds.Egress, "php_version": ver,
					"php_memory": ds.PHPMemory, "php_upload": ds.PHPUpload, "php_time": ds.PHPTime}})
		}

		// hosts
		c = nil
		c.set("aliases", cur.Aliases, want.Aliases)
		c.set("redirects", cur.Redirects, want.Redirects)
		if len(c) > 0 {
			b.add(Step{Op: "set-hosts", Target: ds.Domain, Detail: c, Method: "POST", Path: "/api/v1/sites/" + d + "/hosts",
				Body: map[string]any{"aliases": nonNil(ds.Aliases), "redirects": nonNil(ds.Redirects)}})
		}

		// performance
		if cur.Preset != want.Preset {
			var pc changes
			pc.set("preset", cur.Preset, want.Preset)
			b.add(Step{Op: "set-preset", Target: ds.Domain, Detail: pc, Method: "POST", Path: "/api/v1/sites/" + d + "/preset", Body: map[string]any{"preset": ds.Preset}})
		}
		if cur.PageCache != want.PageCache || cur.CacheTTL != want.CacheTTL {
			var pc changes
			pc.set("page_cache", cur.PageCache, want.PageCache)
			pc.set("cache_ttl", cur.CacheTTL, want.CacheTTL)
			b.add(Step{Op: "set-cache", Target: ds.Domain, Detail: pc, Method: "POST", Path: "/api/v1/sites/" + d + "/cache",
				Body: map[string]any{"enabled": ds.PageCache, "ttl": ds.CacheTTL}})
		}

		planAccess(b, ds, want, cur, d)

		// tasks
		haveT := map[string]Task{}
		for _, t := range cur.Tasks {
			haveT[t.Name] = t
		}
		wantT := map[string]bool{}
		for _, t := range want.Tasks {
			wantT[t.Name] = true
			old, ok := haveT[t.Name]
			if ok && taskSame(old, t) {
				continue
			}
			body := map[string]any{"id": l.TaskIDs[Key(ds.Domain, t.Name)], "name": t.Name, "kind": t.Kind, "script": t.Script,
				"args": nonNil(t.Args), "preset": t.Preset, "schedule": t.Schedule, "timeout": t.Timeout, "enabled": t.Enabled}
			if ok && t.Timeout == 0 {
				body["timeout"] = old.Timeout
			}
			op := "create-task"
			var tc changes
			if !ok {
				tc = createTaskDetail(t)
			}
			if ok {
				op = "update-task"
				tc.set("kind", old.Kind, t.Kind)
				tc.set("script", old.Script, t.Script)
				tc.set("args", old.Args, t.Args)
				tc.set("preset", old.Preset, t.Preset)
				tc.set("schedule", old.Schedule, t.Schedule)
				if t.Timeout != 0 {
					tc.set("timeout", old.Timeout, t.Timeout)
				}
				tc.set("enabled", old.Enabled, t.Enabled)
			}
			b.add(Step{Op: op, Target: Key(ds.Domain, t.Name), Detail: tc, Method: "POST", Path: "/api/v1/sites/" + d + "/tasks", Body: body})
		}
		for _, t := range cur.Tasks {
			if wantT[t.Name] {
				continue
			}
			k := Key(ds.Domain, t.Name)
			if prune && managed["task:"+k] {
				b.add(Step{Op: "delete-task", Target: k, Method: "DELETE", Path: "/api/v1/sites/" + d + "/tasks/" + l.TaskIDs[k], Delete: true})
			} else {
				p.Kept = append(p.Kept, "task "+k)
			}
		}

		// processes
		haveP := map[string]Process{}
		for _, q := range cur.Processes {
			haveP[q.Name] = q
		}
		wantP := map[string]bool{}
		for _, q := range want.Processes {
			wantP[q.Name] = true
			old, ok := haveP[q.Name]
			if ok && reflect.DeepEqual(old, q) {
				continue
			}
			op := "create-process"
			var pc changes
			if !ok {
				pc = createProcessDetail(q)
			}
			if ok {
				op = "update-process"
				pc.set("script", old.Script, q.Script)
				pc.set("args", old.Args, q.Args)
				pc.set("memory", old.Memory, q.Memory)
				pc.set("enabled", old.Enabled, q.Enabled)
			}
			b.add(Step{Op: op, Target: Key(ds.Domain, q.Name), Detail: pc, Method: "POST", Path: "/api/v1/sites/" + d + "/processes",
				Body: map[string]any{"id": l.ProcIDs[Key(ds.Domain, q.Name)], "name": q.Name, "script": q.Script, "args": nonNil(q.Args), "memory": q.Memory, "enabled": q.Enabled}})
		}
		for _, q := range cur.Processes {
			if wantP[q.Name] {
				continue
			}
			k := Key(ds.Domain, q.Name)
			if prune && managed["proc:"+k] {
				b.add(Step{Op: "delete-process", Target: k, Method: "DELETE", Path: "/api/v1/sites/" + d + "/processes/" + l.ProcIDs[k], Delete: true})
			} else {
				p.Kept = append(p.Kept, "process "+k)
			}
		}
	}

	// Sites that are on the server and not in the file.
	var extra []string
	for d := range l.Sites {
		if !desired[d] {
			extra = append(extra, d)
		}
	}
	sort.Strings(extra)
	for _, d := range extra {
		if prune && managed["site:"+d] {
			b.add(Step{Op: "delete-site", Target: d, Method: "DELETE", Path: "/api/v1/sites/" + url.PathEscape(d), Delete: true,
				Detail: []string{"removes the site from the server"}})
		} else {
			p.Kept = append(p.Kept, "site "+d)
		}
	}
	p.Steps = b.steps
	return p
}

// identityKeys are not listed as untouched: they say what a site is, not how it is protected or tuned.
var identityKeys = set("port", "runtime", "entry", "upstreams", "lb", "health_path", "weights")

// untouched lists the keys the file left out and the server has a value for.
func untouched(ds, cur Site) []string {
	if ds.Present == nil {
		return nil
	}
	v := reflect.ValueOf(cur)
	t := v.Type()
	var out []string
	for i := 0; i < t.NumField(); i++ {
		k, _, _ := strings.Cut(t.Field(i).Tag.Get("json"), ",")
		if k == "" || k == "-" || k == "domain" || k == "kind" || identityKeys[k] || ds.Present[k] {
			continue
		}
		if !v.Field(i).IsZero() && !(v.Field(i).Kind() == reflect.Slice && v.Field(i).Len() == 0) {
			out = append(out, k)
		}
	}
	return out
}

func setIf(m map[string]any, k, v string) {
	if v != "" {
		m[k] = v
	}
}

func nonNil(l []string) []string {
	if l == nil {
		return []string{}
	}
	return l
}

func taskSame(old, want Task) bool {
	if want.Timeout == 0 {
		old.Timeout = 0
	}
	return reflect.DeepEqual(old, want)
}

// planAccess plans the whole access policy as one call. New password-protected
// users need a password, which never comes from a file: that part is manual.
func planAccess(b *builder, ds, want, cur Site, d string) {
	wa, ca := want.Access, cur.Access
	if wa == nil {
		wa = &Access{}
	}
	if ca == nil {
		ca = &Access{}
	}
	if reflect.DeepEqual(*wa, *ca) {
		return
	}
	// Removing a password, the address rules or a limit makes the site more open: that needs --yes.
	weak := (ca.Auth != nil && wa.Auth == nil) || (ca.IP != nil && wa.IP == nil) || (ca.RateLimit > 0 && wa.RateLimit == 0) || (ca.BlockBots && !wa.BlockBots)
	var c changes
	c.set("auth.path", authPath(ca), authPath(wa))
	c.set("auth.users", authNames(ca), authNames(wa))
	c.set("ip", ipText(ca.IP), ipText(wa.IP))
	c.set("rate_limit", ca.RateLimit, wa.RateLimit)
	c.set("block_bots", ca.BlockBots, wa.BlockBots)
	c.set("hsts", ca.HSTS, wa.HSTS)
	c.set("hsts_subdomains", ca.HSTSSubdomains, wa.HSTSSubdomains)
	c.set("frame_options", ca.FrameOptions, wa.FrameOptions)
	c.set("nosniff", ca.NoSniff, wa.NoSniff)
	c.set("referrer_policy", ca.ReferrerPolicy, wa.ReferrerPolicy)
	c.set("csp", ca.CSP, wa.CSP)
	c.set("canonical", ca.Canonical, wa.Canonical)
	c.set("hotlink", ca.Hotlink, wa.Hotlink)

	have := map[string]bool{}
	for _, n := range authNames(ca) {
		have[n] = true
	}
	var fresh []string
	for _, n := range authNames(wa) {
		if !have[n] {
			fresh = append(fresh, n)
		}
	}
	if len(fresh) > 0 {
		b.add(Step{Op: "update-access", Target: ds.Domain, Detail: c, Weakens: weak,
			Manual: "password users " + strings.Join(fresh, ", ") + " are new and passwords are never read from a file; add them in the panel (Access tab), then apply again for the rest"})
		return
	}
	a := ds.Access
	if a == nil {
		a = &Access{}
	}
	body := map[string]any{"rate_limit": a.RateLimit, "block_bots": a.BlockBots, "hsts": a.HSTS, "hsts_subdomains": a.HSTSSubdomains,
		"frame_options": a.FrameOptions, "nosniff": a.NoSniff, "referrer_policy": a.ReferrerPolicy, "csp": a.CSP,
		"canonical": a.Canonical, "hotlink": a.Hotlink}
	if a.Auth != nil && len(a.Auth.Users) > 0 {
		users := []map[string]string{}
		for _, u := range a.Auth.Users {
			users = append(users, map[string]string{"name": u.Name})
		}
		body["auth"] = map[string]any{"path": a.Auth.Path, "users": users}
	}
	if a.IP != nil && len(a.IP.List) > 0 {
		body["ip"] = map[string]any{"path": a.IP.Path, "mode": a.IP.Mode, "list": nonNil(a.IP.List)}
	}
	b.add(Step{Op: "update-access", Target: ds.Domain, Detail: c, Weakens: weak, Method: "PUT", Path: "/api/v1/sites/" + d + "/access", Body: body})
}

func authPath(a *Access) string {
	if a.Auth == nil {
		return ""
	}
	return a.Auth.Path
}

func authNames(a *Access) []string {
	var n []string
	if a.Auth != nil {
		for _, u := range a.Auth.Users {
			n = append(n, u.Name)
		}
	}
	sort.Strings(n)
	return n
}

func ipText(ip *IP) string {
	if ip == nil {
		return ""
	}
	return ip.Mode + " " + ip.Path + " " + strings.Join(ip.List, ",")
}

// createSiteDetail lists what a new site starts with, so a plan shows everything a create will do.
func createSiteDetail(ds, want Site) []string {
	d := []string{"kind " + ds.Kind}
	if ds.Port != 0 {
		d = append(d, fmt.Sprintf("port %d", ds.Port))
	}
	for _, kv := range [][2]string{{"runtime", ds.Runtime}, {"entry", ds.Entry}, {"lb", ds.LB}, {"health_path", ds.HealthPath}, {"php_version", want.PHPVersion}} {
		if kv[1] != "" {
			d = append(d, kv[0]+" "+kv[1])
		}
	}
	for _, u := range ds.Upstreams {
		line := "upstream " + u
		if inwardAddress(u) {
			line += "  (!) this server itself or a private network"
		}
		d = append(d, line)
	}
	if len(ds.Weights) > 0 {
		d = append(d, fmt.Sprintf("weights %v", ds.Weights))
	}
	return d
}

func createTaskDetail(t Task) []string {
	d := []string{"script " + t.Script}
	if len(t.Args) > 0 {
		d = append(d, "args "+strings.Join(t.Args, " "))
	}
	if t.Kind != "" {
		d = append(d, "kind "+t.Kind)
	}
	d = append(d, fmt.Sprintf("schedule %v", t.Schedule), fmt.Sprintf("enabled %v", t.Enabled))
	if t.Timeout != 0 {
		d = append(d, fmt.Sprintf("timeout %d", t.Timeout))
	}
	return d
}

func createProcessDetail(q Process) []string {
	d := []string{"script " + q.Script}
	if len(q.Args) > 0 {
		d = append(d, "args "+strings.Join(q.Args, " "))
	}
	return append(d, fmt.Sprintf("memory %d", q.Memory), fmt.Sprintf("enabled %v", q.Enabled))
}

// inwardAddress reports whether an upstream (host:port) points at this machine or a private network.
func inwardAddress(u string) bool {
	host := u
	if h, _, err := net.SplitHostPort(u); err == nil {
		host = h
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	a, err := netip.ParseAddr(strings.Trim(host, "[]"))
	if err != nil {
		return false
	}
	a = a.Unmap()
	return a.IsLoopback() || a.IsPrivate() || a.IsLinkLocalUnicast() || a.IsUnspecified()
}
