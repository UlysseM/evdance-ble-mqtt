package evdance

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
)

const (
	FrameDelimiter byte = 0x7E
	EscapeByte     byte = 0x7D
	Escape7D       byte = 0x01 // 0x7D -> 0x7D 0x01
	Escape7E       byte = 0x02 // 0x7E -> 0x7D 0x02
)

// Confirmed protocol message types from libapp.so.
const (
	MsgTypeConnectStatus  byte = 0x02
	MsgTypeDPCommand      byte = 0x06
	MsgTypeDPReport       byte = 0x07
	MsgTypeAuthResp       byte = 0x0D
	MsgTypeAuthReq        byte = 0x0E
	MsgTypeAuthResult     byte = 0x10
	MsgTypeACK            byte = 0xFA
	MsgTypeDeviceInfoJSON byte = 0xFB
	MsgTypePropertyJSON1  byte = 0xFC
	MsgTypePropertyJSON2  byte = 0xFE
)

// Confirmed Data Point (DP) keys from libapp.so.
const (
	DPMaxCurrent     uint16 = 0x04 // 2-byte big-endian uint16 (Amps)
	DPThreePhase     uint16 = 0x06 // 3 x 2-byte big-endian uint16 (voltage, current, power)
	DPWorkingMode    uint16 = 0x0E // 1-byte uint8 (1=plug-and-charge, 2=anti-theft)
	DPChargingSwitch uint16 = 0x12 // 1-byte uint8 (0x02=start, 0x01=stop)
)

// Charging working modes (JSON "mtp"/"workingMode" and DP 0x0E).
const (
	WorkingModePlugAndCharge byte = 0x01
	WorkingModeAntiTheft     byte = 0x02
)

// ProtocolMessage represents an unescaped evdance BLE protocol message.
type ProtocolMessage struct {
	MsgType byte
	SubType byte
	Payload []byte
}

// DPMessage represents a Data Point (MessageDataDP) payload.
type DPMessage struct {
	Key   uint16
	Value []byte
}

// CRC8ITU computes CRC-8/ITU (poly=0x07, init=0x00, xorout=0x55, no reflection).
func CRC8ITU(data []byte) byte {
	var crc byte
	for _, b := range data {
		crc ^= b
		for i := 0; i < 8; i++ {
			if crc&0x80 != 0 {
				crc = (crc << 1) ^ 0x07
			} else {
				crc <<= 1
			}
		}
	}
	return crc ^ 0x55
}

// Escape applies byte-stuffing to the inner frame bytes.
func Escape(data []byte) []byte {
	out := make([]byte, 0, len(data))
	for _, b := range data {
		switch b {
		case FrameDelimiter:
			out = append(out, EscapeByte, Escape7E)
		case EscapeByte:
			out = append(out, EscapeByte, Escape7D)
		default:
			out = append(out, b)
		}
	}
	return out
}

// Unescape reverses byte-stuffing on the inner frame bytes.
func Unescape(data []byte) ([]byte, error) {
	out := make([]byte, 0, len(data))
	for i := 0; i < len(data); i++ {
		if data[i] == EscapeByte {
			if i+1 >= len(data) {
				return nil, errors.New("truncated escape sequence")
			}
			switch data[i+1] {
			case Escape7D:
				out = append(out, EscapeByte)
			case Escape7E:
				out = append(out, FrameDelimiter)
			default:
				return nil, fmt.Errorf("invalid escape sequence: 0x7D 0x%02X", data[i+1])
			}
			i++
		} else {
			out = append(out, data[i])
		}
	}
	return out, nil
}

// EncodeFrame serializes a ProtocolMessage into a framed, escaped BLE packet:
// 0x7E + Escape([MsgType, Length(2B BE = 1+len(Payload)), SubType, Payload..., CRC8]) + 0x7E.
func EncodeFrame(msg ProtocolMessage) []byte {
	dataLen := 1 + len(msg.Payload)
	inner := make([]byte, 0, 3+dataLen+1)
	inner = append(inner, msg.MsgType, byte(dataLen>>8), byte(dataLen&0xFF), msg.SubType)
	inner = append(inner, msg.Payload...)
	crc := CRC8ITU(inner)
	inner = append(inner, crc)

	escaped := Escape(inner)
	frame := make([]byte, 0, len(escaped)+2)
	frame = append(frame, FrameDelimiter)
	frame = append(frame, escaped...)
	frame = append(frame, FrameDelimiter)
	return frame
}

// DecodeFrame validates delimiters, unescapes, verifies CRC-8/ITU, and parses ProtocolMessage.
// Note: body[1:3] is intentionally not enforced against len(body)-3 because the charger firmware
// does not always populate body[1:3] as big-endian len(body)-3 (the official app's parser in
// libapp.so likewise relies solely on 0x7E delimiters and CRC-8/ITU).
func DecodeFrame(raw []byte) (ProtocolMessage, error) {
	if len(raw) < 2 || raw[0] != FrameDelimiter || raw[len(raw)-1] != FrameDelimiter {
		return ProtocolMessage{}, errors.New("invalid frame delimiters")
	}
	inner, err := Unescape(raw[1 : len(raw)-1])
	if err != nil {
		return ProtocolMessage{}, err
	}
	if len(inner) < 5 {
		return ProtocolMessage{}, fmt.Errorf("frame too short: %d bytes", len(inner))
	}
	body := inner[:len(inner)-1]
	expectedCRC := inner[len(inner)-1]
	actualCRC := CRC8ITU(body)
	if expectedCRC != actualCRC {
		return ProtocolMessage{}, fmt.Errorf("CRC mismatch: got 0x%02X, want 0x%02X", actualCRC, expectedCRC)
	}
	return ProtocolMessage{
		MsgType: body[0],
		SubType: body[3],
		Payload: body[4:],
	}, nil
}

// EncodeDP serializes a MessageDataDP payload: [dpKey(2B BE), dpLen(2B BE), dpValue].
func EncodeDP(dpKey uint16, value []byte) []byte {
	buf := make([]byte, 4+len(value))
	binary.BigEndian.PutUint16(buf[0:2], dpKey)
	binary.BigEndian.PutUint16(buf[2:4], uint16(len(value)))
	copy(buf[4:], value)
	return buf
}

// DecodeDP parses a MessageDataDP payload.
func DecodeDP(payload []byte) (DPMessage, error) {
	if len(payload) < 4 {
		return DPMessage{}, fmt.Errorf("DP payload too short: %d bytes", len(payload))
	}
	key := binary.BigEndian.Uint16(payload[0:2])
	length := binary.BigEndian.Uint16(payload[2:4])
	if len(payload) < int(4+length) {
		return DPMessage{}, fmt.Errorf("DP value truncated: have %d, need %d", len(payload)-4, length)
	}
	return DPMessage{
		Key:   key,
		Value: payload[4 : 4+length],
	}, nil
}

// BuildACK builds a MessageDataACK frame acknowledging ackedMsgType.
func BuildACK(ackedMsgType byte) []byte {
	return EncodeFrame(ProtocolMessage{
		MsgType: MsgTypeACK,
		SubType: 0x00,
		Payload: []byte{ackedMsgType, 0x00},
	})
}

// BuildAuthResponse builds the 0x0D handshake response sent upon receiving 0x0E:
// [0x0E] + "YCC" + [len(deviceName)] + deviceName + [len(userID)] + userID.
func BuildAuthResponse(deviceName, userID string) []byte {
	d := []byte(deviceName)
	if len(d) > 255 {
		d = d[:255]
	}
	u := []byte(userID)
	if len(u) > 255 {
		u = u[:255]
	}
	payload := make([]byte, 0, 3+1+len(d)+1+len(u))
	payload = append(payload, "YCC"...)
	payload = append(payload, byte(len(d)))
	payload = append(payload, d...)
	payload = append(payload, byte(len(u)))
	payload = append(payload, u...)
	return EncodeFrame(ProtocolMessage{
		MsgType: MsgTypeAuthResp,
		SubType: MsgTypeAuthReq,
		Payload: payload,
	})
}

func buildDPCommand(dpKey uint16, value []byte) []byte {
	dp := EncodeDP(dpKey, value)
	return EncodeFrame(ProtocolMessage{
		MsgType: MsgTypeDPCommand,
		SubType: dp[0],
		Payload: dp[1:],
	})
}

// BuildStartCharging builds the DP 0x12 start-charging command (0x02).
func BuildStartCharging() []byte {
	return buildDPCommand(DPChargingSwitch, []byte{0x02})
}

// BuildStopCharging builds the DP 0x12 stop-charging command (0x01).
func BuildStopCharging() []byte {
	return buildDPCommand(DPChargingSwitch, []byte{0x01})
}

// BuildSetMaxCurrent builds the DP 0x04 command to set the max charging current limit in Amps.
func BuildSetMaxCurrent(amps uint16) []byte {
	var val [2]byte
	binary.BigEndian.PutUint16(val[:], amps)
	return buildDPCommand(DPMaxCurrent, val[:])
}

// BuildSetPlugAndCharge builds the DP 0x0E command toggling Plug and Charge (true -> 0x01)
// versus Anti-theft charging (false -> 0x02).
func BuildSetPlugAndCharge(enabled bool) []byte {
	mode := WorkingModeAntiTheft
	if enabled {
		mode = WorkingModePlugAndCharge
	}
	return buildDPCommand(DPWorkingMode, []byte{mode})
}

// maxFrameBufferSize caps buffered bytes inside FrameAccumulator to prevent unbounded
// growth if a stream sends a start delimiter without a matching end delimiter.
const maxFrameBufferSize = 4096

// FrameAccumulator buffers incoming BLE notification chunks and extracts 0x7E...0x7E frames.
type FrameAccumulator struct {
	buf bytes.Buffer
}

// Push appends a BLE notification chunk and returns any complete frames found.
func (a *FrameAccumulator) Push(chunk []byte) [][]byte {
	a.buf.Write(chunk)
	var frames [][]byte

	for {
		data := a.buf.Bytes()
		start := bytes.IndexByte(data, FrameDelimiter)
		if start < 0 {
			a.buf.Reset()
			break
		}
		if start > 0 {
			// Discard leading noise before start delimiter.
			a.buf.Next(start)
			data = a.buf.Bytes()
		}
		endRel := bytes.IndexByte(data[1:], FrameDelimiter)
		if endRel < 0 {
			// Incomplete frame; reset if it exceeds the safety cap.
			if len(data) > maxFrameBufferSize {
				a.buf.Reset()
			}
			break
		}
		frameLen := endRel + 2
		frame := make([]byte, frameLen)
		copy(frame, data[:frameLen])
		a.buf.Next(frameLen)

		// Skip empty 0x7E 0x7E syncs if two delimiters were back-to-back.
		if frameLen == 2 {
			continue
		}
		frames = append(frames, frame)
	}
	return frames
}
