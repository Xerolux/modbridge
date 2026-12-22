package main

import (
	"context"
	"crypto/tls"
	_ "expvar"
	"flag"
	"fmt"
	"log"
	"modbridge/pkg/api"
	"modbridge/pkg/auth"
	"modbridge/pkg/backup"
	"modbridge/pkg/config"
	"modbridge/pkg/database"
	"modbridge/pkg/logger"
	"modbridge/pkg/manager"
	"modbridge/pkg/middleware"
	"modbridge/pkg/proxy"
	"modbridge/pkg/users"
	"net"
	"net/http"
	_ "net/http/pprof"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
)

var (
	// Version holds the current version of the application
	Version = "dev"
	// BuildTime holds the timestamp when the application was built
	BuildTime = "unknown"
)

// ipBanDuration is how long a configured blacklist entry stays banned. The
// entries are seeded once at startup, so they must effectively never expire.
const ipBanDuration = 87600 * time.Hour // 10 years

// newIPAccessControl builds the IP allow/deny filter from the configuration.
// Only enabled lists are applied. It returns nil when neither the whitelist
// nor the blacklist is enabled, and in Home Assistant add-on mode: every
// request there arrives from the Supervisor's ingress proxy, so filtering on
// peer addresses could only lock every user out.
func newIPAccessControl(cfg config.Config) *middleware.IPAccessControl {
	if !cfg.IPWhitelistEnabled && !cfg.IPBlacklistEnabled {
		return nil
	}
	if os.Getenv("MODBRIDGE_HA_INGRESS") == "1" {
		return nil
	}
	ipCfg := middleware.IPAccessConfig{
		EnableCheck: true,
		BanDuration: ipBanDuration,
	}
	if cfg.IPWhitelistEnabled {
		ipCfg.Whitelist = cfg.IPWhitelist
	}
	if cfg.IPBlacklistEnabled {
		ipCfg.Blacklist = cfg.IPBlacklist
	}
	return middleware.NewIPAccessControl(ipCfg)
}

// withIPAccess wraps the router with the IP access filter while keeping
// /api/health reachable: external monitors and container health checks must
// not be locked out by an IP filter. Requests arriving through a trusted
// reverse proxy (MODBRIDGE_TRUSTED_PROXIES) are judged by the forwarded client
// address instead of the proxy's own address, and loopback peers are never
// filtered so a local administrator can always reach the UI to correct the
// lists. The application keeps seeing the original request.
func withIPAccess(next http.Handler, ctl *middleware.IPAccessControl) http.Handler {
	if ctl == nil {
		return next
	}
	trusted := middleware.TrustedProxiesFromEnv()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/health" {
			next.ServeHTTP(w, r)
			return
		}
		filtered := r
		if middleware.IsTrustedProxy(trusted, r.RemoteAddr) {
			filtered = r.Clone(r.Context())
			filtered.RemoteAddr = net.JoinHostPort(middleware.ClientIPFromRequest(trusted, r), "0")
		} else if isLoopbackPeer(r.RemoteAddr) {
			next.ServeHTTP(w, r)
			return
		}
		// The filter decides on the request carrying the effective address,
		// while the application is served the original request.
		ctl.Middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			next.ServeHTTP(w, r)
		})).ServeHTTP(w, filtered)
	})
}

// isLoopbackPeer reports whether addr (a host:port address) is loopback.
func isLoopbackPeer(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// applyGlobalConnectionLimit wires cfg.MaxConnections into the proxy
// package's process-wide connection limiter. MODBRIDGE_MAX_CONNECTIONS wins
// over config.json, mirroring the other environment overrides. A value of 0
// or less keeps the built-in default.
func applyGlobalConnectionLimit(cfg config.Config) {
	max := int64(cfg.MaxConnections)
	if env := os.Getenv("MODBRIDGE_MAX_CONNECTIONS"); env != "" {
		if n, err := strconv.ParseInt(env, 10, 64); err == nil && n > 0 {
			max = n
		} else {
			log.Printf("Warning: ignoring invalid MODBRIDGE_MAX_CONNECTIONS %q", env)
		}
	}
	if max <= 0 {
		return
	}
	proxy.SetGlobalMaxConnections(max)
}

// bootstrapUsers ensures a usable admin account exists in multi-user mode.
//   - Fresh install (no users, no prior AdminPassHash): creates an admin with a
//     cryptographically random one-time password and forces a password change.
//   - Migration (no users, but a prior single-user AdminPassHash): creates the
//     admin from the EXISTING bcrypt hash so the operator's old password stays
//     valid; MustChangePassword mirrors the prior ForcePasswordChange flag.
//   - Already populated: no-op.
//
// Safe to call when multi-user is disabled (it still seeds the store if a DB is
// present so the operator can switch to multi-user later without losing state).
func bootstrapUsers(userMgr *users.Manager, cfg config.Config, l *logger.Logger) {
	if userMgr == nil {
		return
	}
	existing, err := userMgr.GetAllUsers()
	if err != nil {
		l.Error("SYSTEM", fmt.Sprintf("bootstrap: cannot read users: %v", err))
		return
	}
	if len(existing) > 0 {
		return // already populated
	}

	if strings.TrimSpace(cfg.AdminPassHash) == "" {
		password, err := auth.GenerateSecurePassword()
		if err != nil {
			l.Error("SYSTEM", fmt.Sprintf("bootstrap: failed to generate initial password: %v", err))
			return
		}
		if _, err := userMgr.EnsureDefaultAdmin("admin", password, "system"); err != nil {
			l.Error("SYSTEM", fmt.Sprintf("bootstrap: failed to create default admin: %v", err))
			return
		}
		log.Printf("SYSTEM: Initial admin password: %s (username: admin; change required on first login)", password)
		return
	}

	// Migration: reuse the existing single-user password hash so the operator
	// does not have to reconfigure their password.
	if _, err := userMgr.EnsureDefaultAdminFromHash("admin", cfg.AdminPassHash, "system"); err != nil {
		l.Error("SYSTEM", fmt.Sprintf("bootstrap: migration failed: %v", err))
		return
	}
	if cfg.ForcePasswordChange {
		// Carry over the prior "must change" requirement.
		if err := userMgr.SetMustChangePasswordByUsername("admin", true); err != nil {
			l.Error("SYSTEM", fmt.Sprintf("bootstrap: could not set MustChangePassword: %v", err))
		}
	}
	l.Info("SYSTEM", "Existing admin password migrated (username: admin).")
	log.Println("SYSTEM: Existing admin password migrated (username: admin).")
}

func main() {
	resetPasswordUser := flag.String("reset-password", "", "generate a new one-time password for the named local user, then exit")
	enableAccountRecovery := flag.Bool("enable-account-recovery", false, "enable a 15-minute WebUI recovery for the local admin, then exit")
	recoveryUser := flag.String("recovery-user", "", "admin username to recover when more than one administrator exists")
	showVersion := flag.Bool("version", false, "print version and build time, then exit")
	flag.Parse()

	if *showVersion {
		fmt.Println(Version)
		return
	}

	// 1. Database
	db, err := database.NewDB(config.DatabasePath())
	if err != nil {
		log.Printf("Warning: Failed to init database: %v. Database features will be disabled.", err)
		db = nil
	} else {
		defer db.Close()
		log.Println("Database initialized successfully")

		// Periodically purge old connection-history rows so the database
		// cannot grow unbounded (a busy proxy can generate millions of
		// rows in a few months). Keep 7 days, run every 6 hours.
		go func() {
			const retention = 7 * 24 * time.Hour
			db.CleanOldHistory(retention) // immediate clean on startup
			ticker := time.NewTicker(6 * time.Hour)
			defer ticker.Stop()
			for range ticker.C {
				db.CleanOldHistory(retention)
			}
		}()
	}

	if strings.TrimSpace(*resetPasswordUser) != "" {
		if db == nil {
			log.Fatal("Password reset requires an available database")
		}
		userMgr := users.NewManager(db)
		allUsers, err := userMgr.GetAllUsers()
		if err != nil {
			log.Fatalf("Password reset failed: %v", err)
		}
		var target *database.User
		for _, user := range allUsers {
			if strings.EqualFold(user.Username, strings.TrimSpace(*resetPasswordUser)) {
				target = user
				break
			}
		}
		if target == nil {
			log.Fatalf("Password reset failed: user %q not found", strings.TrimSpace(*resetPasswordUser))
		}
		password, err := auth.GenerateSecurePassword()
		if err != nil {
			log.Fatalf("Password reset failed: %v", err)
		}
		if err := userMgr.AdminResetPassword(target.ID, password, true); err != nil {
			log.Fatalf("Password reset failed: %v", err)
		}
		log.Printf("One-time password for %s: %s", target.Username, password)
		return
	}

	if *enableAccountRecovery {
		if db == nil {
			log.Fatal("Account recovery requires an available database")
		}
		userMgr := users.NewManager(db)
		allUsers, err := userMgr.GetAllUsers()
		if err != nil {
			log.Fatalf("Account recovery failed: %v", err)
		}
		var admins []*database.User
		requested := strings.TrimSpace(*recoveryUser)
		for _, user := range allUsers {
			if user.Role != "admin" {
				continue
			}
			if requested == "" || strings.EqualFold(user.Username, requested) {
				admins = append(admins, user)
			}
		}
		if len(admins) != 1 {
			var names []string
			for _, user := range allUsers {
				if user.Role == "admin" {
					names = append(names, user.Username)
				}
			}
			if requested != "" {
				log.Fatalf("Account recovery failed: administrator %q not found (available: %s)", requested, strings.Join(names, ", "))
			}
			log.Fatalf("More than one administrator exists. Repeat with --recovery-user <name> (available: %s)", strings.Join(names, ", "))
		}
		token, err := auth.GenerateRecoveryToken()
		if err != nil {
			log.Fatalf("Account recovery failed: %v", err)
		}
		if err := userMgr.CreateAccountRecovery(admins[0].ID, token, time.Now().Add(15*time.Minute)); err != nil {
			log.Fatalf("Account recovery failed: %v", err)
		}
		log.Printf("WebUI account recovery enabled for 15 minutes. Recovery code: %s", token)
		log.Println("Start ModBridge normally, open the login page, and select 'Forgot login details?'.")
		return
	}

	// 2. Config
	cfgMgr := config.NewManager(config.ConfigPath())
	if err := cfgMgr.Load(); err != nil {
		log.Printf("Starting with empty config: %v", err)
	}
	// Report a config that does not validate rather than running on values
	// nothing checked. This is deliberately not fatal: an install with one bad
	// field should still come up so the operator can fix it in the UI.
	if err := cfgMgr.Validate(); err != nil {
		log.Printf("Warning: configuration has validation errors: %v", err)
	}

	// NOTE: The legacy single-user password bootstrap (random password written
	// to AdminPassHash) has been removed. In the new default multi-user mode the
	// admin account is seeded in the user store by bootstrapUsers() below. The
	// single-user fallback path in handleLogin still honours AdminPassHash if a
	// pre-existing config.json carries one.

	// 3. Logger
	l, err := logger.NewLogger(config.LogDir(), 1000)
	if err != nil {
		log.Fatalf("Failed to init logger: %v", err)
	}
	defer l.Close()

	logCfg := cfgMgr.Get()
	l.SetRotation(logger.RotationConfig{
		MaxSizeMB:  logCfg.LogMaxSize,
		MaxFiles:   logCfg.LogMaxFiles,
		MaxAgeDays: logCfg.LogMaxAgeDays,
	})
	// LOG_LEVEL wins over config.json, so an operator can raise verbosity
	// without editing the file.
	level := logCfg.LogLevel
	if env := strings.ToUpper(strings.TrimSpace(os.Getenv("LOG_LEVEL"))); env != "" {
		level = env
	}
	if level != "" {
		// An unrecognised level would otherwise be treated as ERROR and
		// silently swallow INFO and WARN.
		switch logger.LogLevel(strings.ToUpper(level)) {
		case logger.DEBUG, logger.INFO, logger.WARN, logger.ERROR:
			l.SetLogLevel(logger.LogLevel(strings.ToUpper(level)))
		default:
			log.Printf("Warning: unknown log level %q, keeping INFO", level)
		}
	}

	// 4. Manager
	mgr := manager.NewManager(cfgMgr, l, db)
	mgr.Initialize()

	// Restart-applied settings: the UI tells users these need a restart, so
	// they are read once here. Log which of them are active.
	applyGlobalConnectionLimit(logCfg)
	l.Info("SYSTEM", fmt.Sprintf("Global connection limit: %d", proxy.GetGlobalMaxConnections()))

	// 4. Auth
	authenticator := auth.NewAuthenticator()
	authCtx, authCancel := context.WithCancel(context.Background())
	defer authCancel()
	go authenticator.CleanupExpiredSessions(authCtx)

	// 5. API Server
	apiServer := api.NewServer(cfgMgr, mgr, authenticator, l, db, Version, BuildTime)

	// 6. Auto-deactivate expired users periodically + bootstrap multi-user store
	if db != nil {
		userMgr := users.NewManager(db)

		// Bootstrap the initial admin account. Multi-user is the default mode:
		//   - Fresh install -> random one-time password (change forced)
		//   - Migration from single-user -> existing password hash reused
		//   - Already populated -> no-op
		bootstrapUsers(userMgr, cfgMgr.Get(), l)

		go func() {
			ticker := time.NewTicker(1 * time.Hour)
			defer ticker.Stop()
			for {
				select {
				case <-authCtx.Done():
					return
				case <-ticker.C:
					count, err := userMgr.DeactivateExpiredUsers()
					if err != nil {
						l.Error("SYSTEM", fmt.Sprintf("Failed to deactivate expired users: %v", err))
					} else if count > 0 {
						l.Info("SYSTEM", fmt.Sprintf("Auto-deactivated %d expired user(s)", count))
					}
				}
			}
		}()
	}

	// 6. Router
	mux := http.NewServeMux()

	// API Routes
	apiServer.Routes(mux)

	// Web Routes (only if not headless build)
	if handler := getWebHandler(); handler != nil {
		mux.Handle("/", handler)
	}

	// Start server
	addr := cfgMgr.Get().WebPort
	if addr == "" {
		addr = ":8080"
	}
	// Override with environment variable if set
	if envPort := os.Getenv("WEB_PORT"); envPort != "" {
		addr = envPort
	}

	handler := http.Handler(mux)
	// ip_access_whitelist_enabled / ip_access_blacklist_enabled from
	// config.json only take effect when the filter is actually wired into the
	// chain. /api/health stays reachable for monitors either way.
	startCfg := cfgMgr.Get()
	haIngress := os.Getenv("MODBRIDGE_HA_INGRESS") == "1"
	ipCtl := newIPAccessControl(startCfg)
	handler = withIPAccess(handler, ipCtl)
	if ipCtl != nil {
		if startCfg.IPWhitelistEnabled {
			l.Info("SYSTEM", fmt.Sprintf("IP whitelist active: %d entr(ies) allowed, all others denied (restart-applied)", len(startCfg.IPWhitelist)))
		}
		if startCfg.IPBlacklistEnabled {
			l.Info("SYSTEM", fmt.Sprintf("IP blacklist active: %d entr(ies) denied (restart-applied)", len(startCfg.IPBlacklist)))
		}
	} else if haIngress && (startCfg.IPWhitelistEnabled || startCfg.IPBlacklistEnabled) {
		l.Info("SYSTEM", "IP whitelist/blacklist not applied: Home Assistant ingress proxies every request, access is governed by the add-on panel")
	}
	if haIngress {
		handler = middleware.RequireHAIngress(handler)
	}

	server := &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 30 * time.Second,
		ReadTimeout:       60 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    1 << 20, // 1 MiB
	}

	// Apply TLS configuration when enabled.
	tlsEnabled := cfgMgr.Get().TLSEnabled && !haIngress
	tlsCertFile := cfgMgr.Get().TLSCertFile
	tlsKeyFile := cfgMgr.Get().TLSKeyFile
	if tlsEnabled {
		server.TLSConfig = &tls.Config{
			MinVersion: tls.VersionTLS12,
			// ECDHE only — the static RSA suites offer no forward secrecy.
			CipherSuites: []uint16{
				tls.TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384,
				tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256,
				tls.TLS_ECDHE_ECDSA_WITH_CHACHA20_POLY1305,
				tls.TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384,
				tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256,
				tls.TLS_ECDHE_RSA_WITH_CHACHA20_POLY1305,
			},
		}
	}

	if startCfg.BackupEnabled {
		backup.StartScheduler(authCtx, backup.Options{
			Dir:            startCfg.BackupPath,
			Interval:       backup.ParseInterval(startCfg.BackupInterval),
			RetentionCount: startCfg.BackupRetention,
			ConfigPath:     config.ConfigPath(),
			DatabasePath:   config.DatabasePath(),
			BackupConfig:   startCfg.BackupConfig,
			BackupDatabase: startCfg.BackupDatabase,
			OnLog: func(level, msg string) {
				switch level {
				case "ERROR":
					l.Error("SYSTEM", msg)
				case "WARN":
					l.Warn("SYSTEM", msg)
				default:
					l.Info("SYSTEM", msg)
				}
			},
		})
		l.Info("SYSTEM", fmt.Sprintf("Automated backups enabled (interval=%s, dir=%s)", startCfg.BackupInterval, startCfg.BackupPath))
	}

	var metricsServer *http.Server
	if startCfg.MetricsEnabled && startCfg.MetricsPort != "" && startCfg.MetricsPort != addr {
		metricsMux := http.NewServeMux()
		metricsMux.HandleFunc("/metrics", apiServer.HandleMetrics)
		metricsMux.HandleFunc("/api/metrics", apiServer.HandleMetrics)
		metricsServer = &http.Server{
			Addr:              startCfg.MetricsPort,
			Handler:           metricsMux,
			ReadHeaderTimeout: 10 * time.Second,
			ReadTimeout:       30 * time.Second,
			WriteTimeout:      30 * time.Second,
			IdleTimeout:       60 * time.Second,
		}
		go func() {
			l.Info("SYSTEM", "Starting dedicated metrics endpoint on "+startCfg.MetricsPort)
			if err := metricsServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
				l.Error("SYSTEM", fmt.Sprintf("Metrics server error: %v", err))
			}
		}()
	}

	l.Info("SYSTEM", "Starting Modbus Manager on "+addr)
	log.Printf("Listening on %s", addr)

	// Run server in goroutine
	go func() {
		var err error
		if tlsEnabled {
			err = server.ListenAndServeTLS(tlsCertFile, tlsKeyFile)
		} else {
			err = server.ListenAndServe()
		}
		if err != nil && err != http.ErrServerClosed {
			log.Fatalf("Server error: %v", err)
		}
	}()

	// Graceful shutdown — wait for either OS signal or API restart request.
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	select {
	case <-quit:
	case <-apiServer.RestartSignal():
	}

	l.Info("SYSTEM", "Shutting down server...")
	log.Println("Shutting down server...")

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Shutdown the HTTP server first so no new request can reach the proxies
	// or the audit buffer while they are being torn down.
	if err := server.Shutdown(ctx); err != nil {
		log.Printf("Server forced to shutdown: %v", err)
		if closeErr := server.Close(); closeErr != nil {
			log.Printf("Server close error: %v", closeErr)
		}
	}
	if metricsServer != nil {
		if err := metricsServer.Shutdown(ctx); err != nil {
			_ = metricsServer.Close()
		}
	}

	// Stop all proxies
	mgr.Shutdown()

	// Stop API background goroutines and flush the audit buffer
	apiServer.Stop()

	l.Info("SYSTEM", "Server stopped")
	log.Println("Server stopped")
}
