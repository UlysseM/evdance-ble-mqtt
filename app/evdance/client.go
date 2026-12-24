package evdance

import (
	"bytes"
	"cmp"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"tinygo.org/x/bluetooth"
)

const (
	DefaultCharUUID = "0000ff01-0000-1000-8000-00805f9b34fb"

	MinChargingAmps uint16 = 6
	MaxChargingAmps uint16 = 16

	DefaultWatchdogTimeout   = 30 * time.Second
	DefaultReconnectDelay    = 5 * time.Second
	DefaultMaxReconnectDelay = 30 * time.Second
	DefaultConnectTimeout    = 15 * time.Second
	DefaultDisconnectWait    = 3 * time.Second

	adapterResetThreshold = 3
)

// Config configures a BLE Client connection to an EVDANCE charger.
type Config struct {
	DeviceName        string
	DeviceAddr        string
	UserID            string
	ScanTimeout       time.Duration
	WatchdogTimeout   time.Duration
	ReconnectDelay    time.Duration
	MaxReconnectDelay time.Duration
	Logger            *slog.Logger
	OnStateChange     func(ChargerState)
}

// Client manages the BLE connection, protocol handshake, state tracking, and commands.
type Client struct {
	cfg                Config
	logger             *slog.Logger
	adapter            *bluetooth.Adapter
	connectHandlerOnce sync.Once
	device             bluetooth.Device
	writeChar          bluetooth.DeviceCharacteristic
	accMu              sync.Mutex
	acc                FrameAccumulator
	writeMu            sync.Mutex
	stopNotify         func()
	disconnectCh       chan string

	mu            sync.RWMutex
	state         ChargerState
	connected     bool
	connectedName string
	connectedAddr bluetooth.Address
	lastSeenAddr  string
	lastActivity  time.Time
}

// NewClient creates a new EVDANCE BLE client using bluetooth.DefaultAdapter.
func NewClient(cfg Config) *Client {
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	if cfg.ScanTimeout <= 0 {
		cfg.ScanTimeout = 15 * time.Second
	}
	if cfg.WatchdogTimeout <= 0 {
		cfg.WatchdogTimeout = DefaultWatchdogTimeout
	}
	if cfg.ReconnectDelay <= 0 {
		cfg.ReconnectDelay = DefaultReconnectDelay
	}
	if cfg.MaxReconnectDelay <= 0 {
		cfg.MaxReconnectDelay = DefaultMaxReconnectDelay
	}
	if cfg.MaxReconnectDelay < cfg.ReconnectDelay {
		cfg.MaxReconnectDelay = cfg.ReconnectDelay
	}
	return &Client{
		cfg:          cfg,
		logger:       logger,
		adapter:      bluetooth.DefaultAdapter,
		disconnectCh: make(chan string, 1),
	}
}

// State returns a snapshot of the current ChargerState.
func (c *Client) State() ChargerState {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.state
}

// LastActivity returns the timestamp of the last received BLE notification (or connect time).
func (c *Client) LastActivity() time.Time {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.lastActivity
}

func (c *Client) signalDisconnect(reason string) {
	select {
	case c.disconnectCh <- reason:
	default:
	}
}

// SetOnStateChange registers a callback invoked whenever the tracked ChargerState changes.
func (c *Client) SetOnStateChange(fn func(ChargerState)) {
	c.mu.Lock()
	c.cfg.OnStateChange = fn
	c.mu.Unlock()
}

// Connect scans for the configured charger, connects, enables notifications, and sets up listeners.
func (c *Client) Connect(ctx context.Context) error {
	if c.cfg.DeviceName == "" && c.cfg.DeviceAddr == "" {
		return errors.New("either DeviceName or DeviceAddr must be set")
	}

	if err := prepareAdapter(ctx, c.adapter); err != nil {
		return err
	}
	c.connectHandlerOnce.Do(func() {
		c.adapter.SetConnectHandler(func(device bluetooth.Device, connected bool) {
			if connected {
				return
			}
			c.mu.RLock()
			match := c.connected && strings.EqualFold(device.Address.String(), c.connectedAddr.String())
			c.mu.RUnlock()
			if match {
				c.signalDisconnect("adapter_connect_handler")
			}
		})
	})

	found, err := c.scan(ctx)
	if err != nil {
		return err
	}
	c.mu.Lock()
	c.lastSeenAddr = found.Address.String()
	c.mu.Unlock()

	c.logger.Debug("BLE device found; connecting", "name", found.LocalName(), "addr", found.Address.String(), "rssi", found.RSSI)
	// Allow BlueZ a brief moment to settle after StopScan before LE Connect.
	select {
	case <-time.After(500 * time.Millisecond):
	case <-ctx.Done():
		return ctx.Err()
	}

	device, err := connectDevice(ctx, c.adapter, found.Address, DefaultConnectTimeout)
	if err != nil {
		return err
	}
	name := found.LocalName()
	if name == "" {
		name = c.cfg.DeviceName
	}
	c.mu.Lock()
	c.device = device
	c.connectedName = name
	c.mu.Unlock()

	services, err := device.DiscoverServices(nil)
	if err != nil {
		_ = device.Disconnect()
		return fmt.Errorf("discover services: %w", err)
	}

	writeChar, notifyChar, err := c.findCharacteristics(services)
	if err != nil {
		_ = device.Disconnect()
		return err
	}
	c.writeMu.Lock()
	c.writeChar = writeChar
	c.writeMu.Unlock()

	c.logger.Debug("selected BLE characteristics",
		"notify", notifyChar.UUID().String(),
		"write", writeChar.UUID().String())

	c.mu.Lock()
	oldStop := c.stopNotify
	c.stopNotify = nil
	c.mu.Unlock()
	if oldStop != nil {
		oldStop()
	}

	c.accMu.Lock()
	c.acc = FrameAccumulator{}
	c.accMu.Unlock()

	// Drain any stale disconnect signal and mark link state active before enabling
	// notifications so an immediate 0x0E AuthReq can reply and an immediate drop is not lost.
	select {
	case <-c.disconnectCh:
	default:
	}

	c.mu.Lock()
	c.connected = true
	c.connectedAddr = found.Address
	c.lastActivity = time.Now()
	c.mu.Unlock()

	stopNotify, err := startNotifications(
		ctx,
		found.Address.String(),
		notifyChar,
		c.handleNotifyChunk,
		c.signalDisconnect,
	)
	if err != nil {
		c.mu.Lock()
		c.connected = false
		c.mu.Unlock()
		_ = device.Disconnect()
		return fmt.Errorf("enable notifications: %w", err)
	}

	c.mu.Lock()
	c.stopNotify = stopNotify
	c.state.Connected = true
	c.state.HasTelemetry = false
	snap := c.state
	onChange := c.cfg.OnStateChange
	c.mu.Unlock()

	if onChange != nil {
		onChange(snap)
	}

	return nil
}

func (c *Client) handleNotifyChunk(buf []byte) {
	c.mu.Lock()
	c.lastActivity = time.Now()
	c.mu.Unlock()

	c.accMu.Lock()
	frames := c.acc.Push(buf)
	c.accMu.Unlock()

	for _, rawFrame := range frames {
		c.handleFrame(rawFrame)
	}
}

// RunWithReconnect maintains a persistent BLE connection until ctx is cancelled.
// It monitors disconnect signals, adapter power-down/removal, and notification silence
// (WatchdogTimeout), closing and re-establishing the connection with exponential backoff.
// On connection aborts it clears the stale BlueZ device cache, and after repeated
// consecutive connect failures it power-cycles the BLE adapter to recover stuck controllers.
func (c *Client) RunWithReconnect(ctx context.Context) {
	backoff := c.cfg.ReconnectDelay
	consecutiveFailures := 0
	for {
		if ctx.Err() != nil {
			return
		}

		if err := c.Connect(ctx); err != nil {
			if ctx.Err() != nil {
				return
			}
			consecutiveFailures++
			c.logger.Warn("BLE connect failed; retrying", "err", err, "retry_in", backoff, "consecutive_failures", consecutiveFailures)

			if isConnectAbortError(err) {
				addr := c.targetAddr()
				if addr != "" {
					if rmErr := removeCachedDevice(ctx, addr); rmErr != nil {
						c.logger.Debug("failed to remove cached BLE device", "addr", addr, "err", rmErr)
					} else {
						c.logger.Info("removed stale BlueZ device cache entry", "addr", addr)
					}
				}
			}

			if consecutiveFailures%adapterResetThreshold == 0 {
				c.logger.Warn("power-cycling BLE adapter after repeated connect failures", "consecutive_failures", consecutiveFailures)
				if resetErr := resetAdapter(ctx); resetErr != nil {
					c.logger.Warn("BLE adapter power-cycle failed", "err", resetErr)
				} else {
					c.logger.Info("BLE adapter power-cycle complete")
				}
			}

			select {
			case <-time.After(backoff):
				backoff = nextBackoff(backoff, c.cfg.ReconnectDelay, c.cfg.MaxReconnectDelay)
				continue
			case <-ctx.Done():
				return
			}
		}

		consecutiveFailures = 0
		connStart := time.Now()
		c.mu.RLock()
		connName := c.connectedName
		connAddr := c.connectedAddr.String()
		c.mu.RUnlock()
		c.logger.Info("BLE connected", "name", connName, "addr", connAddr)

		// Monitor active link for disconnects or stalled telemetry.
		ticker := time.NewTicker(5 * time.Second)
		reconnecting := false
		for !reconnecting {
			select {
			case <-ctx.Done():
				ticker.Stop()
				_ = c.Disconnect()
				return
			case reason := <-c.disconnectCh:
				backoff = updateReconnectBackoff(connStart, backoff, c.cfg.ReconnectDelay, c.cfg.MaxReconnectDelay)
				c.logger.Warn("BLE connection lost; reconnecting", "reason", reason, "retry_in", backoff)
				reconnecting = true
			case <-ticker.C:
				since := time.Since(c.LastActivity())
				if since > c.cfg.WatchdogTimeout {
					backoff = updateReconnectBackoff(connStart, backoff, c.cfg.ReconnectDelay, c.cfg.MaxReconnectDelay)
					c.logger.Warn("BLE telemetry stalled; reconnecting",
						"stalled_for", since.Round(time.Second),
						"timeout", c.cfg.WatchdogTimeout,
						"retry_in", backoff)
					reconnecting = true
				}
			}
		}
		ticker.Stop()
		_ = c.Disconnect()

		select {
		case <-time.After(backoff):
		case <-ctx.Done():
			return
		}
	}
}

func updateReconnectBackoff(connStart time.Time, cur, base, maxDelay time.Duration) time.Duration {
	if time.Since(connStart) >= 15*time.Second {
		return base
	}
	return nextBackoff(cur, base, maxDelay)
}

func nextBackoff(cur, base, maxDelay time.Duration) time.Duration {
	if base <= 0 {
		base = DefaultReconnectDelay
	}
	if maxDelay < base {
		maxDelay = base
	}
	if cur < base {
		return base
	}
	next := cur * 2
	if next > maxDelay {
		return maxDelay
	}
	return next
}

// Disconnect closes the BLE connection and tears down notification subscriptions if open.
func (c *Client) Disconnect() error {
	c.mu.Lock()
	wasConnected := c.connected
	dev := c.device
	addr := c.connectedAddr.String()
	stopNotify := c.stopNotify
	c.stopNotify = nil
	c.connected = false
	c.state.Connected = false
	c.state.HasTelemetry = false
	snap := c.state
	onChange := c.cfg.OnStateChange
	c.mu.Unlock()

	if stopNotify != nil {
		stopNotify()
	}
	if !wasConnected {
		return nil
	}
	err := dev.Disconnect()
	if addr != "" {
		waitDisconnected(addr, DefaultDisconnectWait)
	}
	if onChange != nil {
		onChange(snap)
	}
	return err
}

// StartCharging sends the DP 0x12 start-charging command (0x02).
func (c *Client) StartCharging() error {
	return c.writePacket(BuildStartCharging())
}

// StopCharging sends the DP 0x12 stop-charging command (0x01).
func (c *Client) StopCharging() error {
	return c.writePacket(BuildStopCharging())
}

// SetMaxCurrent sends the DP 0x04 command to set the maximum charging current limit in Amps (6-16 A).
func (c *Client) SetMaxCurrent(amps uint16) error {
	if amps < MinChargingAmps || amps > MaxChargingAmps {
		return fmt.Errorf("charging current %d A out of range [%d, %d]", amps, MinChargingAmps, MaxChargingAmps)
	}
	return c.writePacket(BuildSetMaxCurrent(amps))
}

// SetPlugAndCharge sends the DP 0x0E command to enable Plug and Charge (true)
// or Anti-theft charging (false).
func (c *Client) SetPlugAndCharge(enabled bool) error {
	return c.writePacket(BuildSetPlugAndCharge(enabled))
}

func (c *Client) writePacket(frame []byte) error {
	c.mu.RLock()
	ok := c.connected
	c.mu.RUnlock()
	if !ok {
		return errors.New("not connected")
	}
	c.writeMu.Lock()
	_, err := c.writeChar.WriteWithoutResponse(frame)
	c.writeMu.Unlock()
	if err != nil {
		if isLinkLostWriteError(err) {
			c.signalDisconnect("write_error: " + err.Error())
		}
		return err
	}
	c.logger.Debug("BLE TX", "frame", hex.EncodeToString(frame))
	return nil
}

func (c *Client) targetAddr() string {
	c.mu.RLock()
	addr := c.lastSeenAddr
	c.mu.RUnlock()
	if addr != "" {
		return addr
	}
	return c.cfg.DeviceAddr
}

func isConnectAbortError(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "le-connection-abort-by-local") ||
		strings.Contains(msg, "br-connection-aborted-by-local") ||
		strings.Contains(msg, "br-connection-create-socket") ||
		strings.Contains(msg, "DoesNotExist") ||
		strings.Contains(msg, `Method "Get"`)
}

func isLinkLostWriteError(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "NotConnected") ||
		strings.Contains(msg, "Not connected") ||
		strings.Contains(msg, "DoesNotExist") ||
		strings.Contains(msg, "NotReady") ||
		strings.Contains(msg, "UnknownObject") ||
		strings.Contains(msg, "Connection reset") ||
		strings.Contains(msg, "closed")
}

func (c *Client) scan(ctx context.Context) (bluetooth.ScanResult, error) {
	// Defensively clear any leftover scan state in tinygo.org/x/bluetooth.
	_ = c.adapter.StopScan()

	var found bluetooth.ScanResult
	foundCh := make(chan bluetooth.ScanResult, 1)
	scanErrCh := make(chan error, 1)
	scanDone := make(chan struct{})

	var seenMu sync.Mutex
	seen := make(map[string]bluetooth.ScanResult)

	go func() {
		defer close(scanDone)
		err := c.adapter.Scan(func(a *bluetooth.Adapter, res bluetooth.ScanResult) {
			seenMu.Lock()
			seen[res.Address.String()] = res
			seenMu.Unlock()

			nameMatch := c.cfg.DeviceName != "" && strings.EqualFold(res.LocalName(), c.cfg.DeviceName)
			addrMatch := c.cfg.DeviceAddr != "" && strings.EqualFold(res.Address.String(), c.cfg.DeviceAddr)
			if nameMatch || addrMatch {
				_ = a.StopScan()
				select {
				case foundCh <- res:
				default:
				}
			}
		})
		if err != nil {
			// Workaround for tinygo.org/x/bluetooth leaving scanCancelChan non-nil if
			// SetDiscoveryFilter or StartDiscovery fails early (e.g., adapter powered off).
			_ = c.adapter.StopScan()
			c.logger.Debug("BLE scan ended with error", "err", err)
			select {
			case scanErrCh <- err:
			default:
			}
		}
	}()

	timer := time.NewTimer(c.cfg.ScanTimeout)
	defer timer.Stop()

	stopScan := func() {
		_ = c.adapter.StopScan()
		waitScanExit(scanDone, 2*time.Second)
	}

	select {
	case found = <-foundCh:
		stopScan()
		return found, nil
	case err := <-scanErrCh:
		select {
		case found = <-foundCh:
			stopScan()
			return found, nil
		default:
		}
		waitScanExit(scanDone, 2*time.Second)
		return bluetooth.ScanResult{}, fmt.Errorf("BLE scan: %w", err)
	case <-ctx.Done():
		stopScan()
		return bluetooth.ScanResult{}, ctx.Err()
	case <-timer.C:
		stopScan()
		seenMu.Lock()
		list := slices.Collect(maps.Values(seen))
		seenMu.Unlock()
		slices.SortFunc(list, func(a, b bluetooth.ScanResult) int {
			return cmp.Compare(b.RSSI, a.RSSI)
		})

		var sb strings.Builder
		fmt.Fprintf(&sb, "timed out waiting for device name=%q addr=%q; discovered %d BLE device(s):",
			c.cfg.DeviceName, c.cfg.DeviceAddr, len(list))
		for _, r := range list {
			name := r.LocalName()
			if name == "" {
				name = "<unnamed>"
			}
			fmt.Fprintf(&sb, "\n  - %s  RSSI=%d  name=%q", r.Address.String(), r.RSSI, name)
		}
		return bluetooth.ScanResult{}, errors.New(sb.String())
	}
}

func waitScanExit(scanDone <-chan struct{}, timeout time.Duration) {
	select {
	case <-scanDone:
	case <-time.After(timeout):
	}
}

func (c *Client) findCharacteristics(services []bluetooth.DeviceService) (bluetooth.DeviceCharacteristic, bluetooth.DeviceCharacteristic, error) {
	var writeChar, notifyChar bluetooth.DeviceCharacteristic
	var hasWrite, hasNotify, writeExact bool

	for _, svc := range services {
		svcUUID := strings.ToLower(svc.UUID().String())
		c.logger.Debug("BLE service discovered", "uuid", svcUUID)
		chars, err := svc.DiscoverCharacteristics(nil)
		if err != nil {
			c.logger.Debug("BLE DiscoverCharacteristics error", "service", svcUUID, "err", err)
			continue
		}
		isStandardSvc := strings.HasPrefix(svcUUID, "00001800") || strings.HasPrefix(svcUUID, "00001801")
		for _, ch := range chars {
			uuidStr := strings.ToLower(ch.UUID().String())
			c.logger.Debug("BLE characteristic discovered", "service", svcUUID, "uuid", uuidStr)

			if isStandardSvc {
				continue
			}

			isDefault := strings.EqualFold(uuidStr, DefaultCharUUID)
			if !hasNotify || isDefault {
				notifyChar = ch
				hasNotify = true
			}
			if isDefault || (!writeExact && (!hasWrite || strings.Contains(uuidStr, "ff02"))) {
				writeChar = ch
				hasWrite = true
				if isDefault {
					writeExact = true
				}
			}
		}
	}

	if !hasNotify {
		return writeChar, notifyChar, errors.New("no notify characteristic found")
	}
	if !hasWrite {
		writeChar = notifyChar
	}
	return writeChar, notifyChar, nil
}

func (c *Client) applyStateUpdate(fn func(*ChargerState) (bool, error)) error {
	c.mu.Lock()
	changed, err := fn(&c.state)
	snap := c.state
	onChange := c.cfg.OnStateChange
	c.mu.Unlock()
	if err != nil {
		return err
	}
	if changed && onChange != nil {
		onChange(snap)
	}
	return nil
}

func (c *Client) handleFrame(raw []byte) {
	msg, err := DecodeFrame(raw)
	if err != nil {
		c.logger.Warn("BLE frame decode error", "err", err, "raw", hex.EncodeToString(raw))
		return
	}

	switch msg.MsgType {
	case MsgTypeAuthReq:
		c.mu.RLock()
		name := c.connectedName
		c.mu.RUnlock()
		c.logger.Debug("RX AuthReq (0x0E); sending 0x0D auth response", "payload", hex.EncodeToString(msg.Payload), "name", name)
		resp := BuildAuthResponse(name, c.cfg.UserID)
		if err := c.writePacket(resp); err != nil {
			c.logger.Warn("failed to send 0x0D auth response", "err", err)
		}

	case MsgTypeAuthResult:
		ok := msg.SubType == 2 && len(msg.Payload) > 0 && msg.Payload[0] == 1
		c.logger.Debug("RX AuthResult (0x10)", "ok", ok, "sub_type", fmt.Sprintf("0x%02X", msg.SubType), "payload", hex.EncodeToString(msg.Payload))

	case MsgTypeConnectStatus:
		c.logger.Debug("RX ConnectStatus (0x02); sending ACK", "payload", hex.EncodeToString(msg.Payload))
		if err := c.writePacket(BuildACK(MsgTypeConnectStatus)); err != nil {
			c.logger.Warn("failed to send 0x02 ACK", "err", err)
		}

	case MsgTypePropertyJSON1, MsgTypePropertyJSON2:
		jsonPayload := msg.Payload
		if len(jsonPayload) > 0 && jsonPayload[0] != '{' {
			if idx := bytes.IndexByte(jsonPayload, '{'); idx >= 0 {
				jsonPayload = jsonPayload[idx:]
			}
		}
		c.logger.Debug("RX PropertyJSON", "msg_type", fmt.Sprintf("0x%02X", msg.MsgType), "sub_type", fmt.Sprintf("0x%02X", msg.SubType), "json", string(jsonPayload))
		if err := c.applyStateUpdate(func(s *ChargerState) (bool, error) {
			return s.ApplyPropertyJSON(jsonPayload)
		}); err != nil {
			c.logger.Warn("PropertyJSON parse error", "err", err)
		}

	case MsgTypeDPReport:
		dp, err := DecodeDP(msg.Payload)
		if err != nil {
			c.logger.Warn("DP decode error", "err", err, "payload", hex.EncodeToString(msg.Payload))
			return
		}
		c.logger.Debug("RX DP (0x07)", "key", fmt.Sprintf("0x%04X", dp.Key), "val", hex.EncodeToString(dp.Value))
		if err := c.applyStateUpdate(func(s *ChargerState) (bool, error) {
			return s.ApplyDP(dp)
		}); err != nil {
			c.logger.Warn("DP apply error", "err", err)
		}

	case MsgTypeDeviceInfoJSON:
		c.logger.Debug("RX DeviceInfoJSON (0xFB)", "json", string(msg.Payload))

	case MsgTypeACK:
		if len(msg.Payload) >= 2 {
			c.logger.Debug("RX ACK (0xFA)",
				"acked_msg_type", fmt.Sprintf("0x%02X", msg.Payload[0]),
				"status", fmt.Sprintf("0x%02X", msg.Payload[1]),
				"sub_type", fmt.Sprintf("0x%02X", msg.SubType),
				"payload", hex.EncodeToString(msg.Payload))
		}

	default:
		c.logger.Debug("RX unhandled BLE message", "msg_type", fmt.Sprintf("0x%02X", msg.MsgType), "payload", hex.EncodeToString(msg.Payload))
	}
}
