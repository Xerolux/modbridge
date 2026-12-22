// Copyright (c) 2026 Xerolux. All rights reserved.
// ModBridge — Modbus TCP Proxy Manager
// Created by Xerolux
// https://github.com/Xerolux/modbridge

package proxy

import (
	"sync"
	"sync/atomic"
	"time"
)

// CircuitBreakerState represents the state of the circuit breaker
type CircuitBreakerState int

const (
	StateClosed   CircuitBreakerState = iota // Normal operation
	StateOpen                                // Failing, reject requests
	StateHalfOpen                            // Testing if recovery is possible
)

// Pacing of the reachability probes that rejected requests ask for while the
// breaker is open (RequestReachabilityProbe). A refused dial costs the target
// nothing, so the first probes come quickly. Every probe round that ends in a
// re-open doubles the pause, so a target that accepts TCP before its Modbus
// application answers is asked less and less often.
const (
	probePauseBase = time.Second
	probePauseMax  = 30 * time.Second
)

// CircuitBreaker implements the circuit breaker pattern to prevent cascading failures
type CircuitBreaker struct {
	mu              sync.RWMutex
	state           CircuitBreakerState
	failureCount    int
	successCount    int
	lastFailureTime time.Time
	lastStateChange time.Time

	threshold        int
	halfOpenAttempts int
	timeout          time.Duration
	successThreshold int

	openCount        int64
	halfOpenInFlight int // probes admitted in half-open state and not yet recorded

	probePause     time.Duration // minimum spacing of two reachability probes
	probePauseBase time.Duration // spacing after a fresh outage
	probePauseMax  time.Duration // spacing after repeated failed probe rounds
	lastProbe      time.Time     // when a rejected request last asked for a probe

	// totalRequests is incremented on every AllowRequest, including the
	// lock-free fast path for closed breakers, so it is an atomic.
	totalRequests    atomic.Int64
	totalFailures    int64
	totalSuccesses   int64
	rejectedRequests int64
	lastResetTime    time.Time
}

// CircuitBreakerConfig holds circuit breaker configuration
type CircuitBreakerConfig struct {
	FailureThreshold int           // Consecutive failures to open circuit (default: 5)
	HalfOpenAttempts int           // Attempts in half-open state (default: 3)
	OpenTimeout      time.Duration // Time in open state (default: 60s)
	SuccessThreshold int           // Successes to close again (default: 2)
}

// DefaultCircuitBreakerConfig returns sensible defaults
func DefaultCircuitBreakerConfig() CircuitBreakerConfig {
	return CircuitBreakerConfig{
		FailureThreshold: 5,
		HalfOpenAttempts: 3,
		OpenTimeout:      60 * time.Second,
		SuccessThreshold: 2,
	}
}

// NewCircuitBreaker creates a new circuit breaker
func NewCircuitBreaker(config CircuitBreakerConfig) *CircuitBreaker {
	if config.FailureThreshold <= 0 {
		config.FailureThreshold = 5
	}
	if config.HalfOpenAttempts <= 0 {
		config.HalfOpenAttempts = 3
	}
	if config.OpenTimeout <= 0 {
		config.OpenTimeout = 60 * time.Second
	}
	if config.SuccessThreshold <= 0 {
		config.SuccessThreshold = 2
	}

	return &CircuitBreaker{
		state:            StateClosed,
		threshold:        config.FailureThreshold,
		halfOpenAttempts: config.HalfOpenAttempts,
		timeout:          config.OpenTimeout,
		successThreshold: config.SuccessThreshold,
		probePause:       probePauseBase,
		probePauseBase:   probePauseBase,
		probePauseMax:    probePauseMax,
		lastResetTime:    time.Now(),
	}
}

// AllowRequest checks if a request should be allowed
func (cb *CircuitBreaker) AllowRequest() bool {
	// Fast path: a closed breaker admits every request and only the counter
	// moves, so the exclusive lock (and the queue behind it) is avoided for
	// the healthy case. Everything that can transition state, reserve a
	// half-open probe slot or reject takes the slow path below.
	cb.mu.RLock()
	if cb.state == StateClosed {
		cb.mu.RUnlock()
		cb.totalRequests.Add(1)
		return true
	}
	cb.mu.RUnlock()

	cb.mu.Lock()
	defer cb.mu.Unlock()

	cb.totalRequests.Add(1)

	effectiveTimeout := cb.adaptiveOpenTimeout()

	if cb.state == StateOpen && time.Since(cb.lastStateChange) > effectiveTimeout {
		cb.transitionToHalfOpen()
	}

	switch cb.state {
	case StateClosed:
		return true
	case StateOpen:
		cb.rejectedRequests++
		return false
	case StateHalfOpen:
		// Allow a bounded number of concurrent probe requests in half-open
		// state (HalfOpenAttempts); each admitted probe must be recorded.
		if cb.halfOpenInFlight >= cb.halfOpenAttempts {
			cb.rejectedRequests++
			return false
		}
		cb.halfOpenInFlight++
		return true
	}

	return false
}

func (cb *CircuitBreaker) adaptiveOpenTimeout() time.Duration {
	backoffMultiplier := time.Duration(1 << min(uint(cb.openCount), 4))
	effective := cb.timeout * backoffMultiplier
	maxTimeout := cb.timeout * 16
	if effective > maxTimeout {
		effective = maxTimeout
	}
	return effective
}

// RecordSuccess records a successful request
func (cb *CircuitBreaker) RecordSuccess() {
	cb.mu.Lock()
	defer cb.mu.Unlock()

	cb.totalSuccesses++

	switch cb.state {
	case StateClosed:
		cb.failureCount = 0
	case StateHalfOpen:
		cb.halfOpenInFlight--
		cb.successCount++
		if cb.successCount >= cb.successThreshold {
			cb.transitionToClosed()
		}
	}
}

// RecordFailure records a failed request
func (cb *CircuitBreaker) RecordFailure() {
	cb.mu.Lock()
	defer cb.mu.Unlock()

	cb.totalFailures++
	cb.lastFailureTime = time.Now()

	switch cb.state {
	case StateClosed:
		cb.failureCount++
		if cb.failureCount >= cb.threshold {
			cb.transitionToOpen()
			cb.resetProbePacing()
		}
	case StateHalfOpen:
		cb.halfOpenInFlight--
		cb.transitionToOpen()
		// The admitted probes failed: ask for the target less often.
		if cb.probePause < cb.probePauseMax {
			cb.probePause = min(cb.probePause*2, cb.probePauseMax)
		}
	}
}

// RequestReachabilityProbe reports whether the caller should dial the target
// now to find out whether it accepts connections again. It answers true only
// while the breaker is open and at most once per probe pause, so a burst of
// rejected requests shares a single dial. The caller ends the open state with
// OnTargetReachable when the dial succeeds; without such a report only the
// adaptive open timeout or the health checker can end it, which turned a
// refusal lasting two seconds into an outage lasting two minutes.
func (cb *CircuitBreaker) RequestReachabilityProbe() bool {
	cb.mu.Lock()
	defer cb.mu.Unlock()

	if cb.state != StateOpen {
		return false
	}
	if !cb.lastProbe.IsZero() && time.Since(cb.lastProbe) < cb.probePause {
		return false
	}
	cb.lastProbe = time.Now()
	return true
}

func (cb *CircuitBreaker) resetProbePacing() {
	cb.probePause = cb.probePauseBase
	cb.lastProbe = time.Time{}
}

// OnTargetReachable reacts to renewed TCP reachability — reported by the
// health checker, or by the probe a rejected request made
// (RequestReachabilityProbe) — without treating it as transaction evidence:
// the adaptive re-open backoff is forgiven and an Open breaker moves to
// HalfOpen so the next real
// client request probes immediately. The breaker still closes only after
// successful requests, so a rebooting device that accepts TCP before its
// Modbus application is ready cannot be flooded by admitted traffic.
func (cb *CircuitBreaker) OnTargetReachable() {
	cb.mu.Lock()
	defer cb.mu.Unlock()

	if cb.state == StateOpen {
		cb.openCount = 0
		cb.transitionToHalfOpen()
	}
}

// GetState returns the current state
func (cb *CircuitBreaker) GetState() CircuitBreakerState {
	cb.mu.RLock()
	defer cb.mu.RUnlock()
	return cb.state
}

// GetMetrics returns current metrics
func (cb *CircuitBreaker) GetMetrics() map[string]interface{} {
	cb.mu.RLock()
	defer cb.mu.RUnlock()

	stateName := "closed"
	switch cb.state {
	case StateOpen:
		stateName = "open"
	case StateHalfOpen:
		stateName = "half-open"
	}

	return map[string]interface{}{
		"state":             stateName,
		"failure_count":     cb.failureCount,
		"success_count":     cb.successCount,
		"total_requests":    cb.totalRequests.Load(),
		"total_failures":    cb.totalFailures,
		"total_successes":   cb.totalSuccesses,
		"rejected_requests": cb.rejectedRequests,
		"last_failure_time": cb.lastFailureTime,
		"last_state_change": cb.lastStateChange,
		"failure_rate":      safeFailureRate(cb.totalFailures, cb.totalRequests.Load()),
		"open_count":        cb.openCount,
		"effective_timeout": cb.adaptiveOpenTimeout(),
	}
}

// Reset resets the circuit breaker to initial state
func (cb *CircuitBreaker) Reset() {
	cb.mu.Lock()
	defer cb.mu.Unlock()

	cb.state = StateClosed
	cb.failureCount = 0
	cb.successCount = 0
	cb.openCount = 0
	cb.halfOpenInFlight = 0
	cb.lastStateChange = time.Now()
	cb.lastResetTime = time.Now()
	cb.resetProbePacing()
}

// safeFailureRate calculates failure rate avoiding division by zero
func safeFailureRate(failures, total int64) float64 {
	if total == 0 {
		return 0
	}
	return float64(failures) / float64(total) * 100
}

// Private transition methods

func (cb *CircuitBreaker) transitionToOpen() {
	cb.state = StateOpen
	cb.openCount++
	cb.lastStateChange = time.Now()
}

func (cb *CircuitBreaker) transitionToHalfOpen() {
	cb.state = StateHalfOpen
	cb.successCount = 0
	cb.halfOpenInFlight = 0
	cb.lastStateChange = time.Now()
}

func (cb *CircuitBreaker) transitionToClosed() {
	cb.state = StateClosed
	cb.failureCount = 0
	cb.successCount = 0
	cb.openCount = 0
	cb.lastStateChange = time.Now()
	cb.resetProbePacing()
}
