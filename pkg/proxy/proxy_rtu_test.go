// Copyright (c) 2026 Xerolux. All rights reserved.
// ModBridge — Modbus TCP Proxy Manager
// Created by Xerolux
// https://github.com/Xerolux/modbridge

package proxy

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"math"
	"net"
	"strings"
	"sync/atomic"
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

// rtuGatewayBehaviour returns the bytes a fakeRTUGateway sends for one FC 3
// request. Several frames may be returned at once; nil means no answer.
type rtuGatewayBehaviour func(conn net.Conn, addr, quantity uint16) []byte

// fakeRTUGateway is an RTU-over-TCP device that answers any number of FC 3
// requests over any number of connections, like a transparent RS485 adapter in
// front of a meter. Every register pair holds one big-endian float32.
type fakeRTUGateway struct {
	addr        string
	words       map[uint16]uint16
	behaviour   rtuGatewayBehaviour
	connections atomic.Int32
}

func startFakeRTUGateway(t *testing.T, behaviour rtuGatewayBehaviour) *fakeRTUGateway {
	t.Helper()
	g := &fakeRTUGateway{
		words:     map[uint16]uint16{},
		behaviour: behaviour,
	}
	for addr, value := range map[uint16]float32{0x5002: 230.1, 0x5008: 50.01, 0x600C: 10319.0} {
		bits := math.Float32bits(value)
		g.words[addr] = uint16(bits >> 16)
		g.words[addr+1] = uint16(bits)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("fake gateway listen: %v", err)
	}
	t.Cleanup(func() { ln.Close() })

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go g.serve(conn)
		}
	}()
	g.addr = ln.Addr().String()
	return g
}

// serve answers FC 3 requests on one connection until the proxy closes it.
func (g *fakeRTUGateway) serve(conn net.Conn) {
	g.connections.Add(1)
	defer conn.Close()

	req := make([]byte, 8) // slave + fc + start (2) + quantity (2) + crc (2)
	for {
		if _, err := io.ReadFull(conn, req); err != nil {
			return
		}
		addr := binary.BigEndian.Uint16(req[2:4])
		quantity := binary.BigEndian.Uint16(req[4:6])
		out := g.behaviour(conn, addr, quantity)
		if len(out) == 0 {
			continue
		}
		if _, err := conn.Write(out); err != nil {
			return
		}
	}
}

// readResponse builds the normal RTU answer to an FC 3 request.
func (g *fakeRTUGateway) readResponse(addr, quantity uint16) []byte {
	data := make([]byte, 2*quantity)
	for i := 0; i < int(quantity); i++ {
		binary.BigEndian.PutUint16(data[2*i:], g.words[addr+uint16(i)])
	}
	tcpResp, err := modbus.CreateReadResponse(0, 1, modbus.FuncReadHoldingRegisters, data)
	if err != nil {
		panic(err)
	}
	resp, err := modbus.TCPToRTU(tcpResp)
	if err != nil {
		panic(err)
	}
	return resp
}

// rtuReadValue sends one FC 3 request for a float32 register pair through the
// proxy's RTU path and returns the four data bytes of the answer.
func rtuReadValue(t *testing.T, p *ProxyInstance, txID uint16, addr uint16) []byte {
	t.Helper()
	resp, err := p.forwardRequestRTU(modbus.CreateReadRequest(txID, 1, modbus.FuncReadHoldingRegisters, addr, 2))
	if err != nil {
		t.Fatalf("read 0x%04X: %v", addr, err)
	}
	if got, ok := modbus.FrameTxID(resp); !ok || got != txID {
		t.Fatalf("read 0x%04X was answered under transaction ID %d, want %d", addr, got, txID)
	}
	data, err := modbus.ParseReadResponse(resp)
	if err != nil {
		t.Fatalf("read 0x%04X: parsing the answer: %v", addr, err)
	}
	return data
}

func float32Bytes(v float32) []byte {
	b := make([]byte, 4)
	binary.BigEndian.PutUint32(b, math.Float32bits(v))
	return b
}

// TestForwardRequestRTUDuplicateResponseIsNotServedToTheNextRequest is the
// reproduction from issue #276: a gateway answers a read with the same valid
// frame twice. The second copy stays behind in the socket and must never be
// handed to the following read as its answer — an RTU frame carries neither a
// register address nor a transaction ID, so nothing in the frame itself would
// give that away.
func TestForwardRequestRTUDuplicateResponseIsNotServedToTheNextRequest(t *testing.T) {
	var g *fakeRTUGateway
	g = startFakeRTUGateway(t, func(_ net.Conn, addr, quantity uint16) []byte {
		resp := g.readResponse(addr, quantity)
		return append(append([]byte{}, resp...), resp...)
	})
	p := newRTUProxy(t, g.addr)

	if got, want := rtuReadValue(t, p, 1, 0x5008), float32Bytes(50.01); !bytes.Equal(got, want) {
		t.Fatalf("read 0x5008 returned % X, want % X", got, want)
	}
	if got, want := rtuReadValue(t, p, 2, 0x600C), float32Bytes(10319.0); !bytes.Equal(got, want) {
		t.Errorf("read 0x600C returned % X — the duplicate of the previous answer — want % X", got, want)
	}
	if p.StaleResponses() == 0 {
		t.Error("the duplicate left on the connection was not counted as a stale response")
	}
	if got := g.connections.Load(); got != 2 {
		t.Errorf("the gateway saw %d connections, want 2: the polluted one must not be reused", got)
	}
}

// TestForwardRequestRTUDiscardsPooledConnectionWithLateData covers the variant
// in which the second copy arrives only after the answer was read and the
// connection went back to the pool: the next request must not be sent on that
// connection.
func TestForwardRequestRTUDiscardsPooledConnectionWithLateData(t *testing.T) {
	var g *fakeRTUGateway
	var first atomic.Bool
	first.Store(true)
	g = startFakeRTUGateway(t, func(conn net.Conn, addr, quantity uint16) []byte {
		resp := g.readResponse(addr, quantity)
		if first.CompareAndSwap(true, false) {
			time.AfterFunc(30*time.Millisecond, func() {
				_, _ = conn.Write(resp)
			})
		}
		return resp
	})
	p := newRTUProxy(t, g.addr)

	rtuReadValue(t, p, 1, 0x5008)
	// Give the late copy time to land while the connection sits in the pool.
	time.Sleep(150 * time.Millisecond)

	if got, want := rtuReadValue(t, p, 2, 0x600C), float32Bytes(10319.0); !bytes.Equal(got, want) {
		t.Errorf("read 0x600C returned % X — the late copy of the previous answer — want % X", got, want)
	}
	if p.StaleResponses() == 0 {
		t.Error("the late copy on the pooled connection was not counted as a stale response")
	}
	if got := g.connections.Load(); got != 2 {
		t.Errorf("the gateway saw %d connections, want 2: the connection with the late copy must not be reused", got)
	}
}

// TestForwardRequestRTURejectsResponseOfWrongLength: an answer whose byte
// count does not fit the request cannot be the answer to that request, so it
// is dropped together with the connection instead of being forwarded.
func TestForwardRequestRTURejectsResponseOfWrongLength(t *testing.T) {
	var g *fakeRTUGateway
	g = startFakeRTUGateway(t, func(_ net.Conn, addr, quantity uint16) []byte {
		if quantity == 6 {
			return g.readResponse(0x5008, 2)
		}
		return g.readResponse(addr, quantity)
	})
	p := newRTUProxy(t, g.addr)

	resp, err := p.forwardRequestRTU(modbus.CreateReadRequest(1, 1, modbus.FuncReadHoldingRegisters, 0x5002, 6))
	if err == nil {
		t.Fatalf("a 6-register request was answered with % X", resp)
	}
	if !strings.Contains(err.Error(), "does not match") {
		t.Errorf("error = %q, want one that names the mismatch", err)
	}
	if got := p.connPool.Stats().TotalConns; got != 0 {
		t.Errorf("pool holds %d connections after a mismatching answer, want 0", got)
	}

	// The discarded connection took the bad answer with it: the next read works.
	if got, want := rtuReadValue(t, p, 2, 0x600C), float32Bytes(10319.0); !bytes.Equal(got, want) {
		t.Errorf("read 0x600C after the rejected answer returned % X, want % X", got, want)
	}
}
