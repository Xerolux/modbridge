// Copyright (c) 2026 Xerolux. All rights reserved.
// ModBridge — Modbus TCP Proxy Manager
// Created by Xerolux
// https://github.com/Xerolux/modbridge

package pool

import (
	"net"
	"syscall"
	"unsafe"
)

var (
	winsock     = syscall.NewLazyDLL("ws2_32.dll")
	wsaPoll     = winsock.NewProc("WSAPoll")
	ioctlSocket = winsock.NewProc("ioctlsocket")
)

// Winsock's WSAPOLLFD uses a pointer-sized SOCKET and two SHORT fields.
type pollFD struct {
	socket          uintptr
	events, revents int16
}

// A zero-timeout poll avoids a blocking recv on Go's overlapped sockets.
// Readiness with zero queued bytes indicates EOF. Leave pending frames intact.
func peekReceive(conn net.Conn) (state recvState, ok bool) {
	const (
		pollReadNormal = 0x0100
		fionread       = 0x4004667f
	)
	tcp, isTCP := conn.(*net.TCPConn)
	if !isTCP {
		return recvEmpty, false
	}
	raw, err := tcp.SyscallConn()
	if err != nil {
		return recvClosed, true
	}
	err = raw.Control(func(fd uintptr) {
		poll := pollFD{socket: fd, events: pollReadNormal}
		n, _, _ := wsaPoll.Call(uintptr(unsafe.Pointer(&poll)), 1, 0)
		if int32(n) < 0 {
			return
		}
		ok = true
		if n == 0 {
			return
		}
		var available uint32
		result, _, _ := ioctlSocket.Call(fd, fionread, uintptr(unsafe.Pointer(&available)))
		if result != 0 || available == 0 {
			state = recvClosed
		} else {
			state = recvPending
		}
	})
	if err != nil {
		return recvClosed, true
	}
	return state, ok
}

func connLiveness(conn net.Conn) (bool, bool) {
	state, ok := peekReceive(conn)
	return state != recvClosed, ok
}
