// Copyright (c) 2026 Xerolux. All rights reserved.
// ModBridge — Modbus TCP Proxy Manager
// Created by Xerolux
// https://github.com/Xerolux/modbridge

package modbus

import "testing"

// rtuFrame wraps a PDU (unit ID onwards) into an RTU frame, CRC included. The
// MBAP header is never looked at by the conversion, so it stays zero.
func rtuFrame(fc byte, data ...byte) []byte {
	tcp := []byte{0, 0, 0, 0, 0, byte(2 + len(data)), 1, fc}
	tcp = append(tcp, data...)
	rtu, err := TCPToRTU(tcp)
	if err != nil {
		panic(err)
	}
	return rtu
}

func TestValidateRTUResponse(t *testing.T) {
	words := func(vals ...uint16) (data []byte) {
		for _, v := range vals {
			data = append(data, byte(v>>8), byte(v))
		}
		return data
	}

	tests := []struct {
		name    string
		req     []byte
		resp    []byte
		wantErr bool
	}{
		{
			name: "read holding registers, answer fits the request",
			req:  rtuFrame(0x03, 0x50, 0x08, 0x00, 0x02),
			resp: rtuFrame(0x03, append([]byte{0x04}, words(0x4248, 0x0A3D)...)...),
		},
		{
			name:    "read holding registers, answer carries fewer registers than requested",
			req:     rtuFrame(0x03, 0x50, 0x02, 0x00, 0x06),
			resp:    rtuFrame(0x03, append([]byte{0x04}, words(0x4248, 0x0A3D)...)...),
			wantErr: true,
		},
		{
			name:    "read holding registers, answer carries more registers than requested",
			req:     rtuFrame(0x03, 0x50, 0x08, 0x00, 0x02),
			resp:    rtuFrame(0x03, append([]byte{0x08}, words(0x4248, 0x0A3D, 0x4621, 0x3C00)...)...),
			wantErr: true,
		},
		{
			name: "read input registers, answer fits the request",
			req:  rtuFrame(0x04, 0x00, 0x00, 0x00, 0x01),
			resp: rtuFrame(0x04, 0x02, 0x00, 0x64),
		},
		{
			name: "read coils, ten coils fit into two bytes",
			req:  rtuFrame(0x01, 0x00, 0x00, 0x00, 0x0A),
			resp: rtuFrame(0x01, 0x02, 0xCD, 0x01),
		},
		{
			name:    "read coils, one byte is not enough for ten coils",
			req:     rtuFrame(0x01, 0x00, 0x00, 0x00, 0x0A),
			resp:    rtuFrame(0x01, 0x01, 0xCD),
			wantErr: true,
		},
		{
			name: "read discrete inputs, one input fits into one byte",
			req:  rtuFrame(0x02, 0x00, 0x00, 0x00, 0x01),
			resp: rtuFrame(0x02, 0x01, 0x01),
		},
		{
			name: "write single register, answer echoes the request",
			req:  rtuFrame(0x06, 0x00, 0x01, 0x00, 0x03),
			resp: rtuFrame(0x06, 0x00, 0x01, 0x00, 0x03),
		},
		{
			name:    "write single register, answer echoes another address",
			req:     rtuFrame(0x06, 0x00, 0x01, 0x00, 0x03),
			resp:    rtuFrame(0x06, 0x00, 0x02, 0x00, 0x03),
			wantErr: true,
		},
		{
			name: "write single coil, answer echoes the request",
			req:  rtuFrame(0x05, 0x00, 0x00, 0xFF, 0x00),
			resp: rtuFrame(0x05, 0x00, 0x00, 0xFF, 0x00),
		},
		{
			name: "write multiple registers, answer echoes address and quantity",
			req:  rtuFrame(0x10, 0x00, 0x01, 0x00, 0x02, 0x04, 0x00, 0x0A, 0x01, 0x02),
			resp: rtuFrame(0x10, 0x00, 0x01, 0x00, 0x02),
		},
		{
			name:    "write multiple registers, answer echoes another quantity",
			req:     rtuFrame(0x10, 0x00, 0x01, 0x00, 0x02, 0x04, 0x00, 0x0A, 0x01, 0x02),
			resp:    rtuFrame(0x10, 0x00, 0x01, 0x00, 0x03),
			wantErr: true,
		},
		{
			name: "write multiple coils, answer echoes address and quantity",
			req:  rtuFrame(0x0F, 0x00, 0x13, 0x00, 0x0A, 0x02, 0xCD, 0x01),
			resp: rtuFrame(0x0F, 0x00, 0x13, 0x00, 0x0A),
		},
		{
			name: "read exception status, one status byte",
			req:  rtuFrame(0x07),
			resp: rtuFrame(0x07, 0x6D),
		},
		{
			name: "get comm event counter, status and count",
			req:  rtuFrame(0x0B),
			resp: rtuFrame(0x0B, 0x00, 0x00, 0x01, 0x08),
		},
		{
			name: "read/write multiple registers, answer carries the read registers",
			req:  rtuFrame(0x17, 0x00, 0x03, 0x00, 0x02, 0x00, 0x10, 0x00, 0x01, 0x02, 0x00, 0x0F),
			resp: rtuFrame(0x17, 0x04, 0x00, 0x0A, 0x01, 0x02),
		},
		{
			name:    "read/write multiple registers, answer is one register short",
			req:     rtuFrame(0x17, 0x00, 0x03, 0x00, 0x02, 0x00, 0x10, 0x00, 0x01, 0x02, 0x00, 0x0F),
			resp:    rtuFrame(0x17, 0x02, 0x00, 0x0A),
			wantErr: true,
		},
		{
			name: "exception response is accepted for any request",
			req:  rtuFrame(0x03, 0x50, 0x08, 0x00, 0x02),
			resp: rtuFrame(0x83, 0x02),
		},
		{
			name:    "response too short to be a frame",
			req:     rtuFrame(0x03, 0x50, 0x08, 0x00, 0x02),
			resp:    rtuFrame(0x03, 0x04, 0x00)[:4],
			wantErr: true,
		},
		{
			name:    "request with an unsupported function code",
			req:     rtuFrame(0x2B, 0x0E, 0x01, 0x00),
			resp:    rtuFrame(0x2B, 0x0E, 0x01, 0x01, 0x00, 0x00, 0x00, 0x00),
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateRTUResponse(tt.req, tt.resp)
			if (err != nil) != tt.wantErr {
				t.Fatalf("ValidateRTUResponse() error = %v, wantErr %t", err, tt.wantErr)
			}
		})
	}
}
