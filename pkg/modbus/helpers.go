// Copyright (c) 2026 Xerolux. All rights reserved.
// ModBridge — Modbus TCP Proxy Manager
// Created by Xerolux
// https://github.com/Xerolux/modbridge

package modbus

import (
	"encoding/binary"
	"fmt"
	"io"
)

const (
	// Modbus Function Codes
	FuncReadHoldingRegisters = 0x03
	FuncReadInputRegisters   = 0x04

	// MaxReadQuantity is the largest number of registers a single read
	// response can carry: the byte count field is one byte, so 125 registers
	// (250 bytes) is the protocol limit.
	MaxReadQuantity = 125

	// Modbus Exceptions
	ExceptionIllegalFunction    = 0x01
	ExceptionIllegalDataAddress = 0x02
	ExceptionIllegalDataValue   = 0x03
	ExceptionSlaveDeviceFailure = 0x04
)

// IsReadRequest checks if the frame is a Read Holding/Input Registers request.
func IsReadRequest(frame []byte) bool {
	if len(frame) < 12 {
		return false
	}
	fc := frame[7]
	return fc == FuncReadHoldingRegisters || fc == FuncReadInputRegisters
}

// ParseReadRequest extracts parameters from a read request frame.
func ParseReadRequest(frame []byte) (txID uint16, unitID uint8, fc uint8, startAddr uint16, quantity uint16, err error) {
	if len(frame) < 12 {
		return 0, 0, 0, 0, 0, fmt.Errorf("frame too short")
	}
	txID = binary.BigEndian.Uint16(frame[0:2])
	unitID = frame[6]
	fc = frame[7]
	startAddr = binary.BigEndian.Uint16(frame[8:10])
	quantity = binary.BigEndian.Uint16(frame[10:12])
	return
}

// CreateReadRequest constructs a Modbus TCP read request frame.
func CreateReadRequest(txID uint16, unitID uint8, fc uint8, startAddr uint16, quantity uint16) []byte {
	frame := make([]byte, 12)
	binary.BigEndian.PutUint16(frame[0:2], txID)
	// Protocol ID is 0
	frame[2] = 0
	frame[3] = 0
	// Length is 6 (UnitID + FC + StartAddr + Quantity)
	binary.BigEndian.PutUint16(frame[4:6], 6)
	frame[6] = unitID
	frame[7] = fc
	binary.BigEndian.PutUint16(frame[8:10], startAddr)
	binary.BigEndian.PutUint16(frame[10:12], quantity)
	return frame
}

// Read and write function codes. Reads may be served from a cache; writes
// change device state and must always reach the target.
const (
	FuncReadCoils              = 0x01
	FuncReadDiscreteInputs     = 0x02
	FuncWriteSingleCoil        = 0x05
	FuncWriteSingleRegister    = 0x06
	FuncWriteMultipleCoils     = 0x0F
	FuncWriteMultipleRegisters = 0x10
	FuncMaskWriteRegister      = 0x16
	FuncReadWriteRegisters     = 0x17
)

// IsReadFunction reports whether fc only reads device state.
func IsReadFunction(fc uint8) bool {
	switch fc {
	case FuncReadCoils, FuncReadDiscreteInputs, FuncReadHoldingRegisters, FuncReadInputRegisters:
		return true
	}
	return false
}

// IsWriteFunction reports whether fc changes device state. Read/write multiple
// (0x17) counts as a write because it modifies registers.
func IsWriteFunction(fc uint8) bool {
	switch fc {
	case FuncWriteSingleCoil, FuncWriteSingleRegister, FuncWriteMultipleCoils,
		FuncWriteMultipleRegisters, FuncMaskWriteRegister, FuncReadWriteRegisters:
		return true
	}
	return false
}

// IsExceptionResponse reports whether a response frame carries a Modbus
// exception (function code with the high bit set).
func IsExceptionResponse(frame []byte) bool {
	_, fc, ok := FrameUnitAndFunction(frame)
	return ok && fc&0x80 != 0
}

// RequestCacheKey derives a cache key from a request frame. The key covers the
// unit ID, function code and all request data (address and quantity), but not
// the transaction ID — two clients asking the same question share an entry.
//
// ok is false for frames that are too short or that are not pure reads;
// only reads may ever be answered from a cache.
func RequestCacheKey(frame []byte) (key uint64, unitID uint8, ok bool) {
	unitID, fc, valid := FrameUnitAndFunction(frame)
	if !valid || !IsReadFunction(fc) {
		return 0, 0, false
	}

	// FNV-1a over the PDU (unit ID onwards).
	const (
		offset64 = 14695981039346656037
		prime64  = 1099511628211
	)
	hash := uint64(offset64)
	for _, b := range frame[MBAPHeaderLength:] {
		hash ^= uint64(b)
		hash *= prime64
	}
	return hash, unitID, true
}

// FrameTxID returns the transaction ID of a Modbus TCP frame. The second
// return value is false when the frame is too short to carry an MBAP header.
func FrameTxID(frame []byte) (uint16, bool) {
	if len(frame) < 2 {
		return 0, false
	}
	return binary.BigEndian.Uint16(frame[0:2]), true
}

// SetFrameTxID overwrites the transaction ID of a Modbus TCP frame in place.
// It reports whether the frame was long enough to be modified.
func SetFrameTxID(frame []byte, txID uint16) bool {
	if len(frame) < 2 {
		return false
	}
	binary.BigEndian.PutUint16(frame[0:2], txID)
	return true
}

// FrameUnitAndFunction returns the unit ID and function code of a Modbus TCP
// frame. The second return value is false when the frame is too short.
func FrameUnitAndFunction(frame []byte) (unitID uint8, fc uint8, ok bool) {
	if len(frame) < 8 {
		return 0, 0, false
	}
	return frame[6], frame[7], true
}

// ResponseMatchesRequest reports whether resp is a plausible answer to req:
// same unit ID and either the same function code or its exception variant
// (FC | 0x80). Transaction IDs are not compared — the proxy assigns its own
// towards the target and checks them separately.
func ResponseMatchesRequest(req, resp []byte) bool {
	reqUnit, reqFC, ok := FrameUnitAndFunction(req)
	if !ok {
		return true // nothing to compare against
	}
	respUnit, respFC, ok := FrameUnitAndFunction(resp)
	if !ok {
		return false
	}
	if reqUnit != respUnit {
		return false
	}
	return respFC == reqFC || respFC == reqFC|0x80
}

// ParseReadResponse extracts data from a read response frame.
func ParseReadResponse(frame []byte) ([]byte, error) {
	if len(frame) < 9 {
		return nil, fmt.Errorf("frame too short")
	}
	// length := binary.BigEndian.Uint16(frame[4:6])
	fc := frame[7]
	if fc >= 0x80 {
		return nil, fmt.Errorf("modbus exception: %d", frame[8])
	}
	byteCount := frame[8]
	if len(frame) < 9+int(byteCount) {
		return nil, fmt.Errorf("frame data incomplete")
	}
	// The bound must be computed in int: 9+byteCount in uint8 arithmetic
	// wraps at 247 data bytes (9+248 = 1), and slicing [9:1] panics — which
	// crashed the whole process on every large combined read.
	return frame[9 : 9+int(byteCount)], nil
}

// CreateReadResponse constructs a Modbus TCP read response frame.
func CreateReadResponse(txID uint16, unitID uint8, fc uint8, data []byte) ([]byte, error) {
	byteCount := len(data)
	if byteCount > 255 {
		return nil, fmt.Errorf("data too large for read response: %d bytes exceeds 255 byte limit", byteCount)
	}
	length := 3 + byteCount // UnitID(1) + FC(1) + ByteCount(1) + Data(N)
	frame := make([]byte, 6+length)

	binary.BigEndian.PutUint16(frame[0:2], txID)
	frame[2] = 0
	frame[3] = 0
	binary.BigEndian.PutUint16(frame[4:6], uint16(length))
	frame[6] = unitID
	frame[7] = fc
	frame[8] = uint8(byteCount) // Safe now due to validation above
	copy(frame[9:], data[:byteCount])
	return frame, nil
}

// ExceptionResponse constructs a Modbus TCP exception response.
func ExceptionResponse(txID uint16, unitID uint8, fc uint8, exceptionCode uint8) []byte {
	length := 3 // UnitID + FC + ExceptionCode
	frame := make([]byte, 6+length)

	binary.BigEndian.PutUint16(frame[0:2], txID)
	frame[2] = 0
	frame[3] = 0
	binary.BigEndian.PutUint16(frame[4:6], uint16(length))
	frame[6] = unitID
	frame[7] = fc | 0x80
	frame[8] = exceptionCode
	return frame
}

// CreateExceptionResponse creates an exception response from a request frame
func CreateExceptionResponse(reqFrame []byte, exceptionCode uint8) []byte {
	if len(reqFrame) < 8 {
		return nil
	}

	txID := binary.BigEndian.Uint16(reqFrame[0:2])
	unitID := reqFrame[6]
	fc := reqFrame[7]

	return ExceptionResponse(txID, unitID, fc, exceptionCode)
}

// --- RTU-over-TCP helpers ---
// These functions convert between Modbus TCP frames (with MBAP header) and
// Modbus RTU frames (with CRC-16 instead of MBAP header).  They are used by
// the proxy when the target speaks RTU over a raw TCP socket.

// TCPToRTU converts a Modbus TCP frame to a Modbus RTU frame.
// It strips the 6-byte MBAP header and appends a CRC-16.
func TCPToRTU(tcpFrame []byte) ([]byte, error) {
	// Minimum TCP frame: 6 (MBAP) + 1 (unit ID) + 1 (function) = 8 bytes
	if len(tcpFrame) < 8 {
		return nil, fmt.Errorf("tcp frame too short for RTU conversion: %d bytes", len(tcpFrame))
	}
	// PDU starts at byte 6 (unit ID + function code + data)
	pdu := tcpFrame[6:]
	rtu := make([]byte, len(pdu)+2)
	copy(rtu, pdu)
	crc := crc16Modbus(pdu)
	rtu[len(pdu)] = crc[0]
	rtu[len(pdu)+1] = crc[1]
	return rtu, nil
}

// RTUToTCP converts a Modbus RTU response frame to a Modbus TCP frame,
// re-using the transaction ID from the original request TCP frame.
func RTUToTCP(rtuFrame []byte, txID uint16) ([]byte, error) {
	// Minimum RTU response: 1 (slave) + 1 (function) + 1 (data) + 2 (CRC) = 5
	if len(rtuFrame) < 5 {
		return nil, fmt.Errorf("rtu frame too short for TCP conversion: %d bytes", len(rtuFrame))
	}
	// Validate CRC
	payload := rtuFrame[:len(rtuFrame)-2]
	expectedCRC := crc16Modbus(payload)
	gotCRC := rtuFrame[len(rtuFrame)-2:]
	if gotCRC[0] != expectedCRC[0] || gotCRC[1] != expectedCRC[1] {
		return nil, fmt.Errorf("RTU CRC mismatch: got %02X%02X, expected %02X%02X",
			gotCRC[0], gotCRC[1], expectedCRC[0], expectedCRC[1])
	}
	// Build TCP frame: MBAP (6) + PDU (without CRC)
	pduLen := uint16(len(payload))
	tcp := make([]byte, 6+int(pduLen))
	binary.BigEndian.PutUint16(tcp[0:2], txID)
	tcp[2] = 0 // Protocol ID high
	tcp[3] = 0 // Protocol ID low
	binary.BigEndian.PutUint16(tcp[4:6], pduLen)
	copy(tcp[6:], payload)
	return tcp, nil
}

// SupportsRTUFunction reports whether ReadRTUFrame knows how long a response to
// fc is. A request with any other function code must be rejected before it is
// sent: the reply would stay in the socket and desynchronise the connection.
func SupportsRTUFunction(fc byte) bool {
	switch fc {
	case 0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x0B, 0x0F, 0x10, 0x17:
		return true
	}
	return false
}

// ValidateRTUResponse checks that resp is a well-formed answer to the RTU
// request req. An exception is accepted for any request. A normal answer must
// have exactly the length the request calls for and, for writes, echo the
// address and value or quantity of the request.
//
// A frame that fails either cannot be the answer to that request. It may still
// be a valid frame — the answer to an earlier request, arriving late or twice —
// and nothing in an RTU frame tells the two apart, so the connection it came
// on must not carry a request again.
func ValidateRTUResponse(req, resp []byte) error {
	if len(req) < 4 || len(resp) < 5 {
		return fmt.Errorf("malformed frames (request %d bytes, response %d bytes)", len(req), len(resp))
	}
	if resp[1]&0x80 != 0 {
		if len(resp) != 5 {
			return fmt.Errorf("exception response is %d bytes long, want 5", len(resp))
		}
		return nil
	}

	want, err := rtuResponseLength(req)
	if err != nil {
		return err
	}
	if len(resp) != want {
		return fmt.Errorf("response is %d bytes long, want %d for function 0x%02X", len(resp), want, req[1])
	}

	switch req[1] {
	case 0x05, 0x06, 0x0F, 0x10:
		// Writes answer by echoing address and value or quantity.
		for i := 2; i < 6; i++ {
			if resp[i] != req[i] {
				return fmt.Errorf("response echoes % X, want the request's % X", resp[2:6], req[2:6])
			}
		}
	}
	return nil
}

// rtuResponseLength returns the total length of a normal RTU response to the
// request req, CRC included.
func rtuResponseLength(req []byte) (int, error) {
	body := req[2 : len(req)-2]
	switch req[1] {
	case 0x01, 0x02:
		// Coils and discrete inputs: one byte per eight requested.
		if len(body) != 4 {
			return 0, fmt.Errorf("malformed request for function 0x%02X: %d data bytes, want 4", req[1], len(body))
		}
		quantity := int(binary.BigEndian.Uint16(body[2:4]))
		return 3 + (quantity+7)/8 + 2, nil
	case 0x03, 0x04, 0x17:
		// Registers: two bytes each. 0x17 answers with the read part only.
		if len(body) < 4 {
			return 0, fmt.Errorf("malformed request for function 0x%02X: %d data bytes, want at least 4", req[1], len(body))
		}
		quantity := int(binary.BigEndian.Uint16(body[2:4]))
		return 3 + 2*quantity + 2, nil
	case 0x05, 0x06, 0x0F, 0x10:
		// Address and value or quantity, echoed.
		if len(req) < 8 {
			return 0, fmt.Errorf("malformed request for function 0x%02X: %d bytes, want at least 8", req[1], len(req))
		}
		return 8, nil
	case 0x07:
		return 5, nil
	case 0x0B:
		return 8, nil
	default:
		return 0, fmt.Errorf("unsupported RTU function code 0x%02X", req[1])
	}
}

// ReadRTUFrame reads one Modbus RTU frame from r, given the expected function
// code and whether an exception response is expected.  It reads enough bytes to
// determine the full frame length, then reads the CRC.
func ReadRTUFrame(r io.Reader, fc byte) ([]byte, error) {
	// Read slave ID + function code
	header := make([]byte, 2)
	if _, err := io.ReadFull(r, header); err != nil {
		return nil, fmt.Errorf("rtu header read: %w", err)
	}
	isException := header[1]&0x80 != 0

	var dataLen int
	if isException {
		dataLen = 1 // exception code
	} else {
		switch fc {
		case 0x01, 0x02, 0x03, 0x04, 0x17:
			// Reads and read/write multiple: the next byte is the data byte
			// count (a 0x17 exception is handled above, so this is the read
			// payload shape).
			bc := make([]byte, 1)
			if _, err := io.ReadFull(r, bc); err != nil {
				return nil, fmt.Errorf("rtu byte count read: %w", err)
			}
			// header + byteCount byte + data bytes + CRC
			full := make([]byte, 2+1+int(bc[0])+2)
			copy(full, header)
			full[2] = bc[0]
			if _, err := io.ReadFull(r, full[3:]); err != nil {
				return nil, fmt.Errorf("rtu data read: %w", err)
			}
			return full, nil
		case 0x07:
			dataLen = 1 // read exception status: one output byte
		case 0x0B:
			dataLen = 4 // comm event counter: status (2) + event count (2)
		case 0x05, 0x06, 0x0F, 0x10:
			dataLen = 4 // address (2) + value/quantity (2)
		default:
			return nil, fmt.Errorf("unsupported RTU function code 0x%02X", fc)
		}
	}

	rest := make([]byte, dataLen+2) // data + CRC
	if _, err := io.ReadFull(r, rest); err != nil {
		return nil, fmt.Errorf("rtu data read: %w", err)
	}
	frame := append(header, rest...)
	return frame, nil
}

// crc16Modbus calculates the CRC-16/Modbus checksum.
var crc16Table [256]uint16

func init() {
	for i := 0; i < 256; i++ {
		crc := uint16(i)
		for j := 0; j < 8; j++ {
			if crc&1 != 0 {
				crc = (crc >> 1) ^ 0xA001
			} else {
				crc >>= 1
			}
		}
		crc16Table[i] = crc
	}
}

// crc16Modbus calculates the CRC-16/Modbus checksum using a pre-calculated lookup table.
func crc16Modbus(data []byte) []byte {
	crc := uint16(0xFFFF)
	for _, b := range data {
		crc = (crc >> 8) ^ crc16Table[byte(crc)^b]
	}
	return []byte{byte(crc), byte(crc >> 8)}
}
