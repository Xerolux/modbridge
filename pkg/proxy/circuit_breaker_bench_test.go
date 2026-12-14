// Copyright (c) 2026 Xerolux. All rights reserved.
// ModBridge — Modbus TCP Proxy Manager
// Created by Xerolux
// https://github.com/Xerolux/modbridge

package proxy

import (
	"testing"
)

// BenchmarkCircuitBreakerAllowRequestClosed measures the common case: a healthy
// proxy whose breaker stays closed, checked once per client request.
func BenchmarkCircuitBreakerAllowRequestClosed(b *testing.B) {
	cb := NewCircuitBreaker(DefaultCircuitBreakerConfig())

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if !cb.AllowRequest() {
			b.Fatal("closed breaker rejected a request")
		}
	}
}

// BenchmarkCircuitBreakerAllowRequestClosedParallel is the same check under
// contention, as with many concurrent client connections.
func BenchmarkCircuitBreakerAllowRequestClosedParallel(b *testing.B) {
	cb := NewCircuitBreaker(DefaultCircuitBreakerConfig())

	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			if !cb.AllowRequest() {
				b.Fatal("closed breaker rejected a request")
			}
		}
	})
}

// BenchmarkCircuitBreakerFullCycle keeps the state machine itself honest: a
// request that is admitted, succeeds, and is counted.
func BenchmarkCircuitBreakerFullCycle(b *testing.B) {
	cb := NewCircuitBreaker(DefaultCircuitBreakerConfig())

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if !cb.AllowRequest() {
			b.Fatal("closed breaker rejected a request")
		}
		cb.RecordSuccess()
	}
}
