// Copyright (c) 2026 Xerolux. All rights reserved.
// ModBridge — Modbus TCP Proxy Manager
// Created by Xerolux
// https://github.com/Xerolux/modbridge

package proxy

import (
	"context"
	"errors"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"modbridge/pkg/logger"
	"modbridge/pkg/modbus"
)

// fakeTarget answers Modbus reads; the test switches it between serving,
// gone (listener closed, every connection reset) and back.
type fakeTarget struct {
	address  string
	mu       sync.Mutex
	listener net.Listener
	clients  map[net.Conn]struct{}
	accepted atomic.Int64
}

func newFakeTarget(t *testing.T) *fakeTarget {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	ft := &fakeTarget{address: ln.Addr().String(), listener: ln, clients: make(map[net.Conn]struct{})}
	ft.serve(ln)
	t.Cleanup(ft.gone)
	return ft
}

func (ft *fakeTarget) serve(ln net.Listener) {
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			ft.mu.Lock()
			ft.clients[conn] = struct{}{}
			ft.mu.Unlock()
			ft.accepted.Add(1)
			go func() {
				defer ft.forget(conn)
				handleMockTarget(conn)
			}()
		}
	}()
}

func (ft *fakeTarget) forget(conn net.Conn) {
	ft.mu.Lock()
	delete(ft.clients, conn)
	ft.mu.Unlock()
	conn.Close()
}

// gone closes the listener and resets every accepted connection: the target
// refuses new connections and the old ones, as a controller does that
// restarts its Modbus server.
func (ft *fakeTarget) gone() {
	ft.mu.Lock()
	defer ft.mu.Unlock()
	ft.listener.Close()
	for conn := range ft.clients {
		conn.Close()
	}
}

// returnTo listens on the same address again.
func (ft *fakeTarget) returnTo(t *testing.T) {
	t.Helper()
	ln, err := net.Listen("tcp", ft.address)
	if err != nil {
		t.Fatalf("target could not return: %v", err)
	}
	ft.mu.Lock()
	ft.listener = ln
	ft.mu.Unlock()
	ft.serve(ln)
}

func (ft *fakeTarget) awaitAccepted(t *testing.T, want int64) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for ft.accepted.Load() != want {
		if time.Now().After(deadline) {
			t.Fatalf("target saw %d connections, want %d", ft.accepted.Load(), want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// unusedAddress returns an address nothing listens on: a free port for the
// proxy to bind, or a target that refuses every connection.
func unusedAddress(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := ln.Addr().String()
	ln.Close()
	return addr
}

// openBreakerProxy returns a proxy that was never started, so that neither
// the health checker nor the pool exist: only allowRequest is under test.
func openBreakerProxy(target string) *ProxyInstance {
	p := NewProxyInstance("breaker-test", "breaker-test", "127.0.0.1:0", target, 0, 1, 1, 0, logger.NewNullLogger(100), nil)
	p.circuitBreaker = NewCircuitBreaker(CircuitBreakerConfig{FailureThreshold: 2, OpenTimeout: time.Hour})
	forceOpen(p.circuitBreaker)
	return p
}

// TestAllowRequestProbesReachableTarget verifies that a request rejected by
// an open breaker dials the target once and is admitted as a half-open probe
// as soon as the target accepts connections again.
func TestAllowRequestProbesReachableTarget(t *testing.T) {
	target := newFakeTarget(t)
	p := openBreakerProxy(target.address)

	if !p.allowRequest() {
		t.Fatal("request was rejected although the target accepts connections")
	}
	if got := p.circuitBreaker.GetState(); got != StateHalfOpen {
		t.Fatalf("breaker state = %v, want half-open", got)
	}

	// The remaining probe slots are admitted without another dial.
	for i := 2; i <= 3; i++ {
		if !p.allowRequest() {
			t.Fatalf("half-open probe %d was rejected", i)
		}
	}
	if p.allowRequest() {
		t.Fatal("fourth probe admitted although half-open allows three")
	}
	target.awaitAccepted(t, 1)
}

// TestAllowRequestKeepsOpenWhenTargetRefuses verifies that a refused probe
// changes nothing: the breaker stays open and the next dial waits out the
// probe pause instead of following every rejected request.
func TestAllowRequestKeepsOpenWhenTargetRefuses(t *testing.T) {
	p := openBreakerProxy(unusedAddress(t))

	for i := 0; i < 3; i++ {
		if p.allowRequest() {
			t.Fatal("request admitted although the target refuses connections")
		}
		if got := p.circuitBreaker.GetState(); got != StateOpen {
			t.Fatalf("breaker state after a refused probe = %v, want open", got)
		}
		if p.circuitBreaker.RequestReachabilityProbe() {
			t.Fatal("second probe admitted inside the probe pause")
		}
	}
}

// TestAllowRequestSkipsProbeWhileCalibrating keeps the probe connection away
// from a target a measurement currently owns.
func TestAllowRequestSkipsProbeWhileCalibrating(t *testing.T) {
	target := newFakeTarget(t)
	p := openBreakerProxy(target.address)
	p.calibrating.Store(true)

	if p.allowRequest() {
		t.Fatal("request admitted while a calibration owns the target")
	}
	if n := target.accepted.Load(); n != 0 {
		t.Fatalf("target saw %d connections during calibration, want none", n)
	}

	p.calibrating.Store(false)
	if !p.allowRequest() {
		t.Fatal("request was rejected after the calibration released the target")
	}
	target.awaitAccepted(t, 1)
}

// TestRouteRecoversWhenTargetReturns drives the outage of issue #278: the
// target refuses connections for a moment, five failures open the breaker,
// and the target is back long before the open timeout. The first request
// after its return must be answered instead of being rejected for the two
// minutes the adaptive timeout used to keep the route closed.
func TestRouteRecoversWhenTargetReturns(t *testing.T) {
	target := newFakeTarget(t)
	proxyAddr := unusedAddress(t)
	p := NewProxyInstance("recover-test", "recover-test", proxyAddr, target.address, 0, 1, 1, 0, logger.NewNullLogger(100), nil)
	p.MaxTargetConns = 1
	if err := p.Start(); err != nil {
		t.Fatalf("start proxy: %v", err)
	}
	defer p.Stop()

	conn, err := net.Dial("tcp", proxyAddr)
	if err != nil {
		t.Fatalf("connect to proxy: %v", err)
	}
	defer conn.Close()

	req := modbus.CreateReadRequest(1, 1, modbus.FuncReadHoldingRegisters, 0, 5)
	request := func() []byte {
		t.Helper()
		if _, err := conn.Write(req); err != nil {
			t.Fatalf("write request: %v", err)
		}
		resp, err := modbus.ReadFrame(conn)
		if err != nil {
			t.Fatalf("read response: %v", err)
		}
		return resp
	}
	isGatewayException := func(resp []byte) bool {
		return modbus.IsExceptionResponse(resp) && resp[len(resp)-1] == 0x0B
	}

	if resp := request(); modbus.IsExceptionResponse(resp) {
		t.Fatalf("request against the healthy target failed: % X", resp)
	}

	// The target goes away: every request now fails and opens the breaker.
	target.gone()
	for i := 0; i < 5; i++ {
		if resp := request(); !isGatewayException(resp) {
			t.Fatalf("request %d against the gone target returned % X, want exception 0x0B", i+1, resp)
		}
	}
	if got := p.circuitBreaker.GetState(); got != StateOpen {
		t.Fatalf("breaker state after five failures = %v, want open", got)
	}
	forwardErrors := 0
	for _, entry := range p.log.GetRecent(50) {
		if !strings.HasPrefix(entry.Message, "Forward error:") {
			continue
		}
		forwardErrors++
		if !strings.Contains(entry.Message, "1 attempt(s)") || !strings.Contains(entry.Message, "budget ") {
			t.Errorf("forward error says neither how long nor how often it tried: %q", entry.Message)
		}
	}
	if forwardErrors != 5 {
		t.Fatalf("logged %d forward errors, want one per failed request", forwardErrors)
	}

	// The target returns on the same address, seconds instead of minutes
	// after the breaker opened.
	target.returnTo(t)
	before := target.accepted.Load()

	if resp := request(); modbus.IsExceptionResponse(resp) {
		t.Fatalf("request after the target returned was rejected: % X", resp)
	}
	if got := target.accepted.Load() - before; got != 1 {
		t.Fatalf("recovery used %d TCP sessions, want one shared by probe and request", got)
	}
	if got := p.circuitBreaker.GetState(); got == StateOpen {
		t.Fatal("breaker still open after the target answered a probe")
	}
	if !strings.Contains(joinMessages(p.log.GetRecent(50)), "accepts connections again") {
		t.Error("recovered reachability was not logged")
	}
}

// TestLogRejectedSummarizes verifies that an open breaker logs its first
// rejected request and then one line per interval carrying the count, instead
// of one line per request.
func TestLogRejectedSummarizes(t *testing.T) {
	l := logger.NewNullLogger(100)
	p := NewProxyInstance("log-test", "log-test", "127.0.0.1:0", unusedAddress(t), 0, 1, 1, 0, l, nil)
	p.circuitBreaker = NewCircuitBreaker(DefaultCircuitBreakerConfig())
	openLines := func() []string {
		var out []string
		for _, entry := range l.GetRecent(100) {
			if entry.Level == logger.ERROR && strings.HasPrefix(entry.Message, "Circuit breaker is OPEN") {
				out = append(out, entry.Message)
			}
		}
		return out
	}

	for i := 0; i < 3; i++ {
		p.logRejected()
	}
	p.logRejected() // inside the interval: counted, not logged
	if got := openLines(); len(got) != 1 || got[0] != "Circuit breaker is OPEN, rejecting request" {
		t.Fatalf("first interval logged %q, want exactly the first-request line", got)
	}

	p.rejectLogAt.Store(time.Now().Add(-openLogInterval - time.Second).UnixNano())
	for i := 0; i < 3; i++ {
		p.logRejected()
	}
	got := openLines()
	want := "Circuit breaker is OPEN, rejected 4 requests in the last 10s"
	if len(got) != 2 || got[1] != want {
		t.Fatalf("second interval logged %q, want %q as second line", got, want)
	}

	// Once the breaker is closed again, the next outage starts with a
	// first-request line instead of a silent count.
	for i := 0; i < 2; i++ {
		p.allowRequest()
		p.circuitBreaker.RecordSuccess()
	}
	if p.rejectLogAt.Load() != 0 {
		t.Fatal("rejected-request log not reset by a recovered breaker")
	}
	p.logRejected()
	if got := openLines(); len(got) != 3 || got[2] != "Circuit breaker is OPEN, rejecting request" {
		t.Fatalf("outage after recovery logged %q, want a first-request line", got)
	}
}

func joinMessages(entries []logger.LogEntry) string {
	var sb strings.Builder
	for _, entry := range entries {
		sb.WriteString(entry.Message)
		sb.WriteByte('\n')
	}
	return sb.String()
}

func TestForwardFailureMessage(t *testing.T) {
	cause := errors.New("dial tcp 10.0.0.2:502: connect: connection refused")
	err := forwardFailure(1500*time.Millisecond, 2, 1, 9999999720*time.Nanosecond, cause)

	want := "failed after 1.5s (2 attempt(s), budget 10s, max 1 retries): dial tcp 10.0.0.2:502: connect: connection refused"
	if err.Error() != want {
		t.Fatalf("forward failure message:\n got %q\nwant %q", err.Error(), want)
	}
	if !errors.Is(err, cause) {
		t.Error("forward failure does not wrap its cause")
	}
}

func TestSingleSessionRetrySurvivesBriefRefusal(t *testing.T) {
	target := newFakeTarget(t)
	log := logger.NewNullLogger(32)
	log.SetLogLevel(logger.DEBUG)
	p := NewProxyInstance("refusal", "refusal", unusedAddress(t), target.address, 0, 2, 2, 1, log, nil)
	p.MaxTargetConns = 1
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	defer p.Stop()
	target.awaitAccepted(t, 1)
	target.gone()
	p.connPool.DrainIdle()

	result := make(chan error, 1)
	go func() {
		req := modbus.CreateReadRequest(1, 1, modbus.FuncReadInputRegisters, 1000, 2)
		resp, err := p.forwardRequest(req)
		if err == nil && (len(resp) != 13 || resp[7] != modbus.FuncReadInputRegisters) {
			err = errors.New("expected a successful FC04 reply")
		}
		result <- err
	}()
	if !waitUntil(t, func() bool {
		return strings.Contains(joinMessages(log.GetRecent(32)), "Target refused TCP connection")
	}) {
		t.Fatal("missing TCP refusal diagnostics")
	}
	// A normal first retry after 100-150 ms would still be refused.
	time.Sleep(300 * time.Millisecond)
	target.returnTo(t)
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	target.awaitAccepted(t, 2)
}

func TestWaitForRedialHonorsCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := waitForRedial(ctx, time.Now().Add(time.Hour)); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, want cancellation", err)
	}
}
