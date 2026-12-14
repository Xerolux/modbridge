// Copyright (c) 2026 Xerolux. All rights reserved.
// ModBridge — Modbus TCP Proxy Manager
// Created by Xerolux
// https://github.com/Xerolux/modbridge

package proxy

import (
	"context"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"modbridge/pkg/logger"
	"modbridge/pkg/modbus"
	"modbridge/pkg/pool"
)

// startRTUTarget runs a one-shot fake RTU-over-TCP device: it reads a single
// FC 3 request and answers with response, keeping the connection open until the
// test tears the listener down.
func startRTUTarget(t *testing.T, response []byte) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("fake target listen: %v", err)
	}
	t.Cleanup(func() { ln.Close() })

	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()

		// FC 3 request: slave + fc + start (2) + quantity (2) + crc (2)
		req := make([]byte, 8)
		if _, err := io.ReadFull(conn, req); err != nil {
			return
		}
		if _, err := conn.Write(response); err != nil {
			return
		}
		// Hold the connection open until the test ends.
		discard := make([]byte, 64)
		for {
			if _, err := conn.Read(discard); err != nil {
				return
			}
		}
	}()
	return ln.Addr().String()
}

// newRTUProxy builds a proxy wired to target without going through Start(), so
// the RTU forward path can be exercised in isolation.
func newRTUProxy(t *testing.T, target string) *ProxyInstance {
	t.Helper()
	p := NewProxyInstance("rtu-test", "rtu-test", "127.0.0.1:0", target, 0, 2, 2, 0, logger.NewNullLogger(100), nil)
	p.Protocol = "rtu-tcp"
	p.ctx = context.Background()

	var err error
	p.connPool, err = pool.NewPool(pool.Config{
		Dialer: func(ctx context.Context) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "tcp", target)
		},
		InitialSize:    0,
		MaxSize:        2,
		AcquireTimeout: 2 * time.Second,
	})
	if err != nil {
		t.Fatalf("connection pool: %v", err)
	}
	t.Cleanup(func() { p.connPool.Close() })
	return p
}

// TestForwardAttemptRTUConnectionReuse covers when a pooled socket may be
// reused: only a response that passed CRC validation goes back to the pool. A
// corrupted answer means the stream is out of sync, and a reused connection
// would serve the next request desynchronised bytes.
func TestForwardAttemptRTUConnectionReuse(t *testing.T) {
	tcpResp, err := modbus.CreateReadResponse(0, 1, modbus.FuncReadHoldingRegisters, []byte{0x12, 0x34, 0x56, 0x78})
	if err != nil {
		t.Fatalf("building TCP response: %v", err)
	}
	valid, err := modbus.TCPToRTU(tcpResp)
	if err != nil {
		t.Fatalf("building valid RTU response: %v", err)
	}
	corrupt := append([]byte{}, valid...)
	corrupt[len(corrupt)-1] ^= 0xFF

	tests := []struct {
		name          string
		response      []byte
		wantErrSubstr string
		wantPoolConns int
	}{
		{
			name:          "corrupt CRC takes the connection out of the pool",
			response:      corrupt,
			wantErrSubstr: "CRC",
			wantPoolConns: 0,
		},
		{
			name:          "valid response returns the connection to the pool",
			response:      valid,
			wantErrSubstr: "",
			wantPoolConns: 1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			target := startRTUTarget(t, tt.response)
			p := newRTUProxy(t, target)

			rtuReq, err := modbus.TCPToRTU(modbus.CreateReadRequest(1, 1, modbus.FuncReadHoldingRegisters, 0, 2))
			if err != nil {
				t.Fatalf("building RTU request: %v", err)
			}

			resp, err := p.forwardAttemptRTU(rtuReq, 1, modbus.FuncReadHoldingRegisters, 42, 5*time.Second)
			if tt.wantErrSubstr == "" {
				if err != nil {
					t.Fatalf("forwardAttemptRTU failed: %v", err)
				}
				if txID, ok := modbus.FrameTxID(resp); !ok || txID != 42 {
					t.Errorf("answer carries transaction ID %d, want 42", txID)
				}
			} else {
				if err == nil || !strings.Contains(err.Error(), tt.wantErrSubstr) {
					t.Fatalf("forwardAttemptRTU error = %v, want one containing %q", err, tt.wantErrSubstr)
				}
			}

			if got := p.connPool.Stats().TotalConns; got != tt.wantPoolConns {
				t.Errorf("pool holds %d connections after the attempt, want %d", got, tt.wantPoolConns)
			}
		})
	}
}
