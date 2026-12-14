// Copyright (c) 2026 Xerolux. All rights reserved.
// ModBridge — Modbus TCP Proxy Manager
// Created by Xerolux
// https://github.com/Xerolux/modbridge

package logger

import (
	"sync"
	"testing"
)

// A broadcast that races with Unsubscribe must never send on a closed channel,
// which would panic the whole process.
func TestLogBroadcastWithConcurrentUnsubscribe(t *testing.T) {
	l, err := NewLogger(t.TempDir(), 100)
	if err != nil {
		t.Fatalf("NewLogger: %v", err)
	}
	defer l.Close()

	var wg sync.WaitGroup
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 500; i++ {
				l.Unsubscribe(l.Subscribe())
			}
		}()
	}
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 500; i++ {
				l.Info("proxy-a", "message")
			}
		}()
	}
	wg.Wait()
}

// A proxy ID must never place its log file outside the log directory.
func TestGetLogFile_RejectsPathOutsideLogDir(t *testing.T) {
	l, err := NewLogger(t.TempDir(), 10)
	if err != nil {
		t.Fatalf("NewLogger: %v", err)
	}
	defer l.Close()

	lf, err := l.getLogFile("a/../../escaped")
	if err == nil || lf != nil {
		t.Fatalf("expected an error for an escaping proxy ID, got lf=%v err=%v", lf, err)
	}
}
