package evdance

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// ChargerState holds the tracked state of the EVDANCE charger.
type ChargerState struct {
	Connected      bool
	HasTelemetry   bool // True once charger property telemetry (0xFC/0xFE) has been received on the current BLE connection.
	Plugged        bool
	Charging       bool
	ChargeComplete bool
	PlugAndCharge  bool
	CurrentAmps    float64
	MaxCurrentAmps uint16
	EnergyWh       float64
	VoltageV       float64
	PowerKW        float64
	TemperatureC   float64
	DurationSec    int
	Status         int
	WorkingMode    int
}

// StatusName returns a human-readable label for the charger's numeric status code.
func (s ChargerState) StatusName() string {
	switch s.Status {
	case 0, 1:
		return "waiting_connect_ev"
	case 2:
		return "wait_charge"
	case 3:
		return "charging"
	case 4, 20:
		return "charging_complete"
	case 5:
		return "failed_over_temperature"
	case 6:
		return "failed_over_voltage_under_voltage"
	case 7:
		return "failed_overcurrent"
	case 8:
		return "failed_leakage"
	case 9:
		return "failed_communication_exception"
	case 10:
		return "failed_not_earthed"
	case 11:
		return "failed_contactor_sticking"
	case 12:
		return "failed_leakage_check_fail"
	case 13:
		return "failed_phase_loss"
	case 14:
		return "undervolt"
	case 15:
		return "overvolt"
	case 16:
		return "permanentover"
	case 17:
		return "abnormalpower"
	case 18:
		return "connectorover"
	case 19:
		return "plugover"
	case 21:
		return "emergencystop_fault"
	case 22:
		return "groundingrelay_fault"
	case 23:
		return "vehicleenddiode_fault"
	default:
		return fmt.Sprintf("fault(%d)", s.Status)
	}
}

// ApplyPropertyJSON updates ChargerState from a 0xFC or 0xFE property JSON payload
// and reports whether any tracked field changed.
func (s *ChargerState) ApplyPropertyJSON(raw []byte) (bool, error) {
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return false, err
	}

	prev := *s
	s.HasTelemetry = true

	if v, ok := getFloat(m, "voltage"); ok {
		s.VoltageV = v
	}
	if v, ok := getFloat(m, "kw"); ok {
		s.PowerKW = v / 1000.0
	}
	if v, ok := getFloat(m, "kwh"); ok {
		s.EnergyWh = v
	}
	if v, ok := getFloat(m, "temper"); ok {
		s.TemperatureC = v
	}
	if v, ok := getInt(m, "setcurrent"); ok && v >= 0 {
		s.MaxCurrentAmps = uint16(v)
	}
	status, hasStatus := getInt(m, "status")
	if hasStatus {
		s.Status = status
	}
	for _, key := range []string{"mtp", "workingMode"} {
		if v, ok := getInt(m, key); ok {
			s.WorkingMode = v
			s.PlugAndCharge = (v == int(WorkingModePlugAndCharge))
		}
	}

	if m["hour"] != nil || m["minute"] != nil || m["second"] != nil {
		h, _ := getInt(m, "hour")
		minute, _ := getInt(m, "minute")
		sec, _ := getInt(m, "second")
		s.DurationSec = h*3600 + minute*60 + sec
	}

	if cur, ok := getFloat(m, "current"); ok {
		s.CurrentAmps = cur
	} else if s.VoltageV > 0 {
		s.CurrentAmps = (s.PowerKW * 1000.0) / s.VoltageV
	}

	// Plug/charge state is derived from "status" only.
	// Fault codes keep the last known plug state.
	if hasStatus {
		switch status {
		case 0, 1:
			s.Plugged = false
			s.Charging = false
			s.ChargeComplete = false
		case 2:
			s.Plugged = true
			s.Charging = false
			s.ChargeComplete = false
		case 3:
			s.Plugged = true
			s.Charging = true
			s.ChargeComplete = false
		case 4, 20:
			s.Plugged = true
			s.Charging = false
			s.ChargeComplete = true
		default:
			s.Charging = false
			s.ChargeComplete = false
		}
	}

	if s.PowerKW > 0.01 || s.CurrentAmps > 0.1 {
		s.Plugged = true
		s.Charging = true
		s.ChargeComplete = false
	} else if !hasStatus {
		s.Charging = false
	}

	return !statesEqual(prev, *s), nil
}

// ApplyDP updates ChargerState from a decoded MessageDataDP payload and reports
// whether any tracked field changed.
func (s *ChargerState) ApplyDP(dp DPMessage) (bool, error) {
	prev := *s

	switch dp.Key {
	case DPMaxCurrent:
		v, ok := decodeUint(dp.Value)
		if !ok {
			return false, fmt.Errorf("unexpected DP 0x04 length: %d", len(dp.Value))
		}
		s.MaxCurrentAmps = uint16(v)
	case DPThreePhase:
		if len(dp.Value) < 6 {
			return false, fmt.Errorf("unexpected DP 0x06 length: %d", len(dp.Value))
		}
		// 3 x 2-byte big-endian uint16 (voltage, current, power).
		// Note: scaling (e.g. tenths vs raw units) is kept unscaled until confirmed on live DP 0x06 traffic.
		rawV := binary.BigEndian.Uint16(dp.Value[0:2])
		rawA := binary.BigEndian.Uint16(dp.Value[2:4])
		rawP := binary.BigEndian.Uint16(dp.Value[4:6])
		s.VoltageV = float64(rawV)
		s.CurrentAmps = float64(rawA)
		s.PowerKW = float64(rawP) / 1000.0
		if rawA > 0 || rawP > 0 {
			s.Plugged = true
			s.Charging = true
		} else {
			s.Charging = false
		}
	case DPWorkingMode:
		v, ok := decodeUint(dp.Value)
		if !ok {
			return false, fmt.Errorf("unexpected DP 0x0E length: %d", len(dp.Value))
		}
		s.WorkingMode = int(v)
		s.PlugAndCharge = (s.WorkingMode == int(WorkingModePlugAndCharge))
	case DPChargingSwitch:
		v, ok := decodeUint(dp.Value)
		if !ok {
			return false, fmt.Errorf("unexpected DP 0x12 length: %d", len(dp.Value))
		}
		switch v {
		case 2:
			s.Charging = true
		case 0, 1:
			s.Charging = false
		}
	}

	return !statesEqual(prev, *s), nil
}

func statesEqual(a, b ChargerState) bool {
	return a.Connected == b.Connected &&
		a.HasTelemetry == b.HasTelemetry &&
		a.Plugged == b.Plugged &&
		a.Charging == b.Charging &&
		a.ChargeComplete == b.ChargeComplete &&
		a.PlugAndCharge == b.PlugAndCharge &&
		math.Abs(a.CurrentAmps-b.CurrentAmps) < 0.005 &&
		a.MaxCurrentAmps == b.MaxCurrentAmps &&
		math.Abs(a.EnergyWh-b.EnergyWh) < 0.05 &&
		math.Abs(a.VoltageV-b.VoltageV) < 0.05 &&
		math.Abs(a.PowerKW-b.PowerKW) < 0.0005 &&
		math.Abs(a.TemperatureC-b.TemperatureC) < 0.05 &&
		a.DurationSec == b.DurationSec &&
		a.Status == b.Status &&
		a.WorkingMode == b.WorkingMode
}

func decodeUint(b []byte) (uint64, bool) {
	switch len(b) {
	case 1:
		return uint64(b[0]), true
	case 2:
		return uint64(binary.BigEndian.Uint16(b)), true
	case 4:
		return uint64(binary.BigEndian.Uint32(b)), true
	default:
		return 0, false
	}
}

func getFloat(m map[string]any, key string) (float64, bool) {
	raw, exists := m[key]
	if !exists || raw == nil {
		return 0, false
	}
	switch v := raw.(type) {
	case float64:
		return v, true
	case string:
		if v == "" {
			return 0, false
		}
		f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		if err != nil {
			return 0, false
		}
		return f, true
	case bool:
		if v {
			return 1, true
		}
		return 0, true
	default:
		return 0, false
	}
}

func getInt(m map[string]any, key string) (int, bool) {
	f, ok := getFloat(m, key)
	if !ok {
		return 0, false
	}
	return int(math.Round(f)), true
}
