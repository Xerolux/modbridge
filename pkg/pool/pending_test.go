// Copyright (c) 2026 Xerolux. All rights reserved.
// ModBridge — Modbus TCP Proxy Manager
// Created by Xerolux
// https://github.com/Xerolux/modbridge

package pool

import (
	"net"
	"runtime"
	"testing"
	"time"
)

// waitForPendingData polls conn for a short while and reports whether unread
// data showed up. The portable probe consumes what it finds, so the answer of
// the call that saw data is the one that counts — never a later one.
func waitForPendingData(conn net.Conn) bool {
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if ConnHasPendingData(conn) {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return ConnHasPendingData(conn)
}

func TestConnHasPendingDataOnIdleConnection(t *testing.T) {
	client, _ := pipePair(t)

	if ConnHasPendingData(client) {
		t.Error("ConnHasPendingData = true on a connection nobody wrote to, want false")
	}
}

func TestConnHasPendingDataDetectsUnreadFrame(t *testing.T) {
	client, server := pipePair(t)

	want := []byte{0x00, 0x01, 0x00, 0x00, 0x00, 0x06, 0x01, 0x03, 0x00, 0x00}
	if _, err := server.Write(want); err != nil {
		t.Fatalf("Write: %v", err)
	}

	// The frame has to arrive before the check can see it.
	if !waitForPendingData(client) {
		t.Fatal("ConnHasPendingData stayed false with a frame waiting in the receive queue")
	}
}

func TestConnHasPendingDataSeesThroughWrappedConn(t *testing.T) {
	client, server := pipePair(t)
	wrapped := &WrappedConn{Conn: client}

	if ConnHasPendingData(wrapped) {
		t.Error("ConnHasPendingData = true on an idle wrapped connection, want false")
	}

	if _, err := server.Write([]byte{0x01}); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if !waitForPendingData(wrapped) {
		t.Fatal("ConnHasPendingData stayed false on a wrapped connection with data waiting")
	}
}

func TestConnHasPendingDataLeavesFrameInQueue(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" && runtime.GOOS != "windows" {
		t.Skip("only platforms that can peek report pending data without consuming it")
	}

	client, server := pipePair(t)

	want := []byte{0x00, 0x01, 0x00, 0x00, 0x00, 0x06, 0x01, 0x03, 0x00, 0x00}
	if _, err := server.Write(want); err != nil {
		t.Fatalf("Write: %v", err)
	}
	// A second look must not make the first one's bytes disappear.
	if !waitForPendingData(client) || !ConnHasPendingData(client) {
		t.Fatal("ConnHasPendingData did not keep reporting a frame waiting in the receive queue")
	}

	if err := client.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatalf("SetReadDeadline: %v", err)
	}
	got := make([]byte, len(want))
	if _, err := readFull(client, got); err != nil {
		t.Fatalf("the pending frame was consumed by the check: %v", err)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("frame changed: got %v, want %v", got, want)
		}
	}
}

// TestConnHasPendingDataIgnoresClosedPeer pins the meaning of the answer: a
// closed connection has no unread bytes. Whether it can still be used is
// ConnHealthy's question, and a caller that counts pending data as unsolicited
// frames must not see a routine disconnect as one.
func TestConnHasPendingDataIgnoresClosedPeer(t *testing.T) {
	client, server := pipePair(t)
	server.Close()

	// Wait for the FIN: nothing else will ever arrive on this connection.
	if err := client.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatalf("SetReadDeadline: %v", err)
	}
	if n, err := client.Read(make([]byte, 1)); n != 0 || err == nil {
		t.Fatalf("expected the peer's FIN, got %d bytes and %v", n, err)
	}

	if ConnHasPendingData(client) {
		t.Error("ConnHasPendingData = true on a connection whose peer closed it, want false")
	}
}

func TestConnHasPendingDataOnNil(t *testing.T) {
	if ConnHasPendingData(nil) {
		t.Error("ConnHasPendingData(nil) = true, want false")
	}
}
