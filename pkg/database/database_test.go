// Copyright (c) 2026 Xerolux. All rights reserved.
// ModBridge — Modbus TCP Proxy Manager
// Created by Xerolux
// https://github.com/Xerolux/modbridge

package database

import (
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
)

func assertProxyTimeIndexExists(t *testing.T, db *DB) {
	t.Helper()

	var sqlDef string
	err := db.conn.QueryRow(
		`SELECT sql FROM sqlite_master WHERE type = 'index' AND tbl_name = 'connection_history' AND name = 'idx_connection_history_proxy_time'`,
	).Scan(&sqlDef)
	if err != nil {
		t.Fatalf("expected index idx_connection_history_proxy_time on connection_history, got error: %v", err)
	}

	normalized := strings.ToLower(sqlDef)
	if !strings.Contains(normalized, "proxy_id") || !strings.Contains(normalized, "connected_at desc") {
		t.Fatalf("unexpected index definition: %s", sqlDef)
	}
}

func TestConnectionHistoryProxyTimeIndexFreshDB(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "fresh.db")
	db, err := NewDB(dbPath)
	if err != nil {
		t.Fatalf("NewDB failed: %v", err)
	}
	defer db.Close()

	assertProxyTimeIndexExists(t, db)
}

func TestConnectionHistoryProxyTimeIndexExistingDB(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "legacy.db")

	// Simulate a database created before idx_connection_history_proxy_time existed.
	raw, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatalf("sql.Open failed: %v", err)
	}
	legacySchema := `
	CREATE TABLE devices (
		ip TEXT PRIMARY KEY,
		mac TEXT,
		name TEXT,
		first_seen DATETIME NOT NULL,
		last_connect DATETIME NOT NULL,
		request_count INTEGER DEFAULT 0,
		proxy_id TEXT,
		created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
		updated_at DATETIME DEFAULT CURRENT_TIMESTAMP
	);
	CREATE TABLE connection_history (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		device_ip TEXT NOT NULL,
		proxy_id TEXT NOT NULL,
		connected_at DATETIME NOT NULL,
		request_count INTEGER DEFAULT 1,
		FOREIGN KEY (device_ip) REFERENCES devices(ip) ON DELETE CASCADE
	);
	CREATE INDEX idx_connection_history_device ON connection_history(device_ip);
	CREATE INDEX idx_connection_history_time ON connection_history(connected_at);
	CREATE INDEX idx_devices_proxy ON devices(proxy_id);
	`
	if _, err := raw.Exec(legacySchema); err != nil {
		raw.Close()
		t.Fatalf("failed to seed legacy schema: %v", err)
	}
	if err := raw.Close(); err != nil {
		t.Fatalf("failed to close raw db: %v", err)
	}

	db, err := NewDB(dbPath)
	if err != nil {
		t.Fatalf("NewDB on legacy db failed: %v", err)
	}
	defer db.Close()
	assertProxyTimeIndexExists(t, db)
	if err := db.Close(); err != nil {
		t.Fatalf("db.Close failed: %v", err)
	}

	// Reopening must remain idempotent.
	db2, err := NewDB(dbPath)
	if err != nil {
		t.Fatalf("second NewDB on migrated db failed: %v", err)
	}
	defer db2.Close()
	assertProxyTimeIndexExists(t, db2)
}
