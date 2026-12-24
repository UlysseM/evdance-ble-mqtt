package evdance

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"sync"
	"testing"
	"time"
)

func TestCRC8ITU(t *testing.T) {
	got := CRC8ITU([]byte("123456789"))
	if got != 0xA1 {
		t.Fatalf("CRC8ITU(\"123456789\") = 0x%02X, want 0xA1", got)
	}
}

func TestFrameRoundTripWithEscaping(t *testing.T) {
	dp := EncodeDP(DPMaxCurrent, []byte{0x7E, 0x7D, 0x10})
	msg := ProtocolMessage{MsgType: MsgTypeDPCommand, SubType: dp[0], Payload: dp[1:]}

	raw := EncodeFrame(msg)
	if raw[0] != FrameDelimiter || raw[len(raw)-1] != FrameDelimiter {
		t.Fatalf("missing 0x7E frame delimiters: %x", raw)
	}

	var acc FrameAccumulator
	mid := len(raw) / 2
	if f := acc.Push(raw[:mid]); len(f) != 0 {
		t.Fatalf("expected 0 frames after first chunk, got %d", len(f))
	}
	frames := acc.Push(raw[mid:])
	if len(frames) != 1 {
		t.Fatalf("expected 1 frame after second chunk, got %d", len(frames))
	}

	decoded, err := DecodeFrame(frames[0])
	if err != nil {
		t.Fatalf("DecodeFrame failed: %v", err)
	}
	if decoded.MsgType != msg.MsgType || decoded.SubType != msg.SubType || !bytes.Equal(decoded.Payload, msg.Payload) {
		t.Fatalf("round-trip mismatch: got %+v, want %+v", decoded, msg)
	}
	if reEncoded := EncodeFrame(decoded); !bytes.Equal(reEncoded, raw) {
		t.Fatalf("re-encode mismatch: got %x, want %x", reEncoded, raw)
	}

	parsedDP, err := DecodeDP(append([]byte{decoded.SubType}, decoded.Payload...))
	if err != nil {
		t.Fatalf("DecodeDP failed: %v", err)
	}
	if parsedDP.Key != DPMaxCurrent || !bytes.Equal(parsedDP.Value, []byte{0x7E, 0x7D, 0x10}) {
		t.Fatalf("DP mismatch: got %+v", parsedDP)
	}

	// CRC-valid frames whose header bytes body[1:3] differ from len(body)-3 must still
	// decode cleanly (matches libapp.so, which validates delimiters + CRC-8/ITU only).
	altHdrInner := []byte{MsgTypePropertyJSON1, 0x00, 0x02, 0x6C, '{', '}'}
	altHdrRaw := append([]byte{FrameDelimiter}, Escape(append(altHdrInner, CRC8ITU(altHdrInner)))...)
	altHdrRaw = append(altHdrRaw, FrameDelimiter)
	altDecoded, err := DecodeFrame(altHdrRaw)
	if err != nil {
		t.Fatalf("DecodeFrame rejected CRC-valid frame with non-standard header length: %v", err)
	}
	if altDecoded.MsgType != MsgTypePropertyJSON1 || altDecoded.SubType != 0x6C || string(altDecoded.Payload) != "{}" {
		t.Fatalf("unexpected decode for alt header frame: %+v", altDecoded)
	}
}

func TestLiveIncomingFrames(t *testing.T) {
	// Live 0x10 AuthResult packet: body[0]=0x10, body[1]=0x00, body[2]=0x02, body[3]=0x02 (SubType), body[4]=0x01 (Payload)
	authResInner := []byte{0x10, 0x00, 0x02, 0x02, 0x01}
	authResRaw := append([]byte{FrameDelimiter}, Escape(append(authResInner, CRC8ITU(authResInner)))...)
	authResRaw = append(authResRaw, FrameDelimiter)

	authResMsg, err := DecodeFrame(authResRaw)
	if err != nil {
		t.Fatalf("DecodeFrame(0x10) failed: %v", err)
	}
	if authResMsg.MsgType != MsgTypeAuthResult || authResMsg.SubType != 0x02 || !bytes.Equal(authResMsg.Payload, []byte{0x01}) {
		t.Fatalf("unexpected 0x10 decode: %+v", authResMsg)
	}

	// Live 0xFC PropertyJSON packet with leading 0x6C ('l') SubType byte.
	jsonBody := []byte(`{"voltage":242,"current":0,"status":2,"temper":32,"kw":0,"kwh":20,"mtp":1,"hour":0,"minute":0,"setcurrent":16,"setKwh":0}`)
	propInner := append([]byte{MsgTypePropertyJSON1, 0x00, byte(len(jsonBody) + 1), 0x6C}, jsonBody...)
	propRaw := append([]byte{FrameDelimiter}, Escape(append(propInner, CRC8ITU(propInner)))...)
	propRaw = append(propRaw, FrameDelimiter)

	propMsg, err := DecodeFrame(propRaw)
	if err != nil {
		t.Fatalf("DecodeFrame(0xFC) failed: %v", err)
	}
	if propMsg.MsgType != MsgTypePropertyJSON1 || propMsg.SubType != 0x6C || !bytes.Equal(propMsg.Payload, jsonBody) {
		t.Fatalf("unexpected 0xFC decode: msgType=0x%02X subType=0x%02X payload=%q", propMsg.MsgType, propMsg.SubType, propMsg.Payload)
	}
}

func TestCommandBuilders(t *testing.T) {
	authRaw := BuildAuthResponse("EVDANCE0000000000000", "")
	authMsg, err := DecodeFrame(authRaw)
	if err != nil {
		t.Fatalf("DecodeFrame(auth) failed: %v", err)
	}
	if authMsg.MsgType != MsgTypeAuthResp {
		t.Fatalf("auth MsgType = 0x%02X, want 0x%02X", authMsg.MsgType, MsgTypeAuthResp)
	}
	wantFull := append([]byte{0x0E}, []byte("YCC")...)
	wantFull = append(wantFull, byte(len("EVDANCE0000000000000")))
	wantFull = append(wantFull, []byte("EVDANCE0000000000000")...)
	wantFull = append(wantFull, 0)
	gotFull := append([]byte{authMsg.SubType}, authMsg.Payload...)
	if !bytes.Equal(gotFull, wantFull) {
		t.Fatalf("auth payload = %x, want %x", gotFull, wantFull)
	}

	startMsg, err := DecodeFrame(BuildStartCharging())
	if err != nil {
		t.Fatalf("DecodeFrame(start) failed: %v", err)
	}
	if startMsg.MsgType != MsgTypeDPCommand {
		t.Fatalf("start MsgType = 0x%02X, want 0x%02X", startMsg.MsgType, MsgTypeDPCommand)
	}
	startDP, err := DecodeDP(append([]byte{startMsg.SubType}, startMsg.Payload...))
	if err != nil || startDP.Key != DPChargingSwitch || !bytes.Equal(startDP.Value, []byte{0x02}) {
		t.Fatalf("start DP = %+v, err=%v", startDP, err)
	}

	stopMsg, err := DecodeFrame(BuildStopCharging())
	if err != nil {
		t.Fatalf("DecodeFrame(stop) failed: %v", err)
	}
	stopDP, err := DecodeDP(append([]byte{stopMsg.SubType}, stopMsg.Payload...))
	if err != nil || stopDP.Key != DPChargingSwitch || !bytes.Equal(stopDP.Value, []byte{0x01}) {
		t.Fatalf("stop DP = %+v, err=%v", stopDP, err)
	}

	ampMsg, err := DecodeFrame(BuildSetMaxCurrent(16))
	if err != nil {
		t.Fatalf("DecodeFrame(amp) failed: %v", err)
	}
	ampDP, err := DecodeDP(append([]byte{ampMsg.SubType}, ampMsg.Payload...))
	if err != nil || ampDP.Key != DPMaxCurrent || binary.BigEndian.Uint16(ampDP.Value) != 16 {
		t.Fatalf("amp DP = %+v, err=%v", ampDP, err)
	}

	pncOnMsg, err := DecodeFrame(BuildSetPlugAndCharge(true))
	if err != nil {
		t.Fatalf("DecodeFrame(plug_and_charge=true) failed: %v", err)
	}
	pncOnDP, err := DecodeDP(append([]byte{pncOnMsg.SubType}, pncOnMsg.Payload...))
	if err != nil || pncOnDP.Key != DPWorkingMode || !bytes.Equal(pncOnDP.Value, []byte{WorkingModePlugAndCharge}) {
		t.Fatalf("plug_and_charge=true DP = %+v, err=%v", pncOnDP, err)
	}

	pncOffMsg, err := DecodeFrame(BuildSetPlugAndCharge(false))
	if err != nil {
		t.Fatalf("DecodeFrame(plug_and_charge=false) failed: %v", err)
	}
	pncOffDP, err := DecodeDP(append([]byte{pncOffMsg.SubType}, pncOffMsg.Payload...))
	if err != nil || pncOffDP.Key != DPWorkingMode || !bytes.Equal(pncOffDP.Value, []byte{WorkingModeAntiTheft}) {
		t.Fatalf("plug_and_charge=false DP = %+v, err=%v", pncOffDP, err)
	}

	// Verify exact wire bytes against known-good captures from hardware.
	if got := hex.EncodeToString(BuildACK(MsgTypeAuthReq)); got != "7efa0003000e009b7e" {
		t.Fatalf("BuildACK(0x0E) = %s, want 7efa0003000e009b7e", got)
	}
	if got := hex.EncodeToString(BuildStopCharging()); got != "7e0600050012000101eb7e" {
		t.Fatalf("BuildStopCharging() = %s, want 7e0600050012000101eb7e", got)
	}
	if got := hex.EncodeToString(BuildSetMaxCurrent(3)); got != "7e060006000400020003d87e" {
		t.Fatalf("BuildSetMaxCurrent(3) = %s, want 7e060006000400020003d87e", got)
	}
}

func TestApplyPropertyJSON(t *testing.T) {
	var st ChargerState
	st.Connected = true
	if st.HasTelemetry {
		t.Fatal("expected HasTelemetry=false before first PropertyJSON apply")
	}

	payload := []byte(`{"voltage":242,"current":0,"status":2,"temper":32,"kw":0,"kwh":20,"mtp":1,"hour":0,"minute":0,"setcurrent":16,"setKwh":0}`)

	changed, err := st.ApplyPropertyJSON(payload)
	if err != nil {
		t.Fatalf("ApplyPropertyJSON failed: %v", err)
	}
	if !changed {
		t.Fatal("expected changed=true on first PropertyJSON apply")
	}
	if !st.HasTelemetry {
		t.Fatal("expected HasTelemetry=true after PropertyJSON apply")
	}
	if st.VoltageV != 242 || st.TemperatureC != 32 || st.Status != 2 {
		t.Fatalf("unexpected telemetry: V=%.1f temp=%.1f status=%d", st.VoltageV, st.TemperatureC, st.Status)
	}
	if !st.Plugged || st.MaxCurrentAmps != 16 || st.EnergyWh != 20 || st.Charging {
		t.Fatalf("unexpected plug/limits/energy/charging: plugged=%v max=%d wh=%.1f charging=%v", st.Plugged, st.MaxCurrentAmps, st.EnergyWh, st.Charging)
	}

	// Re-applying identical JSON should report changed=false.
	changed, err = st.ApplyPropertyJSON(payload)
	if err != nil {
		t.Fatalf("second ApplyPropertyJSON failed: %v", err)
	}
	if changed {
		t.Fatal("expected changed=false on identical PropertyJSON")
	}

	// After a BLE reconnect (HasTelemetry reset to false), re-applying identical JSON reports changed=true.
	st.HasTelemetry = false
	changed, err = st.ApplyPropertyJSON(payload)
	if err != nil || !changed || !st.HasTelemetry {
		t.Fatalf("expected changed=true and HasTelemetry=true on first telemetry after reconnect: changed=%v hasTelemetry=%v err=%v", changed, st.HasTelemetry, err)
	}

	// Simulate unplugged status=1.
	unpluggedPayload := []byte(`{"voltage":242,"current":0,"status":1,"temper":32,"kw":0,"kwh":20,"hour":0,"minute":0,"setcurrent":16}`)
	changed, err = st.ApplyPropertyJSON(unpluggedPayload)
	if err != nil || !changed || st.Plugged || st.Charging {
		t.Fatalf("unplugged status=1 failed: changed=%v err=%v plugged=%v charging=%v", changed, err, st.Plugged, st.Charging)
	}

	// Simulate active charging via status=3, kw=3585 (W), current=15, kwh=43 (Wh), mtp=1 (Plug and Charge).
	chargingPayload := []byte(`{"voltage":239,"current":15,"status":3,"temper":32,"kw":3585,"kwh":43,"mtp":1,"hour":0,"minute":10,"setcurrent":16}`)
	changed, err = st.ApplyPropertyJSON(chargingPayload)
	if err != nil || !changed {
		t.Fatalf("charging ApplyPropertyJSON failed: changed=%v err=%v", changed, err)
	}
	if !st.Plugged || !st.Charging || st.ChargeComplete || !st.PlugAndCharge || st.WorkingMode != 1 || st.CurrentAmps != 15 || st.PowerKW != 3.585 || st.EnergyWh != 43 || st.DurationSec != 600 {
		t.Fatalf("unexpected charging state: %+v", st)
	}

	// Simulate anti-theft mode (mtp=2) and charge complete (status=4).
	completePayload := []byte(`{"voltage":240,"current":0,"status":4,"temper":31,"kw":0,"kwh":43,"mtp":2,"hour":0,"minute":10,"setcurrent":16}`)
	changed, err = st.ApplyPropertyJSON(completePayload)
	if err != nil || !changed {
		t.Fatalf("charge complete ApplyPropertyJSON failed: changed=%v err=%v", changed, err)
	}
	if !st.Plugged || st.Charging || !st.ChargeComplete || st.PlugAndCharge || st.WorkingMode != 2 {
		t.Fatalf("unexpected charge complete state: %+v", st)
	}

	// Returning to charging clears ChargeComplete.
	changed, err = st.ApplyPropertyJSON(chargingPayload)
	if err != nil || !changed || st.ChargeComplete {
		t.Fatalf("expected ChargeComplete=false on resume charging: changed=%v err=%v complete=%v", changed, err, st.ChargeComplete)
	}

	// Connecting when the EV has already finished charging (status=20 -> charging_complete).
	var finishedState ChargerState
	finishedState.Connected = true
	evCompletePayload := []byte(`{"voltage":240,"current":0,"status":20,"temper":28,"kw":0,"kwh":43,"mtp":1,"hour":0,"minute":10,"setcurrent":16}`)
	changed, err = finishedState.ApplyPropertyJSON(evCompletePayload)
	if err != nil || !changed {
		t.Fatalf("status=20 ApplyPropertyJSON failed: changed=%v err=%v", changed, err)
	}
	if !finishedState.Plugged || finishedState.Charging || !finishedState.ChargeComplete || finishedState.StatusName() != "charging_complete" {
		t.Fatalf("unexpected status=20 state: %+v statusName=%q", finishedState, finishedState.StatusName())
	}

	// Unplugging after completion (status=1) clears Plugged and ChargeComplete.
	changed, err = finishedState.ApplyPropertyJSON(unpluggedPayload)
	if err != nil || !changed {
		t.Fatalf("unplug after status=20 failed: changed=%v err=%v", changed, err)
	}
	if finishedState.Plugged || finishedState.Charging || finishedState.ChargeComplete {
		t.Fatalf("expected unplugged and ChargeComplete=false after status=1: %+v", finishedState)
	}
}

func TestSetMaxCurrentValidation(t *testing.T) {
	c := NewClient(Config{DeviceName: "TEST"})
	for _, invalid := range []uint16{0, 1, 5, 17, 32} {
		if err := c.SetMaxCurrent(invalid); err == nil {
			t.Errorf("SetMaxCurrent(%d) expected error, got nil", invalid)
		}
	}
	// Valid value fails only because client is not connected, not range check.
	if err := c.SetMaxCurrent(10); err == nil || err.Error() != "not connected" {
		t.Errorf("SetMaxCurrent(10) expected 'not connected', got %v", err)
	}
}

func TestConcurrentNotificationAndWriteSafety(t *testing.T) {
	if !isLinkLostWriteError(errors.New("org.bluez.Error.NotConnected")) {
		t.Fatal("expected NotConnected to trigger disconnect")
	}
	if isLinkLostWriteError(errors.New("org.bluez.Error.InProgress")) {
		t.Fatal("expected transient InProgress error not to trigger disconnect")
	}

	c := NewClient(Config{DeviceName: "EVDANCE0000000000000"})
	c.SetOnStateChange(func(st ChargerState) {
		_ = st.StatusName()
	})

	jsonBody := []byte(`{"voltage":240,"current":12,"status":3,"temper":31,"kw":2880,"kwh":43,"mtp":1,"hour":0,"minute":5,"setcurrent":16}`)
	propInner := append([]byte{MsgTypePropertyJSON1, 0x00, byte(len(jsonBody) + 1), 0x6C}, jsonBody...)
	propRaw := append([]byte{FrameDelimiter}, Escape(append(propInner, CRC8ITU(propInner)))...)
	propRaw = append(propRaw, FrameDelimiter)

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Go(func() {
			for j := 0; j < 25; j++ {
				c.handleNotifyChunk(propRaw[:10])
				c.handleNotifyChunk(propRaw[10:])
				_ = c.State()
				_ = c.LastActivity()
			}
		})
	}
	wg.Wait()
}

func TestBackoffAndWriteErrors(t *testing.T) {
	base := 5 * time.Second
	maxDelay := 30 * time.Second

	b := nextBackoff(base, base, maxDelay)
	if b != 10*time.Second {
		t.Fatalf("step 1 = %v, want 10s", b)
	}
	b = nextBackoff(b, base, maxDelay)
	if b != 20*time.Second {
		t.Fatalf("step 2 = %v, want 20s", b)
	}
	b = nextBackoff(b, base, maxDelay)
	if b != 30*time.Second {
		t.Fatalf("step 3 = %v, want 30s", b)
	}
	b = nextBackoff(b, base, maxDelay)
	if b != 30*time.Second {
		t.Fatalf("step 4 = %v, want 30s (capped)", b)
	}

	for _, errMsg := range []string{
		"org.bluez.Error.NotConnected",
		"org.bluez.Error.NotReady",
		"org.freedesktop.DBus.Error.UnknownObject",
		"read: connection closed",
	} {
		if !isLinkLostWriteError(errors.New(errMsg)) {
			t.Errorf("isLinkLostWriteError(%q) = false, want true", errMsg)
		}
	}
	if isLinkLostWriteError(errors.New("org.bluez.Error.InProgress")) {
		t.Error("isLinkLostWriteError(InProgress) = true, want false")
	}

	for _, errMsg := range []string{
		"connect to AA:BB:CC:DD:EE:FF: le-connection-abort-by-local",
		`Method "Get" with signature "ss" on interface "org.freedesktop.DBus.Properties" doesn't exist`,
		"org.bluez.Error.DoesNotExist",
	} {
		if !isConnectAbortError(errors.New(errMsg)) {
			t.Errorf("isConnectAbortError(%q) = false, want true", errMsg)
		}
	}
	if isConnectAbortError(errors.New("timed out waiting for device")) {
		t.Error("isConnectAbortError(timeout) = true, want false")
	}
}

func TestApplyDP(t *testing.T) {
	var st ChargerState

	changed, err := st.ApplyDP(DPMessage{Key: DPMaxCurrent, Value: []byte{0x00, 0x20}})
	if err != nil || !changed || st.MaxCurrentAmps != 32 {
		t.Fatalf("DP 0x04 failed: changed=%v err=%v max=%d", changed, err, st.MaxCurrentAmps)
	}

	changed, err = st.ApplyDP(DPMessage{Key: DPChargingSwitch, Value: []byte{0x02}})
	if err != nil || !changed || !st.Charging {
		t.Fatalf("DP 0x12 start failed: changed=%v err=%v charging=%v", changed, err, st.Charging)
	}

	changed, err = st.ApplyDP(DPMessage{Key: DPChargingSwitch, Value: []byte{0x02}})
	if err != nil || changed {
		t.Fatalf("DP 0x12 duplicate should not mark changed: changed=%v err=%v", changed, err)
	}

	changed, err = st.ApplyDP(DPMessage{Key: DPChargingSwitch, Value: []byte{0x01}})
	if err != nil || !changed || st.Charging {
		t.Fatalf("DP 0x12 stop failed: changed=%v err=%v charging=%v", changed, err, st.Charging)
	}

	changed, err = st.ApplyDP(DPMessage{Key: DPWorkingMode, Value: []byte{WorkingModePlugAndCharge}})
	if err != nil || !changed || !st.PlugAndCharge || st.WorkingMode != 1 {
		t.Fatalf("DP 0x0E plug_and_charge failed: changed=%v err=%v pnc=%v mode=%d", changed, err, st.PlugAndCharge, st.WorkingMode)
	}

	if changed, err := st.ApplyDP(DPMessage{Key: DPWorkingMode, Value: []byte{WorkingModeAntiTheft}}); err != nil || !changed || st.PlugAndCharge || st.WorkingMode != 2 {
		t.Fatalf("DP 0x0E anti_theft failed: changed=%v err=%v pnc=%v mode=%d", changed, err, st.PlugAndCharge, st.WorkingMode)
	}
}

func TestFrameAccumulatorMaxBufferCap(t *testing.T) {
	var acc FrameAccumulator
	chunk := make([]byte, maxFrameBufferSize+16)
	chunk[0] = FrameDelimiter
	if frames := acc.Push(chunk); len(frames) != 0 {
		t.Fatalf("expected 0 frames for unterminated oversized chunk, got %d", len(frames))
	}
	if acc.buf.Len() != 0 {
		t.Fatalf("expected accumulator buffer reset after exceeding %d bytes, got %d", maxFrameBufferSize, acc.buf.Len())
	}
}
