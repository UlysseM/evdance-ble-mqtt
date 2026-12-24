//go:build !linux

package evdance

import (
	"context"
	"fmt"
	"sync/atomic"
	"time"

	"tinygo.org/x/bluetooth"
)

func prepareAdapter(_ context.Context, adapter *bluetooth.Adapter) error {
	if err := adapter.Enable(); err != nil {
		return fmt.Errorf("enable BLE adapter: %w", err)
	}
	return nil
}

func removeCachedDevice(_ context.Context, _ string) error { return nil }

func resetAdapter(_ context.Context) error { return nil }

func connectDevice(_ context.Context, adapter *bluetooth.Adapter, addr bluetooth.Address, timeout time.Duration) (bluetooth.Device, error) {
	device, err := adapter.Connect(addr, bluetooth.ConnectionParams{
		ConnectionTimeout: bluetooth.NewDuration(timeout),
	})
	if err != nil {
		return bluetooth.Device{}, fmt.Errorf("connect to %s: %w", addr.String(), err)
	}
	return device, nil
}

func waitDisconnected(_ string, _ time.Duration) {}

func startNotifications(
	_ context.Context,
	_ string,
	notifyChar bluetooth.DeviceCharacteristic,
	onData func([]byte),
	_ func(reason string),
) (func(), error) {
	var stopped atomic.Bool
	if err := notifyChar.EnableNotifications(func(buf []byte) {
		if stopped.Load() {
			return
		}
		if onData != nil {
			onData(buf)
		}
	}); err != nil {
		return nil, err
	}
	return func() {
		stopped.Store(true)
	}, nil
}
