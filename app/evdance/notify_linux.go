//go:build linux

package evdance

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"
	"tinygo.org/x/bluetooth"
)

const defaultBlueZAdapterPath = dbus.ObjectPath("/org/bluez/hci0")

type managedObjects = map[dbus.ObjectPath]map[string]map[string]dbus.Variant

func getManagedObjects(ctx context.Context, bus *dbus.Conn) (managedObjects, error) {
	bluez := bus.Object("org.bluez", dbus.ObjectPath("/"))
	var managed managedObjects
	if err := bluez.CallWithContext(ctx, "org.freedesktop.DBus.ObjectManager.GetManagedObjects", 0).Store(&managed); err != nil {
		return nil, err
	}
	return managed, nil
}

func fallbackDevicePath(adapterPath dbus.ObjectPath, addr string) dbus.ObjectPath {
	return dbus.ObjectPath(string(adapterPath) + "/dev_" + strings.ReplaceAll(strings.ToUpper(addr), ":", "_"))
}

func adapterPathFromDevice(devicePath dbus.ObjectPath) dbus.ObjectPath {
	if idx := strings.Index(string(devicePath), "/dev_"); idx > 0 {
		return dbus.ObjectPath(string(devicePath)[:idx])
	}
	return defaultBlueZAdapterPath
}

func resolveAdapterPath(managed managedObjects) dbus.ObjectPath {
	if _, ok := managed[defaultBlueZAdapterPath]["org.bluez.Adapter1"]; ok {
		return defaultBlueZAdapterPath
	}
	var adapters []dbus.ObjectPath
	for objPath, ifaces := range managed {
		if _, ok := ifaces["org.bluez.Adapter1"]; ok {
			adapters = append(adapters, objPath)
		}
	}
	if len(adapters) > 0 {
		slices.Sort(adapters)
		return adapters[0]
	}
	return defaultBlueZAdapterPath
}

func resolveDevicePath(managed managedObjects, deviceAddr string) dbus.ObjectPath {
	for objPath, ifaces := range managed {
		devProps, ok := ifaces["org.bluez.Device1"]
		if !ok {
			continue
		}
		addrVar, ok := devProps["Address"]
		if !ok {
			continue
		}
		if addr, ok := addrVar.Value().(string); ok && strings.EqualFold(addr, deviceAddr) {
			return objPath
		}
	}
	return ""
}

func findBlueZAdapterPath(ctx context.Context, bus *dbus.Conn) dbus.ObjectPath {
	if managed, err := getManagedObjects(ctx, bus); err == nil {
		return resolveAdapterPath(managed)
	}
	return defaultBlueZAdapterPath
}

func findBlueZDevicePath(ctx context.Context, bus *dbus.Conn, deviceAddr string) dbus.ObjectPath {
	if managed, err := getManagedObjects(ctx, bus); err == nil {
		if p := resolveDevicePath(managed, deviceAddr); p != "" {
			return p
		}
		return fallbackDevicePath(resolveAdapterPath(managed), deviceAddr)
	}
	return fallbackDevicePath(defaultBlueZAdapterPath, deviceAddr)
}

func prepareAdapter(ctx context.Context, adapter *bluetooth.Adapter) error {
	if err := adapter.Enable(); err != nil {
		return fmt.Errorf("enable BLE adapter: %w", err)
	}

	bus, err := dbus.SystemBus()
	if err != nil {
		return fmt.Errorf("connect system dbus: %w", err)
	}

	adapterPath := findBlueZAdapterPath(ctx, bus)
	adapterObj := bus.Object("org.bluez", adapterPath)
	var poweredVar dbus.Variant
	if err := adapterObj.CallWithContext(ctx, "org.freedesktop.DBus.Properties.Get", 0, "org.bluez.Adapter1", "Powered").Store(&poweredVar); err != nil {
		return fmt.Errorf("read adapter powered state: %w", err)
	}
	if powered, ok := poweredVar.Value().(bool); ok && !powered {
		_ = adapterObj.CallWithContext(ctx, "org.freedesktop.DBus.Properties.Set", 0, "org.bluez.Adapter1", "Powered", dbus.MakeVariant(true)).Err
		var recheck dbus.Variant
		if err := adapterObj.CallWithContext(ctx, "org.freedesktop.DBus.Properties.Get", 0, "org.bluez.Adapter1", "Powered").Store(&recheck); err != nil {
			return fmt.Errorf("bluetooth adapter %s is powered off (%w)", adapterPath, err)
		}
		if p, ok := recheck.Value().(bool); !ok || !p {
			return fmt.Errorf("bluetooth adapter %s is powered off", adapterPath)
		}
	}
	return nil
}

// removeCachedDevice removes a device from BlueZ's cache (equivalent to `bluetoothctl remove <MAC>`).
func removeCachedDevice(ctx context.Context, deviceAddr string) error {
	if deviceAddr == "" {
		return nil
	}
	rmCtx, cancel := context.WithTimeout(ctx, DefaultDisconnectWait)
	defer cancel()

	bus, err := dbus.SystemBus()
	if err != nil {
		return fmt.Errorf("connect system dbus: %w", err)
	}
	managed, err := getManagedObjects(rmCtx, bus)
	if err != nil {
		return err
	}
	devPath := resolveDevicePath(managed, deviceAddr)
	if devPath == "" {
		return nil
	}
	adapterPath := adapterPathFromDevice(devPath)
	return bus.Object("org.bluez", adapterPath).CallWithContext(rmCtx, "org.bluez.Adapter1.RemoveDevice", 0, devPath).Err
}

// resetAdapter power-cycles the BlueZ adapter (equivalent to `bluetoothctl power off && sleep 1 && bluetoothctl power on`).
func resetAdapter(ctx context.Context) error {
	resetCtx, cancel := context.WithTimeout(ctx, DefaultConnectTimeout)
	defer cancel()

	bus, err := dbus.SystemBus()
	if err != nil {
		return fmt.Errorf("connect system dbus: %w", err)
	}
	adapterPath := findBlueZAdapterPath(resetCtx, bus)
	adapterObj := bus.Object("org.bluez", adapterPath)

	if err := adapterObj.CallWithContext(resetCtx, "org.freedesktop.DBus.Properties.Set", 0, "org.bluez.Adapter1", "Powered", dbus.MakeVariant(false)).Err; err != nil {
		return fmt.Errorf("power off adapter %s: %w", adapterPath, err)
	}

	select {
	case <-time.After(time.Second):
	case <-resetCtx.Done():
		return resetCtx.Err()
	}

	if err := adapterObj.CallWithContext(resetCtx, "org.freedesktop.DBus.Properties.Set", 0, "org.bluez.Adapter1", "Powered", dbus.MakeVariant(true)).Err; err != nil {
		return fmt.Errorf("power on adapter %s: %w", adapterPath, err)
	}

	select {
	case <-time.After(500 * time.Millisecond):
	case <-resetCtx.Done():
		return resetCtx.Err()
	}
	return nil
}

func connectDevice(ctx context.Context, adapter *bluetooth.Adapter, addr bluetooth.Address, timeout time.Duration) (bluetooth.Device, error) {
	connectCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	bus, err := dbus.SystemBus()
	if err != nil {
		return bluetooth.Device{}, fmt.Errorf("connect system dbus: %w", err)
	}

	devPath := findBlueZDevicePath(connectCtx, bus, addr.String())
	devObj := bus.Object("org.bluez", devPath)

	var connVar dbus.Variant
	if err := devObj.CallWithContext(connectCtx, "org.freedesktop.DBus.Properties.Get", 0, "org.bluez.Device1", "Connected").Store(&connVar); err != nil {
		return bluetooth.Device{}, fmt.Errorf("connect to %s: %w", addr.String(), err)
	}
	alreadyConnected, _ := connVar.Value().(bool)

	if !alreadyConnected {
		abortDisconnect := func() {
			abortCtx, abortCancel := context.WithTimeout(context.Background(), time.Second)
			defer abortCancel()
			_ = devObj.CallWithContext(abortCtx, "org.bluez.Device1.Disconnect", 0).Err
		}

		if err := devObj.CallWithContext(connectCtx, "org.bluez.Device1.Connect", 0).Err; err != nil {
			if connectCtx.Err() != nil {
				abortDisconnect()
			}
			return bluetooth.Device{}, fmt.Errorf("connect to %s: %w", addr.String(), err)
		}

		// Ensure BlueZ reports Connected == true before calling adapter.Connect, which
		// would otherwise block indefinitely on <-connectChan in tinygo.org/x/bluetooth.
		for {
			var v dbus.Variant
			if err := devObj.CallWithContext(connectCtx, "org.freedesktop.DBus.Properties.Get", 0, "org.bluez.Device1", "Connected").Store(&v); err != nil {
				return bluetooth.Device{}, fmt.Errorf("connect to %s: %w", addr.String(), err)
			}
			if c, ok := v.Value().(bool); ok && c {
				break
			}
			select {
			case <-connectCtx.Done():
				abortDisconnect()
				return bluetooth.Device{}, fmt.Errorf("connect to %s: %w", addr.String(), connectCtx.Err())
			case <-time.After(50 * time.Millisecond):
			}
		}
	}

	device, err := adapter.Connect(addr, bluetooth.ConnectionParams{
		ConnectionTimeout: bluetooth.NewDuration(timeout),
	})
	if err != nil {
		return bluetooth.Device{}, fmt.Errorf("connect to %s: %w", addr.String(), err)
	}
	return device, nil
}

func waitDisconnected(deviceAddr string, maxWait time.Duration) {
	if deviceAddr == "" || maxWait <= 0 {
		return
	}
	bus, err := dbus.SystemBus()
	if err != nil {
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), maxWait)
	defer cancel()

	devPath := findBlueZDevicePath(ctx, bus, deviceAddr)
	devObj := bus.Object("org.bluez", devPath)

	for ctx.Err() == nil {
		var v dbus.Variant
		if err := devObj.CallWithContext(ctx, "org.freedesktop.DBus.Properties.Get", 0, "org.bluez.Device1", "Connected").Store(&v); err != nil {
			return
		}
		if c, ok := v.Value().(bool); ok && !c {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// startNotifications subscribes directly to BlueZ D-Bus PropertiesChanged and ObjectManager
// signals for the target characteristic (Value), device (Connected == false), adapter
// (Powered == false), and InterfacesRemoved, returning a stop function that cleanly tears
// down the match rules, signal channel, and listener goroutine on disconnect/reconnect.
func startNotifications(
	ctx context.Context,
	deviceAddr string,
	notifyChar bluetooth.DeviceCharacteristic,
	onData func([]byte),
	onDisconnect func(reason string),
) (func(), error) {
	setupCtx, cancel := context.WithTimeout(ctx, DefaultConnectTimeout)
	defer cancel()

	bus, err := dbus.SystemBus()
	if err != nil {
		return nil, fmt.Errorf("connect system dbus: %w", err)
	}

	managed, err := getManagedObjects(setupCtx, bus)
	if err != nil {
		return nil, fmt.Errorf("bluez GetManagedObjects: %w", err)
	}

	devicePath := resolveDevicePath(managed, deviceAddr)
	if devicePath == "" {
		return nil, fmt.Errorf("bluez device object not found for %s", deviceAddr)
	}
	adapterPath := adapterPathFromDevice(devicePath)

	targetUUID := notifyChar.UUID().String()
	servicePrefix := string(devicePath) + "/service"
	var charPath dbus.ObjectPath
	var notifying bool
	for objPath, ifaces := range managed {
		if !strings.HasPrefix(string(objPath), servicePrefix) {
			continue
		}
		charProps, ok := ifaces["org.bluez.GattCharacteristic1"]
		if !ok {
			continue
		}
		uuidVar, ok := charProps["UUID"]
		if !ok {
			continue
		}
		if u, ok := uuidVar.Value().(string); ok && strings.EqualFold(u, targetUUID) {
			charPath = objPath
			if nVar, ok := charProps["Notifying"]; ok {
				notifying, _ = nVar.Value().(bool)
			}
			break
		}
	}
	if charPath == "" {
		return nil, fmt.Errorf("bluez characteristic %s not found under %s", targetUUID, devicePath)
	}

	charMatch := []dbus.MatchOption{
		dbus.WithMatchSender("org.bluez"),
		dbus.WithMatchInterface("org.freedesktop.DBus.Properties"),
		dbus.WithMatchObjectPath(charPath),
	}
	devMatch := []dbus.MatchOption{
		dbus.WithMatchSender("org.bluez"),
		dbus.WithMatchInterface("org.freedesktop.DBus.Properties"),
		dbus.WithMatchObjectPath(devicePath),
	}
	adapterMatch := []dbus.MatchOption{
		dbus.WithMatchSender("org.bluez"),
		dbus.WithMatchInterface("org.freedesktop.DBus.Properties"),
		dbus.WithMatchObjectPath(adapterPath),
	}
	objMgrMatch := []dbus.MatchOption{
		dbus.WithMatchSender("org.bluez"),
		dbus.WithMatchInterface("org.freedesktop.DBus.ObjectManager"),
	}

	sigCh := make(chan *dbus.Signal, 32)
	bus.Signal(sigCh)

	addedMatches := make([][]dbus.MatchOption, 0, 4)
	cleanupMatches := func() {
		bus.RemoveSignal(sigCh)
		for i := len(addedMatches) - 1; i >= 0; i-- {
			_ = bus.RemoveMatchSignal(addedMatches[i]...)
		}
	}

	for _, m := range [][]dbus.MatchOption{charMatch, devMatch, adapterMatch, objMgrMatch} {
		if err := bus.AddMatchSignal(m...); err != nil {
			cleanupMatches()
			return nil, fmt.Errorf("add dbus match: %w", err)
		}
		addedMatches = append(addedMatches, m)
	}

	charObj := bus.Object("org.bluez", charPath)
	if !notifying {
		if err := charObj.CallWithContext(setupCtx, "org.bluez.GattCharacteristic1.StartNotify", 0).Err; err != nil {
			cleanupMatches()
			return nil, err
		}
	}

	stopCh := make(chan struct{})
	doneCh := make(chan struct{})

	go func() {
		defer close(doneCh)
		for {
			select {
			case <-stopCh:
				return
			default:
			}
			select {
			case <-stopCh:
				return
			case sig, ok := <-sigCh:
				if !ok || sig == nil {
					if onDisconnect != nil {
						onDisconnect("dbus_signal_closed")
					}
					return
				}

				switch sig.Name {
				case "org.freedesktop.DBus.ObjectManager.InterfacesRemoved":
					if len(sig.Body) >= 1 {
						if removedPath, ok := sig.Body[0].(dbus.ObjectPath); ok {
							if removedPath == charPath || removedPath == devicePath || removedPath == adapterPath {
								if onDisconnect != nil {
									onDisconnect("interfaces_removed:" + string(removedPath))
								}
							}
						}
					}

				case "org.freedesktop.DBus.Properties.PropertiesChanged":
					if len(sig.Body) < 2 {
						continue
					}
					iface, ok := sig.Body[0].(string)
					if !ok {
						continue
					}
					changes, ok := sig.Body[1].(map[string]dbus.Variant)
					if !ok {
						continue
					}

					switch {
					case sig.Path == charPath && iface == "org.bluez.GattCharacteristic1":
						if valVar, ok := changes["Value"]; ok {
							if val, ok := valVar.Value().([]byte); ok && onData != nil {
								cp := make([]byte, len(val))
								copy(cp, val)
								onData(cp)
							}
						}
					case sig.Path == devicePath && iface == "org.bluez.Device1":
						if connVar, ok := changes["Connected"]; ok {
							if conn, ok := connVar.Value().(bool); ok && !conn && onDisconnect != nil {
								onDisconnect("device_disconnected")
							}
						}
					case sig.Path == adapterPath && iface == "org.bluez.Adapter1":
						if powVar, ok := changes["Powered"]; ok {
							if pow, ok := powVar.Value().(bool); ok && !pow && onDisconnect != nil {
								onDisconnect("adapter_powered_off")
							}
						}
					}
				}
			}
		}
	}()

	var stopOnce sync.Once
	stop := func() {
		stopOnce.Do(func() {
			close(stopCh)
			<-doneCh
			cleanupMatches()
			stopCtx, stopCancel := context.WithTimeout(context.Background(), DefaultDisconnectWait)
			defer stopCancel()
			_ = charObj.CallWithContext(stopCtx, "org.bluez.GattCharacteristic1.StopNotify", 0).Err
		})
	}

	return stop, nil
}
