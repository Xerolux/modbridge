// Copyright (c) 2026 Xerolux. All rights reserved.
// ModBridge — Modbus TCP Proxy Manager
// Created by Xerolux
// https://github.com/Xerolux/modbridge

package backup

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Options configures automated backups of config and database files.
type Options struct {
	Dir            string
	Interval       time.Duration
	RetentionCount int
	ConfigPath     string
	DatabasePath   string
	BackupConfig   bool
	BackupDatabase bool
	OnLog          func(level, msg string)
}

// ParseInterval parses backup interval strings like "24h", "6h", "daily", "weekly", "hourly".
func ParseInterval(raw string) time.Duration {
	s := strings.ToLower(strings.TrimSpace(raw))
	switch s {
	case "", "daily":
		return 24 * time.Hour
	case "hourly":
		return time.Hour
	case "weekly":
		return 7 * 24 * time.Hour
	}
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 {
		return 24 * time.Hour
	}
	return d
}

// RunOnce creates a timestamped backup directory under opts.Dir and prunes old backups.
func RunOnce(opts Options) error {
	if opts.Dir == "" {
		opts.Dir = "backups"
	}
	if !opts.BackupConfig && !opts.BackupDatabase {
		return nil
	}
	if err := os.MkdirAll(opts.Dir, 0o750); err != nil {
		return fmt.Errorf("create backup dir: %w", err)
	}

	stamp := time.Now().UTC().Format("20060102-150405.000000000")
	destDir := filepath.Join(opts.Dir, "backup-"+stamp)
	if err := os.MkdirAll(destDir, 0o750); err != nil {
		return fmt.Errorf("create snapshot dir: %w", err)
	}

	if opts.BackupConfig && opts.ConfigPath != "" {
		if _, err := os.Stat(opts.ConfigPath); err == nil {
			if err := copyFile(opts.ConfigPath, filepath.Join(destDir, filepath.Base(opts.ConfigPath))); err != nil {
				return fmt.Errorf("backup config: %w", err)
			}
		}
	}
	if opts.BackupDatabase && opts.DatabasePath != "" {
		if _, err := os.Stat(opts.DatabasePath); err == nil {
			if err := copyFile(opts.DatabasePath, filepath.Join(destDir, filepath.Base(opts.DatabasePath))); err != nil {
				return fmt.Errorf("backup database: %w", err)
			}
		}
	}

	if opts.RetentionCount > 0 {
		if err := pruneOldBackups(opts.Dir, opts.RetentionCount); err != nil && opts.OnLog != nil {
			opts.OnLog("WARN", fmt.Sprintf("backup prune warning: %v", err))
		}
	}
	return nil
}

// StartScheduler runs periodic backups until ctx is cancelled.
func StartScheduler(ctx context.Context, opts Options) {
	interval := opts.Interval
	if interval <= 0 {
		interval = 24 * time.Hour
	}

	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := RunOnce(opts); err != nil {
					if opts.OnLog != nil {
						opts.OnLog("ERROR", fmt.Sprintf("Scheduled backup failed: %v", err))
					}
				} else if opts.OnLog != nil {
					opts.OnLog("INFO", fmt.Sprintf("Scheduled backup completed in %s", opts.Dir))
				}
			}
		}
	}()
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	closeErr := out.Close()
	if copyErr != nil {
		return copyErr
	}
	return closeErr
}

func pruneOldBackups(dir string, keep int) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var dirs []string
	for _, e := range entries {
		if e.IsDir() && strings.HasPrefix(e.Name(), "backup-") {
			dirs = append(dirs, e.Name())
		}
	}
	if len(dirs) <= keep {
		return nil
	}
	sort.Strings(dirs)
	for _, old := range dirs[:len(dirs)-keep] {
		if err := os.RemoveAll(filepath.Join(dir, old)); err != nil {
			return err
		}
	}
	return nil
}
