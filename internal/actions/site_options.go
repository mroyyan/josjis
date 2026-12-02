package actions

import (
	"context"
	"encoding/json"
	"time"

	"josjis/internal/validate"
)

// SiteOptions changes a site's isolation and limits. All three values are
// given every time, so the result is exactly what was asked for.
var SiteOptions = &Def{
	Name: "site.options", MinRole: RoleAdmin, Sensitive: true, Timeout: 90 * time.Second, Target: siteTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p siteParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if validate.Domain(p.Domain) != nil {
			return nil, invalid("the domain is not valid")
		}
		if p.Kind != "" || p.Port != 0 || p.Runtime != "" || p.Entry != "" {
			return nil, invalid("unexpected field")
		}
		sitesMu.Lock()
		defer sitesMu.Unlock()
		list, err := loadSites(env)
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the site list could not be read"}
		}
		idx := -1
		for i, s := range list {
			if s.Domain == p.Domain {
				idx = i
			}
		}
		if idx < 0 {
			return nil, invalid("no such site")
		}
		next := list[idx]
		next.Isolation, next.AllowExec, next.Egress = p.Isolation, p.AllowExec, p.Egress
		if p.PHPMemory != nil {
			next.PHPMemory = *p.PHPMemory
		}
		if p.PHPUpload != nil {
			next.PHPUpload = *p.PHPUpload
		}
		if p.PHPTime != nil {
			next.PHPTime = *p.PHPTime
		}
		switch p.PHPVersion {
		case "":
		case "default":
			next.PHPVersion = ""
		default:
			next.PHPVersion = p.PHPVersion
		}
		if err := next.validate(); err != nil {
			return nil, err
		}
		if next.PHPVersion != "" && next.PHPVersion != list[idx].PHPVersion && !phpInstalled(env, next.PHPVersion) {
			return nil, invalid("PHP %s is not installed. Install it from Components first", next.PHPVersion)
		}
		ws, err := activeServer(ctx, env)
		if err != nil {
			return nil, err
		}
		old := list[idx]
		list[idx] = next
		if next.Kind == "php" {
			if err := configurePHP(ctx, env, next, ws); err != nil {
				return nil, err
			}
		}
		// The web server must point at the new socket.
		if err := ws.Apply(ctx, env, list); err != nil {
			if old.Kind == "php" {
				_ = configurePHP(ctx, env, old, ws)
			}
			return nil, err
		}
		if err := saveSites(env, list); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the site list could not be saved"}
		}
		if next.Kind == "php" && next.PHPVersion != old.PHPVersion {
			refreshCronJobs(ctx, env, next) // the tasks follow the site's PHP version
			refreshProcs(ctx, env, next)    // and so do its long-running processes
		}
		enforced, _ := applyEgress(ctx, env, list)
		return map[string]any{"domain": p.Domain, "result": "updated", "egress_enforced": enforced}, nil
	},
}
