// Copyright (c) 2026 Xerolux. All rights reserved.
// ModBridge — Modbus TCP Proxy Manager
// Created by Xerolux
// https://github.com/Xerolux/modbridge

package config

import (
	"os"
	"path/filepath"
	"testing"
)

// breakConfigPath makes the config path unwritable by replacing it with a
// directory: the rename onto it fails and the in-place fallback cannot open a
// directory for writing, so writeConfigFile always fails on this path.
func breakConfigPath(t *testing.T, path string) {
	t.Helper()
	if err := os.Remove(path); err != nil {
		t.Fatalf("failed to remove config file: %v", err)
	}
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatalf("failed to place directory at config path: %v", err)
	}
}

// TestUpdateKeepsInMemoryConfigWhenWriteFails verifies that a failed
// config.json write leaves the previously active config live in memory instead
// of the rejected one.
func TestUpdateKeepsInMemoryConfigWhenWriteFails(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	m := NewManager(path)

	if err := m.Update(func(c *Config) error {
		c.WebPort = ":9999"
		return nil
	}); err != nil {
		t.Fatalf("seeding update failed: %v", err)
	}
	want := m.Get().WebPort
	if want != ":9999" {
		t.Fatalf("seed update did not stick: web_port = %q", want)
	}

	breakConfigPath(t, path)

	if err := m.Update(func(c *Config) error {
		c.WebPort = ":12345"
		return nil
	}); err == nil {
		t.Fatal("Update should fail when the config file cannot be written")
	}

	if got := m.Get().WebPort; got != want {
		t.Errorf("in-memory config diverged after failed write: web_port = %q, want %q", got, want)
	}
}

// TestRollbackKeepsInMemoryConfigWhenWriteFails verifies that a failed
// rollback write keeps the current config active in memory and preserves the
// snapshot so the rollback can be retried.
func TestRollbackKeepsInMemoryConfigWhenWriteFails(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	m := NewManager(path)

	if err := m.Update(func(c *Config) error {
		c.WebPort = ":9999"
		return nil
	}); err != nil {
		t.Fatalf("seeding update failed: %v", err)
	}
	if !m.CanRollback() {
		t.Fatal("no rollback snapshot after update")
	}

	breakConfigPath(t, path)

	if err := m.Rollback(); err == nil {
		t.Fatal("Rollback should fail when the config file cannot be written")
	}

	if got := m.Get().WebPort; got != ":9999" {
		t.Errorf("in-memory config changed after failed rollback: web_port = %q, want %q", got, ":9999")
	}
	if !m.CanRollback() {
		t.Error("rollback snapshot was consumed although the write failed")
	}
}
