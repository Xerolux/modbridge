// Copyright (c) 2026 Xerolux. All rights reserved.
// ModBridge — Modbus TCP Proxy Manager
// Created by Xerolux
// https://github.com/Xerolux/modbridge

package manager

import (
	"testing"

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
