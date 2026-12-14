// Copyright (c) 2026 Xerolux. All rights reserved.
// ModBridge — Modbus TCP Proxy Manager
// Created by Xerolux
// https://github.com/Xerolux/modbridge

package manager

import (
	"net"
	"sync"
	"testing"
	"time"

	"modbridge/pkg/config"
)

// TestReloadReplacesProxiesWithCurrentConfig verifies that Reload drops
// proxies the current config no longer contains (config import/rollback
// leaves) and keeps the ones it does.
func TestReloadReplacesProxiesWithCurrentConfig(t *testing.T) {
	m, cfgMgr := newPersistTestManager(t)

	kept := config.ProxyConfig{
		ID:         "reload-kept",
		Name:       "Reload Kept",
		ListenAddr: freeListenAddr(t),
		TargetAddr: "192.168.178.196:502",
		Enabled:    false,
	}
	removed := config.ProxyConfig{
		ID:         "reload-removed",
		Name:       "Reload Removed",
		ListenAddr: freeListenAddr(t),
		TargetAddr: "192.168.178.196:502",
		Enabled:    false,
	}
	for _, cfg := range []config.ProxyConfig{kept, removed} {
		if err := m.AddProxy(cfg, true); err != nil {
			t.Fatalf("AddProxy(%s) failed: %v", cfg.ID, err)
		}
	}

	// Simulate a config import that omits one proxy.
	if err := cfgMgr.Update(func(c *config.Config) error {
		keptList := make([]config.ProxyConfig, 0, len(c.Proxies))
		for _, pc := range c.Proxies {
			if pc.ID != removed.ID {
				keptList = append(keptList, pc)
			}
		}
		c.Proxies = keptList
		return nil
	}); err != nil {
		t.Fatalf("config update failed: %v", err)
	}

	if err := m.Reload(); err != nil {
		t.Fatalf("Reload failed: %v", err)
	}

	m.mu.RLock()
	_, removedPresent := m.proxies[removed.ID]
	_, keptPresent := m.proxies[kept.ID]
	count := len(m.proxies)
	m.mu.RUnlock()

	if removedPresent {
		t.Error("removed proxy is still in the manager after Reload")
	}
	if !keptPresent {
		t.Error("kept proxy is missing from the manager after Reload")
	}
	if count != 1 {
		t.Errorf("manager holds %d proxies after Reload, want 1", count)
	}
}

// TestReloadStartsEnabledProxies verifies that Reload starts the proxies the
// config enables, like startup does.
func TestReloadStartsEnabledProxies(t *testing.T) {
	m, _ := newPersistTestManager(t)

	cfg := config.ProxyConfig{
		ID:         "reload-started",
		Name:       "Reload Started",
		ListenAddr: freeListenAddr(t),
		TargetAddr: "192.168.178.196:502",
		Enabled:    true,
	}
	if err := m.AddProxy(cfg, true); err != nil {
		t.Fatalf("AddProxy failed: %v", err)
	}

	if err := m.Reload(); err != nil {
		t.Fatalf("Reload failed: %v", err)
	}

	p, ok := m.GetProxyInstance(cfg.ID)
	if !ok {
		t.Fatalf("proxy %s missing after Reload", cfg.ID)
	}
	if p.Stats.GetStatus() != "Running" {
		t.Errorf("enabled proxy status after Reload = %q, want Running", p.Stats.GetStatus())
	}
}

// TestReloadConcurrentWithInitialize exercises the health-monitor stop/start
// path from Initialize and Reload at the same time. Run under -race this
// catches unprotected access to the health monitor fields.
func TestReloadConcurrentWithInitialize(t *testing.T) {
	m, _ := newPersistTestManager(t)

	cfg := config.ProxyConfig{
		ID:         "reload-race",
		Name:       "Reload Race",
		ListenAddr: freeListenAddr(t),
		TargetAddr: "192.168.178.196:502",
		Enabled:    false,
	}
	if err := m.AddProxy(cfg, true); err != nil {
		t.Fatalf("AddProxy failed: %v", err)
	}

	initDone := make(chan struct{})
	go func() {
		defer close(initDone)
		m.Initialize()
	}()

	for i := 0; i < 5; i++ {
		if err := m.Reload(); err != nil {
			t.Errorf("Reload failed: %v", err)
		}
	}

	<-initDone
}

// TestOverlappingReloadsLeaveOnlyFinalSetRunning forces two Reload calls to
// overlap: the first is held between its stop phase and its map swap via the
// test hook while the second completes against a newer config. Only the
// final set may be left running; no instance of the superseded set may keep
// its listener.
func TestOverlappingReloadsLeaveOnlyFinalSetRunning(t *testing.T) {
	m, cfgMgr := newPersistTestManager(t)

	initial := config.ProxyConfig{
		ID:         "overlap",
		Name:       "Overlap",
		ListenAddr: freeListenAddr(t),
		TargetAddr: "192.168.178.196:502",
		Enabled:    true,
	}
	if err := m.AddProxy(initial, true); err != nil {
		t.Fatalf("AddProxy failed: %v", err)
	}
	if err := m.StartProxy(initial.ID); err != nil {
		t.Fatalf("StartProxy failed: %v", err)
	}

	// The config the first reload will apply.
	first := freeListenAddr(t)
	if err := cfgMgr.Update(func(c *config.Config) error {
		c.Proxies[0].ListenAddr = first
		return nil
	}); err != nil {
		t.Fatalf("config update failed: %v", err)
	}

	reached := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	hookReloadAfterStop = func() {
		once.Do(func() {
			close(reached)
			<-release
		})
	}
	defer func() { hookReloadAfterStop = nil }()

	reload1Done := make(chan error, 1)
	go func() {
		reload1Done <- m.Reload()
	}()

	select {
	case <-reached:
	case <-time.After(5 * time.Second):
		t.Fatal("first Reload never reached the post-stop phase")
	}

	// The config the second reload will apply.
	second := freeListenAddr(t)
	if err := cfgMgr.Update(func(c *config.Config) error {
		c.Proxies[0].ListenAddr = second
		return nil
	}); err != nil {
		t.Fatalf("config update failed: %v", err)
	}

	reload2Done := make(chan error, 1)
	go func() {
		reload2Done <- m.Reload()
	}()

	// Let the first reload finish; the second must run strictly after it.
	close(release)
	if err := <-reload1Done; err != nil {
		t.Fatalf("first Reload failed: %v", err)
	}
	if err := <-reload2Done; err != nil {
		t.Fatalf("second Reload failed: %v", err)
	}

	// The running instance must belong to the final config set.
	p, ok := m.GetProxyInstance(initial.ID)
	if !ok {
		t.Fatalf("proxy %s missing after the reloads", initial.ID)
	}
	if p.ListenAddr != second {
		t.Errorf("running instance listens on %s, want the final set's %s", p.ListenAddr, second)
	}
	if p.Stats.GetStatus() != "Running" {
		t.Errorf("final instance status = %q, want Running", p.Stats.GetStatus())
	}

	// No superseded instance may keep its listener.
	if conn, err := net.DialTimeout("tcp", first, 500*time.Millisecond); err == nil {
		conn.Close()
		t.Errorf("superseded instance from the first Reload still listens on %s", first)
	}
}

// TestReloadAfterShutdownDoesNotRestartProxiesOrMonitor verifies that a
// Reload or Initialize after Shutdown is a no-op: no proxy may be started
// again and no health-monitor goroutine may come back.
func TestReloadAfterShutdownDoesNotRestartProxiesOrMonitor(t *testing.T) {
	m, _ := newPersistTestManager(t)

	cfg := config.ProxyConfig{
		ID:         "after-shutdown",
		Name:       "After Shutdown",
		ListenAddr: freeListenAddr(t),
		TargetAddr: "192.168.178.196:502",
		Enabled:    true,
	}
	if err := m.AddProxy(cfg, true); err != nil {
		t.Fatalf("AddProxy failed: %v", err)
	}
	if err := m.StartProxy(cfg.ID); err != nil {
		t.Fatalf("StartProxy failed: %v", err)
	}

	m.Shutdown()

	if err := m.Reload(); err != nil {
		t.Fatalf("Reload after Shutdown failed: %v", err)
	}
	m.Initialize()

	p, ok := m.GetProxyInstance(cfg.ID)
	if !ok {
		t.Fatalf("proxy %s missing after Shutdown", cfg.ID)
	}
	if p.Stats.GetStatus() != "Stopped" {
		t.Errorf("proxy status after Shutdown + Reload + Initialize = %q, want Stopped", p.Stats.GetStatus())
	}

	m.healthMu.Lock()
	monitorRunning := m.healthCancel != nil
	m.healthMu.Unlock()
	if monitorRunning {
		t.Error("health monitor is running after Shutdown + Reload + Initialize, want it stopped")
	}
}
