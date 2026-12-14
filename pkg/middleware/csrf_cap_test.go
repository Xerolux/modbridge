// Copyright (c) 2026 Xerolux. All rights reserved.
// ModBridge — Modbus TCP Proxy Manager
// Created by Xerolux
// https://github.com/Xerolux/modbridge

package middleware

import (
	"fmt"
	"testing"
)

// TestGenerateTokenCapsTokenMap verifies that the token map stays bounded when
// more distinct sessions request tokens than the cap allows.
func TestGenerateTokenCapsTokenMap(t *testing.T) {
	m := NewCSRFMiddleware("secret")
	defer m.Stop()

	total := maxCSRFEntries + 10
	for i := 0; i < total; i++ {
		id := fmt.Sprintf("session-%d", i)
		if m.GenerateToken(id) == "" {
			t.Fatalf("GenerateToken returned an empty token for %s", id)
		}
	}

	m.mu.Lock()
	size := len(m.csrfTokens)
	m.mu.Unlock()

	if size > maxCSRFEntries {
		t.Errorf("token map holds %d entries, want at most %d", size, maxCSRFEntries)
	}
}

// TestGenerateTokenEvictsLeastRecentlyUsed verifies that eviction targets the
// least recently used sessions and spares the session that is currently
// making requests.
func TestGenerateTokenEvictsLeastRecentlyUsed(t *testing.T) {
	m := NewCSRFMiddleware("secret")
	defer m.Stop()

	tokens := make(map[string]string, maxCSRFEntries)
	for i := 0; i < maxCSRFEntries; i++ {
		id := fmt.Sprintf("session-%d", i)
		tokens[id] = m.GenerateToken(id)
	}

	// A session that keeps making requests: validating its token marks it as
	// recently used even though it is the oldest by creation time.
	if !m.ValidateToken("session-0", tokens["session-0"]) {
		t.Fatal("active session token rejected before eviction")
	}

	// Three new sessions force three evictions.
	for i := 0; i < 3; i++ {
		if m.GenerateToken(fmt.Sprintf("new-%d", i)) == "" {
			t.Fatalf("GenerateToken returned an empty token for new-%d", i)
		}
	}

	// The active session must keep its token despite being the oldest.
	if !m.ValidateToken("session-0", tokens["session-0"]) {
		t.Error("token of the recently used session was evicted")
	}

	// The least recently used sessions are the ones that were evicted.
	for i := 1; i <= 3; i++ {
		id := fmt.Sprintf("session-%d", i)
		if m.ValidateToken(id, tokens[id]) {
			t.Errorf("%s was not evicted although it is among the least recently used", id)
		}
	}
}

// TestGenerateTokenReissuesAfterEviction verifies that an evicted session
// simply receives a fresh token instead of being locked out.
func TestGenerateTokenReissuesAfterEviction(t *testing.T) {
	m := NewCSRFMiddleware("secret")
	defer m.Stop()

	first := m.GenerateToken("session-evicted")
	if first == "" {
		t.Fatal("GenerateToken returned an empty token")
	}

	for i := 0; i < maxCSRFEntries; i++ {
		m.GenerateToken(fmt.Sprintf("flood-%d", i))
	}

	second := m.GenerateToken("session-evicted")
	if second == "" {
		t.Fatal("GenerateToken returned an empty token after eviction")
	}
	if !m.ValidateToken("session-evicted", second) {
		t.Error("reissued token does not validate")
	}
}
