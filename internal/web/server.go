// Package web is the panel's HTTP interface. It runs without any special
// privilege and can only act on the server through the agent.
package web

import (
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"runtime/debug"
	"strings"
	"sync/atomic"
	"time"

	"josjis/internal/notify"
	"josjis/internal/ratelimit"
	"josjis/internal/remote"
	"josjis/internal/secretbox"
	"josjis/internal/session"
	"josjis/internal/store"
	"josjis/internal/webauthn"
	"josjis/internal/wire"
)

//go:embed static
var staticFS embed.FS

// Agent is the privileged helper. The real implementation is agentclient.Client.
type Agent interface {
	Do(ctx context.Context, action string, params any, actor wire.Actor, reauthAt int64) (json.RawMessage, error)
}

type Config struct {
	DB       *store.DB
	Box      *secretbox.Box
	Sessions *session.Manager
	Agent    Agent
	Log      *slog.Logger

	// AllowedHosts lists the exact Host header values accepted, for example
	// "127.0.0.1:8888" and "localhost:8888". Requests with any other Host are
	// refused, which defeats DNS rebinding.
	AllowedHosts []string
	// CookieSecure marks cookies Secure (with the __Host- prefix) and adds HSTS. Set it when visitors
	// reach the panel over HTTPS: served with --tls-cert, or behind a proxy that ends TLS
	// (a --public-origin that starts with https://).
	CookieSecure bool
	Issuer       string
	// PublicOrigin is the address people open the panel at, for example
	// https://panel.example.com. Passkeys are bound to it. Empty derives it from
	// the Host header (checked against AllowedHosts) and CookieSecure.
	PublicOrigin string
	// TrustedProxyHops is how many reverse proxies stand between visitors and the panel; the visitor's
	// address for rate limits is that many entries from the right of X-Forwarded-For. 0 means 1.
	TrustedProxyHops int
	// TrustedProxies are further reverse proxies (besides loopback) whose X-Forwarded-For is believed.
	TrustedProxies []netip.Prefix
	// Version is shown to signed-in users.
	Version string
	// Notifier sends alerts to the webhook; nil builds one from the stored setting.
	Notifier *notify.Notifier
	// Remote reaches other servers; nil means only this server is managed.
	Remote *remote.Manager
	// DataDir is the panel's data folder; builds offered from CI wait in its artifacts folder.
	DataDir string
	// ArtifactMaxBytes caps an uploaded build; 0 means the default (256 MiB).
	ArtifactMaxBytes int64
}

type Server struct {
	cfg         Config
	hosts       map[string]bool
	ipLimit     *ratelimit.Limiter // login attempts per client address
	userLimit   *ratelimit.Limiter // login attempts per account name
	apiLimit    *ratelimit.Limiter // general API requests per client address
	jobs        *jobs
	dummyHash   string
	anon        anonAudit // aggregates the audit rows of failed anonymous sign-ins
	hashes      hashGate  // bounds the password checks running at once
	static      fs.FS
	cookieName  string
	adminer     adminerLinks
	pendName    string
	notifier    *notify.Notifier
	hookLimit   *ratelimit.Limiter // webhook deliveries per client address
	freeing     atomic.Bool
	proxyWarned atomic.Int64 // Unix time of the last warning about an unreadable X-Forwarded-For
	hooks       hookGuard
	prom        promCache
	alertSnap   alertSnapshot
	heal        healState
	redisWatch  redisWatchState
	ceremonies  *webauthn.Ceremonies // outstanding passkey challenges
	uptime      uptimeRuntime
	artifacts   artifactState
}

func New(cfg Config) *Server {
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.NewTextHandler(discard{}, nil))
	}
	if cfg.Issuer == "" {
		cfg.Issuer = "Josjis"
	}
	s := &Server{
		cfg:       cfg,
		hosts:     map[string]bool{},
		ipLimit:   ratelimit.New(12, 6, 10000),
		userLimit: ratelimit.New(6, 6, 10000),
		apiLimit:  ratelimit.New(600, 120, 10000),
		hookLimit: ratelimit.New(60, 20, 10000),
		jobs:      newJobs(),
		artifacts: newArtifactState(),
		dummyHash: dummyHash(),
		hashes:    newHashGate(),
	}
	s.ceremonies = webauthn.NewCeremonies(cfg.DB.Now)
	for _, h := range cfg.AllowedHosts {
		s.hosts[strings.ToLower(h)] = true
	}
	s.notifier = cfg.Notifier
	if s.notifier == nil {
		s.notifier = notify.New(s.loadWebhook, cfg.Log)
	}
	s.jobs.onFail = func(action, target, msg string) {
		s.notifier.Notify("job.failed", action+":"+target, "Task "+action+" ("+target+") failed: "+msg)
	}
	s.cookieName, s.pendName = "jj_session", "jj_pending"
	if cfg.CookieSecure {
		// The __Host- prefix makes browsers refuse cookies that are not Secure,
		// not scoped to the whole host, or set by a sibling domain.
		s.cookieName, s.pendName = "__Host-jj_session", "__Host-jj_pending"
	}
	sub, err := fs.Sub(staticFS, "static")
	if err != nil {
		panic(err)
	}
	s.static = sub
	return s
}

type discard struct{}

func (discard) Write(p []byte) (int, error) { return len(p), nil }

// HTTPServer returns an http.Server with strict timeouts.
func (s *Server) HTTPServer(addr string) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           s.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    16 * 1024,
		ErrorLog:          slog.NewLogLogger(s.cfg.Log.Handler(), slog.LevelWarn),
	}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("ok\n"))
	})

	// Authentication endpoints: no session yet, same-origin JSON only.
	mux.Handle("POST /api/v1/auth/login", s.public(http.HandlerFunc(s.handleLogin)))
	mux.Handle("POST /api/v1/auth/totp", s.public(http.HandlerFunc(s.handleTOTP)))
	mux.Handle("POST /api/v1/auth/recovery", s.public(http.HandlerFunc(s.handleRecovery)))
	mux.Handle("POST /api/v1/auth/passkey/options", s.public(http.HandlerFunc(s.handlePasskeyOptions)))
	mux.Handle("POST /api/v1/auth/passkey", s.public(http.HandlerFunc(s.handlePasskey)))
	mux.Handle("POST /api/v1/auth/passkey/login/options", s.public(http.HandlerFunc(s.handlePasskeyOptionsDiscoverable)))
	mux.Handle("POST /api/v1/auth/passkey/login", s.public(http.HandlerFunc(s.handlePasskeyLogin)))

	// Everything else needs a full session.
	mux.Handle("POST /api/v1/auth/reauth", s.authed(store.RoleViewer, http.HandlerFunc(s.handleReauth)))
	mux.Handle("POST /api/v1/auth/logout", s.authed(store.RoleViewer, http.HandlerFunc(s.handleLogout)))
	mux.Handle("GET /api/v1/me", s.authed(store.RoleViewer, http.HandlerFunc(s.handleMe)))
	mux.Handle("GET /api/v1/openapi.json", s.api(store.RoleViewer, "system:read", http.HandlerFunc(s.handleOpenAPI)))
	mux.Handle("GET /api/v1/system", s.api(store.RoleViewer, "system:read", http.HandlerFunc(s.handleSystem)))
	mux.Handle("GET /api/v1/services/{service}", s.api(store.RoleViewer, "services:read", http.HandlerFunc(s.handleServiceStatus)))
	mux.Handle("POST /api/v1/services/{service}/restart", s.api(store.RoleOperator, "services:write", http.HandlerFunc(s.handleServiceRestart)))
	mux.Handle("GET /api/v1/components", s.api(store.RoleViewer, "components:read", http.HandlerFunc(s.handleComponents)))
	mux.Handle("POST /api/v1/components/{id}/install", s.authed(store.RoleAdmin, s.componentJob("component.install")))
	mux.Handle("POST /api/v1/components/{id}/remove", s.authed(store.RoleAdmin, s.componentJob("component.remove")))
	mux.Handle("GET /api/v1/php/{version}/extensions", s.api(store.RoleOperator, "components:read", http.HandlerFunc(s.handlePHPExtensions)))
	mux.Handle("POST /api/v1/php/{version}/extensions/{ext}/install", s.authed(store.RoleAdmin, s.componentJob("php.ext.install")))
	mux.Handle("POST /api/v1/php/{version}/extensions/{ext}/remove", s.authed(store.RoleAdmin, s.componentJob("php.ext.remove")))
	mux.Handle("POST /api/v1/repos/sury/enable", s.authed(store.RoleAdmin, s.componentJob("repo.sury.enable")))
	mux.Handle("POST /api/v1/repos/sury/disable", s.authed(store.RoleAdmin, s.componentJob("repo.sury.disable")))
	mux.Handle("POST /api/v1/repos/mongodb/enable", s.authed(store.RoleAdmin, s.componentJob("repo.mongodb.enable")))
	mux.Handle("POST /api/v1/repos/mongodb/disable", s.authed(store.RoleAdmin, s.componentJob("repo.mongodb.disable")))
	mux.Handle("GET /api/v1/jobs/{id}", s.authed(store.RoleOperator, http.HandlerFunc(s.handleJob)))
	mux.Handle("GET /api/v1/jobs/{id}/events", s.authed(store.RoleOperator, http.HandlerFunc(s.handleJobEvents)))
	mux.Handle("GET /api/v1/sites", s.api(store.RoleViewer, "sites:read", http.HandlerFunc(s.handleSites)))
	mux.Handle("POST /api/v1/sites", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleSiteAdd)))
	mux.Handle("DELETE /api/v1/sites/{domain}", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleSiteRemove)))
	mux.Handle("GET /api/v1/tokens", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleTokenList)))
	mux.Handle("POST /api/v1/tokens", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleTokenCreate)))
	mux.Handle("DELETE /api/v1/tokens/{id}", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleTokenRevoke)))
	mux.Handle("GET /api/v1/databases", s.api(store.RoleOperator, "databases:read", http.HandlerFunc(s.handleDatabases)))
	mux.Handle("POST /api/v1/databases", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleDatabaseCreate)))
	mux.Handle("POST /api/v1/databases/{engine}/{name}/password", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleDatabasePassword)))
	mux.Handle("POST /api/v1/databases/{engine}/{name}/drop", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleDatabaseDrop)))
	mux.Handle("GET /api/v1/sites/{domain}/env", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleEnvList)))
	mux.Handle("PUT /api/v1/sites/{domain}/env/{name}", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleEnvSet)))
	mux.Handle("DELETE /api/v1/sites/{domain}/env/{name}", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleEnvDelete)))
	mux.Handle("POST /api/v1/sites/{domain}/env/{name}/reveal", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleEnvReveal)))
	mux.Handle("GET /api/v1/sites/{domain}/deployments", s.api(store.RoleOperator, "deployments:read", http.HandlerFunc(s.handleDeployList)))
	mux.Handle("POST /api/v1/sites/{domain}/deploy-key", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleDeployKey)))
	mux.Handle("POST /api/v1/sites/{domain}/deploy", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleDeploy)))
	mux.Handle("GET /api/v1/sites/{domain}/wp/{what}", s.authed(store.RoleOperator, http.HandlerFunc(s.handleWPRead)))
	mux.Handle("POST /api/v1/sites/{domain}/wp/change", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleWPChange)))
	mux.Handle("POST /api/v1/sites/{domain}/wp/clone", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleWPClone)))
	mux.Handle("POST /api/v1/sites/{domain}/wp/snapshot", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleWPSnapshot)))
	mux.Handle("POST /api/v1/sites/{domain}/wp/login", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleWPLogin)))
	mux.Handle("POST /api/v1/sites/{domain}/wordpress", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleWordPress)))
	mux.Handle("GET /api/v1/sites/{domain}/app", s.authed(store.RoleOperator, s.appCall("app.status")))
	mux.Handle("POST /api/v1/sites/{domain}/app/restart", s.authed(store.RoleOperator, s.appCall("app.restart")))
	mux.Handle("GET /api/v1/sites/{domain}/app/logs", s.authed(store.RoleAdmin, s.appCall("app.logs")))
	mux.Handle("POST /api/v1/sites/{domain}/options", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleSiteOptions)))
	mux.Handle("POST /api/v1/sites/{domain}/wpcron", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleWPCron)))
	mux.Handle("POST /api/v1/sites/{domain}/codemode", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleCodeMode)))
	mux.Handle("POST /api/v1/sites/{domain}/isolate", s.authed(store.RoleAdmin, s.siteAction("site.isolate")))
	mux.Handle("POST /api/v1/sites/{domain}/unisolate", s.authed(store.RoleAdmin, s.siteAction("site.unisolate")))
	mux.Handle("POST /api/v1/sites/{domain}/rotate", s.authed(store.RoleAdmin, s.siteAction("wordpress.rotate")))
	mux.Handle("POST /api/v1/sites/{domain}/wordpress/update", s.authed(store.RoleAdmin, s.jobAction("wordpress.update", true, 12*time.Minute)))
	mux.Handle("POST /api/v1/sites/{domain}/wordpress/verify", s.authed(store.RoleOperator, s.jobAction("wordpress.verify", false, 6*time.Minute)))
	mux.Handle("POST /api/v1/sites/{domain}/wordpress/plugins", s.authed(store.RoleOperator, s.jobAction("wordpress.plugins", false, 6*time.Minute)))
	mux.Handle("POST /api/v1/sites/{domain}/scan", s.authed(store.RoleOperator, http.HandlerFunc(s.handleScan)))
	mux.Handle("POST /api/v1/backups/{file}/restore", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleRestore)))
	mux.Handle("POST /api/v1/sites/{domain}/rollback", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleDeployRollback)))
	mux.Handle("GET /api/v1/tuning", s.authed(store.RoleViewer, http.HandlerFunc(s.handleTuning)))
	mux.Handle("POST /api/v1/tuning/{component}/apply", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleTuningApply)))
	mux.Handle("GET /api/v1/backups", s.api(store.RoleOperator, "backups:read", http.HandlerFunc(s.handleBackupList)))
	mux.Handle("POST /api/v1/backups", s.authed(store.RoleOperator, http.HandlerFunc(s.handleBackupCreate)))
	mux.Handle("GET /api/v1/backups/remote", s.api(store.RoleOperator, "backups:read", http.HandlerFunc(s.handleRemoteGet)))
	mux.Handle("PUT /api/v1/backups/remote", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleRemoteSet)))
	mux.Handle("DELETE /api/v1/backups/remote", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleRemoteClear)))
	mux.Handle("POST /api/v1/backups/remote/test", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleRemoteTest)))
	mux.Handle("GET /api/v1/backups/schedule", s.api(store.RoleOperator, "backups:read", http.HandlerFunc(s.handleScheduleGet)))
	mux.Handle("PUT /api/v1/backups/schedule", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleSchedulePut)))
	mux.Handle("POST /api/v1/backups/{file}/upload", s.authed(store.RoleOperator, http.HandlerFunc(s.handleBackupUpload)))
	mux.Handle("POST /api/v1/backups/key", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleBackupKey)))
	mux.Handle("POST /api/v1/backups/{file}/verify", s.authed(store.RoleOperator, http.HandlerFunc(s.handleBackupVerify)))
	mux.Handle("DELETE /api/v1/backups/{file}", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleBackupDelete)))
	mux.Handle("GET /api/v1/firewall", s.api(store.RoleViewer, "firewall:read", s.fwCall("firewall.status", nil)))
	mux.Handle("POST /api/v1/firewall/rules", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleFirewallAdd)))
	mux.Handle("DELETE /api/v1/firewall/rules/{id}", s.authed(store.RoleAdmin, s.fwCall("firewall.remove", func(r *http.Request) any { return map[string]string{"id": r.PathValue("id")} })))
	mux.Handle("POST /api/v1/firewall/enable", s.authed(store.RoleAdmin, s.fwCall("firewall.enable", nil)))
	mux.Handle("POST /api/v1/firewall/disable", s.authed(store.RoleAdmin, s.fwCall("firewall.disable", nil)))
	mux.Handle("POST /api/v1/firewall/confirm", s.authed(store.RoleAdmin, s.fwCall("firewall.confirm", nil)))
	mux.Handle("POST /api/v1/firewall/cancel", s.authed(store.RoleAdmin, s.fwCall("firewall.cancel", nil)))
	mux.Handle("GET /api/v1/webserver", s.authed(store.RoleViewer, http.HandlerFunc(s.handleWebServer)))
	mux.Handle("POST /api/v1/webserver", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleWebServerSet)))
	mux.Handle("GET /api/v1/sites/{domain}/tasks", s.api(store.RoleOperator, "sites:read", http.HandlerFunc(s.handleTasks)))
	mux.Handle("POST /api/v1/sites/{domain}/tasks", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleTaskSave)))
	mux.Handle("DELETE /api/v1/sites/{domain}/tasks/{id}", s.authed(store.RoleAdmin, s.taskCall("cron.delete")))
	mux.Handle("POST /api/v1/sites/{domain}/tasks/{id}/run", s.authed(store.RoleAdmin, s.taskCall("cron.run")))
	mux.Handle("GET /api/v1/sites/{domain}/tasks/{id}/log", s.api(store.RoleOperator, "sites:read", s.taskCall("cron.log")))
	mux.Handle("GET /api/v1/sites/{domain}/stats", s.api(store.RoleOperator, "sites:read", http.HandlerFunc(s.handleSiteStats)))
	mux.Handle("GET /api/v1/sites/{domain}/logs", s.api(store.RoleOperator, "sites:read", http.HandlerFunc(s.handleSiteLogs)))
	mux.Handle("GET /api/v1/traffic", s.api(store.RoleViewer, "system:read", http.HandlerFunc(s.handleTraffic)))
	mux.Handle("POST /api/v1/databases/{engine}/{name}/adminer", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleAdminerStart)))
	mux.Handle("POST /api/v1/adminer/{token}/close", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleAdminerClose)))
	mux.HandleFunc("GET /adminer/{token}/{rest...}", s.handleAdminerProxy)
	mux.HandleFunc("POST /adminer/{token}/{rest...}", s.handleAdminerProxy)
	mux.Handle("POST /api/v1/sites/{domain}/hosts", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleSiteHosts)))
	mux.Handle("POST /api/v1/sites/{domain}/tls", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleTLS)))
	mux.Handle("GET /api/v1/users", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleUsers)))
	mux.Handle("POST /api/v1/users", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleUserCreate)))
	mux.Handle("POST /api/v1/users/{name}", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleUserUpdate)))
	mux.Handle("POST /api/v1/users/{name}/reset", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleUserReset)))
	mux.Handle("GET /api/v1/account", s.authed(store.RoleViewer, http.HandlerFunc(s.handleAccountInfo)))
	mux.Handle("POST /api/v1/account/password", s.authed(store.RoleViewer, http.HandlerFunc(s.handleChangePassword)))
	mux.Handle("POST /api/v1/account/recovery", s.authed(store.RoleViewer, http.HandlerFunc(s.handleRegenerateRecovery)))
	mux.Handle("GET /api/v1/account/passkeys", s.authed(store.RoleViewer, http.HandlerFunc(s.handlePasskeyList)))
	mux.Handle("POST /api/v1/account/passkeys/register/options", s.authed(store.RoleViewer, http.HandlerFunc(s.handlePasskeyRegisterBegin)))
	mux.Handle("POST /api/v1/account/passkeys/register", s.authed(store.RoleViewer, http.HandlerFunc(s.handlePasskeyRegisterFinish)))
	mux.Handle("POST /api/v1/account/passkeys/{id}/delete", s.authed(store.RoleViewer, http.HandlerFunc(s.handlePasskeyDelete)))
	mux.Handle("POST /api/v1/account/passkeys/login", s.authed(store.RoleViewer, http.HandlerFunc(s.handlePasskeyLoginSetting)))
	mux.Handle("GET /api/v1/account/sessions", s.authed(store.RoleViewer, http.HandlerFunc(s.handleSessionList)))
	mux.Handle("POST /api/v1/account/sessions/revoke-others", s.authed(store.RoleViewer, http.HandlerFunc(s.handleSessionRevokeOthers)))
	mux.Handle("DELETE /api/v1/account/sessions/{id}", s.authed(store.RoleViewer, http.HandlerFunc(s.handleSessionRevoke)))
	mux.Handle("GET /api/v1/settings", s.authed(store.RoleViewer, http.HandlerFunc(s.handleSettings)))
	mux.Handle("GET /api/v1/audit", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleAudit)))

	// Unknown API paths answer with JSON, never with the HTML shell.
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "not found")
	})

	mux.Handle("GET /static/", s.staticFiles())
	mux.HandleFunc("GET /{$}", s.handleIndex)
	mux.HandleFunc("GET /login", s.handleLoginPage)
	mux.HandleFunc("GET /logs", func(w http.ResponseWriter, r *http.Request) { s.serveHTML(w, r, "logs.html") })
	mux.HandleFunc("GET /components", func(w http.ResponseWriter, r *http.Request) { s.serveHTML(w, r, "components.html") })
	mux.HandleFunc("GET /sites", func(w http.ResponseWriter, r *http.Request) { s.serveHTML(w, r, "sites.html") })
	mux.HandleFunc("GET /sites/{domain}", func(w http.ResponseWriter, r *http.Request) { s.serveHTML(w, r, "site.html") })
	// Adding a website is a dialog on the list; the old address opens it.
	mux.HandleFunc("GET /sites/new", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/sites?new=1", http.StatusSeeOther) })
	mux.HandleFunc("GET /tokens", func(w http.ResponseWriter, r *http.Request) { s.serveHTML(w, r, "tokens.html") })
	mux.HandleFunc("GET /databases", func(w http.ResponseWriter, r *http.Request) { s.serveHTML(w, r, "databases.html") })
	mux.HandleFunc("GET /sites/{domain}/env", func(w http.ResponseWriter, r *http.Request) { s.serveHTML(w, r, "env.html") })
	mux.HandleFunc("GET /sites/{domain}/deployments", func(w http.ResponseWriter, r *http.Request) { s.serveHTML(w, r, "deployments.html") })
	mux.HandleFunc("GET /setup", func(w http.ResponseWriter, r *http.Request) { s.serveHTML(w, r, "setup.html") })
	mux.HandleFunc("GET /backups", func(w http.ResponseWriter, r *http.Request) { s.serveHTML(w, r, "backups.html") })
	mux.Handle("GET /api/v1/security/permissions", s.authed(store.RoleAdmin, http.HandlerFunc(s.handlePermissions)))
	mux.Handle("POST /api/v1/transfers", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleTransfer)))
	mux.Handle("GET /api/v1/replication", s.authed(store.RoleOperator, http.HandlerFunc(s.handleReplicationStatus)))
	mux.Handle("POST /api/v1/replication", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleReplicationSetup)))
	mux.Handle("POST /api/v1/replication/promote", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleReplicationPromote)))
	mux.Handle("POST /api/v1/replication/disable", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleReplicationDisable)))
	mux.Handle("GET /api/v1/vip", s.authed(store.RoleOperator, http.HandlerFunc(s.handleVIPStatus)))
	mux.Handle("POST /api/v1/vip", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleVIPSet)))
	mux.Handle("GET /api/v1/panel/address", s.authed(store.RoleOperator, http.HandlerFunc(s.handlePanelAddress)))
	mux.Handle("PUT /api/v1/panel/address", s.authed(store.RoleAdmin, http.HandlerFunc(s.handlePanelAddressSet)))
	mux.Handle("GET /api/v1/panel/access", s.api(store.RoleOperator, "security:read", http.HandlerFunc(s.handlePanelAccess)))
	mux.Handle("GET /api/v1/security/crowdsec", s.api(store.RoleOperator, "security:read", http.HandlerFunc(s.handleCrowdSec)))
	mux.Handle("GET /api/v1/security/hardening", s.api(store.RoleOperator, "security:read", http.HandlerFunc(s.handleHardening)))
	mux.Handle("GET /api/v1/notifications", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleNotifyGet)))
	mux.Handle("POST /api/v1/notifications", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleNotifySet)))
	mux.Handle("POST /api/v1/notifications/test", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleNotifyTest)))
	mux.HandleFunc("GET /notifications", func(w http.ResponseWriter, r *http.Request) { s.serveHTML(w, r, "notifications.html") })
	mux.Handle("GET /api/v1/sites/{domain}/webhook", s.authed(store.RoleOperator, http.HandlerFunc(s.handleHookStatus)))
	mux.Handle("POST /api/v1/sites/{domain}/webhook", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleHookSet)))
	mux.Handle("DELETE /api/v1/sites/{domain}/webhook", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleHookClear)))
	// Called by GitHub or GitLab, not by a browser: no session, the secret is the credential.
	mux.HandleFunc("POST /hooks/{domain}", s.handleHook)
	mux.HandleFunc("POST /hooks/{server}/{domain}", s.handleHook)
	mux.Handle("GET /api/v1/sites/{domain}/files", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleFileList)))
	mux.Handle("POST /api/v1/sites/{domain}/files/read", s.authed(store.RoleAdmin, s.fileAction("fm.read")))
	mux.Handle("POST /api/v1/sites/{domain}/files/write", s.authed(store.RoleAdmin, s.fileAction("fm.write")))
	mux.Handle("POST /api/v1/sites/{domain}/files/upload", s.authed(store.RoleAdmin, s.fileAction("fm.upload")))
	mux.Handle("POST /api/v1/sites/{domain}/files/mkdir", s.authed(store.RoleAdmin, s.fileAction("fm.mkdir")))
	mux.Handle("POST /api/v1/sites/{domain}/files/delete", s.authed(store.RoleAdmin, s.fileAction("fm.delete")))
	mux.Handle("POST /api/v1/sites/{domain}/files/rename", s.authed(store.RoleAdmin, s.fileAction("fm.rename")))
	mux.Handle("POST /api/v1/sites/{domain}/files/copy", s.authed(store.RoleAdmin, s.fileAction("fm.copy")))
	mux.Handle("POST /api/v1/sites/{domain}/files/chmod", s.authed(store.RoleAdmin, s.fileAction("fm.chmod")))
	mux.Handle("POST /api/v1/sites/{domain}/files/zip", s.authed(store.RoleAdmin, s.fileAction("fm.zip")))
	mux.Handle("POST /api/v1/sites/{domain}/files/extract", s.authed(store.RoleAdmin, s.fileAction("fm.extract")))
	mux.Handle("GET /api/v1/sites/{domain}/files/download", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleFileDownload)))
	mux.HandleFunc("GET /sites/{domain}/wordpress", func(w http.ResponseWriter, r *http.Request) { s.serveHTML(w, r, "wordpress.html") })
	mux.HandleFunc("GET /sites/{domain}/files", func(w http.ResponseWriter, r *http.Request) { s.serveHTML(w, r, "files.html") })
	mux.Handle("GET /api/v1/docker", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleDockerList)))
	mux.Handle("GET /api/v1/docker/images", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleDockerImages)))
	mux.Handle("POST /api/v1/docker/containers", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleDockerRun)))
	mux.Handle("POST /api/v1/docker/containers/{name}/{op}", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleDockerOp)))
	mux.Handle("GET /api/v1/docker/containers/{name}/logs", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleDockerLogs)))
	mux.HandleFunc("GET /docker", func(w http.ResponseWriter, r *http.Request) { s.serveHTML(w, r, "docker.html") })
	mux.Handle("GET /api/v1/servers", s.authed(store.RoleViewer, http.HandlerFunc(s.handleServerList)))
	mux.Handle("POST /api/v1/servers", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleServerAdd)))
	mux.Handle("DELETE /api/v1/servers/{name}", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleServerDelete)))
	mux.Handle("POST /api/v1/servers/select", s.authed(store.RoleViewer, http.HandlerFunc(s.handleServerSelect)))
	mux.HandleFunc("GET /servers", func(w http.ResponseWriter, r *http.Request) { s.serveHTML(w, r, "servers.html") })
	mux.Handle("GET /api/v1/update", s.api(store.RoleOperator, "update:read", http.HandlerFunc(s.handleUpdateCheck)))
	mux.Handle("POST /api/v1/update/apply", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleUpdateApply)))
	mux.Handle("POST /api/v1/update/rollback", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleUpdateRollback)))
	mux.HandleFunc("GET /security/hardening", func(w http.ResponseWriter, r *http.Request) { s.serveHTML(w, r, "hardening.html") })
	mux.HandleFunc("GET /security/permissions", func(w http.ResponseWriter, r *http.Request) { s.serveHTML(w, r, "permissions.html") })
	mux.HandleFunc("GET /updates", func(w http.ResponseWriter, r *http.Request) { s.serveHTML(w, r, "updates.html") })
	// Files belong to a website; the old index of sites with files is its list.
	mux.HandleFunc("GET /files", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/sites", http.StatusSeeOther) })
	mux.HandleFunc("GET /account", func(w http.ResponseWriter, r *http.Request) { s.serveHTML(w, r, "account.html") })
	mux.HandleFunc("GET /security", func(w http.ResponseWriter, r *http.Request) { s.serveHTML(w, r, "security.html") })
	for _, page := range []string{"access", "performance", "activity"} {
		page := page
		mux.HandleFunc("GET /sites/{domain}/"+page, func(w http.ResponseWriter, r *http.Request) { s.serveHTML(w, r, page+".html") })
	}
	mux.HandleFunc("GET /sites/{domain}/tasks", func(w http.ResponseWriter, r *http.Request) { s.serveHTML(w, r, "tasks.html") })
	mux.HandleFunc("GET /sites/{domain}/protect", func(w http.ResponseWriter, r *http.Request) { s.serveHTML(w, r, "protect.html") })
	mux.HandleFunc("GET /settings", func(w http.ResponseWriter, r *http.Request) { s.serveHTML(w, r, "settings.html") })

	for _, add := range extraRoutes {
		add(s, mux)
	}

	return s.recoverer(s.withVisitor(s.headers(s.hostCheck(s.pageGate(mux)))))
}

// extraRoutes are routes that files of their own add in init(), so a feature
// does not have to edit the long route table above.
var extraRoutes []func(s *Server, mux *http.ServeMux)

// connIP is the address of the TCP peer.
func connIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

type visitorKey struct{}

// proxyHeaders are the headers a reverse proxy adds. A request from loopback that carries one came
// through a proxy; one without comes straight from this machine (an SSH tunnel, curl).
var proxyHeaders = []string{"X-Forwarded-For", "Forwarded", "X-Real-Ip", "X-Forwarded-Proto", "X-Forwarded-Host"}

// proxiedUnknown starts the key of requests that came through a trusted proxy but whose visitor
// address cannot be told (too few entries or not an address). They share a bucket per proxy (the
// key ends in the proxy's address), never the one of the direct loopback users, and a warning is
// logged because every visitor behind that proxy now shares one budget.
const proxiedUnknown = "proxied-unknown"

// MaxTrustedProxies is how many entries --trusted-proxy takes.
const MaxTrustedProxies = 32

// ParseTrustedProxies reads the --trusted-proxy values: addresses or CIDR ranges of the reverse
// proxies whose X-Forwarded-For is believed (loopback always is). A range that would trust a large
// part of the internet is refused.
func ParseTrustedProxies(list []string) ([]netip.Prefix, error) {
	if len(list) > MaxTrustedProxies {
		return nil, fmt.Errorf("--trusted-proxy takes at most %d entries", MaxTrustedProxies)
	}
	var out []netip.Prefix
	for _, v := range list {
		v = strings.TrimSpace(v)
		p, err := netip.ParsePrefix(v)
		if err != nil {
			a, aerr := netip.ParseAddr(v)
			if aerr != nil {
				return nil, fmt.Errorf("--trusted-proxy %q is not an address or a CIDR range", v)
			}
			p = netip.PrefixFrom(a.Unmap(), a.Unmap().BitLen())
		}
		p = p.Masked()
		if (p.Addr().Is4() && p.Bits() < 8) || (p.Addr().Is6() && p.Bits() < 16) {
			return nil, fmt.Errorf("--trusted-proxy %q is far too wide: name the proxies, not a large part of the internet", v)
		}
		out = append(out, p)
	}
	return out, nil
}

// visitorAddr is visitorAddrTrusted with loopback as the only trusted proxy.
func visitorAddr(r *http.Request, hops int) string { return visitorAddrTrusted(r, hops, nil) }

// visitorAddrTrusted is the address rate limits and the audit log use for a request. A trusted
// proxy is a peer on loopback or inside one of the trusted ranges. From any other peer it is the
// peer itself and every proxy header is ignored. From a trusted peer with a proxy header it is the
// visitor the trusted proxies saw (see hookClientIP), or proxiedUnknown plus the peer. From a
// trusted peer without one it is the peer: an SSH-tunnel user or a local tool, who must not share
// a bucket with strangers on the internet.
func visitorAddrTrusted(r *http.Request, hops int, trusted []netip.Prefix) string {
	ip := connIP(r)
	a, err := netip.ParseAddr(ip)
	if err != nil {
		return ip
	}
	a = a.Unmap().WithZone("")
	isTrusted := a.IsLoopback()
	for _, p := range trusted {
		if !isTrusted && p.Contains(a) {
			isTrusted = true
		}
	}
	if !isTrusted {
		return ip
	}
	proxied := false
	for _, h := range proxyHeaders {
		if len(r.Header.Values(h)) > 0 {
			proxied = true
			break
		}
	}
	if !proxied {
		return ip
	}
	if hops < 1 {
		hops = 1
	}
	if parts := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ","); len(parts) >= hops {
		if v, err := netip.ParseAddr(strings.TrimSpace(parts[len(parts)-hops])); err == nil {
			return v.Unmap().WithZone("").String()
		}
	}
	return proxiedUnknown + ":" + a.String()
}

// withVisitor computes the visitor address once per request.
func (s *Server) withVisitor(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		v := visitorAddrTrusted(r, s.cfg.TrustedProxyHops, s.cfg.TrustedProxies)
		if strings.HasPrefix(v, proxiedUnknown) {
			s.warnProxyOnce(v)
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), visitorKey{}, v)))
	})
}

// warnProxyOnce logs at most one warning a minute about requests behind a trusted proxy whose
// visitor address could not be read.
func (s *Server) warnProxyOnce(key string) {
	now := time.Now().Unix()
	last := s.proxyWarned.Load()
	if now-last >= 60 && s.proxyWarned.CompareAndSwap(last, now) {
		s.cfg.Log.Warn("a request through a trusted proxy had no usable X-Forwarded-For; its visitors share one rate limit bucket "+
			"(check the proxy sends X-Forwarded-For and --trusted-proxy-hops)", "bucket", key)
	}
}

// clientIP is the visitor's address: see visitorAddr. Outside the server's handler chain it is the
// connection's own address.
func clientIP(r *http.Request) string {
	if v, ok := r.Context().Value(visitorKey{}).(string); ok {
		return v
	}
	return connIP(r)
}

// releaseSoon hands memory back to the system a few seconds after a request
// that hashed a password (about 19 MiB at once), so a quiet panel stays small.
func (s *Server) releaseSoon() {
	if s.freeing.CompareAndSwap(false, true) {
		time.AfterFunc(3*time.Second, func() {
			debug.FreeOSMemory()
			s.freeing.Store(false)
		})
	}
}
