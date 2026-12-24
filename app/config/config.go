package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// ConfigPath is the default path to the YAML configuration file.
const ConfigPath = "/config"

// DefaultMQTTPort is used when the configured MQTT server does not include a port.
const DefaultMQTTPort = 1883

// DefaultTopicPrefix is the root MQTT topic used when mqtt.base_topic is omitted.
const DefaultTopicPrefix = "evdance"

// DefaultHomeAssistantDiscoveryPrefix is the default MQTT discovery prefix used by Home Assistant.
const DefaultHomeAssistantDiscoveryPrefix = "homeassistant"

// DefaultScanTimeoutSec is used when charger.scan_timeout_sec is omitted or non-positive.
const DefaultScanTimeoutSec = 15

// Config holds the runtime configuration loaded from a YAML file.
type Config struct {
	Charger       ChargerConfig       `yaml:"charger"`
	MQTT          MQTTConfig          `yaml:"mqtt"`
	HomeAssistant HomeAssistantConfig `yaml:"homeassistant"`
}

// ChargerConfig configures the EVDANCE BLE charger connection and handshake.
type ChargerConfig struct {
	DeviceID       string `yaml:"device_id"`
	Addr           string `yaml:"addr,omitempty"`
	UserID         string `yaml:"user_id,omitempty"`
	ScanTimeoutSec int    `yaml:"scan_timeout_sec,omitempty"`
}

// MQTTConfig configures the MQTT broker connection and topic prefix.
type MQTTConfig struct {
	BaseTopic string `yaml:"base_topic"`
	Server    string `yaml:"server"`
	ClientID  string `yaml:"client_id"`
	Password  string `yaml:"password"`
	User      string `yaml:"user"`
}

// HomeAssistantConfig configures Home Assistant MQTT auto-discovery.
type HomeAssistantConfig struct {
	Enabled         bool   `yaml:"enabled"`
	DiscoveryPrefix string `yaml:"discovery_prefix,omitempty"`
}

// Load reads, parses, and validates YAML configuration from the given file path.
func Load(path string) (Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("read config file %q: %w", path, err)
	}

	var cfg Config
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&cfg); err != nil && !errors.Is(err, io.EOF) {
		return Config{}, fmt.Errorf("parse config file %q: %w", path, err)
	}

	cfg.applyDefaults()
	if err := cfg.Validate(); err != nil {
		return Config{}, fmt.Errorf("invalid config in %q: %w", path, err)
	}

	return cfg, nil
}

func (c *Config) applyDefaults() {
	c.Charger.DeviceID = strings.TrimSpace(c.Charger.DeviceID)
	c.Charger.Addr = strings.TrimSpace(c.Charger.Addr)
	c.Charger.UserID = strings.TrimSpace(c.Charger.UserID)
	c.MQTT.Server = strings.TrimSpace(c.MQTT.Server)
	c.MQTT.BaseTopic = strings.Trim(strings.TrimSpace(c.MQTT.BaseTopic), "/")
	c.MQTT.ClientID = strings.TrimSpace(c.MQTT.ClientID)
	c.HomeAssistant.DiscoveryPrefix = strings.Trim(strings.TrimSpace(c.HomeAssistant.DiscoveryPrefix), "/")

	if c.Charger.ScanTimeoutSec <= 0 {
		c.Charger.ScanTimeoutSec = DefaultScanTimeoutSec
	}
	if c.MQTT.BaseTopic == "" {
		c.MQTT.BaseTopic = DefaultTopicPrefix
	}
	if c.MQTT.ClientID == "" {
		c.MQTT.ClientID = "evdance-mqtt"
	}
	if c.HomeAssistant.DiscoveryPrefix == "" {
		c.HomeAssistant.DiscoveryPrefix = DefaultHomeAssistantDiscoveryPrefix
	}
}

// Validate checks that required configuration fields are present and valid.
func (c Config) Validate() error {
	if c.Charger.DeviceID == "" && c.Charger.Addr == "" {
		return errors.New("charger.device_id (or charger.addr) is required")
	}
	if c.MQTT.Server == "" {
		return errors.New("mqtt.server is required")
	}
	if _, err := c.MQTTBrokerURL(); err != nil {
		return fmt.Errorf("invalid mqtt.server: %w", err)
	}
	return nil
}

// MQTTBrokerURL builds a parsed broker URL from MQTT.Server.
// Only plaintext mqtt:// (or tcp://) brokers are supported. If MQTT.Server omits
// a scheme or port, mqtt:// and port 1883 are applied.
func (c Config) MQTTBrokerURL() (*url.URL, error) {
	raw := strings.TrimSpace(c.MQTT.Server)
	if raw == "" {
		return nil, errors.New("empty mqtt server")
	}
	if !strings.Contains(raw, "://") {
		if strings.Count(raw, ":") > 1 && !strings.HasPrefix(raw, "[") {
			raw = "[" + raw + "]"
		}
		raw = "mqtt://" + raw
	}

	u, err := url.Parse(raw)
	if err != nil {
		return nil, err
	}
	switch strings.ToLower(u.Scheme) {
	case "mqtt", "tcp":
	default:
		return nil, fmt.Errorf("unsupported mqtt scheme %q (only mqtt:// and tcp:// are supported)", u.Scheme)
	}
	host := u.Hostname()
	if host == "" {
		return nil, fmt.Errorf("missing host in %q", c.MQTT.Server)
	}
	if u.Port() == "" {
		u.Host = net.JoinHostPort(host, strconv.Itoa(DefaultMQTTPort))
	}
	return u, nil
}
