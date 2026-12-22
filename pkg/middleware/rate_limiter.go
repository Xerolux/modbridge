// Copyright (c) 2026 Xerolux. All rights reserved.
// ModBridge — Modbus TCP Proxy Manager
// Created by Xerolux
// https://github.com/Xerolux/modbridge

package middleware

import (
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

// maxClients limits the number of tracked IPs to prevent unbounded memory growth.
const maxClients = 10000

// RateLimiter implements a token bucket rate limiter
type RateLimiter struct {
	clients        map[string]*clientLimiter
	mu             sync.RWMutex
	rate           int
	burst          int
	trustedProxies []*net.IPNet
	unlimited      bool
	stop           chan struct{}
	wg             sync.WaitGroup
}

type clientLimiter struct {
	// lastSeen is guarded by RateLimiter.mu and drives LRU eviction.
	lastSeen time.Time

	tokens     float64
	lastRefill time.Time
	mu         sync.Mutex
}

// NewRateLimiter creates a new rate limiter. If MODBRIDGE_TRUSTED_PROXIES is
// set (comma-separated IPs or CIDRs), X-Forwarded-For/X-Real-IP headers are
// only trusted when the direct connection comes from one of those addresses.
// Without trusted proxies the limiter falls back to RemoteAddr to prevent
// clients from spoofing their IP and bypassing the rate limit.
func NewRateLimiter(rate, burst int) *RateLimiter {
	rl := &RateLimiter{
		clients:        make(map[string]*clientLimiter),
		rate:           rate,
		burst:          burst,
		trustedProxies: parseTrustedProxies(),
		stop:           make(chan struct{}),
	}
	rl.wg.Add(1)
	go rl.cleanup()
	return rl
}

// Stop gracefully shuts down the background cleanup goroutine.
func (rl *RateLimiter) Stop() {
	close(rl.stop)
	rl.wg.Wait()
}

// NewUnlimitedRateLimiter returns a rate limiter that never rejects requests.
// It is used when the operator disabled rate limiting in the configuration;
// the instance still participates in the middleware chain and Stop lifecycle.
func NewUnlimitedRateLimiter() *RateLimiter {
	rl := &RateLimiter{
		clients:        make(map[string]*clientLimiter),
		trustedProxies: parseTrustedProxies(),
		unlimited:      true,
		stop:           make(chan struct{}),
	}
	rl.wg.Add(1)
	go rl.cleanup()
	return rl
}

// Rate returns the configured refill rate (requests per minute).
func (rl *RateLimiter) Rate() int {
	return rl.rate
}

// Burst returns the configured bucket burst size.
func (rl *RateLimiter) Burst() int {
	return rl.burst
}

// Unlimited reports whether enforcement is switched off.
func (rl *RateLimiter) Unlimited() bool {
	return rl.unlimited
}

// parseTrustedProxies parses the MODBRIDGE_TRUSTED_PROXIES environment variable.
func parseTrustedProxies() []*net.IPNet {
	raw := strings.TrimSpace(os.Getenv("MODBRIDGE_TRUSTED_PROXIES"))
	if raw == "" {
		return nil
	}

	var result []*net.IPNet
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}

		if ip := net.ParseIP(part); ip != nil {
			bits := 32
			if ip.To4() == nil {
				bits = 128
			}
			result = append(result, &net.IPNet{IP: ip, Mask: net.CIDRMask(bits, bits)})
			continue
		}

		if _, cidr, err := net.ParseCIDR(part); err == nil {
			result = append(result, cidr)
		}
	}
	return result
}

// TrustedProxiesFromEnv returns the proxy networks configured via
// MODBRIDGE_TRUSTED_PROXIES (comma-separated IPs or CIDRs). It returns nil when
// the variable is unset, meaning no proxy headers may be trusted.
func TrustedProxiesFromEnv() []*net.IPNet {
	return parseTrustedProxies()
}

// IsTrustedProxy reports whether addr (a host or host:port address such as
// http.Request.RemoteAddr) belongs to one of the given trusted proxy networks.
func IsTrustedProxy(trusted []*net.IPNet, addr string) bool {
	if len(trusted) == 0 {
		return false
	}

	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}

	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}

	for _, n := range trusted {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// HAIngressPeer is the Home Assistant Supervisor ingress proxy address. In
// add-on mode (MODBRIDGE_HA_INGRESS=1) every request arrives from this peer.
const HAIngressPeer = "172.30.32.2"

// HAIngressUserHeader carries the Supervisor-provided identity of the
// logged-in Home Assistant user. It is only believed when the request comes
// directly from HAIngressPeer and MODBRIDGE_HA_INGRESS is enabled.
const HAIngressUserHeader = "X-Remote-User-Id"

// HAIngressUserPrefix marks an identity derived from the Supervisor header so
// it can never collide with a real network address in rate-limit buckets or
// audit records.
const HAIngressUserPrefix = "ha-user:"

// HAIngressIdentity returns the Supervisor-provided user id for a request
// arriving through the Home Assistant ingress proxy, or "" when add-on mode
// is disabled (MODBRIDGE_HA_INGRESS != 1), the peer is not the ingress proxy,
// or the header is absent. The header is never trusted from any other peer.
func HAIngressIdentity(r *http.Request) string {
	if strings.TrimSpace(os.Getenv("MODBRIDGE_HA_INGRESS")) != "1" {
		return ""
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if host != HAIngressPeer {
		return ""
	}
	return strings.TrimSpace(r.Header.Get(HAIngressUserHeader))
}

// hostOnly strips the port from a host:port address, returning the bare host.
func hostOnly(addr string) string {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return addr
	}
	return host
}

// isTrustedIP reports whether ip belongs to one of the trusted proxy networks.
func isTrustedIP(trusted []*net.IPNet, ip net.IP) bool {
	for _, n := range trusted {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// ClientIPFromRequest resolves the originating client IP of a request for rate
// limiting and audit attribution. When the direct peer (RemoteAddr) is a
// trusted proxy, X-Forwarded-For is walked right-to-left and the first entry
// that parses as an IP address and is not itself a trusted proxy is returned
// (X-Real-IP is consulted only when no X-Forwarded-For entry qualifies); any
// other peer is returned as-is so clients cannot spoof their address. In Home
// Assistant add-on mode the Supervisor-provided X-Remote-User-Id identity
// takes precedence so all ingress users do not share one bucket. The result is
// a valid IP string, an HAIngressUserPrefix identity, or "unknown".
func ClientIPFromRequest(trusted []*net.IPNet, r *http.Request) string {
	if id := HAIngressIdentity(r); id != "" {
		return HAIngressUserPrefix + id
	}

	peer := hostOnly(r.RemoteAddr)
	peerIP := net.ParseIP(peer)

	// Fall back to the direct connection address when the request does not
	// come from a trusted proxy. This prevents clients from spoofing their IP.
	if !IsTrustedProxy(trusted, r.RemoteAddr) {
		if peerIP != nil {
			return peerIP.String()
		}
		return "unknown"
	}

	// Walk X-Forwarded-For right-to-left: entries appended by untrusted hops
	// can be forged by the client, so trusted proxies are skipped from the
	// right until the first untrusted valid IP address is reached. Any
	// unparseable entry terminates the walk so malformed hops cannot smuggle
	// an address further left.
	if xffValues := r.Header.Values("X-Forwarded-For"); len(xffValues) > 0 {
		var parts []string
		for _, v := range xffValues {
			parts = append(parts, strings.Split(v, ",")...)
		}
		for i := len(parts) - 1; i >= 0; i-- {
			candidate := strings.TrimSpace(parts[i])
			if candidate == "" {
				continue
			}
			ip := net.ParseIP(candidate)
			if ip == nil {
				break
			}
			if isTrustedIP(trusted, ip) {
				continue
			}
			return ip.String()
		}
	}

	// X-Real-IP is set by the immediate proxy only; apply the same validity
	// and trusted filters.
	if xri := r.Header.Get("X-Real-IP"); xri != "" {
		if ip := net.ParseIP(strings.TrimSpace(xri)); ip != nil && !isTrustedIP(trusted, ip) {
			return ip.String()
		}
	}

	// Nothing trustworthy in the headers: attribute the request to the peer.
	if peerIP != nil {
		return peerIP.String()
	}
	return "unknown"
}

// Middleware returns a rate limiting middleware
func (rl *RateLimiter) Middleware(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if rl.unlimited {
			next(w, r)
			return
		}

		ip := rl.getClientIP(r)

		if !rl.allow(ip) {
			http.Error(w, "Rate limit exceeded. Please try again later.", http.StatusTooManyRequests)
			return
		}

		next(w, r)
	}
}

// evictOldestLocked removes the least recently seen client. Callers must hold
// rl.mu. Evicting one entry keeps the map bounded without locking out every
// new client once the capacity is reached.
func (rl *RateLimiter) evictOldestLocked() {
	var oldestIP string
	var oldest time.Time
	for ip, c := range rl.clients {
		if oldestIP == "" || c.lastSeen.Before(oldest) {
			oldestIP = ip
			oldest = c.lastSeen
		}
	}
	if oldestIP != "" {
		delete(rl.clients, oldestIP)
	}
}

// allow checks if the request is allowed
func (rl *RateLimiter) allow(ip string) bool {
	now := time.Now()

	rl.mu.Lock()
	limiter, exists := rl.clients[ip]
	if !exists {
		if len(rl.clients) >= maxClients {
			rl.evictOldestLocked()
		}
		limiter = &clientLimiter{
			tokens:     float64(rl.burst),
			lastRefill: now,
		}
		rl.clients[ip] = limiter
	}
	limiter.lastSeen = now
	rl.mu.Unlock()

	limiter.mu.Lock()
	defer limiter.mu.Unlock()

	// Refill tokens (rl.rate is requests per minute). Fractional tokens are kept
	// so a rate below one token per call interval still accumulates instead of
	// being rounded away.
	if elapsed := now.Sub(limiter.lastRefill).Seconds(); elapsed > 0 {
		limiter.tokens += elapsed * float64(rl.rate) / 60.0
		if limiter.tokens > float64(rl.burst) {
			limiter.tokens = float64(rl.burst)
		}
		limiter.lastRefill = now
	}

	if limiter.tokens >= 1 {
		limiter.tokens--
		return true
	}

	return false
}

// getClientIP extracts the client IP address used to key rate-limit buckets.
// Proxy headers are only used when the direct connection originates from a
// trusted proxy; see ClientIPFromRequest for the resolution rules.
func (rl *RateLimiter) getClientIP(r *http.Request) string {
	return ClientIPFromRequest(rl.trustedProxies, r)
}

// cleanup removes inactive clients
func (rl *RateLimiter) cleanup() {
	defer rl.wg.Done()

	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()

	for {
		select {
		case <-rl.stop:
			return
		case <-ticker.C:
			now := time.Now()
			// Collect stale IPs first (under limiter lock), then delete them.
			var stale []string
			rl.mu.RLock()
			for ip, limiter := range rl.clients {
				limiter.mu.Lock()
				idle := now.Sub(limiter.lastRefill)
				limiter.mu.Unlock()
				if idle > 10*time.Minute {
					stale = append(stale, ip)
				}
			}
			rl.mu.RUnlock()

			if len(stale) > 0 {
				rl.mu.Lock()
				for _, ip := range stale {
					delete(rl.clients, ip)
				}
				rl.mu.Unlock()
			}
		}
	}
}
