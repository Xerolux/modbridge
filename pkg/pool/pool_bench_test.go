// Copyright (c) 2026 Xerolux. All rights reserved.
// ModBridge — Modbus TCP Proxy Manager
// Created by Xerolux
// https://github.com/Xerolux/modbridge

package pool

import (
	"context"
	"net"
	"testing"
	"time"
)

// benchPool returns a pool that always hands out the same idle connection, so
// Get exercises the fast path: take from the channel, return it via Close.
func benchPool(b *testing.B) *Pool {
	b.Helper()
	p, err := NewPool(Config{
		Dialer: func(ctx context.Context) (net.Conn, error) {
			c1, c2 := net.Pipe()
			c2.Close()
			return c1, nil
		},
		InitialSize: 1,
		MaxSize:     1,
	})
	if err != nil {
		b.Fatalf("pool: %v", err)
	}
	b.Cleanup(func() { p.Close() })
	return p
}

// BenchmarkPoolGetFastPath measures Get on a pool with an idle healthy
// connection, the common case for a warm pool serving a busy proxy.
func BenchmarkPoolGetFastPath(b *testing.B) {
	p := benchPool(b)
	ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
	defer cancel()

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		conn, err := p.Get(ctx)
		if err != nil {
			b.Fatalf("get: %v", err)
		}
		conn.Close()
	}
}

// BenchmarkPoolGetFastPathNoDeadline is the fast path with a caller context
// that carries no deadline: the pool must answer from its idle connection
// without deriving a wait context or timer for it.
func BenchmarkPoolGetFastPathNoDeadline(b *testing.B) {
	p := benchPool(b)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		conn, err := p.Get(context.Background())
		if err != nil {
			b.Fatalf("get: %v", err)
		}
		conn.Close()
	}
}

// BenchmarkPoolGetFastPathParallel is the same fast path under contention from
// several goroutines, as with multiple proxy clients sharing a pool.
func BenchmarkPoolGetFastPathParallel(b *testing.B) {
	p := benchPool(b)
	ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
	defer cancel()

	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			conn, err := p.Get(ctx)
			if err != nil {
				b.Fatalf("get: %v", err)
			}
			conn.Close()
		}
	})
}
