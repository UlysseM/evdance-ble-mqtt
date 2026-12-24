package mqtt

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/UlysseM/evdance-ble-mqtt/app/config"
	"github.com/UlysseM/evdance-ble-mqtt/app/evdance"
)

type discoveryDevice struct {
	Identifiers  []string `json:"identifiers"`
	Name         string   `json:"name"`
	Manufacturer string   `json:"manufacturer,omitempty"`
}

type discoveryAvailability struct {
	Topic               string `json:"topic"`
	PayloadAvailable    string `json:"payload_available"`
	PayloadNotAvailable string `json:"payload_not_available"`
}

type discoveryPayload struct {
	Name              string                  `json:"name"`
	UniqueID          string                  `json:"unique_id"`
	StateTopic        string                  `json:"state_topic,omitempty"`
	CommandTopic      string                  `json:"command_topic,omitempty"`
	Availability      []discoveryAvailability `json:"availability"`
	AvailabilityMode  string                  `json:"availability_mode,omitempty"`
	DeviceClass       string                  `json:"device_class,omitempty"`
	UnitOfMeasurement string                  `json:"unit_of_measurement,omitempty"`
	StateClass        string                  `json:"state_class,omitempty"`
	PayloadOn         string                  `json:"payload_on,omitempty"`
	PayloadOff        string                  `json:"payload_off,omitempty"`
	StateOn           string                  `json:"state_on,omitempty"`
	StateOff          string                  `json:"state_off,omitempty"`
	Min               *float64                `json:"min,omitempty"`
	Max               *float64                `json:"max,omitempty"`
	Step              *float64                `json:"step,omitempty"`
	Mode              string                  `json:"mode,omitempty"`
	EntityCategory    string                  `json:"entity_category,omitempty"`
	Icon              string                  `json:"icon,omitempty"`
	Device            discoveryDevice         `json:"device"`
}

type discoveryEntity struct {
	component string
	objectID  string
	payload   discoveryPayload
}

// PublishHomeAssistantDiscovery publishes retained MQTT discovery configs for Home Assistant
// when HomeAssistant.Enabled is true in config.
func (b *Bridge) PublishHomeAssistantDiscovery(ctx context.Context, pub Publisher) error {
	if !b.cfg.HomeAssistant.Enabled {
		return nil
	}

	prefix := strings.Trim(strings.TrimSpace(b.cfg.HomeAssistant.DiscoveryPrefix), "/")
	if prefix == "" {
		prefix = config.DefaultHomeAssistantDiscoveryPrefix
	}

	nodeID := sanitizeDiscoveryID(b.cfg.Charger.DeviceID)
	if nodeID == "" {
		nodeID = sanitizeDiscoveryID(b.cfg.MQTT.ClientID)
	}
	if nodeID == "" {
		nodeID = sanitizeDiscoveryID(b.topics.Prefix)
	}
	if nodeID == "" {
		nodeID = "evdance-mqtt"
	}

	deviceName := "EVDANCE Charger"
	if b.cfg.Charger.DeviceID != "" {
		deviceName = "EVDANCE " + b.cfg.Charger.DeviceID
	}

	device := discoveryDevice{
		Identifiers:  []string{nodeID},
		Name:         deviceName,
		Manufacturer: "EVDANCE",
	}

	bridgeAvail := discoveryAvailability{
		Topic:               b.topics.BridgeAvailability,
		PayloadAvailable:    "online",
		PayloadNotAvailable: "offline",
	}
	chargerAvail := discoveryAvailability{
		Topic:               b.topics.Availability,
		PayloadAvailable:    "online",
		PayloadNotAvailable: "offline",
	}

	// Charger entities are available only when the bridge is running AND BLE telemetry is live.
	base := func(objectID, name string) discoveryPayload {
		return discoveryPayload{
			Name:             name,
			UniqueID:         nodeID + "_" + objectID,
			Availability:     []discoveryAvailability{bridgeAvail, chargerAvail},
			AvailabilityMode: "all",
			Device:           device,
		}
	}

	// The BLE connectivity sensor only depends on the bridge being up, so it can report
	// "Disconnected" (instead of "Unavailable") while the BLE link is down.
	bleConnected := discoveryPayload{
		Name:           "Bluetooth Connection",
		UniqueID:       nodeID + "_ble_connected",
		StateTopic:     b.topics.BLEConnected,
		Availability:   []discoveryAvailability{bridgeAvail},
		PayloadOn:      "true",
		PayloadOff:     "false",
		DeviceClass:    "connectivity",
		EntityCategory: "diagnostic",
		Icon:           "mdi:bluetooth-connect",
		Device:         device,
	}

	pluggedIn := base("plugged_in", "Plugged In")
	pluggedIn.StateTopic = b.topics.PluggedIn
	pluggedIn.PayloadOn = "true"
	pluggedIn.PayloadOff = "false"
	pluggedIn.DeviceClass = "plug"

	charging := base("charging", "Charging")
	charging.StateTopic = b.topics.Charging
	charging.PayloadOn = "true"
	charging.PayloadOff = "false"
	charging.DeviceClass = "battery_charging"

	chargeComplete := base("charge_complete", "Charge Complete")
	chargeComplete.StateTopic = b.topics.ChargeComplete
	chargeComplete.PayloadOn = "true"
	chargeComplete.PayloadOff = "false"
	chargeComplete.Icon = "mdi:battery-check"

	temperature := base("temperature", "Temperature")
	temperature.StateTopic = b.topics.Temperature
	temperature.DeviceClass = "temperature"
	temperature.UnitOfMeasurement = "°C"
	temperature.StateClass = "measurement"

	voltage := base("voltage", "Voltage")
	voltage.StateTopic = b.topics.Voltage
	voltage.DeviceClass = "voltage"
	voltage.UnitOfMeasurement = "V"
	voltage.StateClass = "measurement"

	current := base("current", "Current")
	current.StateTopic = b.topics.Current
	current.DeviceClass = "current"
	current.UnitOfMeasurement = "A"
	current.StateClass = "measurement"

	power := base("power", "Power")
	power.StateTopic = b.topics.Power
	power.DeviceClass = "power"
	power.UnitOfMeasurement = "kW"
	power.StateClass = "measurement"

	energy := base("energy", "Energy Delivered")
	energy.StateTopic = b.topics.Energy
	energy.DeviceClass = "energy"
	energy.UnitOfMeasurement = "Wh"
	energy.StateClass = "total_increasing"

	chargeDuration := base("charge_duration", "Charge Duration")
	chargeDuration.StateTopic = b.topics.ChargeDuration
	chargeDuration.DeviceClass = "duration"
	chargeDuration.UnitOfMeasurement = "s"
	chargeDuration.StateClass = "measurement"

	chargingSwitch := base("charging_control", "Charging Switch")
	chargingSwitch.StateTopic = b.topics.Charging
	chargingSwitch.StateOn = "true"
	chargingSwitch.StateOff = "false"
	chargingSwitch.CommandTopic = b.topics.CommandCharging
	chargingSwitch.PayloadOn = "start"
	chargingSwitch.PayloadOff = "stop"
	chargingSwitch.Icon = "mdi:ev-station"

	minAmps := float64(evdance.MinChargingAmps)
	maxAmps := float64(evdance.MaxChargingAmps)
	stepAmps := 1.0
	maxCurrent := base("max_current", "Charging Current Limit")
	maxCurrent.StateTopic = b.topics.MaxCurrent
	maxCurrent.CommandTopic = b.topics.CommandMaxCurrent
	maxCurrent.DeviceClass = "current"
	maxCurrent.UnitOfMeasurement = "A"
	maxCurrent.Min = &minAmps
	maxCurrent.Max = &maxAmps
	maxCurrent.Step = &stepAmps
	maxCurrent.Mode = "slider"
	maxCurrent.Icon = "mdi:current-ac"

	plugAndCharge := base("plug_and_charge", "Plug and Charge")
	plugAndCharge.StateTopic = b.topics.PlugAndCharge
	plugAndCharge.StateOn = "true"
	plugAndCharge.StateOff = "false"
	plugAndCharge.CommandTopic = b.topics.CommandPlugAndCharge
	plugAndCharge.PayloadOn = "true"
	plugAndCharge.PayloadOff = "false"
	plugAndCharge.EntityCategory = "config"
	plugAndCharge.Icon = "mdi:ev-plug-type1"

	entities := []discoveryEntity{
		{component: "binary_sensor", objectID: "ble_connected", payload: bleConnected},
		{component: "binary_sensor", objectID: "plugged_in", payload: pluggedIn},
		{component: "binary_sensor", objectID: "charging", payload: charging},
		{component: "binary_sensor", objectID: "charge_complete", payload: chargeComplete},
		{component: "sensor", objectID: "temperature", payload: temperature},
		{component: "sensor", objectID: "voltage", payload: voltage},
		{component: "sensor", objectID: "current", payload: current},
		{component: "sensor", objectID: "power", payload: power},
		{component: "sensor", objectID: "energy", payload: energy},
		{component: "sensor", objectID: "charge_duration", payload: chargeDuration},
		{component: "switch", objectID: "charging_control", payload: chargingSwitch},
		{component: "switch", objectID: "plug_and_charge", payload: plugAndCharge},
		{component: "number", objectID: "max_current", payload: maxCurrent},
	}

	pubCtx, cancel := context.WithTimeout(ctx, publishTimeout)
	defer cancel()

	var errs []error
	for _, entity := range entities {
		topic := fmt.Sprintf("%s/%s/%s/%s/config", prefix, entity.component, nodeID, entity.objectID)
		data, err := json.Marshal(entity.payload)
		if err != nil {
			errs = append(errs, fmt.Errorf("marshal discovery %s: %w", entity.objectID, err))
			continue
		}
		if err := b.publishBytes(pubCtx, pub, topic, data, true); err != nil {
			errs = append(errs, err)
		}
	}

	return errors.Join(errs...)
}

func sanitizeDiscoveryID(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z',
			r >= 'A' && r <= 'Z',
			r >= '0' && r <= '9',
			r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	return b.String()
}
