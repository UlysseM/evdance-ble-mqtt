package main

import (
	"context"
	"flag"
	"log/slog"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/UlysseM/evdance-ble-mqtt/app/config"
	"github.com/UlysseM/evdance-ble-mqtt/app/evdance"
	"github.com/UlysseM/evdance-ble-mqtt/app/mqtt"
)

func main() {
	configPath := flag.String("config", config.ConfigPath, "Path to YAML configuration file")
	verbose := flag.Bool("verbose", false, "Log raw BLE frames, JSON payloads, and ACKs")
	flag.Parse()

	level := slog.LevelInfo
	if *verbose {
		level = slog.LevelDebug
	}
	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{
		Level: level,
	}))

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if err := runBridge(ctx, stop, *configPath, logger); err != nil {
		os.Exit(1)
	}
}

func runBridge(ctx context.Context, stop context.CancelFunc, cfgPath string, logger *slog.Logger) error {
	cfg, err := config.Load(cfgPath)
	if err != nil {
		logger.Error("failed to load configuration", "path", cfgPath, "err", err)
		return err
	}

	client := evdance.NewClient(evdance.Config{
		DeviceName:  cfg.Charger.DeviceID,
		DeviceAddr:  cfg.Charger.Addr,
		UserID:      cfg.Charger.UserID,
		ScanTimeout: time.Duration(cfg.Charger.ScanTimeoutSec) * time.Second,
		Logger:      logger,
	})

	bridge := mqtt.NewBridge(cfg, client, logger)
	client.SetOnStateChange(bridge.NotifyState)

	var bleWg sync.WaitGroup
	bleWg.Go(func() {
		logger.Info("starting EVDANCE BLE connection loop",
			"device_id", cfg.Charger.DeviceID,
			"addr", cfg.Charger.Addr,
			"topic_prefix", bridge.Topics().Prefix)
		client.RunWithReconnect(ctx)
	})

	logger.Info("starting evdance-ble-mqtt bridge", "topic_prefix", bridge.Topics().Prefix)
	err = bridge.Run(ctx)
	stop()
	bleWg.Wait()
	if err != nil {
		logger.Error("bridge exited with error", "err", err)
		return err
	}
	return nil
}
