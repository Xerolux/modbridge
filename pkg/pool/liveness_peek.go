// Copyright (c) 2026 Xerolux. All rights reserved.
// ModBridge — Modbus TCP Proxy Manager
// Created by Xerolux
// https://github.com/Xerolux/modbridge

//go:build linux || darwin

package pool

import (
	"net"
	"syscall"
)

// peekReceive looks at the receive queue of conn without consuming from it
// and without blocking (MSG_PEEK | MSG_DONTWAIT), so a Modbus frame already
// waiting in the buffer stays where it is. A zero-length result means the
// peer has closed its side, an error other than "would block" means the
// socket is broken.
//
// The second return value is false when the connection cannot be inspected
// this way; the caller then has to find out by other means.
func peekReceive(conn net.Conn) (state recvState, ok bool) {
	sc, isSyscallConn := conn.(syscall.Conn)
	if !isSyscallConn {
		return recvEmpty, false
	}
	raw, err := sc.SyscallConn()
	if err != nil {
		return recvClosed, true
	}

	var buf [1]byte
	ctrlErr := raw.Control(func(fd uintptr) {
		n, _, rerr := syscall.Recvfrom(int(fd), buf[:], syscall.MSG_PEEK|syscall.MSG_DONTWAIT)
		switch {
		case rerr == syscall.EAGAIN || rerr == syscall.EWOULDBLOCK:
			// Nothing pending and the socket is open.
		case rerr != nil, n == 0:
			state = recvClosed
		default:
			state = recvPending
		}
	})
	if ctrlErr != nil {
		return recvClosed, true
	}
	return state, true
}

// connLiveness reports whether conn still has a peer on the other end.
//
// The check leaves everything in the receive queue where it is. The second
// return value is false when the connection cannot be inspected this way; the
// caller then has to assume it is usable.
func connLiveness(conn net.Conn) (alive bool, ok bool) {
	state, ok := peekReceive(conn)
	if !ok {
		return true, false
	}
	return state != recvClosed, true
}
