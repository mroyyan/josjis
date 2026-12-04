package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strings"
	"syscall"
	"time"

	"josjis/internal/agentclient"
	"josjis/internal/netpolicy"
	"josjis/internal/remote"
	"josjis/internal/secretbox"
	"josjis/internal/session"
	"josjis/internal/store"
	"josjis/internal/tlsreload"
	"josjis/internal/version"
	"josjis/internal/web"
)

type listFlag []string

func (l *listFlag) String() string     { return strings.Join(*l, ",") }
func (l *listFlag) Set(v string) error { *l = append(*l, v); return nil }

func runPanel(args []string) error {
	fs := flag.NewFlagSet("panel", flag.ContinueOnError)
	listen := fs.String("listen", "127.0.0.1:8888", "address to listen on (loopback or private network only)")
	data := fs.String("data", "/var/lib/josjis", "data directory")
	sock := fs.String("agent-socket", "/run/josjis/agent.sock", "agent socket")
	certFile := fs.String("tls-cert", "", "TLS certificate (enables HTTPS); read again when the file changes, so a renewal needs no restart")
	keyFile := fs.String("tls-key", "", "TLS key")
	allowPublic := fs.Bool("allow-public", false, "DANGEROUS: allow listening on a public IP address; refused unless HTTPS is in effect (--tls-cert and --tls-key, or an https --public-origin)")
	backupAt := fs.String("backup-daily", "", "make encrypted backups every day at this local time (HH:MM); off by default")
	allowRoot := fs.Bool("allow-root", false, "DANGEROUS: allow running as root")
	var extra listFlag
	fs.Var(&extra, "allow-host", "additional Host header value to accept, for example panel.example.com:8888 (repeatable)")
	proxyHops := fs.Int("trusted-proxy-hops", 1, "reverse proxies in front of the panel (1 to 10); the address of a visitor to /hooks and /status is that many entries from the right of X-Forwarded-For (1 = the last, a CDN plus a local proxy = 2)")
	var trustedProxy listFlag
	fs.Var(&trustedProxy, "trusted-proxy", "address or CIDR range of a reverse proxy whose X-Forwarded-For is believed, besides loopback (repeatable); a request from any other address is limited and logged by its own address and its proxy headers are ignored")
	var onlyFrom listFlag
	fs.Var(&onlyFrom, "only-from", "address or CIDR range that may connect, besides loopback (repeatable); every other peer is closed at once. Used with a private network so that only the tunnel's range reaches the panel")
	artifactMB := fs.Int("artifact-max-mb", 256, "largest build (.tar.gz) a CI artifact key may upload, in MiB (1 to 2048)")
	publicOrigin := fs.String("public-origin", "", "address people open the panel at, for example https://panel.example.com; passkeys are bound to it (default: the Host of the request)")
	if err := fs.Parse(args); err != nil {
		return usageError(err.Error())
	}

	if *artifactMB < 1 || *artifactMB > 2048 {
		return usageError("--artifact-max-mb must be between 1 and 2048")
	}
	if os.Geteuid() == 0 && !*allowRoot {
		return errors.New("refusing to run the panel as root; run it as an unprivileged user (see deploy/systemd)")
	}
	if err := netpolicy.CheckBind(*listen, *allowPublic); err != nil {
		return fmt.Errorf("%w: the panel is only for loopback or private networks such as WireGuard or Tailscale", err)
	}
	if (*certFile == "") != (*keyFile == "") {
		return usageError("--tls-cert and --tls-key must be given together")
	}
	useTLS := *certFile != ""

	log := slog.New(slog.NewTextHandler(os.Stderr, nil))

	key, err := secretbox.LoadOrCreateKey(filepath.Join(*data, "master.key"))
	if err != nil {
		return err
	}
	box, err := secretbox.New(key)
	if err != nil {
		return err
	}
	defer box.Zero()
	dbPath := filepath.Join(*data, "panel.db")
	db, err := store.Open(dbPath)
	if errors.Is(err, store.ErrNewer) {
		// A rollback to an older program: use the copy taken before the update.
		if ok, rerr := store.RestoreSnapshot(dbPath); rerr == nil && ok {
			log.Warn("database restored from the copy taken before the update; the newer one is kept as panel.db.newer")
			db, err = store.Open(dbPath)
		}
	}
	if err != nil {
		return err
	}
	defer db.Close()

	if n, err := db.AuditVerify(context.Background()); err != nil {
		return fmt.Errorf("the audit log failed verification and the panel will not start: %w", err)
	} else {
		log.Info("audit log verified", "entries", n)
	}
	if n, _ := db.CountUsers(context.Background()); n == 0 {
		log.Warn("no accounts exist yet; run: josjis init-admin")
	}

	_, port, _ := net.SplitHostPort(*listen)
	hosts := []string{*listen}
	if netpolicy.IsLoopback(*listen) {
		hosts = append(hosts, "localhost:"+port)
	}
	hosts = append(hosts, extra...)
	hops, err := web.ParseTrustedProxyHops(*proxyHops)
	if err != nil {
		return usageError(err.Error())
	}
	proxies, err := web.ParseTrustedProxies(trustedProxy)
	if err != nil {
		return usageError(err.Error())
	}
	allowedFrom, err := parseOnlyFrom(onlyFrom)
	if err != nil {
		return usageError(err.Error())
	}
	origin := ""
	if *publicOrigin != "" {
		o, err := web.ParsePublicOrigin(*publicOrigin)
		if err != nil {
			return usageError(err.Error())
		}
		origin = o
		if u, perr := url.Parse(o); perr == nil {
			hosts = append(hosts, u.Host) // the panel must answer to the host it is bound to
		}
	}

	// An https public origin means a reverse proxy ends TLS for the browser: the session cookie must then
	// be Secure with the __Host- prefix and the panel must send HSTS, even though it listens on plain http.
	secure := cookieSecure(useTLS, origin)
	// A public address without HTTPS would send passwords over the internet in clear text and set
	// cookies that are not Secure: --allow-public does not excuse that.
	if err := netpolicy.CheckPublicTLS(*listen, secure); err != nil {
		return err
	}

	rm, err := remote.New(db, *data)
	if err != nil {
		return fmt.Errorf("remote identity: %w", err)
	}
	srv := web.New(web.Config{
		DB: db, Box: box, Sessions: session.NewManager(db), Agent: agentclient.New(*sock),
		Log: log, AllowedHosts: hosts, CookieSecure: secure, PublicOrigin: origin, TrustedProxyHops: hops, TrustedProxies: proxies, Version: version.Current(), Remote: rm,
		DataDir: *data, ArtifactMaxBytes: int64(*artifactMB) << 20,
	})
	// Hashing the dummy password at start-up used 19 MiB, which the Go runtime
	// would otherwise keep for minutes. Give it back right away.
	debug.FreeOSMemory()
	hs := srv.HTTPServer(*listen)
	if useTLS {
		// The pair is read again when its files change (a renewal), checked at most once a minute.
		rl, err := tlsreload.New(*certFile, *keyFile, func(msg string, err error) { log.Warn(msg, "err", err) })
		if err != nil {
			return fmt.Errorf("TLS certificate: %w", err)
		}
		hs.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: rl.GetCertificate}
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	go func() {
		t := time.NewTicker(10 * time.Minute)
		defer t.Stop()
		sm := session.NewManager(db)
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				_, _ = sm.Cleanup(context.Background())
				// A sign-in needs about 19 MiB for its password hash; return it when idle.
				debug.FreeOSMemory()
			}
		}
	}()

	go srv.Monitor(ctx)
	// Scheduled malware scans of sites, set on each site's Protection page.
	go srv.ScanScheduler(ctx)
	go srv.SyncScheduler(ctx)
	// Removes per-branch previews that are past their time (set up on the Deployments tab).
	go srv.PreviewScheduler(ctx)
	go srv.ReplicationWatch(ctx)
	// Optional, per service and off by default: restart a managed service that stopped (Server page).
	go srv.AutoHeal(ctx)
	// Frees the shared Redis when a Lua script blocks it (silent unless Redis is installed and locked down).
	go srv.RedisWatchdog(ctx)
	// Uptime monitors and their results, set on the Uptime page.
	go srv.UptimeScheduler(ctx)
	// One sample of the server's health a minute, for the Monitoring page and its alerts.
	go srv.Sample(ctx)

	// The daily backup comes from the Backups page; the flag only sets the default time
	// until something is saved there.
	defHH, defMM, defOn := 3, 0, false
	if *backupAt != "" {
		hh, mm, err := parseClock(*backupAt)
		if err != nil {
			return usageError("--backup-daily: " + err.Error())
		}
		defHH, defMM, defOn = hh, mm, true
	}
	go dailyBackups(ctx, agentclient.New(*sock), log, srv.Notify, func() backupPlan {
		if sc, ok := srv.LoadBackupSchedule(ctx); ok {
			if hh, mm, err := parseClock(sc.Time); err == nil {
				return backupPlan{enabled: sc.Enabled, hh: hh, mm: mm}
			}
		}
		return backupPlan{enabled: defOn, hh: defHH, mm: defMM}
	})

	errc := make(chan error, 1)
	go func() {
		ln, err := net.Listen("tcp", *listen)
		if err != nil {
			errc <- err
			return
		}
		// At most 256 connections at once and 16 from one address (loopback and trusted proxies
		// are exempt from the second), so idle or slow ones cannot use up the descriptors.
		ln = onlyFromListener(ln, allowedFrom)
		ln = web.LimitListener(ln, web.MaxConns, web.MaxConnsPerAddr, proxies)
		log.Info("panel listening", "addr", *listen, "tls", useTLS)
		if useTLS {
			errc <- hs.ServeTLS(ln, "", "")
		} else {
			errc <- hs.Serve(ln)
		}
	}()
	select {
	case err := <-errc:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	case <-ctx.Done():
		sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return hs.Shutdown(sctx)
	}
	return nil
}

// cookieSecure reports whether visitors reach the panel over https: it serves TLS itself, or the public
// origin it is told is https (a proxy in front ends TLS). Plain http on localhost keeps working without.
func cookieSecure(useTLS bool, origin string) bool {
	return useTLS || strings.HasPrefix(origin, "https://")
}
