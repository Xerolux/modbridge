// Copyright (c) 2026 Xerolux. All rights reserved.
// ModBridge — Modbus TCP Proxy Manager
// Created by Xerolux
// https://github.com/Xerolux/modbridge

package manager

import (
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"modbridge/pkg/config"
	"modbridge/pkg/logger"
)

// newPersistTestManager returns a manager whose config manager writes to a
// real file in a temporary directory.
func newPersistTestManager(t *testing.T) (*Manager, *config.Manager) {
	t.Helper()
	dir := t.TempDir()
	log, err := logger.NewLogger(dir, 100)
	if err != nil {
		t.Fatalf("Failed to create logger: %v", err)
	}
	t.Cleanup(func() { log.Close() })
	cfgMgr := config.NewManager(filepath.Join(dir, "config.json"))
	return NewManager(cfgMgr, log, nil), cfgMgr
}

// freeListenAddr returns a free local address for a proxy to listen on.
func freeListenAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("failed to reserve a free port: %v", err)
	}
	defer l.Close()
	return l.Addr().String()
}

// waitForEvent reads events until one of the given type arrives.
func waitForEvent(t *testing.T, ch chan interface{}, typ string) map[string]interface{} {
	t.Helper()
	timeout := time.After(2 * time.Second)
	for {
		select {
		case ev := <-ch:
			if m, ok := ev.(map[string]interface{}); ok && m["type"] == typ {
				return m
			}
		case <-timeout:
			t.Fatalf("no %s event received", typ)
		}
	}
}

// TestAddProxyDoesNotInsertWhenPersistFails verifies that a proxy is not added
// to the manager when persisting its config fails, so the runtime map never
// holds a proxy the config rejected.
func TestAddProxyDoesNotInsertWhenPersistFails(t *testing.T) {
	dir := t.TempDir()
	log, err := logger.NewLogger(dir, 100)
	if err != nil {
		t.Fatalf("Failed to create logger: %v", err)
	}
	defer log.Close()

	cfgPath := filepath.Join(dir, "config.json")
	if err := os.Mkdir(cfgPath, 0o755); err != nil {
		t.Fatalf("failed to block the config path: %v", err)
	}
	m := NewManager(config.NewManager(cfgPath), log, nil)

	cfg := config.ProxyConfig{
		ID:         "persist-fail",
		Name:       "Persist Fail",
		ListenAddr: ":5020",
		TargetAddr: "192.168.1.100:502",
		Enabled:    true,
	}

	if err := m.AddProxy(cfg, true); err == nil {
		t.Fatal("AddProxy should fail when the config cannot be persisted")
	}

	m.mu.RLock()
	_, exists := m.proxies[cfg.ID]
	m.mu.RUnlock()
	if exists {
		t.Error("proxy was inserted into the manager despite failed persist")
	}
}

// TestStartProxyBroadcastsPersistedEnabledState verifies that the
// proxy_started event reports the enabled state that is on disk after the
// start, not the stale pre-start value.
func TestStartProxyBroadcastsPersistedEnabledState(t *testing.T) {
	m, _ := newPersistTestManager(t)

	cfg := config.ProxyConfig{
		ID:         "start-broadcast",
		Name:       "Start Broadcast",
		ListenAddr: freeListenAddr(t),
		TargetAddr: "192.168.178.196:502",
		Enabled:    false,
	}
	if err := m.AddProxy(cfg, true); err != nil {
		t.Fatalf("AddProxy failed: %v", err)
	}

	sub := m.GetProxyEventsSubscription()
	defer m.UnsubscribeProxyEvents(sub)

	if err := m.StartProxy(cfg.ID); err != nil {
		t.Fatalf("StartProxy failed: %v", err)
	}

	ev := waitForEvent(t, sub, "proxy_started")
	proxy, ok := ev["proxy"].(map[string]interface{})
	if !ok {
		t.Fatalf("event carries no proxy status: %v", ev)
	}
	if proxy["enabled"] != true {
		t.Errorf("proxy_started event reports enabled = %v, want true (persisted state)", proxy["enabled"])
	}
}

// TestStopProxyBroadcastsPersistedEnabledState verifies that the
// proxy_stopped event reports the enabled state that is on disk after the
// stop, not the stale pre-stop value.
func TestStopProxyBroadcastsPersistedEnabledState(t *testing.T) {
	m, _ := newPersistTestManager(t)

	cfg := config.ProxyConfig{
		ID:         "stop-broadcast",
		Name:       "Stop Broadcast",
		ListenAddr: freeListenAddr(t),
		TargetAddr: "192.168.178.196:502",
		Enabled:    true,
	}
	if err := m.AddProxy(cfg, true); err != nil {
		t.Fatalf("AddProxy failed: %v", err)
	}

	sub := m.GetProxyEventsSubscription()
	defer m.UnsubscribeProxyEvents(sub)

	if err := m.StopProxy(cfg.ID); err != nil {
		t.Fatalf("StopProxy failed: %v", err)
	}

	ev := waitForEvent(t, sub, "proxy_stopped")
	proxy, ok := ev["proxy"].(map[string]interface{})
	if !ok {
		t.Fatalf("event carries no proxy status: %v", ev)
	}
	if proxy["enabled"] != false {
		t.Errorf("proxy_stopped event reports enabled = %v, want false (persisted state)", proxy["enabled"])
	}
}

// TestStopAllPersistPersistsDisabledConfig verifies that StopAllPersist stops
// the running instances and persists Enabled=false for every proxy, mirroring
// what a single-proxy stop persists.
func TestStopAllPersistPersistsDisabledConfig(t *testing.T) {
	m, cfgMgr := newPersistTestManager(t)

	listen := freeListenAddr(t)
	running := config.ProxyConfig{
		ID:         "stop-all-running",
		Name:       "Stop All Running",
		ListenAddr: listen,
		TargetAddr: "192.168.178.196:502",
		Enabled:    true,
	}
	stopped := config.ProxyConfig{
		ID:         "stop-all-stopped",
		Name:       "Stop All Already Stopped",
		ListenAddr: freeListenAddr(t),
		TargetAddr: "192.168.178.196:502",
		Enabled:    true,
	}
	for _, cfg := range []config.ProxyConfig{running, stopped} {
		if err := m.AddProxy(cfg, true); err != nil {
			t.Fatalf("AddProxy(%s) failed: %v", cfg.ID, err)
		}
	}
	if err := m.StartProxy(running.ID); err != nil {
		t.Fatalf("StartProxy failed: %v", err)
	}

	if err := m.StopAllPersist(); err != nil {
		t.Fatalf("StopAllPersist failed: %v", err)
	}

	// The running instance must actually be stopped.
	p, ok := m.GetProxyInstance(running.ID)
	if !ok {
		t.Fatalf("proxy %s missing from manager", running.ID)
	}
	if p.Stats.GetStatus() != "Stopped" {
		t.Errorf("proxy status after StopAllPersist = %q, want Stopped", p.Stats.GetStatus())
	}

	// Enabled=false must be persisted for every proxy.
	for _, pc := range cfgMgr.Get().Proxies {
		if pc.Enabled {
			t.Errorf("config still has %s enabled after StopAllPersist", pc.ID)
		}
	}
}

// TestUpdateProxyBroadcastsPersistedConfigFields verifies that the
// proxy_updated event reflects the persisted config, not the pre-update one.
func TestUpdateProxyBroadcastsPersistedConfigFields(t *testing.T) {
	m, _ := newPersistTestManager(t)

	initial := config.ProxyConfig{
		ID:          "update-broadcast",
		Name:        "Initial",
		ListenAddr:  freeListenAddr(t),
		TargetAddr:  "192.168.178.196:502",
		Description: "old description",
		MaxRetries:  3,
	}
	if err := m.AddProxy(initial, true); err != nil {
		t.Fatalf("AddProxy failed: %v", err)
	}

	sub := m.GetProxyEventsSubscription()
	defer m.UnsubscribeProxyEvents(sub)

	updated := initial
	updated.Description = "new description"
	updated.MaxRetries = 7
	if err := m.UpdateProxy(updated); err != nil {
		t.Fatalf("UpdateProxy failed: %v", err)
	}

	ev := waitForEvent(t, sub, "proxy_updated")
	proxy, ok := ev["proxy"].(map[string]interface{})
	if !ok {
		t.Fatalf("event carries no proxy status: %v", ev)
	}
	if proxy["description"] != "new description" {
		t.Errorf("proxy_updated event reports description = %v, want the persisted value", proxy["description"])
	}
	if proxy["max_retries"] != 7 {
		t.Errorf("proxy_updated event reports max_retries = %v, want the persisted value 7", proxy["max_retries"])
	}
}
