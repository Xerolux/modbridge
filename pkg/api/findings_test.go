package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"modbridge/pkg/auth"
	"modbridge/pkg/config"
	"modbridge/pkg/database"
	"modbridge/pkg/logger"
	"modbridge/pkg/manager"
)

// newFindingsServer builds a Server whose config manager points at a temp
// file, so tests that persist proxy state never touch the shared
// pkg/api/test.json. withAudit additionally backs the server with a temp
// SQLite DB so the auditor is available. Returns the server, its config
// manager and a valid admin session token.
func newFindingsServer(t *testing.T, withAudit bool) (*Server, *config.Manager, string) {
	t.Helper()
	log := logger.NewNullLogger(500)
	cfgMgr := config.NewManager(filepath.Join(t.TempDir(), "config.json"))

	var db *database.DB
	if withAudit {
		n := atomic.AddInt64(&dbCounter, 1)
		var err error
		db, err = database.NewDB(filepath.Join(t.TempDir(), fmt.Sprintf("findings-%d.db", n)))
		if err != nil {
			t.Fatalf("database: %v", err)
		}
		t.Cleanup(func() { db.Close() })
	}

	mgr := manager.NewManager(cfgMgr, log, db)
	authenticator := auth.NewAuthenticator()
	server := NewServer(cfgMgr, mgr, authenticator, log, db, "test", "unknown")
	if withAudit {
		t.Cleanup(func() { server.Stop() })
	}

	token, err := authenticator.CreateSession("1", "admin", "admin", 24*time.Hour, false)
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	return server, cfgMgr, token
}

// mustTrustedNets parses CIDRs into trusted proxy networks for tests.
func mustTrustedNets(t *testing.T, cidrs ...string) []*net.IPNet {
	t.Helper()
	var out []*net.IPNet
	for _, c := range cidrs {
		_, n, err := net.ParseCIDR(c)
		if err != nil {
			t.Fatalf("ParseCIDR(%s): %v", c, err)
		}
		out = append(out, n)
	}
	return out
}

// --- Finding 1: calibration must survive the server WriteTimeout ---

// writeDeadlineRecorder records SetWriteDeadline calls, which httptest's
// plain ResponseRecorder does not implement.
type writeDeadlineRecorder struct {
	*httptest.ResponseRecorder
	deadline time.Time
	set      bool
}

func (w *writeDeadlineRecorder) SetWriteDeadline(t time.Time) error {
	w.deadline = t
	w.set = true
	return nil
}

func TestHandleProxyCalibrateExtendsWriteDeadline(t *testing.T) {
	server, _, token := newFindingsServer(t, false)
	pc := config.ProxyConfig{
		ID:                "cal-1",
		Name:              "Cal",
		ListenAddr:        freeTestPort(),
		TargetAddr:        "127.0.0.1:1",
		ConnectionTimeout: 5,
		ReadTimeout:       5,
		MaxRetries:        1,
		MaxReadSize:       100,
	}
	if err := server.mgr.AddProxy(pc, false); err != nil {
		t.Fatalf("AddProxy: %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/proxies/calibrate", strings.NewReader(`{"id":"cal-1"}`))
	req.AddCookie(&http.Cookie{Name: "session_token", Value: token})
	w := &writeDeadlineRecorder{ResponseRecorder: httptest.NewRecorder()}

	server.handleProxyCalibrate(w, req)

	// The run happens synchronously; without the extended deadline the
	// server-wide 60 s WriteTimeout cuts off any run longer than 60 s.
	if !w.set {
		t.Fatal("handler did not extend the write deadline; calibrations longer than the server WriteTimeout would fail with an i/o timeout")
	}
	if until := time.Until(w.deadline); until <= 4*time.Minute {
		t.Fatalf("write deadline only %v away, want about 5 minutes", until)
	}
}

// --- Findings 8/9a: requestMeta client attribution ---

func TestRequestMetaSkipsTrustedProxiesRightToLeft(t *testing.T) {
	orig := auditTrustedProxies
	auditTrustedProxies = mustTrustedNets(t, "10.0.0.0/24")
	defer func() { auditTrustedProxies = orig }()

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "10.0.0.1:5555"
	req.Header.Set("X-Forwarded-For", "203.0.113.10, 10.0.0.5")
	ip, _ := requestMeta(req)
	if ip != "203.0.113.10" {
		t.Fatalf("ip = %q, want the first untrusted XFF entry 203.0.113.10", ip)
	}

	// A peer that is not a trusted proxy gets no say at all.
	spoof := httptest.NewRequest(http.MethodGet, "/", nil)
	spoof.RemoteAddr = "192.0.2.9:5555"
	spoof.Header.Set("X-Forwarded-For", "6.6.6.6")
	ip, _ = requestMeta(spoof)
	if ip != "192.0.2.9" {
		t.Fatalf("ip = %q, want the untrusted peer 192.0.2.9", ip)
	}
}

func TestRequestMetaHAIngressIdentity(t *testing.T) {
	// Without add-on mode the header must never be trusted.
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "172.30.32.2:4444"
	req.Header.Set("X-Remote-User-Id", "ha-user-1")
	ip, _ := requestMeta(req)
	if ip != "172.30.32.2" {
		t.Fatalf("ip = %q, want the ingress peer address without MODBRIDGE_HA_INGRESS", ip)
	}

	t.Setenv("MODBRIDGE_HA_INGRESS", "1")
	ip, _ = requestMeta(req)
	if ip != "ha-user:ha-user-1" {
		t.Fatalf("ip = %q, want the Supervisor-provided ingress identity", ip)
	}
}

// --- Finding 4: SSE streams ---

func waitForHeartbeat(t *testing.T, body io.Reader) int {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	var acc bytes.Buffer
	buf := make([]byte, 256)
	for time.Now().Before(deadline) {
		n, err := body.Read(buf)
		if n > 0 {
			acc.Write(buf[:n])
			if strings.Contains(acc.String(), "event: heartbeat") {
				return acc.Len()
			}
		}
		if err != nil {
			t.Fatalf("stream closed before any heartbeat: %v", err)
		}
	}
	t.Fatal("no heartbeat within 3 s")
	return 0
}

func TestProxiesStreamClosesWhenSessionInvalidated(t *testing.T) {
	server, _, token := newFindingsServer(t, false)
	server.streamHeartbeatInterval = 25 * time.Millisecond
	server.streamIdleTimeout = 30 * time.Second

	ts := httptest.NewServer(http.HandlerFunc(server.handleProxiesStream))
	defer ts.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL, nil)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	req.AddCookie(&http.Cookie{Name: "session_token", Value: token})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer resp.Body.Close()

	waitForHeartbeat(t, resp.Body) // stream is alive while the session is valid

	// Pull the session out from under the stream (logout, disable, delete or
	// demote all end in an invalidated session).
	server.auth.InvalidateSession(token)

	done := make(chan error, 1)
	go func() {
		_, err := io.ReadAll(resp.Body)
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("stream read: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("stream still open 2 s after session invalidation")
	}
}

func TestLogStreamClosesWhenSessionInvalidated(t *testing.T) {
	server, _, token := newFindingsServer(t, false)
	server.streamHeartbeatInterval = 25 * time.Millisecond
	server.streamIdleTimeout = 30 * time.Second

	ts := httptest.NewServer(http.HandlerFunc(server.handleLogStream))
	defer ts.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL, nil)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	req.AddCookie(&http.Cookie{Name: "session_token", Value: token})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer resp.Body.Close()

	waitForHeartbeat(t, resp.Body)
	server.auth.InvalidateSession(token)

	done := make(chan error, 1)
	go func() {
		_, err := io.ReadAll(resp.Body)
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("stream read: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("stream still open 2 s after session invalidation")
	}
}

func TestStreamsAnnounceConnectionBeforePeriodicHeartbeat(t *testing.T) {
	server, _, token := newFindingsServer(t, false)
	server.streamHeartbeatInterval = time.Hour
	for name, handler := range map[string]http.HandlerFunc{
		"logs": server.handleLogStream, "proxies": server.handleProxiesStream,
	} {
		t.Run(name, func(t *testing.T) {
			ts := httptest.NewServer(handler)
			defer ts.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL, nil)
			if err != nil {
				t.Fatal(err)
			}
			req.AddCookie(&http.Cookie{Name: "session_token", Value: token})
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			waitForHeartbeat(t, resp.Body)
		})
	}
}

func TestProxiesStreamIdleTimeoutEndsConnection(t *testing.T) {
	server, _, token := newFindingsServer(t, false)
	server.streamHeartbeatInterval = 25 * time.Millisecond
	server.streamIdleTimeout = 200 * time.Millisecond

	ts := httptest.NewServer(http.HandlerFunc(server.handleProxiesStream))
	defer ts.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL, nil)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	req.AddCookie(&http.Cookie{Name: "session_token", Value: token})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer resp.Body.Close()

	// The connection must close on its own even though heartbeats keep
	// flowing: heartbeats must not reset the idle timer.
	done := make(chan string, 1)
	go func() {
		b, _ := io.ReadAll(resp.Body)
		done <- string(b)
	}()
	var body string
	select {
	case body = <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("stream did not close within 3 s despite an idle timeout of 200 ms; heartbeats still reset the idle timer")
	}
	if !strings.Contains(body, "event: heartbeat") {
		t.Fatal("expected at least one heartbeat before the idle timeout closed the stream")
	}
}

// --- Finding 5: /api/logs proxy_id filter ---

func TestHandleLogsFiltersByProxyBeforeLimit(t *testing.T) {
	server, _, token := newFindingsServer(t, false)
	for i := 0; i < 150; i++ {
		server.log.Info("px-a", fmt.Sprintf("a-%d", i))
	}
	for i := 0; i < 50; i++ {
		server.log.Info("px-b", fmt.Sprintf("b-%d", i))
	}

	req := httptest.NewRequest(http.MethodGet, "/api/logs?proxy_id=px-a", nil)
	req.AddCookie(&http.Cookie{Name: "session_token", Value: token})
	w := httptest.NewRecorder()
	server.handleLogs(w, req)

	var entries []logger.LogEntry
	if err := json.Unmarshal(w.Body.Bytes(), &entries); err != nil {
		t.Fatalf("decode: %v (%s)", err, w.Body.String())
	}
	if len(entries) != 100 {
		t.Fatalf("got %d entries for px-a, want 100: filtering must happen before the limit is applied", len(entries))
	}
	for _, e := range entries {
		if e.ProxyID != "px-a" {
			t.Fatalf("entry from %s leaked into the filtered result", e.ProxyID)
		}
	}
	if entries[len(entries)-1].Message != "a-149" {
		t.Fatalf("newest entry = %q, want a-149", entries[len(entries)-1].Message)
	}
}

func TestHandleLogsUnfilteredKeepsBehaviour(t *testing.T) {
	server, _, token := newFindingsServer(t, false)
	for i := 0; i < 120; i++ {
		server.log.Info("px-a", fmt.Sprintf("a-%d", i))
	}
	for i := 0; i < 30; i++ {
		server.log.Info("px-b", fmt.Sprintf("b-%d", i))
	}

	req := httptest.NewRequest(http.MethodGet, "/api/logs", nil)
	req.AddCookie(&http.Cookie{Name: "session_token", Value: token})
	w := httptest.NewRecorder()
	server.handleLogs(w, req)

	var entries []logger.LogEntry
	if err := json.Unmarshal(w.Body.Bytes(), &entries); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(entries) != 100 {
		t.Fatalf("got %d entries, want the unchanged default of 100", len(entries))
	}
	sawA, sawB := false, false
	for _, e := range entries {
		switch e.ProxyID {
		case "px-a":
			sawA = true
		case "px-b":
			sawB = true
		}
	}
	if !sawA || !sawB {
		t.Fatal("unfiltered view should still contain mixed proxies")
	}
}

// --- Finding 7: PUT /api/config/system log level validation ---

func validSystemConfig() config.Config {
	return config.Config{
		WebPort:            ":8080",
		Proxies:            []config.ProxyConfig{},
		LogLevel:           "INFO",
		LogMaxSize:         10,
		LogMaxFiles:        5,
		LogMaxAgeDays:      30,
		SessionTimeout:     24,
		MaxConnections:     100,
		CORSAllowedOrigins: []string{"*"},
		CORSAllowedHeaders: []string{"Content-Type"},
		RateLimitEnabled:   true,
		RateLimitRequests:  100,
		RateLimitBurst:     100,
	}
}

func TestHandleSystemConfigPutNormalizesLogLevel(t *testing.T) {
	server, cfgMgr, token := newFindingsServer(t, true)
	body := validSystemConfig()
	body.LogLevel = "warn"
	raw, _ := json.Marshal(body)

	req := httptest.NewRequest(http.MethodPut, "/api/config/system", bytes.NewReader(raw))
	req.AddCookie(&http.Cookie{Name: "session_token", Value: token})
	w := httptest.NewRecorder()
	server.handleSystemConfig(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body: %s)", w.Code, w.Body.String())
	}
	if got := cfgMgr.Get().LogLevel; got != "WARN" {
		t.Fatalf("stored log level = %q, want normalized WARN", got)
	}
	if got := server.log.GetLogLevel(); got != logger.WARN {
		t.Fatalf("logger level = %q, want WARN (a lowercase value used to fall into the default case and silence INFO/WARN)", got)
	}
	if server.log.IsInfoEnabled() {
		t.Fatal("INFO should be suppressed at level WARN")
	}
	if findAuditEntry(t, server, "config.updated", true) == nil {
		t.Fatal("successful system config change not audited")
	}
}

func TestHandleSystemConfigPutRejectsInvalidLogLevel(t *testing.T) {
	server, cfgMgr, token := newFindingsServer(t, true)
	for _, level := range []string{"", "bogus"} {
		body := validSystemConfig()
		body.LogLevel = level
		raw, _ := json.Marshal(body)

		req := httptest.NewRequest(http.MethodPut, "/api/config/system", bytes.NewReader(raw))
		req.AddCookie(&http.Cookie{Name: "session_token", Value: token})
		w := httptest.NewRecorder()
		server.handleSystemConfig(w, req)

		if w.Code != http.StatusBadRequest {
			t.Fatalf("log_level %q: status = %d, want 400", level, w.Code)
		}
	}
	if got := cfgMgr.Get().LogLevel; got != "INFO" {
		t.Fatalf("stored log level = %q, want the untouched default INFO", got)
	}
	if got := server.log.GetLogLevel(); got != logger.INFO {
		t.Fatalf("logger level = %q, want unchanged INFO after rejected update", got)
	}
	if findAuditEntry(t, server, "config.updated", false) == nil {
		t.Fatal("rejected system config change not audited")
	}
}

// --- Finding 6a: rate limiter wired from config ---

func TestNewServerAppliesRateLimitConfig(t *testing.T) {
	log := logger.NewNullLogger(10)
	cfgMgr := config.NewManager(filepath.Join(t.TempDir(), "config.json"))
	if err := cfgMgr.Update(func(c *config.Config) error {
		c.RateLimitEnabled = true
		c.RateLimitRequests = 7
		c.RateLimitBurst = 9
		return nil
	}); err != nil {
		t.Fatalf("Update: %v", err)
	}
	server := NewServer(cfgMgr, manager.NewManager(cfgMgr, log, nil), auth.NewAuthenticator(), log, nil, "test", "unknown")
	if server.rateLimiter.Rate() != 7 || server.rateLimiter.Burst() != 9 {
		t.Fatalf("rate limiter = %d/%d, want 7/9 from config", server.rateLimiter.Rate(), server.rateLimiter.Burst())
	}
}

func TestNewServerDisablesRateLimitWhenConfiguredOff(t *testing.T) {
	log := logger.NewNullLogger(10)
	cfgMgr := config.NewManager(filepath.Join(t.TempDir(), "config.json"))
	if err := cfgMgr.Update(func(c *config.Config) error {
		c.RateLimitEnabled = false
		return nil
	}); err != nil {
		t.Fatalf("Update: %v", err)
	}
	server := NewServer(cfgMgr, manager.NewManager(cfgMgr, log, nil), auth.NewAuthenticator(), log, nil, "test", "unknown")

	handler := server.rateLimiter.Middleware(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "192.0.2.10:1000"
	for i := 0; i < 500; i++ {
		w := httptest.NewRecorder()
		handler(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("request %d blocked with %d despite rate_limit_enabled=false", i, w.Code)
		}
	}
}

// --- Finding 9b: self_update capability flag ---

func TestHandleUpdateCheckReportsSelfUpdateCapability(t *testing.T) {
	release := `{"tag_name":"v9.9.9.9","prerelease":false,"assets":[{"name":"modbridge-linux-amd64","browser_download_url":"http://example.com/a","size":100}]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(release))
	}))
	defer srv.Close()

	server, _, token := newFindingsServer(t, false)
	server.updater.SetAPIBase(srv.URL)

	do := func() updateCheckResponse {
		req := httptest.NewRequest(http.MethodGet, "/api/update/check", nil)
		req.AddCookie(&http.Cookie{Name: "session_token", Value: token})
		w := httptest.NewRecorder()
		server.handleUpdateCheck(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200 (body: %s)", w.Code, w.Body.String())
		}
		var resp updateCheckResponse
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		return resp
	}

	if resp := do(); !resp.SelfUpdate {
		t.Fatal("self_update = false outside HA ingress mode, want true")
	}

	t.Setenv("MODBRIDGE_HA_INGRESS", "1")
	if resp := do(); resp.SelfUpdate {
		t.Fatal("self_update = true in HA ingress mode, want false (the binary cannot replace itself under /app)")
	}
}

// --- Finding 2: stop_all must persist Enabled=false ---

func bulkProxyConfig(id string) config.ProxyConfig {
	return config.ProxyConfig{
		ID:                id,
		Name:              "Bulk " + id,
		ListenAddr:        freeTestPort(),
		TargetAddr:        "127.0.0.1:1",
		ConnectionTimeout: 5,
		ReadTimeout:       5,
		MaxRetries:        1,
		MaxReadSize:       100,
		Enabled:           true,
	}
}

func TestHandleProxyControlStopAllPersistsDisabled(t *testing.T) {
	server, cfgMgr, token := newFindingsServer(t, false)
	if err := server.mgr.AddProxy(bulkProxyConfig("bulk-1"), true); err != nil {
		t.Fatalf("AddProxy: %v", err)
	}

	control := func(action string) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/api/proxies/control", strings.NewReader(fmt.Sprintf(`{"action":%q}`, action)))
		req.AddCookie(&http.Cookie{Name: "session_token", Value: token})
		w := httptest.NewRecorder()
		server.handleProxyControl(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("%s: status = %d (body: %s)", action, w.Code, w.Body.String())
		}
	}

	control("stop_all")
	for _, p := range cfgMgr.Get().Proxies {
		if p.ID == "bulk-1" && p.Enabled {
			t.Fatal("stop_all left enabled=true in the config; the health monitor would restart the proxy within about 30 s")
		}
	}

	control("start_all")
	for _, p := range cfgMgr.Get().Proxies {
		if p.ID == "bulk-1" && !p.Enabled {
			t.Fatal("start_all did not persist enabled=true; a later stop_all/start_all round trip would not revive the proxy")
		}
	}
}

// TestHandleProxyControlStartAllSkipsPaused verifies that "start all" leaves
// paused proxies alone: starting a proxy clears its pause, so the bulk action
// must not resume a proxy the operator deliberately paused.
func TestHandleProxyControlStartAllSkipsPaused(t *testing.T) {
	server, cfgMgr, token := newFindingsServer(t, false)
	for _, id := range []string{"bulk-1", "bulk-2"} {
		if err := server.mgr.AddProxy(bulkProxyConfig(id), true); err != nil {
			t.Fatalf("AddProxy(%s): %v", id, err)
		}
	}
	if err := server.mgr.PauseProxy("bulk-2"); err != nil {
		t.Fatalf("PauseProxy: %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/proxies/control", strings.NewReader(`{"action":"start_all"}`))
	req.AddCookie(&http.Cookie{Name: "session_token", Value: token})
	w := httptest.NewRecorder()
	server.handleProxyControl(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("start_all: status = %d (body: %s)", w.Code, w.Body.String())
	}

	byID := make(map[string]config.ProxyConfig)
	for _, pc := range cfgMgr.Get().Proxies {
		byID[pc.ID] = pc
	}
	if !byID["bulk-1"].Enabled || byID["bulk-1"].Paused {
		t.Errorf("bulk-1 config after start_all = enabled %v, paused %v; want enabled and not paused", byID["bulk-1"].Enabled, byID["bulk-1"].Paused)
	}
	if !byID["bulk-2"].Paused {
		t.Error("start_all cleared the pause of bulk-2; a proxy the operator paused must stay paused")
	}

	for id, want := range map[string]string{"bulk-1": "Running", "bulk-2": "Stopped"} {
		p, ok := server.mgr.GetProxyInstance(id)
		if !ok {
			t.Fatalf("proxy %s missing from the manager", id)
		}
		if got := p.Stats.GetStatus(); got != want {
			t.Errorf("proxy %s status after start_all = %q, want %q", id, got, want)
		}
	}
}

// --- Finding 3: import/rollback must not leave ghost instances ---

func proxyIDsOf(proxies []map[string]interface{}) []string {
	ids := make([]string, 0, len(proxies))
	for _, p := range proxies {
		if id, ok := p["id"].(string); ok {
			ids = append(ids, id)
		}
	}
	return ids
}

func TestHandleConfigImportDropsGhostProxies(t *testing.T) {
	server, _, token := newFindingsServer(t, false)
	ghost := bulkProxyConfig("ghost-1")
	ghost.Enabled = false
	kept := bulkProxyConfig("keep-1")
	kept.Enabled = false
	if err := server.mgr.AddProxy(kept, true); err != nil {
		t.Fatalf("AddProxy: %v", err)
	}
	if err := server.mgr.AddProxy(ghost, true); err != nil {
		t.Fatalf("AddProxy: %v", err)
	}

	imported := validSystemConfig()
	imported.Proxies = []config.ProxyConfig{kept}
	raw, _ := json.Marshal(imported)
	req := httptest.NewRequest(http.MethodPost, "/api/config/import", bytes.NewReader(raw))
	req.AddCookie(&http.Cookie{Name: "session_token", Value: token})
	w := httptest.NewRecorder()
	server.handleConfigImport(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body: %s)", w.Code, w.Body.String())
	}
	ids := proxyIDsOf(server.mgr.GetProxies())
	if len(ids) != 1 || ids[0] != "keep-1" {
		t.Fatalf("proxies after import = %v; the instance set must match the imported config exactly", ids)
	}
}

func TestHandleConfigRollbackDropsGhostProxies(t *testing.T) {
	server, _, token := newFindingsServer(t, false)
	base := bulkProxyConfig("base-1")
	base.Enabled = false
	if err := server.mgr.AddProxy(base, true); err != nil {
		t.Fatalf("AddProxy: %v", err)
	}
	ghost := bulkProxyConfig("ghost-1")
	ghost.Enabled = false
	if err := server.mgr.AddProxy(ghost, true); err != nil {
		t.Fatalf("AddProxy: %v", err)
	}

	// The rollback snapshot predates ghost-1, so restoring it must also
	// remove the running ghost instance.
	req := httptest.NewRequest(http.MethodPost, "/api/config/rollback", nil)
	req.AddCookie(&http.Cookie{Name: "session_token", Value: token})
	w := httptest.NewRecorder()
	server.handleConfigRollback(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body: %s)", w.Code, w.Body.String())
	}
	ids := proxyIDsOf(server.mgr.GetProxies())
	if len(ids) != 1 || ids[0] != "base-1" {
		t.Fatalf("proxies after rollback = %v; the instance set must match the restored config exactly", ids)
	}
}
