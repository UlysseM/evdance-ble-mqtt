package mqtt

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/eclipse/paho.golang/autopaho"
	"github.com/eclipse/paho.golang/paho"

	"github.com/UlysseM/evdance-ble-mqtt/app/config"
	"github.com/UlysseM/evdance-ble-mqtt/app/evdance"
)

const (
	publishTimeout   = 5 * time.Second
	subscribeTimeout = 5 * time.Second
	shutdownTimeout  = 5 * time.Second
)

// Publisher abstracts MQTT publishing for testability; *autopaho.ConnectionManager implements it.
type Publisher interface {
	Publish(ctx context.Context, p *paho.Publish) (*paho.PublishResponse, error)
}

// ChargerController abstracts the EVDANCE charger operations needed by the MQTT bridge.
type ChargerController interface {
	State() evdance.ChargerState
	StartCharging() error
	StopCharging() error
	SetMaxCurrent(amps uint16) error
	SetPlugAndCharge(enabled bool) error
}

// Topics defines the MQTT topic layout under a configured prefix.
type Topics struct {
	Prefix               string
	Availability         string
	BridgeAvailability   string
	BLEConnected         string
	PluggedIn            string
	Charging             string
	Temperature          string
	Voltage              string
	Current              string
	Power                string
	Energy               string
	ChargeDuration       string
	ChargeComplete       string
	MaxCurrent           string
	PlugAndCharge        string
	State                string
	CommandCharging      string
	CommandMaxCurrent    string
	CommandPlugAndCharge string
}

// NewTopics builds MQTT topics for the given root prefix.
func NewTopics(prefix string) Topics {
	p := strings.Trim(strings.TrimSpace(prefix), "/")
	if p == "" {
		p = config.DefaultTopicPrefix
	}
	return Topics{
		Prefix:               p,
		Availability:         p + "/availability",
		BridgeAvailability:   p + "/bridge/availability",
		BLEConnected:         p + "/sensor/ble_connected",
		PluggedIn:            p + "/sensor/plugged_in",
		Charging:             p + "/sensor/charging",
		Temperature:          p + "/sensor/temperature",
		Voltage:              p + "/sensor/voltage",
		Current:              p + "/sensor/current",
		Power:                p + "/sensor/power",
		Energy:               p + "/sensor/energy",
		ChargeDuration:       p + "/sensor/charge_duration",
		ChargeComplete:       p + "/sensor/charge_complete",
		MaxCurrent:           p + "/sensor/max_current",
		PlugAndCharge:        p + "/sensor/plug_and_charge",
		State:                p + "/state",
		CommandCharging:      p + "/command/charging",
		CommandMaxCurrent:    p + "/command/max_current",
		CommandPlugAndCharge: p + "/command/plug_and_charge",
	}
}

// StatePayload is the combined JSON representation published on <base_topic>/state.
type StatePayload struct {
	Connected      bool    `json:"connected"`
	PluggedIn      bool    `json:"plugged_in"`
	Charging       bool    `json:"charging"`
	TemperatureC   float64 `json:"temperature_c"`
	VoltageV       float64 `json:"voltage_v"`
	CurrentA       float64 `json:"current_a"`
	PowerKW        float64 `json:"power_kw"`
	EnergyWh       float64 `json:"energy_wh"`
	ChargeDuration int     `json:"charge_duration_s"`
	ChargeComplete bool    `json:"charge_complete"`
	MaxCurrentA    uint16  `json:"max_current_a"`
	PlugAndCharge  bool    `json:"plug_and_charge"`
	Status         int     `json:"status"`
	StatusName     string  `json:"status_name"`
}

// Bridge coordinates publishing EVDANCE charger state and handling control commands over MQTT.
type Bridge struct {
	cfg                config.Config
	topics             Topics
	charger            ChargerController
	logger             *slog.Logger
	stateCh            chan evdance.ChargerState
	reconnectCh        chan struct{}
	chargingCmdCh      chan bool
	maxCurrentCmdCh    chan uint16
	plugAndChargeCmdCh chan bool

	mu            sync.Mutex
	lastPublished map[string]string
}

// NewBridge creates a new MQTT bridge for the configured charger.
func NewBridge(cfg config.Config, charger ChargerController, logger *slog.Logger) *Bridge {
	if logger == nil {
		logger = slog.Default()
	}
	return &Bridge{
		cfg:                cfg,
		topics:             NewTopics(cfg.MQTT.BaseTopic),
		charger:            charger,
		logger:             logger,
		stateCh:            make(chan evdance.ChargerState, 1),
		reconnectCh:        make(chan struct{}, 1),
		chargingCmdCh:      make(chan bool, 1),
		maxCurrentCmdCh:    make(chan uint16, 1),
		plugAndChargeCmdCh: make(chan bool, 1),
		lastPublished:      make(map[string]string),
	}
}

// Topics returns the configured MQTT topics.
func (b *Bridge) Topics() Topics {
	return b.topics
}

// NotifyState queues the latest charger state for MQTT publication without blocking the BLE callback.
func (b *Bridge) NotifyState(state evdance.ChargerState) {
	queueLatest(b.stateCh, state)
}

// Run connects to the MQTT broker via autopaho, subscribes to command topics, and bridges charger state.
func (b *Bridge) Run(ctx context.Context) error {
	brokerURL, err := b.cfg.MQTTBrokerURL()
	if err != nil {
		return err
	}

	cliCfg := autopaho.ClientConfig{
		ServerUrls:                    []*url.URL{brokerURL},
		KeepAlive:                     30,
		CleanStartOnInitialConnection: false,
		SessionExpiryInterval:         60,
		ConnectUsername:               b.cfg.MQTT.User,
		// The LWT marks the bridge process itself offline. Charger entities in Home Assistant
		// require both this topic and the BLE/telemetry availability topic to be online.
		WillMessage: &paho.WillMessage{
			Topic:   b.topics.BridgeAvailability,
			Payload: []byte("offline"),
			QoS:     1,
			Retain:  true,
		},
		OnConnectionUp: func(cm *autopaho.ConnectionManager, _ *paho.Connack) {
			b.logger.Info("connected to MQTT broker", "broker", brokerURL.String())

			subCtx, cancel := context.WithTimeout(ctx, subscribeTimeout)
			defer cancel()

			if _, err := cm.Subscribe(subCtx, &paho.Subscribe{
				Subscriptions: []paho.SubscribeOptions{
					{Topic: b.topics.CommandCharging, QoS: 1},
					{Topic: b.topics.CommandMaxCurrent, QoS: 1},
					{Topic: b.topics.CommandPlugAndCharge, QoS: 1},
				},
			}); err != nil {
				b.logger.Error("failed to subscribe to command topics", "err", err)
			} else {
				b.logger.Info("subscribed to command topics",
					"charging", b.topics.CommandCharging,
					"max_current", b.topics.CommandMaxCurrent,
					"plug_and_charge", b.topics.CommandPlugAndCharge)
			}

			pubCtx, pubCancel := context.WithTimeout(ctx, publishTimeout)
			defer pubCancel()
			if err := b.publishText(pubCtx, cm, b.topics.BridgeAvailability, "online", true); err != nil {
				b.logger.Error("failed to publish bridge availability", "err", err)
			}
			if b.cfg.HomeAssistant.Enabled {
				if err := b.PublishHomeAssistantDiscovery(ctx, cm); err != nil {
					b.logger.Error("failed to publish Home Assistant discovery", "err", err)
				} else {
					b.logger.Info("published Home Assistant discovery configs", "prefix", b.cfg.HomeAssistant.DiscoveryPrefix)
				}
			}
			queueLatest(b.reconnectCh, struct{}{})
		},
		OnConnectError: func(err error) {
			b.logger.Error("MQTT connection error", "err", err)
		},
		ClientConfig: paho.ClientConfig{
			ClientID: b.cfg.MQTT.ClientID,
			OnPublishReceived: []func(paho.PublishReceived) (bool, error){
				b.handleInboundMessage,
			},
		},
	}
	if b.cfg.MQTT.Password != "" {
		cliCfg.ConnectPassword = []byte(b.cfg.MQTT.Password)
	}

	cm, err := autopaho.NewConnection(ctx, cliCfg)
	if err != nil {
		return fmt.Errorf("create autopaho connection: %w", err)
	}

	if err := cm.AwaitConnection(ctx); err != nil {
		return fmt.Errorf("await initial MQTT connection: %w", err)
	}

	for {
		select {
		case <-ctx.Done():
			b.shutdown(cm)
			return nil
		case <-b.reconnectCh:
			b.resetLastPublished()
			var st evdance.ChargerState
			if b.charger != nil {
				st = b.charger.State()
			}
			if err := b.PublishState(ctx, cm, st); err != nil {
				b.logger.Error("failed to publish charger state after MQTT connect", "err", err)
			}
		case state := <-b.stateCh:
			if err := b.PublishState(ctx, cm, state); err != nil {
				b.logger.Error("failed to publish charger state", "err", err)
			}
		case start := <-b.chargingCmdCh:
			b.handleChargingCommand(ctx, cm, start)
		case amps := <-b.maxCurrentCmdCh:
			b.handleMaxCurrentCommand(ctx, cm, amps)
		case enabled := <-b.plugAndChargeCmdCh:
			b.handlePlugAndChargeCommand(ctx, cm, enabled)
		}
	}
}

func (b *Bridge) shutdown(cm *autopaho.ConnectionManager) {
	b.logger.Info("shutting down MQTT bridge")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()

	if err := b.publishText(shutdownCtx, cm, b.topics.BLEConnected, "false", true); err != nil {
		b.logger.Warn("failed to publish BLE disconnected state", "err", err)
	}
	if err := b.publishText(shutdownCtx, cm, b.topics.Availability, "offline", true); err != nil {
		b.logger.Warn("failed to publish offline availability", "err", err)
	}
	if err := b.publishText(shutdownCtx, cm, b.topics.BridgeAvailability, "offline", true); err != nil {
		b.logger.Warn("failed to publish offline bridge availability", "err", err)
	}
	if err := cm.Disconnect(shutdownCtx); err != nil {
		b.logger.Warn("MQTT disconnect error", "err", err)
	}
}

func (b *Bridge) handleInboundMessage(pr paho.PublishReceived) (bool, error) {
	if pr.Packet == nil {
		return false, nil
	}

	topic := pr.Packet.Topic
	raw := strings.TrimSpace(string(pr.Packet.Payload))
	lower := strings.ToLower(raw)

	switch topic {
	case b.topics.CommandCharging:
		b.logger.Info("received MQTT charging command", "topic", topic, "payload", raw)
		start, ok := parseChargingCommand(lower)
		if !ok {
			b.logger.Warn("invalid charging command", "payload", raw)
			return true, nil
		}
		queueLatest(b.chargingCmdCh, start)
		return true, nil

	case b.topics.CommandMaxCurrent:
		b.logger.Info("received MQTT max current command", "topic", topic, "payload", raw)
		amps, err := parseChargingRate(raw)
		if err != nil {
			b.logger.Warn("invalid max current command", "payload", raw, "err", err)
			return true, nil
		}
		queueLatest(b.maxCurrentCmdCh, amps)
		return true, nil

	case b.topics.CommandPlugAndCharge:
		b.logger.Info("received MQTT plug and charge command", "topic", topic, "payload", raw)
		enabled, ok := parsePlugAndChargeCommand(lower)
		if !ok {
			b.logger.Warn("invalid plug and charge command", "payload", raw)
			return true, nil
		}
		queueLatest(b.plugAndChargeCmdCh, enabled)
		return true, nil

	default:
		return false, nil
	}
}

func parseChargingCommand(cmd string) (bool, bool) {
	switch cmd {
	case "start", "on", "true", "1":
		return true, true
	case "stop", "off", "false", "0":
		return false, true
	default:
		return false, false
	}
}

func parsePlugAndChargeCommand(cmd string) (bool, bool) {
	switch cmd {
	case "true", "on", "1", "enable", "plug_and_charge":
		return true, true
	case "false", "off", "0", "disable", "anti_theft":
		return false, true
	default:
		return false, false
	}
}

func parseChargingRate(raw string) (uint16, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, errors.New("empty current value")
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, fmt.Errorf("invalid numeric current %q", raw)
	}
	if f != math.Trunc(f) {
		return 0, fmt.Errorf("current %q must be a whole integer in 1 A increments", raw)
	}
	n := int(f)
	if n < int(evdance.MinChargingAmps) || n > int(evdance.MaxChargingAmps) {
		return 0, fmt.Errorf("current %d A out of allowed range [%d, %d]", n, evdance.MinChargingAmps, evdance.MaxChargingAmps)
	}
	return uint16(n), nil
}

func queueLatest[T any](ch chan T, val T) {
	for {
		select {
		case ch <- val:
			return
		default:
			select {
			case <-ch:
			default:
			}
		}
	}
}

func (b *Bridge) executeChargerCommand(ctx context.Context, pub Publisher, action string, fn func() error, logAttrs ...any) {
	if b.charger == nil {
		return
	}
	b.logger.Info(action, logAttrs...)
	if err := fn(); err != nil {
		b.logger.Error(action+" failed", append(logAttrs, "err", err)...)
		return
	}
	if err := b.PublishState(ctx, pub, b.charger.State()); err != nil {
		b.logger.Error("failed to publish state after "+action, "err", err)
	}
}

func (b *Bridge) handleChargingCommand(ctx context.Context, pub Publisher, start bool) {
	if start {
		b.executeChargerCommand(ctx, pub, "starting charging via MQTT", func() error {
			return b.charger.StartCharging()
		}, "start", true)
		return
	}
	b.executeChargerCommand(ctx, pub, "stopping charging via MQTT", func() error {
		return b.charger.StopCharging()
	}, "start", false)
}

func (b *Bridge) handleMaxCurrentCommand(ctx context.Context, pub Publisher, amps uint16) {
	b.executeChargerCommand(ctx, pub, "setting max charging current via MQTT", func() error {
		return b.charger.SetMaxCurrent(amps)
	}, "amps", amps)
}

func (b *Bridge) handlePlugAndChargeCommand(ctx context.Context, pub Publisher, enabled bool) {
	b.executeChargerCommand(ctx, pub, "setting plug and charge mode via MQTT", func() error {
		return b.charger.SetPlugAndCharge(enabled)
	}, "enabled", enabled)
}

// PublishState publishes changed ChargerState fields and combined JSON state to MQTT.
// The BLE link state (sensor/ble_connected) is always published on change. Until BLE is connected
// and charger property telemetry has arrived, the only other update is availability "offline".
func (b *Bridge) PublishState(ctx context.Context, pub Publisher, s evdance.ChargerState) error {
	pubCtx, cancel := context.WithTimeout(ctx, publishTimeout)
	defer cancel()

	var errs []error

	prevBLEConnected, hadBLEConnected := b.lastPublishedValue(b.topics.BLEConnected)
	if changed, err := b.publishTextIfChanged(pubCtx, pub, b.topics.BLEConnected, strconv.FormatBool(s.Connected)); err != nil {
		errs = append(errs, err)
	} else if changed {
		if s.Connected {
			b.logger.Info("BLE connection established")
		} else if hadBLEConnected && prevBLEConnected == "true" {
			b.logger.Warn("BLE connection dropped")
		}
	}

	if !s.Connected || !s.HasTelemetry {
		if _, err := b.publishTextIfChanged(pubCtx, pub, b.topics.Availability, "offline"); err != nil {
			errs = append(errs, err)
		}
		return errors.Join(errs...)
	}

	publishIfChanged := func(topic, value string) {
		if _, err := b.publishTextIfChanged(pubCtx, pub, topic, value); err != nil {
			errs = append(errs, err)
		}
	}

	publishIfChanged(b.topics.PluggedIn, strconv.FormatBool(s.Plugged))
	publishIfChanged(b.topics.Charging, strconv.FormatBool(s.Charging))
	publishIfChanged(b.topics.Temperature, formatFloat(s.TemperatureC))
	publishIfChanged(b.topics.Voltage, formatFloat(s.VoltageV))
	publishIfChanged(b.topics.Current, formatFloat(s.CurrentAmps))
	publishIfChanged(b.topics.Power, formatFloat(s.PowerKW))
	publishIfChanged(b.topics.Energy, formatFloat(s.EnergyWh))
	publishIfChanged(b.topics.ChargeDuration, strconv.Itoa(s.DurationSec))
	publishIfChanged(b.topics.ChargeComplete, strconv.FormatBool(s.ChargeComplete))
	publishIfChanged(b.topics.MaxCurrent, strconv.FormatUint(uint64(s.MaxCurrentAmps), 10))
	publishIfChanged(b.topics.PlugAndCharge, strconv.FormatBool(s.PlugAndCharge))
	publishIfChanged(b.topics.Availability, "online")

	stateJSON := StatePayload{
		Connected:      s.Connected,
		PluggedIn:      s.Plugged,
		Charging:       s.Charging,
		TemperatureC:   s.TemperatureC,
		VoltageV:       s.VoltageV,
		CurrentA:       s.CurrentAmps,
		PowerKW:        s.PowerKW,
		EnergyWh:       s.EnergyWh,
		ChargeDuration: s.DurationSec,
		ChargeComplete: s.ChargeComplete,
		MaxCurrentA:    s.MaxCurrentAmps,
		PlugAndCharge:  s.PlugAndCharge,
		Status:         s.Status,
		StatusName:     s.StatusName(),
	}
	payload, err := json.Marshal(stateJSON)
	if err != nil {
		errs = append(errs, fmt.Errorf("marshal state JSON: %w", err))
	} else {
		publishIfChanged(b.topics.State, string(payload))
	}

	return errors.Join(errs...)
}

func (b *Bridge) resetLastPublished() {
	b.mu.Lock()
	defer b.mu.Unlock()
	clear(b.lastPublished)
}

func (b *Bridge) lastPublishedValue(topic string) (string, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	val, ok := b.lastPublished[topic]
	return val, ok
}

func (b *Bridge) publishTextIfChanged(ctx context.Context, pub Publisher, topic, value string) (bool, error) {
	b.mu.Lock()
	prev, ok := b.lastPublished[topic]
	b.mu.Unlock()
	if ok && prev == value {
		return false, nil
	}

	if err := b.publishText(ctx, pub, topic, value, true); err != nil {
		return false, err
	}

	b.mu.Lock()
	b.lastPublished[topic] = value
	b.mu.Unlock()
	return true, nil
}

func (b *Bridge) publishText(ctx context.Context, pub Publisher, topic, value string, retain bool) error {
	return b.publishBytes(ctx, pub, topic, []byte(value), retain)
}

func (b *Bridge) publishBytes(ctx context.Context, pub Publisher, topic string, payload []byte, retain bool) error {
	_, err := pub.Publish(ctx, &paho.Publish{
		Topic:   topic,
		QoS:     1,
		Retain:  retain,
		Payload: payload,
	})
	if err != nil {
		return fmt.Errorf("publish %s: %w", topic, err)
	}
	return nil
}

func formatFloat(v float64) string {
	return strconv.FormatFloat(v, 'f', -1, 64)
}
