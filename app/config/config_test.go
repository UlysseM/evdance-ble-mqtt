package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadYAMLConfig(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	content := `charger:
  device_id: EVDANCE0000000000000
  addr: AA:BB:CC:DD:EE:FF
mqtt:
  base_topic: evdance2mqtt
  server: mqtt://host.docker.internal:1883
  client_id: some-client-id
  password: some-password
  user: evdance
homeassistant:
  enabled: true
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write temp config: %v", err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load returned error: %v", err)
	}

	if cfg.Charger.DeviceID != "EVDANCE0000000000000" {
		t.Errorf("expected device_id EVDANCE0000000000000, got %q", cfg.Charger.DeviceID)
	}
	if cfg.Charger.Addr != "AA:BB:CC:DD:EE:FF" {
		t.Errorf("expected addr AA:BB:CC:DD:EE:FF, got %q", cfg.Charger.Addr)
	}
	if cfg.MQTT.BaseTopic != "evdance2mqtt" {
		t.Errorf("expected base_topic evdance2mqtt, got %q", cfg.MQTT.BaseTopic)
	}
	if cfg.MQTT.ClientID != "some-client-id" {
		t.Errorf("expected client_id some-client-id, got %q", cfg.MQTT.ClientID)
	}
	if cfg.MQTT.User != "evdance" || cfg.MQTT.Password != "some-password" {
		t.Errorf("unexpected mqtt credentials: user=%q password=%q", cfg.MQTT.User, cfg.MQTT.Password)
	}
	if !cfg.HomeAssistant.Enabled {
		t.Error("expected homeassistant.enabled=true")
	}
	if cfg.HomeAssistant.DiscoveryPrefix != DefaultHomeAssistantDiscoveryPrefix {
		t.Errorf("expected default DiscoveryPrefix %q, got %q", DefaultHomeAssistantDiscoveryPrefix, cfg.HomeAssistant.DiscoveryPrefix)
	}

	brokerURL, err := cfg.MQTTBrokerURL()
	if err != nil {
		t.Fatalf("MQTTBrokerURL error: %v", err)
	}
	if brokerURL.String() != "mqtt://host.docker.internal:1883" {
		t.Errorf("unexpected broker URL: %s", brokerURL.String())
	}
}

func TestLoadYAMLDefaults(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "minimal.yaml")
	content := `charger:
  device_id: EVDANCE0000000000000
mqtt:
  server: 192.168.1.10
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write temp config: %v", err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load returned error: %v", err)
	}

	if cfg.MQTT.BaseTopic != DefaultTopicPrefix {
		t.Errorf("expected default BaseTopic %q, got %q", DefaultTopicPrefix, cfg.MQTT.BaseTopic)
	}
	if cfg.MQTT.ClientID != "evdance-mqtt" {
		t.Errorf("expected default ClientID evdance-mqtt, got %q", cfg.MQTT.ClientID)
	}
	if cfg.Charger.ScanTimeoutSec != DefaultScanTimeoutSec {
		t.Errorf("expected default ScanTimeoutSec %d, got %d", DefaultScanTimeoutSec, cfg.Charger.ScanTimeoutSec)
	}
	if cfg.HomeAssistant.Enabled {
		t.Error("expected homeassistant.enabled to default to false")
	}

	brokerURL, err := cfg.MQTTBrokerURL()
	if err != nil {
		t.Fatalf("MQTTBrokerURL error: %v", err)
	}
	if brokerURL.String() != "mqtt://192.168.1.10:1883" {
		t.Errorf("unexpected broker URL: %s", brokerURL.String())
	}
}

func TestLoadValidationErrors(t *testing.T) {
	dir := t.TempDir()

	for _, tc := range []struct {
		name    string
		content string
	}{
		{
			name:    "missing-device.yaml",
			content: "mqtt:\n  server: 10.0.0.1\n",
		},
		{
			name:    "missing-mqtt.yaml",
			content: "charger:\n  device_id: EVDANCE0000000000000\n",
		},
		{
			name:    "unknown-field.yaml",
			content: "charger:\n  device_id: EVDANCE0000000000000\n  unknown_key: true\nmqtt:\n  server: 10.0.0.1\n",
		},
	} {
		path := filepath.Join(dir, tc.name)
		if err := os.WriteFile(path, []byte(tc.content), 0o600); err != nil {
			t.Fatalf("write temp config %s: %v", tc.name, err)
		}
		if _, err := Load(path); err == nil {
			t.Errorf("%s: expected validation error, got nil", tc.name)
		}
	}
}

func TestMQTTBrokerURLDefaults(t *testing.T) {
	for _, tc := range []struct {
		server string
		want   string
	}{
		{"192.168.1.10", "mqtt://192.168.1.10:1883"},
		{"192.168.1.10:1884", "mqtt://192.168.1.10:1884"},
		{"mqtt://192.168.1.10", "mqtt://192.168.1.10:1883"},
		{"tcp://192.168.1.10", "tcp://192.168.1.10:1883"},
		{"::1", "mqtt://[::1]:1883"},
		{"[::1]:1885", "mqtt://[::1]:1885"},
	} {
		cfg := Config{MQTT: MQTTConfig{Server: tc.server}}
		u, err := cfg.MQTTBrokerURL()
		if err != nil {
			t.Errorf("MQTTBrokerURL(%q) error: %v", tc.server, err)
			continue
		}
		if u.String() != tc.want {
			t.Errorf("MQTTBrokerURL(%q) = %q, want %q", tc.server, u.String(), tc.want)
		}
	}

	for _, unsupported := range []string{"mqtts://broker.local", "tls://broker.local:8883"} {
		cfg := Config{MQTT: MQTTConfig{Server: unsupported}}
		if _, err := cfg.MQTTBrokerURL(); err == nil {
			t.Errorf("MQTTBrokerURL(%q) expected error for unsupported scheme, got nil", unsupported)
		}
	}
}
