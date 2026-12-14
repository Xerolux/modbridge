// Copyright (c) 2026 Xerolux. All rights reserved.
// ModBridge — Modbus TCP Proxy Manager
// Created by Xerolux
// https://github.com/Xerolux/modbridge

package proxy

import (
	"modbridge/pkg/logger"
	"modbridge/pkg/modbus"
	"testing"
)

// TestHandleSplitReadRejectsAddressRangePastRegisterSpace keeps a split read
// whose range ends past register 65535 from wrapping its chunk address back to
// 0 and reading the wrong registers. The client gets the illegal-address
// exception the spec calls for, like an unsplittable read would.
func TestHandleSplitReadRejectsAddressRangePastRegisterSpace(t *testing.T) {
	// MaxReadSize smaller than the quantity forces the split path; the target
	// is never reached because the request is rejected up front.
	p := NewProxyInstance("split-test", "split-test", "127.0.0.1:0", "127.0.0.1:1", 5, 1, 1, 0, logger.NewNullLogger(100), nil)

	frame := modbus.CreateReadRequest(7, 1, modbus.FuncReadHoldingRegisters, 65534, 4) // 65534+4 > 65536
	resp, err := p.handleSplitRead(frame)
	if err != nil {
		t.Fatalf("handleSplitRead returned error: %v", err)
	}
	if !modbus.IsExceptionResponse(resp) {
		t.Fatalf("expected an exception response, got % X", resp)
	}
	if got := resp[len(resp)-1]; got != modbus.ExceptionIllegalDataAddress {
		t.Errorf("exception code = 0x%02X, want 0x%02X (illegal data address)", got, modbus.ExceptionIllegalDataAddress)
	}
	if txID, ok := modbus.FrameTxID(resp); !ok || txID != 7 {
		t.Errorf("exception carries transaction ID %d, want 7", txID)
	}
}
