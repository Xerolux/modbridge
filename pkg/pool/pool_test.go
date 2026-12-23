// Copyright (c) 2026 Xerolux. All rights reserved.
// ModBridge — Modbus TCP Proxy Manager
// Created by Xerolux
// https://github.com/Xerolux/modbridge

package pool

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"
)

// pipeDialer returns a dialer handing out net.Pipe ends whose peer is closed
// immediately: the pooled connections are healthy placeholders no test needs
// to exchange data on.
func pipeDialer() func(context.Context) (net.Conn, error) {
	return func(ctx context.Context) (net.Conn, error) {
		c1, c2 := net.Pipe()
		c2.Close()
		return c1, nil
	}
}

// exhaustedPool returns a pool whose single connection is already checked out,
// so Get has to wait (or fail) instead of answering from the pool.
func exhaustedPool(t *testing.T, acquireTimeout time.Duration) (*Pool, net.Conn) {
	t.Helper()
	p, err := NewPool(Config{
		Dialer:         pipeDialer(),
		InitialSize:    1,
		MaxSize:        1,
		AcquireTimeout: acquireTimeout,
	})
	if err != nil {
		t.Fatalf("NewPool: %v", err)
	}
	t.Cleanup(func() { p.Close() })

	conn, err := p.Get(context.Background())
	if err != nil {
		t.Fatalf("initial Get: %v", err)
	}
	return p, conn
}

// TestGetExhaustedPoolReturnsErrPoolExhaustedAfterAcquireTimeout verifies that
// an exhausted pool fails with ErrPoolExhausted after AcquireTimeout even when
// the caller's context carries a much longer deadline: the caller deadline is
// the request budget, not the time the proxy may spend waiting for a pool slot.
func TestGetExhaustedPoolReturnsErrPoolExhaustedAfterAcquireTimeout(t *testing.T) {
	const acquireTimeout = 250 * time.Millisecond
	p, held := exhaustedPool(t, acquireTimeout)
	defer held.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()

	start := time.Now()
	_, err := p.Get(ctx)
	elapsed := time.Since(start)

	if !errors.Is(err, ErrPoolExhausted) {
		t.Fatalf("Get error = %v, want ErrPoolExhausted", err)
	}
	if elapsed > 3*time.Second {
		t.Fatalf("Get returned after %v, want a failure after about %v", elapsed, acquireTimeout)
	}
}

// TestGetExhaustedPoolShortCallerDeadlineWins verifies that a caller deadline
// shorter than AcquireTimeout still terminates the wait with the context
// error rather than the pool's own timeout.
func TestGetExhaustedPoolShortCallerDeadlineWins(t *testing.T) {
	p, held := exhaustedPool(t, 10*time.Second)
	defer held.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	_, err := p.Get(ctx)

	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Get error = %v, want context.DeadlineExceeded", err)
	}
}

// TestGetBoundsDialByAcquireTimeoutWhenCallerDeadlineLater verifies that the
// factory dial is bounded by AcquireTimeout when the caller gave a deadline
// later than the pool allows (or none at all).
func TestGetBoundsDialByAcquireTimeoutWhenCallerDeadlineLater(t *testing.T) {
	const acquireTimeout = 250 * time.Millisecond

	var dialDeadline time.Time
	p, err := NewPool(Config{
		Dialer: func(ctx context.Context) (net.Conn, error) {
			dialDeadline, _ = ctx.Deadline()
			return pipeDialer()(ctx)
		},
		InitialSize:    0,
		MaxSize:        1,
		AcquireTimeout: acquireTimeout,
	})
	if err != nil {
		t.Fatalf("NewPool: %v", err)
	}
	t.Cleanup(func() { p.Close() })

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	if _, err := p.Get(ctx); err != nil {
		t.Fatalf("Get: %v", err)
	}

	if dialDeadline.IsZero() {
		t.Fatal("dialer received a context without deadline, want one bounded by AcquireTimeout")
	}
	if until := time.Until(dialDeadline); until > acquireTimeout {
		t.Fatalf("dial deadline is %v away, want at most AcquireTimeout (%v)", until, acquireTimeout)
	}
}

// TestGetExhaustedPoolNoDeadlineCallerStillBounded verifies that a caller
// without a deadline still fails with ErrPoolExhausted after AcquireTimeout —
// and with ErrPoolExhausted, not the internal wait context's
// DeadlineExceeded.
func TestGetExhaustedPoolNoDeadlineCallerStillBounded(t *testing.T) {
	const acquireTimeout = 250 * time.Millisecond
	p, held := exhaustedPool(t, acquireTimeout)
	defer held.Close()

	start := time.Now()
	_, err := p.Get(context.Background())
	elapsed := time.Since(start)

	if !errors.Is(err, ErrPoolExhausted) {
		t.Fatalf("Get error = %v, want ErrPoolExhausted", err)
	}
	if elapsed > 3*time.Second {
		t.Fatalf("Get returned after %v, want a failure after about %v", elapsed, acquireTimeout)
	}
}

func TestGetWakesWhenBrokenConnectionIsDiscarded(t *testing.T) {
	p, held := exhaustedPool(t, 5*time.Second)
	defer held.Close()
	result := make(chan error, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	go func() {
		conn, err := p.Get(ctx)
		if err == nil {
			conn.Close()
		}
		result <- err
	}()
	for {
		p.mu.Lock()
		waiting := p.slotFreed != nil
		p.mu.Unlock()
		if waiting {
			break
		}
		if ctx.Err() != nil {
			t.Fatal("Get never waited for capacity")
		}
		time.Sleep(time.Millisecond)
	}
	held.(*WrappedConn).MarkBroken()
	held.Close()
	if err := <-result; err != nil {
		t.Fatal(err)
	}
}

func TestPreWarmReservesCapacityBeforeDial(t *testing.T) {
	started := make(chan struct{}, 2)
	release := make(chan struct{})
	p, err := NewPool(Config{MaxSize: 1, Dialer: func(ctx context.Context) (net.Conn, error) {
		started <- struct{}{}
		select {
		case <-release:
			return pipeDialer()(ctx)
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- p.PreWarm(ctx, 1) }()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("prewarm did not dial")
	}
	if got := p.Stats().TotalConns; got != 1 {
		t.Errorf("prewarm reserved %d slots, want 1", got)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	conn, err := p.Get(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if len(started) != 0 {
		t.Fatal("Get did not reuse the warmed session")
	}
}

func TestGetReplacesIdleSocketAfterPeerShutdown(t *testing.T) {
	first, peer := pipePair(t)
	if _, ok := peekReceive(first); !ok {
		t.Skip("socket inspection unavailable")
	}
	second, _ := pipePair(t)
	dials := 0
	discarded := 0
	p, err := NewPool(Config{InitialSize: 1, MaxSize: 1, OnIdleDisconnect: func(time.Duration) { discarded++ }, Dialer: func(context.Context) (net.Conn, error) {
		dials++
		if dials == 1 {
			return first, nil
		}
		return second, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	if err := peer.(*net.TCPConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for ConnHealthy(first) && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	got, err := p.Get(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer got.Close()
	if discarded != 1 {
		t.Fatalf("got %d idle disconnect notifications, want 1", discarded)
	}
	if got.(*WrappedConn).Conn != second || dials != 2 {
		t.Fatalf("expected one replacement dial before sending, got %d total dials", dials)
	}
}
