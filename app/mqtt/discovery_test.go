package mqtt

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/UlysseM/evdance-ble-mqtt/app/config"
)

func TestPublishHomeAssistantDiscoveryDisabled(t *testing.T) {
	bridge := NewBridge(config.Config{
		Charger: config.ChargerConfig{DeviceID: "EVDANCE0000000000000"},
		MQTT: config.MQTTConfig{
			BaseTopic: "evdance",
			ClientID:  "evdance-mqtt",
		},
		HomeAssistant: config.HomeAssistantConfig{Enabled: false},
	}, nil, nil)
	pub := &mockPublisher{}

	if err := bridge.PublishHomeAssistantDiscovery(context.Background(), pub); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(pub.published) != 0 {
		t.Fatalf("expected 0 messages when disabled, got %d", len(pub.published))
	}
}

func TestPublishHomeAssistantDiscoveryEnabled(t *testing.T) {
	bridge := NewBridge(config.Config{
		Charger: config.ChargerConfig{DeviceID: "EVDANCE0000000000000"},
		MQTT: config.MQTTConfig{
			BaseTopic: "evdance2mqtt",
			ClientID:  "evdance-mqtt",
		},
		HomeAssistant: config.HomeAssistantConfig{
			Enabled:         true,
			DiscoveryPrefix: "homeassistant",
		},
	}, nil, nil)
	pub := &mockPublisher{}

	if err := bridge.PublishHomeAssistantDiscovery(context.Background(), pub); err != nil {
		t.Fatalf("PublishHomeAssistantDiscovery error: %v", err)
	}

	if len(pub.published) != 13 {
		t.Fatalf("expected 13 discovery messages, got %d", len(pub.published))
	}

	got := make(map[string]discoveryPayload, len(pub.published))
	for _, msg := range pub.published {
		if !msg.Retain {
			t.Errorf("expected retained discovery message on %s", msg.Topic)
		}
		if msg.QoS != 1 {
			t.Errorf("expected QoS 1 on %s, got %d", msg.Topic, msg.QoS)
		}
		var payload discoveryPayload
		if err := json.Unmarshal(msg.Payload, &payload); err != nil {
			t.Fatalf("unmarshal discovery payload on %s: %v", msg.Topic, err)
		}
		if len(payload.Availability) == 0 || payload.Availability[0].Topic != "evdance2mqtt/bridge/availability" {
			t.Errorf("expected bridge availability first on %s: %+v", msg.Topic, payload.Availability)
		}
		if strings.HasSuffix(msg.Topic, "/ble_connected/config") {
			if len(payload.Availability) != 1 {
				t.Errorf("ble_connected must depend only on bridge availability: %+v", payload.Availability)
			}
		} else if len(payload.Availability) != 2 || payload.Availability[1].Topic != "evdance2mqtt/availability" || payload.AvailabilityMode != "all" {
			t.Errorf("unexpected charger availability on %s: %+v mode=%q", msg.Topic, payload.Availability, payload.AvailabilityMode)
		}
		if len(payload.Device.Identifiers) != 1 || payload.Device.Identifiers[0] != "EVDANCE0000000000000" {
			t.Errorf("unexpected device identifiers on %s: %+v", msg.Topic, payload.Device.Identifiers)
		}
		got[msg.Topic] = payload
	}

	if ble, ok := got["homeassistant/binary_sensor/EVDANCE0000000000000/ble_connected/config"]; !ok ||
		ble.StateTopic != "evdance2mqtt/sensor/ble_connected" ||
		ble.DeviceClass != "connectivity" ||
		ble.PayloadOn != "true" || ble.PayloadOff != "false" ||
		ble.EntityCategory != "diagnostic" {
		t.Errorf("unexpected ble_connected discovery: %+v (ok=%v)", ble, ok)
	}
	if plugged, ok := got["homeassistant/binary_sensor/EVDANCE0000000000000/plugged_in/config"]; !ok || plugged.StateTopic != "evdance2mqtt/sensor/plugged_in" {
		t.Errorf("unexpected plugged_in discovery: %+v (ok=%v)", plugged, ok)
	}
	if complete, ok := got["homeassistant/binary_sensor/EVDANCE0000000000000/charge_complete/config"]; !ok || complete.StateTopic != "evdance2mqtt/sensor/charge_complete" {
		t.Errorf("unexpected charge_complete discovery: %+v (ok=%v)", complete, ok)
	}
	if energy, ok := got["homeassistant/sensor/EVDANCE0000000000000/energy/config"]; !ok || energy.UnitOfMeasurement != "Wh" || energy.StateTopic != "evdance2mqtt/sensor/energy" {
		t.Errorf("unexpected energy discovery: %+v (ok=%v)", energy, ok)
	}
	if sw, ok := got["homeassistant/switch/EVDANCE0000000000000/charging_control/config"]; !ok ||
		sw.StateTopic != "evdance2mqtt/sensor/charging" ||
		sw.CommandTopic != "evdance2mqtt/command/charging" ||
		sw.PayloadOn != "start" || sw.PayloadOff != "stop" {
		t.Errorf("unexpected charging_control switch discovery: %+v (ok=%v)", sw, ok)
	}
	if pnc, ok := got["homeassistant/switch/EVDANCE0000000000000/plug_and_charge/config"]; !ok ||
		pnc.StateTopic != "evdance2mqtt/sensor/plug_and_charge" ||
		pnc.CommandTopic != "evdance2mqtt/command/plug_and_charge" ||
		pnc.PayloadOn != "true" || pnc.PayloadOff != "false" ||
		pnc.EntityCategory != "config" {
		t.Errorf("unexpected plug_and_charge switch discovery: %+v (ok=%v)", pnc, ok)
	}
	if num, ok := got["homeassistant/number/EVDANCE0000000000000/max_current/config"]; !ok ||
		num.StateTopic != "evdance2mqtt/sensor/max_current" ||
		num.CommandTopic != "evdance2mqtt/command/max_current" ||
		num.Min == nil || *num.Min != 6 ||
		num.Max == nil || *num.Max != 16 ||
		num.Step == nil || *num.Step != 1 {
		t.Errorf("unexpected max_current number discovery: %+v (ok=%v)", num, ok)
	}
}
