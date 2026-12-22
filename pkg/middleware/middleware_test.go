// Copyright (c) 2026 Xerolux. All rights reserved.
// ModBridge — Modbus TCP Proxy Manager
// Created by Xerolux
// https://github.com/Xerolux/modbridge

package middleware

import (
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"modbridge/pkg/config"
)

func TestValidateProxyConfig(t *testing.T) {
	v := NewValidator()

	t.Run("Valid config", func(t *testing.T) {
		cfg := config.ProxyConfig{
			ID:                "test-id",
			Name:              "Test Proxy",
			ListenAddr:        ":5020",
			TargetAddr:        "192.168.1.100:502",
			ConnectionTimeout: 10,
			ReadTimeout:       30,
			MaxRetries:        3,
			MaxReadSize:       100,
		}

		err := v.ValidateProxyConfig(cfg)
		if err != nil {
			t.Errorf("Valid config failed validation: %v", err)
		}
	})

	t.Run("Empty name", func(t *testing.T) {
		cfg := config.ProxyConfig{
			ID:         "test-id",
			ListenAddr: ":5020",
			TargetAddr: "192.168.1.100:502",
		}

		err := v.ValidateProxyConfig(cfg)
		if err == nil {
			t.Error("Expected error for empty name")
		}
	})

	t.Run("Invalid port", func(t *testing.T) {
		cfg := config.ProxyConfig{
			ID:         "test-id",
			Name:       "Test Proxy",
			ListenAddr: ":99999",
			TargetAddr: "192.168.1.100:502",
		}

		err := v.ValidateProxyConfig(cfg)
		if err == nil {
			t.Error("Expected error for invalid port")
		}
	})

	t.Run("Timeout too high", func(t *testing.T) {
		cfg := config.ProxyConfig{
			ID:                "test-id",
			Name:              "Test Proxy",
			ListenAddr:        ":5020",
			TargetAddr:        "192.168.1.100:502",
			ConnectionTimeout: 500,
			ReadTimeout:       600,
		}

		err := v.ValidateProxyConfig(cfg)
		if err == nil {
			t.Error("Expected error for timeout too high")
		}
	})

	t.Run("Too many retries", func(t *testing.T) {
		cfg := config.ProxyConfig{
			ID:         "test-id",
			Name:       "Test Proxy",
			ListenAddr: ":5020",
			TargetAddr: "192.168.1.100:502",
			MaxRetries: 20,
		}

		err := v.ValidateProxyConfig(cfg)
		if err == nil {
			t.Error("Expected error for too many retries")
		}
	})

	t.Run("Negative connect delay", func(t *testing.T) {
		cfg := config.ProxyConfig{
			ID:             "test-id",
			Name:           "Test Proxy",
			ListenAddr:     ":5020",
			TargetAddr:     "192.168.1.100:502",
			ConnectDelayMs: -1,
		}

		err := v.ValidateProxyConfig(cfg)
		if err == nil {
			t.Error("Expected error for negative connect delay")
		}
	})

	t.Run("Connect delay too high", func(t *testing.T) {
		cfg := config.ProxyConfig{
			ID:             "test-id",
			Name:           "Test Proxy",
			ListenAddr:     ":5020",
			TargetAddr:     "192.168.1.100:502",
			ConnectDelayMs: 60001,
		}

		err := v.ValidateProxyConfig(cfg)
		if err == nil {
			t.Error("Expected error for connect delay too high")
		}
	})

	t.Run("Valid connect delay (Huawei typical)", func(t *testing.T) {
		cfg := config.ProxyConfig{
			ID:                "test-id",
			Name:              "Test Proxy",
			ListenAddr:        ":5020",
			TargetAddr:        "192.168.1.100:502",
			ConnectionTimeout: 10,
			ReadTimeout:       30,
			ConnectDelayMs:    300,
		}

		err := v.ValidateProxyConfig(cfg)
		if err != nil {
			t.Errorf("Valid connect delay failed validation: %v", err)
		}
	})

	t.Run("Invalid address format", func(t *testing.T) {
		cfg := config.ProxyConfig{
			ID:         "test-id",
			Name:       "Test Proxy",
			ListenAddr: "invalid-address",
			TargetAddr: "192.168.1.100:502",
		}

		err := v.ValidateProxyConfig(cfg)
		if err == nil {
			t.Error("Expected error for invalid address format")
		}
	})
}

func TestValidateAddress(t *testing.T) {
	v := NewValidator()

	t.Run("Valid port only", func(t *testing.T) {
		err := v.validateAddress(":5020")
		if err != nil {
			t.Errorf("Valid port address failed: %v", err)
		}
	})

	t.Run("Valid IP:Port", func(t *testing.T) {
		err := v.validateAddress("192.168.1.100:502")
		if err != nil {
			t.Errorf("Valid IP:Port address failed: %v", err)
		}
	})

	t.Run("Valid Hostname:Port", func(t *testing.T) {
		err := v.validateAddress("localhost:5020")
		if err != nil {
			t.Errorf("Valid Hostname:Port address failed: %v", err)
		}
	})

	t.Run("Empty address", func(t *testing.T) {
		err := v.validateAddress("")
		if err == nil {
			t.Error("Expected error for empty address")
		}
	})

	t.Run("Invalid hostname", func(t *testing.T) {
		err := v.validateAddress("invalid host name:5020")
		if err == nil {
			t.Error("Expected error for invalid hostname")
		}
	})
}

func TestRateLimiter(t *testing.T) {
	rl := NewRateLimiter(10, 20)

	t.Run("Allow within limit", func(t *testing.T) {
		for i := 0; i < 10; i++ {
			if !rl.allow("test-ip") {
				t.Errorf("Request %d should be allowed", i)
			}
		}
	})

	t.Run("Exceed limit", func(t *testing.T) {
		allowed := true
		for i := 0; i < 30; i++ {
			if !rl.allow("test-ip2") {
				allowed = false
				break
			}
		}
		if allowed {
			t.Error("Expected rate limit to be exceeded")
		}
	})

	t.Run("Different IPs independent", func(t *testing.T) {
		for i := 0; i < 10; i++ {
			if !rl.allow("ip1") {
				t.Error("IP1 should be allowed")
			}
			if !rl.allow("ip2") {
				t.Error("IP2 should be allowed")
			}
		}
	})
}

func TestRateLimiterGetClientIP(t *testing.T) {
	rl := NewRateLimiter(10, 20)

	t.Run("x-forwarded-for ignored without trusted proxy", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/", nil)
		req.RemoteAddr = "192.0.2.1:12345"
		req.Header.Set("X-Forwarded-For", "203.0.113.10, 198.51.100.1")
		if got := rl.getClientIP(req); got != "192.0.2.1" {
			t.Fatalf("expected RemoteAddr, got %q", got)
		}
	})

	t.Run("x-real-ip ignored without trusted proxy", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/", nil)
		req.RemoteAddr = "192.0.2.1:12345"
		req.Header.Set("X-Real-IP", "198.51.100.20")
		if got := rl.getClientIP(req); got != "192.0.2.1" {
			t.Fatalf("expected RemoteAddr, got %q", got)
		}
	})

	t.Run("proxy headers used with trusted proxy", func(t *testing.T) {
		rl := &RateLimiter{
			clients:        make(map[string]*clientLimiter),
			rate:           10,
			burst:          20,
			trustedProxies: []*net.IPNet{{IP: net.ParseIP("10.0.0.1"), Mask: net.CIDRMask(32, 32)}},
		}
		req := httptest.NewRequest("GET", "/", nil)
		req.RemoteAddr = "10.0.0.1:12345"
		req.Header.Set("X-Forwarded-For", "203.0.113.10, 10.0.0.1")
		if got := rl.getClientIP(req); got != "203.0.113.10" {
			t.Fatalf("expected first untrusted forwarded IP, got %q", got)
		}
	})

	t.Run("x-real-ip used with trusted proxy", func(t *testing.T) {
		rl := &RateLimiter{
			clients:        make(map[string]*clientLimiter),
			rate:           10,
			burst:          20,
			trustedProxies: []*net.IPNet{{IP: net.ParseIP("10.0.0.1"), Mask: net.CIDRMask(32, 32)}},
		}
		req := httptest.NewRequest("GET", "/", nil)
		req.RemoteAddr = "10.0.0.1:12345"
		req.Header.Set("X-Real-IP", "198.51.100.20")
		if got := rl.getClientIP(req); got != "198.51.100.20" {
			t.Fatalf("expected X-Real-IP, got %q", got)
		}
	})

	t.Run("intermediate trusted proxies skipped", func(t *testing.T) {
		rl := &RateLimiter{
			clients: make(map[string]*clientLimiter),
			rate:    10,
			burst:   20,
			trustedProxies: []*net.IPNet{
				{IP: net.ParseIP("10.0.0.0"), Mask: net.CIDRMask(24, 32)},
			},
		}
		req := httptest.NewRequest("GET", "/", nil)
		req.RemoteAddr = "10.0.0.1:12345"
		req.Header.Set("X-Forwarded-For", "203.0.113.10, 10.0.0.5")
		if got := rl.getClientIP(req); got != "203.0.113.10" {
			t.Fatalf("expected address beyond trusted chain, got %q", got)
		}
	})

	t.Run("invalid x-forwarded-for entries rejected", func(t *testing.T) {
		rl := &RateLimiter{
			clients: make(map[string]*clientLimiter),
			rate:    10,
			burst:   20,
			trustedProxies: []*net.IPNet{
				{IP: net.ParseIP("10.0.0.0"), Mask: net.CIDRMask(24, 32)},
			},
		}
		req := httptest.NewRequest("GET", "/", nil)
		req.RemoteAddr = "10.0.0.1:12345"
		req.Header.Set("X-Forwarded-For", "not-an-ip, garbage2, 10.0.0.5")
		if got := rl.getClientIP(req); got != "10.0.0.1" {
			t.Fatalf("expected trusted peer as fallback, got %q", got)
		}
	})

	t.Run("client cannot spoof through untrusted chain", func(t *testing.T) {
		rl := &RateLimiter{
			clients:        make(map[string]*clientLimiter),
			rate:           10,
			burst:          20,
			trustedProxies: []*net.IPNet{{IP: net.ParseIP("10.0.0.1"), Mask: net.CIDRMask(32, 32)}},
		}
		req := httptest.NewRequest("GET", "/", nil)
		req.RemoteAddr = "10.0.0.1:12345"
		req.Header.Set("X-Forwarded-For", "6.6.6.6, 198.51.100.1")
		if got := rl.getClientIP(req); got != "198.51.100.1" {
			t.Fatalf("expected right-most untrusted entry, got %q", got)
		}
	})

	t.Run("remote-addr-with-port", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/", nil)
		req.RemoteAddr = "192.0.2.55:54321"
		if got := rl.getClientIP(req); got != "192.0.2.55" {
			t.Fatalf("expected stripped remote address, got %q", got)
		}
	})
}

func TestRateLimiterHAIngressIdentity(t *testing.T) {
	rl := NewRateLimiter(60, 100)

	t.Run("header ignored when ha ingress disabled", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/", nil)
		req.RemoteAddr = "172.30.32.2:12345"
		req.Header.Set("X-Remote-User-Id", "user-a")
		if got := rl.getClientIP(req); got != "172.30.32.2" {
			t.Fatalf("expected ingress peer address without MODBRIDGE_HA_INGRESS, got %q", got)
		}
	})

	t.Run("header ignored from any other peer", func(t *testing.T) {
		t.Setenv("MODBRIDGE_HA_INGRESS", "1")
		req := httptest.NewRequest("GET", "/", nil)
		req.RemoteAddr = "192.0.2.1:12345"
		req.Header.Set("X-Remote-User-Id", "user-a")
		if got := rl.getClientIP(req); got != "192.0.2.1" {
			t.Fatalf("expected peer address for non-ingress peer, got %q", got)
		}
	})

	t.Run("identity keyed on supervisor header", func(t *testing.T) {
		t.Setenv("MODBRIDGE_HA_INGRESS", "1")
		req := httptest.NewRequest("GET", "/", nil)
		req.RemoteAddr = "172.30.32.2:12345"
		req.Header.Set("X-Remote-User-Id", "user-a")
		if got := rl.getClientIP(req); got != "ha-user:user-a" {
			t.Fatalf("expected ha-user identity, got %q", got)
		}
	})

	t.Run("users get independent buckets", func(t *testing.T) {
		t.Setenv("MODBRIDGE_HA_INGRESS", "1")
		single := NewRateLimiter(1, 2)
		mk := func(user string) *http.Request {
			req := httptest.NewRequest("GET", "/", nil)
			req.RemoteAddr = "172.30.32.2:12345"
			req.Header.Set("X-Remote-User-Id", user)
			return req
		}
		// Exhaust user-a's bucket.
		for i := 0; i < 2; i++ {
			if !single.allow(single.getClientIP(mk("user-a"))) {
				t.Fatalf("request %d for user-a should be allowed", i)
			}
		}
		if single.allow(single.getClientIP(mk("user-a"))) {
			t.Fatal("user-a bucket should be exhausted")
		}
		// user-b must not share user-a's bucket despite the same peer address.
		if !single.allow(single.getClientIP(mk("user-b"))) {
			t.Fatal("user-b should be allowed independently of user-a")
		}
	})

	t.Run("empty header falls back to peer", func(t *testing.T) {
		t.Setenv("MODBRIDGE_HA_INGRESS", "1")
		req := httptest.NewRequest("GET", "/", nil)
		req.RemoteAddr = "172.30.32.2:12345"
		req.Header.Set("X-Remote-User-Id", "   ")
		if got := rl.getClientIP(req); got != "172.30.32.2" {
			t.Fatalf("expected peer fallback for empty identity, got %q", got)
		}
	})
}

func TestCache(t *testing.T) {
	// Use a reasonable TTL (1 second) instead of 1ns
	cache := NewCache(1 * time.Second)

	t.Run("Set and Get", func(t *testing.T) {
		cache.Set("key1", "value1")
		val, found := cache.Get("key1")
		if !found {
			t.Error("Value not found in cache")
		}
		if val != "value1" {
			t.Errorf("Expected value1, got %v", val)
		}
	})

	t.Run("Get non-existent", func(t *testing.T) {
		_, found := cache.Get("non-existent")
		if found {
			t.Error("Non-existent key should not be found")
		}
	})

	t.Run("Delete", func(t *testing.T) {
		cache.Set("key2", "value2")
		cache.Delete("key2")
		_, found := cache.Get("key2")
		if found {
			t.Error("Deleted key should not be found")
		}
	})

	t.Run("Clear", func(t *testing.T) {
		cache.Set("key3", "value3")
		cache.Clear()
		if cache.Size() != 0 {
			t.Errorf("Expected cache size 0, got %d", cache.Size())
		}
	})
}

func TestValidatePort(t *testing.T) {
	v := NewValidator()

	t.Run("Valid port only", func(t *testing.T) {
		err := v.ValidatePort(":8080")
		if err != nil {
			t.Errorf("Valid port failed: %v", err)
		}
	})

	t.Run("Valid IP:Port", func(t *testing.T) {
		err := v.ValidatePort("127.0.0.1:8080")
		if err != nil {
			t.Errorf("Valid IP:Port failed: %v", err)
		}
	})

	t.Run("Valid Hostname:Port", func(t *testing.T) {
		err := v.ValidatePort("localhost:8080")
		if err != nil {
			t.Errorf("Valid Hostname:Port failed: %v", err)
		}
	})

	t.Run("Empty port", func(t *testing.T) {
		err := v.ValidatePort("")
		if err == nil {
			t.Error("Expected error for empty port")
		}
	})

	t.Run("Invalid port number", func(t *testing.T) {
		err := v.ValidatePort(":99999")
		if err == nil {
			t.Error("Expected error for invalid port number")
		}
	})

	t.Run("Port too low", func(t *testing.T) {
		err := v.ValidatePort(":0")
		if err == nil {
			t.Error("Expected error for port 0")
		}
	})

	t.Run("Invalid format", func(t *testing.T) {
		err := v.ValidatePort("invalid")
		if err == nil {
			t.Error("Expected error for invalid format")
		}
	})
}

func TestRateLimiterPerMinuteRefill(t *testing.T) {
	rl := NewRateLimiter(60, 1)
	defer rl.Stop()

	if !rl.allow("client") {
		t.Fatal("initial burst token should be allowed")
	}
	if rl.allow("client") {
		t.Fatal("second immediate request should be rejected")
	}

	// Simulate 500ms elapsed: at 60 req/min (1 req/sec), only 0.5 tokens refill,
	// so the request must still be rejected (would have refilled 30 tokens under per-sec bug).
	rl.mu.RLock()
	cl := rl.clients["client"]
	rl.mu.RUnlock()
	cl.mu.Lock()
	cl.lastRefill = cl.lastRefill.Add(-500 * time.Millisecond)
	cl.mu.Unlock()

	if rl.allow("client") {
		t.Fatal("60 req/min should not refill a full token in 500ms")
	}

	// Simulate another 600ms elapsed (total 1.1s): >1 token refilled.
	cl.mu.Lock()
	cl.lastRefill = cl.lastRefill.Add(-600 * time.Millisecond)
	cl.mu.Unlock()

	if !rl.allow("client") {
		t.Fatal("60 req/min should refill >=1 token after >1s")
	}
}
