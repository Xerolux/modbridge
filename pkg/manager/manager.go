// Copyright (c) 2026 Xerolux. All rights reserved.
// ModBridge — Modbus TCP Proxy Manager
// Created by Xerolux
// https://github.com/Xerolux/modbridge

package manager

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"modbridge/pkg/config"
	"modbridge/pkg/database"
	"modbridge/pkg/devices"
	"modbridge/pkg/logger"
	"modbridge/pkg/metrics"
	"modbridge/pkg/proxy"
	"sync"
	"time"
)

// Manager manages proxies.
type Manager struct {
	mu            sync.RWMutex
	proxies       map[string]*proxy.ProxyInstance
	cfgMgr        *config.Manager
	log           *logger.Logger
	deviceTracker *devices.Tracker
	broadcaster   *EventBroadcaster

	// lifecycleMu serializes Initialize, Reload and Shutdown. Each of them
	// stops and (re)starts proxies and the health monitor in several phases;
	// two overlapping operations would interleave those phases, leaving
	// instances of a superseded set running — their listeners leak and the
	// final set fails to bind the port.
	lifecycleMu sync.Mutex

	// shutdown records that Shutdown has run. Afterwards proxies and the
	// health monitor must not be restarted. Guarded by lifecycleMu.
	shutdown bool

	// healthMu guards the health monitor lifecycle fields below: Initialize
	// and Reload both stop and restart the monitor and may run concurrently.
	healthMu     sync.Mutex
	healthCancel context.CancelFunc
	healthWg     sync.WaitGroup

	// changing counts the lifecycle operations currently in flight per proxy
	// ID. Between a Stop() and the config or map update that follows it, a
	// proxy looks "unexpectedly stopped" to the health monitor, which would
	// restart the very instance that is being replaced or deliberately shut
	// down. The monitor skips every ID listed here.
	changing map[string]int
}

// hookReloadAfterStop, when set, runs inside Reload after the old instances
// have been stopped and before the new set is swapped in. Tests use it to
// hold one Reload at a known phase; production leaves it nil.
var hookReloadAfterStop func()

// hookStopAllPersistBeforeUpdate, when set, runs inside StopAllPersist after
// the proxies have been stopped and before the config update is persisted.
// Tests use it to run work inside that window; production leaves it nil.
var hookStopAllPersistBeforeUpdate func()

// NewManager creates a manager with database support.
func NewManager(cfgMgr *config.Manager, log *logger.Logger, db *database.DB) *Manager {
	m := &Manager{
		proxies:       make(map[string]*proxy.ProxyInstance),
		cfgMgr:        cfgMgr,
		log:           log,
		deviceTracker: devices.NewTracker(db),
		broadcaster:   NewEventBroadcaster(),
		changing:      make(map[string]int),
	}
	return m
}

// newProxyInstance builds a proxy instance from its configuration, applying
// the optional tuning fields.
func (m *Manager) newProxyInstance(cfg config.ProxyConfig) *proxy.ProxyInstance {
	p := proxy.NewProxyInstance(cfg.ID, cfg.Name, cfg.ListenAddr, cfg.TargetAddr, cfg.MaxReadSize, cfg.ConnectionTimeout, cfg.ReadTimeout, cfg.MaxRetries, m.log, m.deviceTracker)
	if cfg.Protocol != "" {
		p.Protocol = cfg.Protocol
	}
	if cfg.ConnectDelayMs > 0 {
		p.ConnectDelay = time.Duration(cfg.ConnectDelayMs) * time.Millisecond
	}
	if cfg.MaxTargetConns > 0 {
		p.MaxTargetConns = cfg.MaxTargetConns
	}
	if cfg.MinRequestGapMs > 0 {
		p.MinRequestGap = time.Duration(cfg.MinRequestGapMs) * time.Millisecond
	}
	if cfg.RequestTimeoutMs > 0 {
		p.RequestTimeout = time.Duration(cfg.RequestTimeoutMs) * time.Millisecond
	}
	p.CacheEnabled = cfg.CacheEnabled
	if cfg.CacheTTLMs > 0 {
		p.CacheTTL = time.Duration(cfg.CacheTTLMs) * time.Millisecond
	}
	if cfg.PollIntervalMs > 0 {
		p.PollInterval = time.Duration(cfg.PollIntervalMs) * time.Millisecond
	}
	return p
}

// beginChange marks a proxy as being reconfigured and returns the function that
// releases the mark. Call it before stopping the proxy and defer the result.
func (m *Manager) beginChange(id string) func() {
	m.mu.Lock()
	m.changing[id]++
	m.mu.Unlock()

	return func() {
		m.mu.Lock()
		if m.changing[id] <= 1 {
			delete(m.changing, id)
		} else {
			m.changing[id]--
		}
		m.mu.Unlock()
	}
}

// Initialize loads config and starts enabled proxies.
func (m *Manager) Initialize() {
	m.lifecycleMu.Lock()
	defer m.lifecycleMu.Unlock()

	if m.shutdown {
		return
	}

	m.stopHealthMonitor()

	cfg := m.cfgMgr.Get()
	for _, pCfg := range cfg.Proxies {
		if err := m.AddProxy(pCfg, false); err != nil {
			m.log.Error(pCfg.ID, fmt.Sprintf("Failed to add proxy: %v", err))
			continue
		}
		// Paused proxies stay stopped across a restart, like Reload and
		// StartAll treat them; only an explicit start or resume clears the
		// flag.
		if pCfg.Enabled && !pCfg.Paused {
			if err := m.StartProxy(pCfg.ID); err != nil {
				m.log.Error(pCfg.ID, fmt.Sprintf("Failed to start proxy: %v", err))
			}
		}
	}

	m.startHealthMonitor()
}

// Reload replaces the running set of proxies with the current config. Every
// instance is rebuilt from the config, so proxies the config no longer
// contains disappear and imported or rolled-back settings take effect. It
// returns a combined error listing the proxies that failed to start.
//
// Use it after the config was replaced wholesale (import, rollback). For
// single-proxy changes use AddProxy / UpdateProxy / RemoveProxy instead.
func (m *Manager) Reload() error {
	m.lifecycleMu.Lock()
	defer m.lifecycleMu.Unlock()

	if m.shutdown {
		return nil
	}

	// Stop the monitor first so it cannot restart proxies that are about to
	// be replaced, and bring it back once the new set is in place — but only
	// if it was running: a Reload on a manager that was never initialized
	// must not start it.
	m.healthMu.Lock()
	wasMonitoring := m.healthCancel != nil
	m.healthMu.Unlock()
	m.stopHealthMonitor()
	defer func() {
		if wasMonitoring {
			m.startHealthMonitor()
		}
	}()

	cfg := m.cfgMgr.Get()

	// Stop every running instance outside m.mu, like StopAll does: Stop()
	// can block on lingering client connections.
	m.mu.Lock()
	var wg sync.WaitGroup
	for _, p := range m.proxies {
		if p.Stats.GetStatus() == "Running" {
			wg.Add(1)
			go func(px *proxy.ProxyInstance) {
				defer wg.Done()
				px.Stop()
			}(p)
		}
	}
	m.mu.Unlock()
	wg.Wait()

	if hookReloadAfterStop != nil {
		hookReloadAfterStop()
	}

	// Build fresh instances from the current config outside m.mu and swap the
	// whole map in one step: omitted IDs disappear, nothing stale survives.
	cfgs := make(map[string]config.ProxyConfig, len(cfg.Proxies))
	fresh := make(map[string]*proxy.ProxyInstance, len(cfg.Proxies))
	for _, pc := range cfg.Proxies {
		cfgs[pc.ID] = pc
		fresh[pc.ID] = m.newProxyInstance(pc)
	}

	m.mu.Lock()
	m.proxies = fresh
	m.mu.Unlock()

	// Start the enabled proxies without persisting — the config on disk is
	// already the source of truth.
	var errs []error
	for id, pc := range cfgs {
		if !pc.Enabled || pc.Paused {
			continue
		}
		if err := fresh[id].Start(); err != nil {
			m.log.Error(id, fmt.Sprintf("Failed to start proxy: %v", err))
			errs = append(errs, fmt.Errorf("%s: %w", id, err))
		}
	}
	return errors.Join(errs...)
}

// AddProxy adds a new proxy or updates existing.
func (m *Manager) AddProxy(cfg config.ProxyConfig, save bool) error {
	defer m.beginChange(cfg.ID)()

	m.mu.Lock()
	old, ok := m.proxies[cfg.ID]
	m.mu.Unlock()

	// Stop existing if any without holding the lock
	if ok {
		old.Stop()
	}

	p := m.newProxyInstance(cfg)

	// Persist before touching the manager state: the config manager validates
	// the new proxy and writes config.json. On failure the map must not hold
	// the proxy, and m.mu must not be held across the disk I/O below.
	if save {
		if err := m.cfgMgr.Update(func(c *config.Config) error {
			// Check if exists
			found := false
			for i, pc := range c.Proxies {
				if pc.ID == cfg.ID {
					c.Proxies[i] = cfg
					found = true
					break
				}
			}
			if !found {
				c.Proxies = append(c.Proxies, cfg)
			}
			return nil
		}); err != nil {
			return err
		}
	}

	m.mu.Lock()
	m.proxies[cfg.ID] = p
	m.mu.Unlock()

	// Broadcast event
	m.broadcaster.Broadcast(map[string]interface{}{
		"type":      "proxy_added",
		"timestamp": time.Now(),
		"proxy":     m.getProxyStatus(cfg.ID),
	})
	return nil
}

// RemoveProxy removes a proxy.
func (m *Manager) RemoveProxy(id string) error {
	defer m.beginChange(id)()

	m.mu.RLock()
	p, ok := m.proxies[id]
	m.mu.RUnlock()

	if !ok {
		return fmt.Errorf("proxy not found")
	}

	// Stop outside the lock: Stop() can block on lingering client
	// connections, and holding m.mu across it would freeze every manager
	// read (status, proxies list, metrics) for that duration.
	p.Stop()

	m.mu.Lock()
	delete(m.proxies, id)
	m.mu.Unlock()

	// Broadcast event
	m.broadcaster.Broadcast(map[string]interface{}{
		"type":      "proxy_removed",
		"timestamp": time.Now(),
		"proxy_id":  id,
	})

	return m.cfgMgr.Update(func(c *config.Config) error {
		newProxies := make([]config.ProxyConfig, 0, len(c.Proxies))
		for _, pc := range c.Proxies {
			if pc.ID != id {
				newProxies = append(newProxies, pc)
			}
		}
		c.Proxies = newProxies
		return nil
	})
}

// StartProxy starts a proxy.
func (m *Manager) StartProxy(id string) error {
	m.mu.Lock()
	p, ok := m.proxies[id]
	m.mu.Unlock()

	if !ok {
		return fmt.Errorf("proxy not found")
	}

	if err := p.Start(); err != nil {
		return err
	}

	// Update enabled state before broadcasting so the event reports the
	// config that is actually on disk, not the pre-start value. Starting
	// also clears Paused, like ResumeProxy does: an explicitly started
	// proxy must not stay marked paused in the config, or the next reload
	// or restart would skip it while it is in fact running.
	cfgErr := m.cfgMgr.Update(func(c *config.Config) error {
		for i, pc := range c.Proxies {
			if pc.ID == id {
				c.Proxies[i].Enabled = true
				c.Proxies[i].Paused = false
			}
		}
		return nil
	})

	// Broadcast event
	m.broadcaster.Broadcast(map[string]interface{}{
		"type":      "proxy_started",
		"timestamp": time.Now(),
		"proxy":     m.getProxyStatus(id),
	})

	return cfgErr
}

// StopProxy stops a proxy.
func (m *Manager) StopProxy(id string) error {
	defer m.beginChange(id)()

	m.mu.Lock()
	p, ok := m.proxies[id]
	m.mu.Unlock()

	if !ok {
		return fmt.Errorf("proxy not found")
	}

	p.Stop()

	// Update enabled state before broadcasting so the event reports the
	// config that is actually on disk, not the pre-stop value.
	cfgErr := m.cfgMgr.Update(func(c *config.Config) error {
		for i, pc := range c.Proxies {
			if pc.ID == id {
				c.Proxies[i].Enabled = false
			}
		}
		return nil
	})

	// Broadcast event
	m.broadcaster.Broadcast(map[string]interface{}{
		"type":      "proxy_stopped",
		"timestamp": time.Now(),
		"proxy":     m.getProxyStatus(id),
	})

	return cfgErr
}

// StartProxies starts multiple proxies (used by selective bulk actions).
// It continues on individual failures and returns a combined error listing
// every proxy that could not be started.
func (m *Manager) StartProxies(ids []string) error {
	var errs []error
	for _, id := range ids {
		if err := m.StartProxy(id); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", id, err))
		}
	}
	return errors.Join(errs...)
}

// StopProxies stops multiple proxies (used by selective bulk actions).
// It continues on individual failures and returns a combined error listing
// every proxy that could not be stopped.
func (m *Manager) StopProxies(ids []string) error {
	var errs []error
	for _, id := range ids {
		if err := m.StopProxy(id); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", id, err))
		}
	}
	return errors.Join(errs...)
}

// PauseProxy pauses a running proxy.
func (m *Manager) PauseProxy(id string) error {
	defer m.beginChange(id)()

	m.mu.Lock()
	p, ok := m.proxies[id]
	m.mu.Unlock()

	if !ok {
		return fmt.Errorf("proxy not found")
	}

	// Stop the proxy but keep enabled=true, set paused=true
	p.Stop()

	return m.cfgMgr.Update(func(c *config.Config) error {
		for i, pc := range c.Proxies {
			if pc.ID == id {
				c.Proxies[i].Paused = true
			}
		}
		return nil
	})
}

// ResumeProxy resumes a paused proxy.
func (m *Manager) ResumeProxy(id string) error {
	m.mu.Lock()
	p, ok := m.proxies[id]
	m.mu.Unlock()

	if !ok {
		return fmt.Errorf("proxy not found")
	}

	// Start the proxy and set paused=false
	if err := p.Start(); err != nil {
		return err
	}

	return m.cfgMgr.Update(func(c *config.Config) error {
		for i, pc := range c.Proxies {
			if pc.ID == id {
				c.Proxies[i].Paused = false
				c.Proxies[i].Enabled = true
			}
		}
		return nil
	})
}

// UpdateProxy updates an existing proxy configuration.
func (m *Manager) UpdateProxy(cfg config.ProxyConfig) error {
	defer m.beginChange(cfg.ID)()

	m.mu.Lock()
	old, ok := m.proxies[cfg.ID]
	m.mu.Unlock()

	// Check if proxy exists
	if !ok {
		return fmt.Errorf("proxy not found")
	}

	// Stop the old proxy without holding the lock
	old.Stop()

	// Create new proxy with updated config
	p := m.newProxyInstance(cfg)

	// Start outside the lock: Start() pre-warms the pool with a synchronous
	// dial to the target (up to the connection timeout) and would block all
	// manager reads if the target is unreachable.
	var startErr error
	if cfg.Enabled && !cfg.Paused {
		startErr = p.Start()
	}

	m.mu.Lock()
	m.proxies[cfg.ID] = p
	m.mu.Unlock()

	// Persist the configuration even when the new instance failed to start.
	// The create path already treats "exists but failed to start" as a valid
	// state the health monitor can retry; returning early here instead would
	// leave config.json describing the old proxy while the map holds the new
	// one, silently reverting the update on the next restart.
	cfgErr := m.cfgMgr.Update(func(c *config.Config) error {
		for i, pc := range c.Proxies {
			if pc.ID == cfg.ID {
				c.Proxies[i] = cfg
				break
			}
		}
		return nil
	})

	// Broadcast after the persist so the event reports the persisted config
	// fields, not the pre-update values.
	m.mu.RLock()
	m.broadcaster.Broadcast(map[string]interface{}{
		"type":      "proxy_updated",
		"timestamp": time.Now(),
		"proxy":     m.getProxyStatusLocked(cfg.ID),
	})
	m.mu.RUnlock()

	if startErr != nil {
		return fmt.Errorf("proxy %s failed to start after update: %w", cfg.ID, startErr)
	}
	return cfgErr
}

// GetProxies returns status of all proxies.
// ProxyDiagnostics reports the per-proxy counters that only the proxy knows,
// keyed by proxy ID, for the metrics exporter.
func (m *Manager) ProxyDiagnostics() map[string]metrics.ProxyDiagnostics {
	m.mu.RLock()
	defer m.mu.RUnlock()

	out := make(map[string]metrics.ProxyDiagnostics, len(m.proxies))
	for id, p := range m.proxies {
		cache := p.CacheStats()
		polled, _, _ := p.PollerStats()
		out[id] = metrics.ProxyDiagnostics{
			StaleResponses: p.StaleResponses(),
			CacheHits:      cache.Hits,
			CacheMisses:    cache.Misses,
			CacheEntries:   cache.Size,
			PolledRequests: polled,
		}
	}
	return out
}

// ProxyMetricsStats reports live per-proxy request, error, connection, and
// latency counters for the Prometheus exporter.
func (m *Manager) ProxyMetricsStats() map[string]metrics.ProxyStats {
	m.mu.RLock()
	defer m.mu.RUnlock()

	out := make(map[string]metrics.ProxyStats, len(m.proxies))
	for id, p := range m.proxies {
		latency := p.LatencyPercentiles()
		out[id] = metrics.ProxyStats{
			Requests:    p.Stats.Requests.Load(),
			Errors:      p.Stats.Errors.Load(),
			ActiveConns: int(p.Stats.ActiveConns.Load()),
			LatencyAvg:  latency.Mean,
			LatencyP50:  latency.P50,
			LatencyP95:  latency.P95,
			LatencyP99:  latency.P99,
		}
	}
	return out
}

// GetProxyInstance returns the running instance for a proxy ID.
func (m *Manager) GetProxyInstance(id string) (*proxy.ProxyInstance, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	p, ok := m.proxies[id]
	return p, ok
}

// RecordCalibration stores a finished measurement against its proxy: when it
// ran and what it found. It touches nothing the proxy behaves by, so the run
// stays a report — applying the recommendation remains a separate, deliberate
// act. The proxy is not restarted; only its stored configuration changes.
func (m *Manager) RecordCalibration(id, at string, report json.RawMessage) error {
	return m.cfgMgr.UpdateProxy(id, func(p *config.ProxyConfig) error {
		p.CalibratedAt = at
		p.LastCalibration = report
		return nil
	})
}

func (m *Manager) GetProxies() []map[string]interface{} {
	m.mu.RLock()
	defer m.mu.RUnlock()

	// Get current config to include paused status and other fields
	cfg := m.cfgMgr.Get()
	cfgMap := make(map[string]config.ProxyConfig)
	for _, pc := range cfg.Proxies {
		cfgMap[pc.ID] = pc
	}

	res := make([]map[string]interface{}, 0, len(m.proxies))
	for _, p := range m.proxies {
		status := &p.Stats
		latency := p.LatencyPercentiles()
		cacheStats := p.CacheStats()
		polledRequests, _, _ := p.PollerStats()
		uptime := time.Duration(0)
		if status.GetStatus() == "Running" {
			uptime = time.Since(status.GetLastStart())
		}

		pCfg := cfgMap[p.ID]

		// Normalize tags so the JSON response never carries a bare null that
		// would break frontend form round-trips (Chips v-model expects an array).
		tags := pCfg.Tags
		if tags == nil {
			tags = config.FlexibleTags{}
		}

		res = append(res, map[string]interface{}{
			"id":                 p.ID,
			"name":               p.Name,
			"listen_addr":        p.ListenAddr,
			"target_addr":        p.TargetAddr,
			"status":             status.GetStatus(),
			"paused":             pCfg.Paused,
			"enabled":            pCfg.Enabled,
			"uptime_s":           uptime.Seconds(),
			"requests":           status.Requests.Load(),
			"errors":             status.Errors.Load(),
			"active_connections": status.ActiveConns.Load(),
			"latency_mean_ms":    latency.Mean.Seconds() * 1000,
			"latency_p50_ms":     latency.P50.Seconds() * 1000,
			"latency_p95_ms":     latency.P95.Seconds() * 1000,
			"latency_p99_ms":     latency.P99.Seconds() * 1000,
			"description":        pCfg.Description,
			"connection_timeout": pCfg.ConnectionTimeout,
			"read_timeout":       pCfg.ReadTimeout,
			"max_retries":        pCfg.MaxRetries,
			"max_read_size":      pCfg.MaxReadSize,
			"connect_delay_ms":   pCfg.ConnectDelayMs,
			"max_target_conns":   pCfg.MaxTargetConns,
			"min_request_gap_ms": pCfg.MinRequestGapMs,
			"request_timeout_ms": pCfg.RequestTimeoutMs,
			"stale_responses":    p.StaleResponses(),
			"device_profile":     pCfg.DeviceProfile,
			"calibrated_at":      pCfg.CalibratedAt,
			"last_calibration":   pCfg.LastCalibration,
			"cache_enabled":      pCfg.CacheEnabled,
			"cache_ttl_ms":       pCfg.CacheTTLMs,
			"poll_interval_ms":   pCfg.PollIntervalMs,
			"cache_hits":         cacheStats.Hits,
			"cache_misses":       cacheStats.Misses,
			"cache_entries":      cacheStats.Size,
			"polled_requests":    polledRequests,
			"tags":               tags,
			"protocol":           pCfg.Protocol,
		})
	}
	return res
}

// StopAll stops all running proxies. It deliberately keeps the health
// monitor and device tracker alive: StopAll is also used by routine bulk
// actions (stop_all/restart_all, config import/rollback), and both helpers
// are one-way — a stopped tracker silently drops all device persistence and
// a stopped health monitor never comes back until the process restarts.
func (m *Manager) StopAll() {
	m.mu.Lock()
	var wg sync.WaitGroup
	for _, p := range m.proxies {
		if p.Stats.GetStatus() == "Running" {
			wg.Add(1)
			go func(px *proxy.ProxyInstance) {
				defer wg.Done()
				px.Stop()
			}(p)
		}
	}
	m.mu.Unlock()

	wg.Wait()
}

// StopAllPersist stops every running proxy and persists Enabled=false for all
// of them, exactly as a single-proxy stop does, so the stopped state survives
// a restart. Use it for operator-initiated bulk stops; use StopAll for
// shutdown and reload paths that must not rewrite the config.
func (m *Manager) StopAllPersist() error {
	m.mu.RLock()
	ids := make([]string, 0, len(m.proxies))
	for id := range m.proxies {
		ids = append(ids, id)
	}
	m.mu.RUnlock()

	// Keep every proxy marked as changing for the whole operation: between a
	// Stop() and the persisted Enabled=false the health monitor would see
	// enabled proxies that are not running and restart them.
	for _, id := range ids {
		defer m.beginChange(id)()
	}

	m.StopAll()

	if hookStopAllPersistBeforeUpdate != nil {
		hookStopAllPersistBeforeUpdate()
	}

	cfgErr := m.cfgMgr.Update(func(c *config.Config) error {
		for i := range c.Proxies {
			c.Proxies[i].Enabled = false
		}
		return nil
	})

	// Broadcast per proxy like StopProxy does, after the persist so the
	// events report the state that is on disk.
	for _, id := range ids {
		m.broadcaster.Broadcast(map[string]interface{}{
			"type":      "proxy_stopped",
			"timestamp": time.Now(),
			"proxy":     m.getProxyStatus(id),
		})
	}

	return cfgErr
}

// Shutdown stops everything the manager owns, including the one-way helpers
// (health monitor, device tracker). Intended for process exit only. After it
// returns, Reload and Initialize leave the manager alone: nothing restarts
// proxies or the health monitor.
func (m *Manager) Shutdown() {
	m.lifecycleMu.Lock()
	defer m.lifecycleMu.Unlock()

	m.shutdown = true

	m.stopHealthMonitor()
	m.StopAll()

	m.mu.Lock()
	m.deviceTracker.Stop()
	m.mu.Unlock()
}

// StartAll starts all enabled proxies.
func (m *Manager) StartAll() {
	m.mu.Lock()
	proxies := make([]*proxy.ProxyInstance, 0, len(m.proxies))
	for _, p := range m.proxies {
		proxies = append(proxies, p)
	}
	m.mu.Unlock()

	cfg := m.cfgMgr.Get()
	cfgMap := make(map[string]config.ProxyConfig)
	for _, pc := range cfg.Proxies {
		cfgMap[pc.ID] = pc
	}

	for _, p := range proxies {
		pCfg := cfgMap[p.ID]
		if pCfg.Enabled && !pCfg.Paused && p.Stats.GetStatus() != "Running" {
			if err := p.Start(); err != nil {
				m.log.Error(p.ID, fmt.Sprintf("Failed to start: %v", err))
			}
		}
	}
}

// GetDevices returns all tracked devices.
func (m *Manager) GetDevices() []devices.Device {
	return m.deviceTracker.GetDevices()
}

// SetDeviceName sets a user-friendly name for a device.
func (m *Manager) SetDeviceName(ip, name string) error {
	return m.deviceTracker.SetDeviceName(ip, name)
}

// GetConnectionHistory returns connection history for a device.
func (m *Manager) GetConnectionHistory(ip string, limit int) ([]*database.ConnectionHistoryEntry, error) {
	return m.deviceTracker.GetConnectionHistory(ip, limit)
}

// GetAllConnectionHistory returns all connection history with optional proxy filter.
func (m *Manager) GetAllConnectionHistory(proxyID string, limit int) ([]*database.ConnectionHistoryEntry, error) {
	return m.deviceTracker.GetAllConnectionHistory(proxyID, limit)
}

// startHealthMonitor starts a background goroutine that monitors proxy health
// and restarts proxies that have unexpectedly stopped. It is a no-op when the
// monitor is already running.
func (m *Manager) startHealthMonitor() {
	m.healthMu.Lock()
	defer m.healthMu.Unlock()

	if m.healthCancel != nil {
		return
	}

	ctx, cancel := context.WithCancel(context.Background())
	m.healthCancel = cancel

	m.healthWg.Add(1)
	go func() {
		defer m.healthWg.Done()

		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()

		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				m.checkAndRestartProxies()
			}
		}
	}()
}

func (m *Manager) stopHealthMonitor() {
	m.healthMu.Lock()
	defer m.healthMu.Unlock()

	if m.healthCancel != nil {
		m.healthCancel()
		m.healthWg.Wait()
		m.healthCancel = nil
	}
}

// checkAndRestartProxies checks all proxies that should be running and restarts
// them if they have unexpectedly stopped (not paused or intentionally disabled).
func (m *Manager) checkAndRestartProxies() {
	cfg := m.cfgMgr.Get()
	cfgMap := make(map[string]config.ProxyConfig)
	for _, pc := range cfg.Proxies {
		cfgMap[pc.ID] = pc
	}

	m.mu.RLock()
	var toRestart []string
	for id, p := range m.proxies {
		pCfg := cfgMap[id]
		if m.changing[id] > 0 {
			continue // Being reconfigured or deliberately stopped right now
		}
		if pCfg.Enabled && !pCfg.Paused && p.Stats.GetStatus() != "Running" {
			toRestart = append(toRestart, id)
		}
	}
	m.mu.RUnlock()

	for _, id := range toRestart {
		m.mu.RLock()
		p, ok := m.proxies[id]
		stillChanging := m.changing[id] > 0
		m.mu.RUnlock()
		if !ok || stillChanging {
			continue
		}

		m.log.Info(id, "Health monitor: proxy unexpectedly stopped, attempting restart")
		if err := p.Start(); err != nil {
			m.log.Error(id, fmt.Sprintf("Health monitor: restart failed: %v", err))
		} else {
			m.log.Info(id, "Health monitor: proxy restarted successfully")
		}
	}
}

// GetProxyEventsSubscription returns a subscription for proxy events
func (m *Manager) GetProxyEventsSubscription() chan interface{} {
	return m.broadcaster.Subscribe()
}

// UnsubscribeProxyEvents unsubscribes from proxy events
func (m *Manager) UnsubscribeProxyEvents(ch chan interface{}) {
	m.broadcaster.Unsubscribe(ch)
}

// getProxyStatus returns proxy status information. It acquires the manager read lock
// and is safe to call when the caller does not already hold a lock.
func (m *Manager) getProxyStatus(id string) map[string]interface{} {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.getProxyStatusLocked(id)
}

// getProxyStatusLocked returns proxy status information assuming the caller already
// holds the manager lock (read or write).
func (m *Manager) getProxyStatusLocked(id string) map[string]interface{} {
	p, ok := m.proxies[id]
	if !ok {
		return nil
	}

	cfg := m.cfgMgr.Get()
	cfgMap := make(map[string]config.ProxyConfig)
	if cfg.Proxies != nil {
		for _, pc := range cfg.Proxies {
			cfgMap[pc.ID] = pc
		}
	}

	status := &p.Stats
	latency := p.LatencyPercentiles()
	cacheStats := p.CacheStats()
	polledRequests, _, _ := p.PollerStats()
	uptime := time.Duration(0)
	if status.GetStatus() == "Running" {
		uptime = time.Since(status.GetLastStart())
	}

	pCfg := cfgMap[p.ID]

	tags := pCfg.Tags
	if tags == nil {
		tags = config.FlexibleTags{}
	}

	return map[string]interface{}{
		"id":                 p.ID,
		"name":               p.Name,
		"listen_addr":        p.ListenAddr,
		"target_addr":        p.TargetAddr,
		"status":             status.GetStatus(),
		"paused":             pCfg.Paused,
		"enabled":            pCfg.Enabled,
		"uptime_s":           uptime.Seconds(),
		"requests":           status.Requests.Load(),
		"errors":             status.Errors.Load(),
		"active_connections": status.ActiveConns.Load(),
		"latency_mean_ms":    latency.Mean.Seconds() * 1000,
		"latency_p50_ms":     latency.P50.Seconds() * 1000,
		"latency_p95_ms":     latency.P95.Seconds() * 1000,
		"latency_p99_ms":     latency.P99.Seconds() * 1000,
		"description":        pCfg.Description,
		"connection_timeout": pCfg.ConnectionTimeout,
		"read_timeout":       pCfg.ReadTimeout,
		"max_retries":        pCfg.MaxRetries,
		"max_read_size":      pCfg.MaxReadSize,
		"connect_delay_ms":   pCfg.ConnectDelayMs,
		"max_target_conns":   pCfg.MaxTargetConns,
		"min_request_gap_ms": pCfg.MinRequestGapMs,
		"request_timeout_ms": pCfg.RequestTimeoutMs,
		"stale_responses":    p.StaleResponses(),
		"device_profile":     pCfg.DeviceProfile,
		"calibrated_at":      pCfg.CalibratedAt,
		"last_calibration":   pCfg.LastCalibration,
		"cache_enabled":      pCfg.CacheEnabled,
		"cache_ttl_ms":       pCfg.CacheTTLMs,
		"poll_interval_ms":   pCfg.PollIntervalMs,
		"cache_hits":         cacheStats.Hits,
		"cache_misses":       cacheStats.Misses,
		"cache_entries":      cacheStats.Size,
		"polled_requests":    polledRequests,
		"tags":               tags,
		"protocol":           pCfg.Protocol,
	}
}
