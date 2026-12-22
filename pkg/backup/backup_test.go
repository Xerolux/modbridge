// Copyright (c) 2026 Xerolux. All rights reserved.
// ModBridge — Modbus TCP Proxy Manager
// Created by Xerolux
// https://github.com/Xerolux/modbridge

package backup

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestParseInterval(t *testing.T) {
	if got := ParseInterval("daily"); got != 24*time.Hour {
		t.Fatalf("daily = %v, want 24h", got)
	}
	if got := ParseInterval("6h"); got != 6*time.Hour {
		t.Fatalf("6h = %v, want 6h", got)
	}
	if got := ParseInterval("invalid"); got != 24*time.Hour {
		t.Fatalf("invalid = %v, want 24h fallback", got)
	}
}

func TestRunOnceAndRetention(t *testing.T) {
	tmp := t.TempDir()
	cfgFile := filepath.Join(tmp, "config.json")
	dbFile := filepath.Join(tmp, "modbridge.db")
	backupDir := filepath.Join(tmp, "backups")

	if err := os.WriteFile(cfgFile, []byte(`{"web_port":":8080"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dbFile, []byte("sqlite-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}

	opts := Options{
		Dir:            backupDir,
		RetentionCount: 2,
		ConfigPath:     cfgFile,
		DatabasePath:   dbFile,
		BackupConfig:   true,
		BackupDatabase: true,
	}

	for i := 0; i < 3; i++ {
		if err := RunOnce(opts); err != nil {
			t.Fatalf("RunOnce #%d failed: %v", i, err)
		}
		time.Sleep(2 * time.Millisecond)
	}

	entries, err := os.ReadDir(backupDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("expected 2 retained backups, got %d", len(entries))
	}
}
