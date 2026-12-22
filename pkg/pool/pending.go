// Copyright (c) 2026 Xerolux. All rights reserved.
// ModBridge — Modbus TCP Proxy Manager
// Created by Xerolux
// https://github.com/Xerolux/modbridge

package pool

import (
	"net"
	"time"
)

// recvState is what a look at a socket's receive queue shows.
type recvState int

const (
	recvEmpty   recvState = iota // nothing pending, socket open
	recvPending                  // unread bytes are waiting
	recvClosed                   // peer closed its side, or the socket is broken
)

// pendingProbeWindow bounds the look a connection gets on platforms where the
// receive queue cannot be peeked at.
const pendingProbeWindow = 2 * time.Millisecond

// ConnHasPendingData reports whether conn carries received bytes that nobody
// has read yet.
//
// A protocol without transaction IDs — Modbus RTU over TCP — has no way to
// tell such bytes from the answer to a request that is about to be sent on
// the connection, so a connection that answers true must be dropped instead
// of reused. A closed connection answers false: it holds nothing, and whether
// it can still be used is ConnHealthy's question.
//
// Where the socket allows it the receive queue is only looked at and nothing
// is consumed. On other platforms the check reads one byte under a very short
// deadline, which is acceptable because the caller drops the connection as
// soon as data is found.
func ConnHasPendingData(conn net.Conn) bool {
	if conn == nil {
		return false
	}
	// The pool hands out WrappedConn values; the socket underneath is what
	// can be looked at.
	if wrapped, ok := conn.(*WrappedConn); ok {
		conn = wrapped.Conn
	}

	state, ok := peekReceive(conn)
	if ok {
		return state == recvPending
	}
	return probePendingData(conn)
}

// probePendingData answers with a one-byte read under a very short deadline,
// the only portable way to learn whether a socket holds data. Anything but
// bytes — the deadline passing, a closed peer — counts as nothing waiting.
func probePendingData(conn net.Conn) bool {
	if err := conn.SetReadDeadline(time.Now().Add(pendingProbeWindow)); err != nil {
		return false
	}
	var buf [1]byte
	// Only the byte count matters: a timeout, a closed peer or a broken
	// socket all mean that nothing is waiting.
	n, _ := conn.Read(buf[:])
	return n > 0
}
