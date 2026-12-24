package mqtt

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/eclipse/paho.golang/paho"

	"github.com/UlysseM/evdance-ble-mqtt/app/config"
	"github.com/UlysseM/evdance-ble-mqtt/app/evdance"
)

type mockPublisher struct {
	published []*paho.Publish
}

func (m *mockPublisher) Publish(_ context.Context, p *paho.Publish) (*paho.PublishResponse, error) {
	m.published = append(m.published, p)
	return &paho.PublishResponse{}, nil
}

type mockCharger struct {
	state       evdance.ChargerState
	startCalled int
	stopCalled  int
	setAmps     []uint16
	setPNC      []bool
}

func (m *mockCharger) State() evdance.ChargerState {
	return m.state
}

func (m *mockCharger) StartCharging() error {
	m.startCalled++
	m.state.Charging = true
	return nil
}

func (m *mockCharger) StopCharging() error {
	m.stopCalled++
	m.state.Charging = false
	return nil
}

func (m *mockCharger) SetMaxCurrent(amps uint16) error {
	m.setAmps = append(m.setAmps, amps)
	m.state.MaxCurrentAmps = amps
	return nil
}

func (m *mockCharger) SetPlugAndCharge(enabled bool) error {
	m.setPNC = append(m.setPNC, enabled)
	m.state.PlugAndCharge = enabled
	return nil
}

type topicPayload struct {
	topic   string
	payload string
}

func assertPublished(t *testing.T, pub *mockPublisher, want []topicPayload) {
	t.Helper()
	if len(pub.published) != len(want) {
		t.Fatalf("expected %d publishes %+v, got %d: %+v", len(want), want, len(pub.published), pub.published)
	}
	for i, w := range want {
		got := pub.published[i]
		if got.Topic != w.topic || string(got.Payload) != w.payload {
			t.Fatalf("publish[%d] = %s=%q, want %s=%q", i, got.Topic, got.Payload, w.topic, w.payload)
		}
		if !got.Retain {
			t.Errorf("expected retained message on %s", got.Topic)
		}
	}
}

func TestPublishStateAndOnlyOnChange(t *testing.T) {
	bridge := NewBridge(config.Config{
		MQTT: config.MQTTConfig{BaseTopic: "evdance"},
	}, nil, nil)
	pub := &mockPublisher{}

	st := evdance.ChargerState{
		Connected:      true,
		HasTelemetry:   true,
		Plugged:        true,
		Charging:       true,
		ChargeComplete: false,
		TemperatureC:   32,
		VoltageV:       240,
		CurrentAmps:    15,
		PowerKW:        3.6,
		EnergyWh:       43,
		DurationSec:    600,
		MaxCurrentAmps: 16,
		PlugAndCharge:  true,
		Status:         3,
	}

	if err := bridge.PublishState(context.Background(), pub, st); err != nil {
		t.Fatalf("PublishState error: %v", err)
	}

	// 1 ble_connected + 1 availability + 11 individual sensor topics + 1 combined state topic = 14 messages.
	if len(pub.published) != 14 {
		t.Fatalf("expected 14 initial publishes, got %d", len(pub.published))
	}

	got := make(map[string]string, len(pub.published))
	for _, msg := range pub.published {
		got[msg.Topic] = string(msg.Payload)
		if !msg.Retain {
			t.Errorf("expected retained message on %s", msg.Topic)
		}
		if msg.QoS != 1 {
			t.Errorf("expected QoS 1 on %s, got %d", msg.Topic, msg.QoS)
		}
	}

	wantTopics := map[string]string{
		"evdance/availability":           "online",
		"evdance/sensor/ble_connected":   "true",
		"evdance/sensor/plugged_in":      "true",
		"evdance/sensor/charging":        "true",
		"evdance/sensor/temperature":     "32",
		"evdance/sensor/voltage":         "240",
		"evdance/sensor/current":         "15",
		"evdance/sensor/power":           "3.6",
		"evdance/sensor/energy":          "43",
		"evdance/sensor/charge_duration": "600",
		"evdance/sensor/charge_complete": "false",
		"evdance/sensor/max_current":     "16",
		"evdance/sensor/plug_and_charge": "true",
	}
	for topic, want := range wantTopics {
		if got[topic] != want {
			t.Errorf("topic %s = %q, want %q", topic, got[topic], want)
		}
	}

	var decoded StatePayload
	if err := json.Unmarshal([]byte(got["evdance/state"]), &decoded); err != nil {
		t.Fatalf("failed to decode state JSON: %v", err)
	}
	if !decoded.PluggedIn || !decoded.Charging || decoded.ChargeComplete || !decoded.PlugAndCharge ||
		decoded.PowerKW != 3.6 || decoded.EnergyWh != 43 || decoded.ChargeDuration != 600 || decoded.MaxCurrentA != 16 {
		t.Errorf("unexpected decoded state JSON: %+v", decoded)
	}

	// Re-publishing unchanged state should publish nothing.
	pub.published = nil
	if err := bridge.PublishState(context.Background(), pub, st); err != nil {
		t.Fatalf("second PublishState error: %v", err)
	}
	if len(pub.published) != 0 {
		t.Fatalf("expected 0 publishes when unchanged, got %d", len(pub.published))
	}

	// Changing Charging -> false and ChargeComplete -> true publishes those two + state.
	pub.published = nil
	st.Charging = false
	st.ChargeComplete = true
	if err := bridge.PublishState(context.Background(), pub, st); err != nil {
		t.Fatalf("third PublishState error: %v", err)
	}
	if len(pub.published) != 3 {
		t.Fatalf("expected 3 publishes (charging + charge_complete + state), got %d", len(pub.published))
	}

	// Changing only Status (e.g. between fault codes) must still republish evdance/state.
	pub.published = nil
	st.Status = 5
	if err := bridge.PublishState(context.Background(), pub, st); err != nil {
		t.Fatalf("status-only PublishState error: %v", err)
	}
	if len(pub.published) != 1 || pub.published[0].Topic != "evdance/state" {
		t.Fatalf("expected only evdance/state on status-only change, got %+v", pub.published)
	}
	var statusDecoded StatePayload
	if err := json.Unmarshal(pub.published[0].Payload, &statusDecoded); err != nil {
		t.Fatalf("decode status-only state JSON: %v", err)
	}
	if statusDecoded.Status != 5 || statusDecoded.StatusName != "failed_over_temperature" {
		t.Fatalf("unexpected status-only state JSON: %+v", statusDecoded)
	}

	// BLE disconnect flips ble_connected=false and availability to offline without publishing sensor/state topics.
	pub.published = nil
	st.Connected = false
	st.HasTelemetry = false
	if err := bridge.PublishState(context.Background(), pub, st); err != nil {
		t.Fatalf("fourth PublishState error: %v", err)
	}
	assertPublished(t, pub, []topicPayload{
		{"evdance/sensor/ble_connected", "false"},
		{"evdance/availability", "offline"},
	})

	// BLE GATT reconnect before metrics arrive publishes only ble_connected=true (availability stays offline).
	pub.published = nil
	st.Connected = true
	st.HasTelemetry = false
	if err := bridge.PublishState(context.Background(), pub, st); err != nil {
		t.Fatalf("reconnect without telemetry PublishState error: %v", err)
	}
	// Only the BLE connectivity sensor flips back to connected.
	assertPublished(t, pub, []topicPayload{{"evdance/sensor/ble_connected", "true"}})

	// Receiving unchanged charger metrics flips availability back to online without redundant state republish.
	pub.published = nil
	st.Connected = true
	st.HasTelemetry = true
	if err := bridge.PublishState(context.Background(), pub, st); err != nil {
		t.Fatalf("fifth PublishState error: %v", err)
	}
	assertPublished(t, pub, []topicPayload{{"evdance/availability", "online"}})
}

func TestPublishStateWaitsForChargerMetrics(t *testing.T) {
	bridge := NewBridge(config.Config{
		MQTT: config.MQTTConfig{BaseTopic: "evdance"},
	}, nil, nil)
	pub := &mockPublisher{}

	// 1. Cold startup (not connected, no telemetry): publishes ble_connected=false and availability=offline.
	if err := bridge.PublishState(context.Background(), pub, evdance.ChargerState{}); err != nil {
		t.Fatalf("startup PublishState error: %v", err)
	}
	assertPublished(t, pub, []topicPayload{
		{"evdance/sensor/ble_connected", "false"},
		{"evdance/availability", "offline"},
	})

	// 2. BLE GATT connected but no PropertyJSON metrics received yet: must NOT publish zeroed sensor/* or state,
	// but the BLE connectivity sensor reports the established link.
	pub.published = nil
	if err := bridge.PublishState(context.Background(), pub, evdance.ChargerState{Connected: true}); err != nil {
		t.Fatalf("pre-telemetry PublishState error: %v", err)
	}
	assertPublished(t, pub, []topicPayload{{"evdance/sensor/ble_connected", "true"}})

	// 3. First real charger telemetry arrives (4300 Wh retained from last session): publishes sensors then online + state, never 0 Wh.
	pub.published = nil
	st := evdance.ChargerState{
		Connected:    true,
		HasTelemetry: true,
		Plugged:      false,
		VoltageV:     242,
		EnergyWh:     4300,
		Status:       1,
	}
	if err := bridge.PublishState(context.Background(), pub, st); err != nil {
		t.Fatalf("first telemetry PublishState error: %v", err)
	}
	// ble_connected was already published in step 2, so 13 messages here.
	if len(pub.published) != 13 {
		t.Fatalf("expected 13 publishes on first telemetry, got %d", len(pub.published))
	}
	got := make(map[string]string, len(pub.published))
	for _, msg := range pub.published {
		got[msg.Topic] = string(msg.Payload)
	}
	if got["evdance/sensor/energy"] != "4300" || got["evdance/availability"] != "online" {
		t.Fatalf("expected energy=4300 and availability=online, got energy=%q avail=%q", got["evdance/sensor/energy"], got["evdance/availability"])
	}
	// availability=online must appear after energy sensor so HA never sees online with stale/zero sensor values.
	var energyIdx, availIdx int
	for i, msg := range pub.published {
		if msg.Topic == "evdance/sensor/energy" {
			energyIdx = i
		}
		if msg.Topic == "evdance/availability" {
			availIdx = i
		}
	}
	if availIdx < energyIdx {
		t.Fatalf("expected availability=online (idx %d) after sensor/energy (idx %d)", availIdx, energyIdx)
	}

	// 4. BLE disconnect -> offline, then reconnect without telemetry -> 0 publishes, then telemetry with same 4300 Wh -> online (energy never goes to 0).
	pub.published = nil
	st.Connected = false
	st.HasTelemetry = false
	if err := bridge.PublishState(context.Background(), pub, st); err != nil {
		t.Fatalf("disconnect PublishState error: %v", err)
	}
	assertPublished(t, pub, []topicPayload{
		{"evdance/sensor/ble_connected", "false"},
		{"evdance/availability", "offline"},
	})

	pub.published = nil
	st.Connected = true
	if err := bridge.PublishState(context.Background(), pub, st); err != nil {
		t.Fatalf("reconnect pre-telemetry error: %v", err)
	}
	assertPublished(t, pub, []topicPayload{{"evdance/sensor/ble_connected", "true"}})

	pub.published = nil
	st.HasTelemetry = true
	if err := bridge.PublishState(context.Background(), pub, st); err != nil {
		t.Fatalf("reconnect telemetry error: %v", err)
	}
	assertPublished(t, pub, []topicPayload{{"evdance/availability", "online"}})
}

func TestHandleInboundChargingCommands(t *testing.T) {
	charger := &mockCharger{}
	bridge := NewBridge(config.Config{
		MQTT: config.MQTTConfig{BaseTopic: "evdance"},
	}, charger, nil)
	pub := &mockPublisher{}

	for _, tc := range []struct {
		topic   string
		payload string
		want    bool
	}{
		{"evdance/command/charging", "start", true},
		{"evdance/command/charging", "OFF", false},
		{"evdance/command/charging", "true", true},
	} {
		handled, err := bridge.handleInboundMessage(paho.PublishReceived{
			Packet: &paho.Publish{
				Topic:   tc.topic,
				Payload: []byte(tc.payload),
			},
		})
		if err != nil {
			t.Fatalf("handleInboundMessage(%s=%q) error: %v", tc.topic, tc.payload, err)
		}
		if !handled {
			t.Fatalf("expected %s=%q to be handled", tc.topic, tc.payload)
		}
		select {
		case got := <-bridge.chargingCmdCh:
			if got != tc.want {
				t.Errorf("%s=%q queued %v, want %v", tc.topic, tc.payload, got, tc.want)
			}
			bridge.handleChargingCommand(context.Background(), pub, got)
		default:
			t.Fatalf("expected chargingCmdCh signal for %s=%q", tc.topic, tc.payload)
		}
	}

	if charger.startCalled != 2 || charger.stopCalled != 1 {
		t.Errorf("expected 2 start and 1 stop calls, got start=%d stop=%d", charger.startCalled, charger.stopCalled)
	}
}

func TestHandleInboundMaxCurrentCommands(t *testing.T) {
	charger := &mockCharger{}
	bridge := NewBridge(config.Config{
		MQTT: config.MQTTConfig{BaseTopic: "evdance"},
	}, charger, nil)
	pub := &mockPublisher{}

	for _, tc := range []struct {
		topic   string
		payload string
		want    uint16
		valid   bool
	}{
		{"evdance/command/max_current", "6", 6, true},
		{"evdance/command/max_current", "10.0", 10, true},
		{"evdance/command/max_current", "16", 16, true},
		{"evdance/command/max_current", "5", 0, false},
		{"evdance/command/max_current", "17", 0, false},
		{"evdance/command/max_current", "10.5", 0, false},
		{"evdance/command/max_current", "abc", 0, false},
	} {
		handled, err := bridge.handleInboundMessage(paho.PublishReceived{
			Packet: &paho.Publish{
				Topic:   tc.topic,
				Payload: []byte(tc.payload),
			},
		})
		if err != nil {
			t.Fatalf("handleInboundMessage(%s=%q) error: %v", tc.topic, tc.payload, err)
		}
		if !handled {
			t.Fatalf("expected %s=%q to be handled", tc.topic, tc.payload)
		}
		select {
		case got := <-bridge.maxCurrentCmdCh:
			if !tc.valid {
				t.Errorf("%s=%q should have been rejected, but queued %d", tc.topic, tc.payload, got)
			} else if got != tc.want {
				t.Errorf("%s=%q queued %d, want %d", tc.topic, tc.payload, got, tc.want)
			}
			bridge.handleMaxCurrentCommand(context.Background(), pub, got)
		default:
			if tc.valid {
				t.Fatalf("expected maxCurrentCmdCh signal for %s=%q", tc.topic, tc.payload)
			}
		}
	}

	if len(charger.setAmps) != 3 {
		t.Fatalf("expected 3 SetMaxCurrent calls, got %v", charger.setAmps)
	}
}

func TestHandleInboundPlugAndChargeCommands(t *testing.T) {
	charger := &mockCharger{}
	bridge := NewBridge(config.Config{
		MQTT: config.MQTTConfig{BaseTopic: "evdance"},
	}, charger, nil)
	pub := &mockPublisher{}

	for _, tc := range []struct {
		topic   string
		payload string
		want    bool
		valid   bool
	}{
		{"evdance/command/plug_and_charge", "true", true, true},
		{"evdance/command/plug_and_charge", "false", false, true},
		{"evdance/command/plug_and_charge", "anti_theft", false, true},
		{"evdance/command/plug_and_charge", "ON", true, true},
		{"evdance/command/plug_and_charge", "invalid", false, false},
	} {
		handled, err := bridge.handleInboundMessage(paho.PublishReceived{
			Packet: &paho.Publish{
				Topic:   tc.topic,
				Payload: []byte(tc.payload),
			},
		})
		if err != nil {
			t.Fatalf("handleInboundMessage(%s=%q) error: %v", tc.topic, tc.payload, err)
		}
		if !handled {
			t.Fatalf("expected %s=%q to be handled", tc.topic, tc.payload)
		}
		select {
		case got := <-bridge.plugAndChargeCmdCh:
			if !tc.valid {
				t.Errorf("%s=%q should have been rejected, but queued %v", tc.topic, tc.payload, got)
			} else if got != tc.want {
				t.Errorf("%s=%q queued %v, want %v", tc.topic, tc.payload, got, tc.want)
			}
			bridge.handlePlugAndChargeCommand(context.Background(), pub, got)
		default:
			if tc.valid {
				t.Fatalf("expected plugAndChargeCmdCh signal for %s=%q", tc.topic, tc.payload)
			}
		}
	}

	wantCalls := []bool{true, false, false, true}
	if len(charger.setPNC) != len(wantCalls) {
		t.Fatalf("expected %d SetPlugAndCharge calls, got %v", len(wantCalls), charger.setPNC)
	}
	for i, w := range wantCalls {
		if charger.setPNC[i] != w {
			t.Errorf("SetPlugAndCharge call[%d] = %v, want %v", i, charger.setPNC[i], w)
		}
	}
}
