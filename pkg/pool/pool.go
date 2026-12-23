// Copyright (c) 2026 Xerolux. All rights reserved.
// ModBridge — Modbus TCP Proxy Manager
// Created by Xerolux
// https://github.com/Xerolux/modbridge

package pool

import (
	"context"
	"errors"
	"net"
	"sync"
	"time"
)

var (
	// ErrPoolClosed is returned when the pool is closed.
	ErrPoolClosed = errors.New("connection pool is closed")
	// ErrPoolExhausted is returned when the pool is exhausted.
	ErrPoolExhausted = errors.New("connection pool exhausted")
)

// Config holds pool configuration.
type Config struct {
	// Initial size of the pool
	InitialSize int
	// Maximum size of the pool
	MaxSize int
	// Maximum idle time before connection is closed
	MaxIdleTime time.Duration
	// Timeout for acquiring a connection
	AcquireTimeout time.Duration
	// Dialer function
	Dialer func(context.Context) (net.Conn, error)
	// OnIdleDisconnect reports a dead socket detected before reuse.
	OnIdleDisconnect func(idle time.Duration)
}

// Pool is a connection pool.
type Pool struct {
	mu      sync.Mutex
	conns   chan *poolConn
	factory func(context.Context) (net.Conn, error)

	onIdleDisconnect func(time.Duration)
	maxIdleTime      time.Duration
	acquireTimeout   time.Duration

	slotFreed chan struct{}
	closed    bool
	size      int
	maxSize   int
	ctx       context.Context
	cancel    context.CancelFunc
}

type poolConn struct {
	conn     net.Conn
	lastUsed time.Time
	inUse    bool
}

// NewPool creates a new connection pool.
func NewPool(cfg Config) (*Pool, error) {
	if cfg.InitialSize < 0 {
		cfg.InitialSize = 0
	}
	if cfg.MaxSize < 1 {
		cfg.MaxSize = 10
	}
	if cfg.MaxIdleTime == 0 {
		cfg.MaxIdleTime = 5 * time.Minute
	}
	if cfg.AcquireTimeout == 0 {
		cfg.AcquireTimeout = 30 * time.Second
	}

	p := &Pool{
		conns:            make(chan *poolConn, cfg.MaxSize),
		factory:          cfg.Dialer,
		onIdleDisconnect: cfg.OnIdleDisconnect,
		maxIdleTime:      cfg.MaxIdleTime,
		acquireTimeout:   cfg.AcquireTimeout,
		maxSize:          cfg.MaxSize,
	}
	p.ctx, p.cancel = context.WithCancel(context.Background())

	// Pre-populate pool. A dial failure here is not fatal: the target may be
	// offline, and the pool's owner must still come up — a proxy that refuses
	// to listen leaves its clients with connection-refused instead of a Modbus
	// exception. The pool dials again on the next Get.
	for i := 0; i < min(cfg.InitialSize, cfg.MaxSize); i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		conn, err := p.factory(ctx)
		cancel()

		if err != nil {
			break
		}

		p.conns <- &poolConn{
			conn:     conn,
			lastUsed: time.Now(),
		}
		p.size++
	}

	go p.cleanup()

	return p, nil
}

// A discarded socket frees capacity without returning a connection to conns.
// Wake blocked callers so one can reserve the slot. Caller holds mu.
func (p *Pool) releaseSlotLocked() {
	p.size--
	if p.slotFreed != nil {
		close(p.slotFreed)
		p.slotFreed = nil
	}
}

// reusable checks a socket removed from the idle queue and releases its
// capacity if the socket expired or the peer disconnected.
func (p *Pool) reusable(pc *poolConn) bool {
	idle := time.Since(pc.lastUsed)
	if idle <= p.maxIdleTime {
		if ConnHealthy(pc.conn) {
			return true
		}
		if p.onIdleDisconnect != nil {
			p.onIdleDisconnect(idle)
		}
	}
	pc.conn.Close()
	p.mu.Lock()
	p.releaseSlotLocked()
	p.mu.Unlock()
	return false
}

// Get acquires a connection from the pool.
func (p *Pool) Get(ctx context.Context) (net.Conn, error) {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil, ErrPoolClosed
	}
	p.mu.Unlock()

	// The timer is created lazily: the fast paths below answer from the pool
	// without waiting, and starting a timer for them only to stop it again
	// costs an allocation on every request. It bounds the wait by the pool's
	// AcquireTimeout even when the caller's context carries a much longer
	// deadline (the request budget), while a shorter caller deadline still
	// wins through ctx.Done().
	var timer *time.Timer
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()

	for {
		select {
		case pc, ok := <-p.conns:
			if !ok {
				return nil, ErrPoolClosed
			}

			if !p.reusable(pc) {
				continue
			}
			pc.inUse = true
			return &WrappedConn{
				Conn: pc.conn,
				pool: p,
				pc:   pc,
			}, nil
		default:
		}

		// Try to create a new connection before waiting.
		p.mu.Lock()
		if p.closed {
			p.mu.Unlock()
			return nil, ErrPoolClosed
		}
		if p.size < p.maxSize {
			p.size++
			p.mu.Unlock()

			conn, err := p.dialBounded(ctx)
			if err != nil {
				p.mu.Lock()
				p.releaseSlotLocked()
				p.mu.Unlock()
				return nil, err
			}

			pc := &poolConn{
				conn:     conn,
				lastUsed: time.Now(),
				inUse:    true,
			}

			return &WrappedConn{
				Conn: conn,
				pool: p,
				pc:   pc,
			}, nil
		}
		if p.slotFreed == nil {
			p.slotFreed = make(chan struct{})
		}
		freed := p.slotFreed
		p.mu.Unlock()

		if timer == nil {
			timer = time.NewTimer(p.acquireTimeout)
		}

		select {
		case <-freed:
			continue
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-timer.C:
			return nil, ErrPoolExhausted
		case pc, ok := <-p.conns:
			if !ok {
				return nil, ErrPoolClosed
			}
			if !p.reusable(pc) {
				continue
			}
			pc.inUse = true
			return &WrappedConn{
				Conn: pc.conn,
				pool: p,
				pc:   pc,
			}, nil
		}
	}
}

// dialBounded dials through the factory with the pool's AcquireTimeout applied
// whenever the caller's context would allow longer; a tighter caller deadline
// already bounds the dial and is left untouched.
func (p *Pool) dialBounded(ctx context.Context) (net.Conn, error) {
	dialCtx := ctx
	if dl, ok := ctx.Deadline(); !ok || time.Until(dl) > p.acquireTimeout {
		var cancel context.CancelFunc
		dialCtx, cancel = context.WithTimeout(ctx, p.acquireTimeout)
		defer cancel()
	}
	return p.factory(dialCtx)
}

// put returns a connection to the pool.
func (p *Pool) put(pc *poolConn) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.closed {
		pc.conn.Close()
		p.releaseSlotLocked()
		return
	}

	pc.lastUsed = time.Now()
	pc.inUse = false

	select {
	case p.conns <- pc:
		// Successfully returned to pool
	default:
		// Pool is full, close the connection
		pc.conn.Close()
		p.releaseSlotLocked()
	}
}

// DrainIdle closes every idle connection and returns how many were released.
// The pool stays usable: the next Get dials again. Used when something else
// needs the target's attention — a device that serves a single Modbus session
// cannot be measured while the pool is holding that session.
func (p *Pool) DrainIdle() int {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return 0
	}
	p.mu.Unlock()

	drained := 0
	for {
		select {
		case pc, ok := <-p.conns:
			if !ok {
				return drained
			}
			pc.conn.Close()
			p.mu.Lock()
			p.releaseSlotLocked()
			p.mu.Unlock()
			drained++
		default:
			return drained
		}
	}
}

// Close closes the pool and all connections.
func (p *Pool) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.closed {
		return nil
	}

	p.closed = true
	p.cancel()
	close(p.conns)

	for pc := range p.conns {
		pc.conn.Close()
		p.releaseSlotLocked()
	}

	return nil
}

// Stats returns pool statistics.
func (p *Pool) Stats() PoolStats {
	p.mu.Lock()
	defer p.mu.Unlock()

	return PoolStats{
		TotalConns:  p.size,
		IdleConns:   len(p.conns),
		ActiveConns: p.size - len(p.conns),
		MaxSize:     p.maxSize,
	}
}

// PreWarm creates new connections up to the specified count.
// This is useful after a target recovers to avoid latency spikes.
func (p *Pool) PreWarm(ctx context.Context, count int) error {
	var firstErr error
	for i := 0; i < count; i++ {
		p.mu.Lock()
		if p.closed {
			p.mu.Unlock()
			return ErrPoolClosed
		}
		if p.size >= p.maxSize {
			p.mu.Unlock()
			break
		}
		p.size++
		p.mu.Unlock()
		conn, err := p.dialBounded(ctx)
		p.mu.Lock()
		if err != nil {
			p.releaseSlotLocked()
			p.mu.Unlock()
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if p.closed {
			p.releaseSlotLocked()
			p.mu.Unlock()
			conn.Close()
			return ErrPoolClosed
		}
		pc := &poolConn{
			conn:     conn,
			lastUsed: time.Now(),
		}
		// Send under the mutex: Close() also runs under it, so the channel
		// cannot be closed between the check and the send (send-on-closed
		// panics kill the process). The send cannot block: the buffer holds
		// cap == maxSize slots and size <= maxSize.
		p.conns <- pc
		p.mu.Unlock()
	}

	return firstErr
}

// PoolStats represents pool statistics.
type PoolStats struct {
	TotalConns  int
	IdleConns   int
	ActiveConns int
	MaxSize     int
}

// cleanup periodically cleans up idle connections.
func (p *Pool) cleanup() {
	ticker := time.NewTicker(1 * time.Minute)
	defer ticker.Stop()

	for {
		select {
		case <-p.ctx.Done():
			return
		case <-ticker.C:
		}

		p.mu.Lock()
		if p.closed {
			p.mu.Unlock()
			return
		}
		// Drain and requeue under the mutex so Close() cannot race us:
		// a send on the closed channel would panic, and a receive on a
		// closed+empty channel yields a nil pc.
		count := len(p.conns)
	drain:
		for i := 0; i < count; i++ {
			select {
			case pc := <-p.conns:
				if time.Since(pc.lastUsed) > p.maxIdleTime {
					pc.conn.Close()
					p.releaseSlotLocked()
				} else {
					p.conns <- pc
				}
			default:
				break drain
			}
		}
		p.mu.Unlock()
	}
}

// WrappedConn wraps a connection to return it to the pool on close.
type WrappedConn struct {
	net.Conn
	pool   *Pool
	pc     *poolConn
	once   sync.Once
	broken bool
}

// MarkBroken marks the connection as broken so it will be discarded instead of returned to the pool.
func (w *WrappedConn) MarkBroken() {
	w.broken = true
}

func (w *WrappedConn) Close() error {
	w.once.Do(func() {
		if w.broken {
			w.pool.mu.Lock()
			w.pc.conn.Close()
			w.pool.releaseSlotLocked()
			w.pool.mu.Unlock()
			return
		}
		w.pool.put(w.pc)
	})
	return nil
}

// ConnHealthy reports whether a connection still has a live peer.
//
// The check peeks at the receive queue without consuming from it and without
// blocking, so a half-open connection (the peer sent FIN or RST while the
// connection sat idle in the pool) is recognised while a Modbus frame already
// waiting in the buffer is left intact. On platforms where the socket cannot be
// inspected this way the connection is reported healthy.
func ConnHealthy(conn net.Conn) bool {
	if conn == nil {
		return false
	}
	alive, ok := connLiveness(conn)
	return !ok || alive
}
