package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"modbridge/pkg/config"
	"modbridge/pkg/proxy"
)

// TestApplyGlobalConnectionLimit verifies that cfg.MaxConnections and the
// MODBRIDGE_MAX_CONNECTIONS override are actually wired into the proxy
// package's process-wide limiter (they were silently ignored before).
func TestApplyGlobalConnectionLimit(t *testing.T) {
	orig := proxy.GetGlobalMaxConnections()
	defer proxy.SetGlobalMaxConnections(orig)

	t.Run("config value applied", func(t *testing.T) {
		t.Setenv("MODBRIDGE_MAX_CONNECTIONS", "")
		applyGlobalConnectionLimit(config.Config{MaxConnections: 1234})
		if got := proxy.GetGlobalMaxConnections(); got != 1234 {
			t.Fatalf("global limit = %d, want 1234 from config", got)
		}
	})

	t.Run("environment wins over config", func(t *testing.T) {
		t.Setenv("MODBRIDGE_MAX_CONNECTIONS", "5000")
		applyGlobalConnectionLimit(config.Config{MaxConnections: 1234})
		if got := proxy.GetGlobalMaxConnections(); got != 5000 {
			t.Fatalf("global limit = %d, want 5000 from MODBRIDGE_MAX_CONNECTIONS", got)
		}
	})

	t.Run("invalid environment ignored", func(t *testing.T) {
		t.Setenv("MODBRIDGE_MAX_CONNECTIONS", "not-a-number")
		applyGlobalConnectionLimit(config.Config{MaxConnections: 1234})
		if got := proxy.GetGlobalMaxConnections(); got != 1234 {
			t.Fatalf("global limit = %d, want the config value 1234", got)
		}
	})

	t.Run("non-positive keeps previous limit", func(t *testing.T) {
		t.Setenv("MODBRIDGE_MAX_CONNECTIONS", "")
		proxy.SetGlobalMaxConnections(orig) // re-baseline: earlier subtests mutated the global
		applyGlobalConnectionLimit(config.Config{MaxConnections: 0})
		if got := proxy.GetGlobalMaxConnections(); got != orig {
			t.Fatalf("global limit = %d, want the untouched default %d", got, orig)
		}
	})
}

// TestWithIPAccessKeepsHealthReachable verifies that an enabled whitelist
// blocks other addresses while /api/health stays reachable for monitors.
func TestWithIPAccessKeepsHealthReachable(t *testing.T) {
	cfg := config.Config{
		IPWhitelistEnabled: true,
		IPWhitelist:        []string{"203.0.113.0/24"},
	}
	ctl := newIPAccessControl(cfg)
	if ctl == nil {
		t.Fatal("expected an IP access controller for an enabled whitelist")
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/api/health", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("/api/login", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	handler := withIPAccess(mux, ctl)

	do := func(path, peer string) int {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.RemoteAddr = peer
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		return w.Code
	}

	if code := do("/api/login", "203.0.113.5:1000"); code != http.StatusOK {
		t.Fatalf("whitelisted peer on /api/login: status %d, want 200", code)
	}
	if code := do("/api/login", "192.0.2.9:1000"); code != http.StatusForbidden {
		t.Fatalf("outside peer on /api/login: status %d, want 403", code)
	}
	if code := do("/api/health", "192.0.2.9:1000"); code != http.StatusOK {
		t.Fatalf("blocked peer on /api/health: status %d, want 200 (health checks must survive an active IP filter)", code)
	}
}

func TestWithIPAccessBlacklistBlocks(t *testing.T) {
	cfg := config.Config{
		IPBlacklistEnabled: true,
		IPBlacklist:        []string{"192.0.2.9"},
	}
	ctl := newIPAccessControl(cfg)
	if ctl == nil {
		t.Fatal("expected an IP access controller for an enabled blacklist")
	}

	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	handler := withIPAccess(next, ctl)

	do := func(peer string) int {
		req := httptest.NewRequest(http.MethodGet, "/api/status", nil)
		req.RemoteAddr = peer
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		return w.Code
	}

	if code := do("192.0.2.9:1000"); code != http.StatusForbidden {
		t.Fatalf("blacklisted peer: status %d, want 403", code)
	}
	if code := do("192.0.2.10:1000"); code != http.StatusOK {
		t.Fatalf("unlisted peer: status %d, want 200", code)
	}
}

func TestNewIPAccessControlNilWhenDisabled(t *testing.T) {
	if ctl := newIPAccessControl(config.Config{}); ctl != nil {
		t.Fatal("expected no IP access controller when whitelist and blacklist are disabled")
	}
}

func TestWithIPAccessIgnoresDisabledLists(t *testing.T) {
	cfg := config.Config{
		IPWhitelistEnabled: false,
		IPWhitelist:        []string{"203.0.113.0/24"},
		IPBlacklistEnabled: true,
		IPBlacklist:        []string{"192.0.2.9"},
	}
	ctl := newIPAccessControl(cfg)
	if ctl == nil {
		t.Fatal("expected an IP access controller for an enabled blacklist")
	}

	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	handler := withIPAccess(next, ctl)

	do := func(peer string) int {
		req := httptest.NewRequest(http.MethodGet, "/api/status", nil)
		req.RemoteAddr = peer
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		return w.Code
	}

	if code := do("198.51.100.7:1000"); code != http.StatusOK {
		t.Fatalf("peer outside the disabled whitelist: status %d, want 200 (a disabled list must not be enforced)", code)
	}
	if code := do("192.0.2.9:1000"); code != http.StatusForbidden {
		t.Fatalf("blacklisted peer: status %d, want 403", code)
	}
}

// A local administrator must always be able to reach the UI to correct the
// lists, so loopback peers are never rejected by an enabled whitelist.
func TestWithIPAccessAllowsLoopback(t *testing.T) {
	cfg := config.Config{
		IPWhitelistEnabled: true,
		IPWhitelist:        []string{"203.0.113.0/24"},
	}
	handler := withIPAccess(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) }), newIPAccessControl(cfg))

	for _, peer := range []string{"127.0.0.1:1000", "[::1]:1000"} {
		req := httptest.NewRequest(http.MethodGet, "/api/status", nil)
		req.RemoteAddr = peer
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("loopback peer %s: status %d, want 200", peer, w.Code)
		}
	}
}

// Behind a trusted reverse proxy every request shares the proxy's address, so
// the forwarded client address decides, not the proxy itself.
func TestWithIPAccessFiltersForwardedClientBehindTrustedProxy(t *testing.T) {
	t.Setenv("MODBRIDGE_TRUSTED_PROXIES", "10.0.0.1")
	cfg := config.Config{
		IPWhitelistEnabled: true,
		IPWhitelist:        []string{"192.168.1.0/24"},
	}
	handler := withIPAccess(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) }), newIPAccessControl(cfg))

	do := func(forwardedFor string) int {
		req := httptest.NewRequest(http.MethodGet, "/api/status", nil)
		req.RemoteAddr = "10.0.0.1:5000"
		req.Header.Set("X-Forwarded-For", forwardedFor)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		return w.Code
	}

	if code := do("192.168.1.5"); code != http.StatusOK {
		t.Fatalf("whitelisted client behind trusted proxy: status %d, want 200", code)
	}
	if code := do("203.0.113.9"); code != http.StatusForbidden {
		t.Fatalf("client outside the whitelist behind trusted proxy: status %d, want 403", code)
	}
}

// In add-on mode every request arrives from the Supervisor's ingress proxy;
// filtering on peer addresses could only lock every user out.
func TestNewIPAccessControlSkippedInHAMode(t *testing.T) {
	t.Setenv("MODBRIDGE_HA_INGRESS", "1")
	cfg := config.Config{IPWhitelistEnabled: true, IPWhitelist: []string{"10.0.0.0/8"}}
	if ctl := newIPAccessControl(cfg); ctl != nil {
		t.Fatal("expected no IP access controller in Home Assistant add-on mode")
	}
}

// TestIPAccessControlBanDurationCoversConfig ensures the configured blacklist
// survives longer than the ban window (a zero BanDuration would immediately
// unban every seeded entry).
func TestIPAccessControlBanDurationCoversConfig(t *testing.T) {
	cfg := config.Config{IPBlacklistEnabled: true, IPBlacklist: []string{"192.0.2.9"}}
	ctl := newIPAccessControl(cfg)
	if ctl == nil {
		t.Fatal("expected controller")
	}
	for i := 0; i < 3; i++ {
		if ctl.Check("192.0.2.9") {
			t.Fatal("blacklisted IP allowed")
		}
	}
}
