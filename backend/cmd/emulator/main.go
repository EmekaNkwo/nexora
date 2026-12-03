// Command emulator runs a fleet of virtual IoT devices, each with its own MQTT
// connection and last-will, plus an HTTP API for injecting faults.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/EmekaNkwo/nexora/backend/internal/config"
	"github.com/EmekaNkwo/nexora/backend/internal/emulator"
)

type options struct {
	devices     int
	seed        uint
	interval    time.Duration
	broker      string
	connectRate int
	control     string
	// backend is the backend base URL used to restore provisioned devices;
	// empty disables restore.
	backend string

	allowedOrigins []string
}

func parseOptions(args []string) (options, error) {
	var o options
	fs := flag.NewFlagSet("emulator", flag.ContinueOnError)
	fs.IntVar(&o.devices, "devices", 500, "number of devices to emulate")
	fs.UintVar(&o.seed, "seed", 24301, "fleet seed (32-bit)")
	fs.DurationVar(&o.interval, "interval", 2*time.Second, "telemetry interval per device")
	fs.StringVar(&o.broker, "broker", "mqtt://127.0.0.1:1883", "MQTT broker URL")
	fs.IntVar(&o.connectRate, "connect-rate", 200, "device connections started per second")
	fs.StringVar(&o.control, "control", "127.0.0.1:8090", "fault-injection API listen address")
	fs.StringVar(&o.backend, "backend", "", "backend base URL (e.g. http://nexora:8080); when set, devices registered through its API are powered on at start")
	origins := fs.String("allowed-origins", "http://localhost:3000", "comma-separated browser origins allowed to call the control API")
	if err := fs.Parse(args); err != nil {
		return o, err
	}
	parsed, err := config.ParseOrigins("--allowed-origins", *origins)
	if err != nil {
		return o, err
	}
	o.allowedOrigins = parsed
	backend, err := parseBackendURL(o.backend)
	if err != nil {
		return o, err
	}
	o.backend = backend
	switch {
	case o.devices < 1:
		return o, fmt.Errorf("--devices must be at least 1, got %d", o.devices)
	case o.seed > 1<<32-1:
		return o, fmt.Errorf("--seed must fit in 32 bits, got %d", o.seed)
	case o.interval <= 0:
		return o, fmt.Errorf("--interval must be positive, got %s", o.interval)
	case o.connectRate < 1 || o.connectRate > 1_000_000:
		return o, fmt.Errorf("--connect-rate must be 1-1000000, got %d", o.connectRate)
	}
	return o, nil
}

// parseBackendURL validates --backend and strips any trailing slash. Empty is
// allowed and means no restore.
func parseBackendURL(raw string) (string, error) {
	if raw == "" {
		return "", nil
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		shown := "(unparseable)"
		if err == nil {
			shown = u.Redacted()
		}
		return "", fmt.Errorf("--backend must be an http(s) URL with a host, got %s", shown)
	}
	return strings.TrimRight(raw, "/"), nil
}

func main() {
	opts, err := parseOptions(os.Args[1:])
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			os.Exit(0)
		}
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	if err := run(opts); err != nil {
		slog.Error("emulator failed", "err", err)
		os.Exit(1)
	}
}

func run(opts options) error {
	if limit, err := raiseFileLimit(); err != nil {
		slog.Warn("could not raise open-file limit; continuing", "err", err)
	} else if limit > 0 {
		slog.Info("open-file limit", "soft", limit)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	faults := emulator.NewFaults()
	var wg sync.WaitGroup
	cfg := emulator.ClientConfig{BrokerURL: opts.broker, Interval: opts.interval}
	runner := emulator.NewRunner(ctx, &wg, cfg, faults, uint32(opts.seed)) //nolint:gosec // G115: parseOptions rejects seeds above 1<<32-1
	srv := &http.Server{
		Addr:              opts.control,
		Handler:           emulator.ControlHandlerWithRunner(faults, opts.allowedOrigins, runner),
		ReadHeaderTimeout: 5 * time.Second,
	}
	serverErr := make(chan error, 1)
	go func() {
		if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
			serverErr <- fmt.Errorf("control api: %w", err)
		}
	}()
	slog.Info("control api listening", "addr", opts.control)

	fleet := emulator.NewFleet(uint32(opts.seed), opts.devices) //nolint:gosec // G115: parseFlags rejects seeds above 1<<32-1
	for _, d := range fleet {
		runner.Reserve(d.ID)
	}
	startFleet(ctx, fleet, runner, opts.connectRate, &wg)
	slog.Info("fleet started", "devices", len(fleet), "broker", opts.broker)

	if opts.backend != "" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := emulator.Restore(ctx, runner, emulator.RestoreConfig{BackendURL: opts.backend}); err != nil && ctx.Err() == nil {
				slog.Error("restoring provisioned devices failed", "err", err)
			}
		}()
	}

	var runErr error
	select {
	case <-ctx.Done():
	case runErr = <-serverErr:
		stop()
	}

	slog.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		slog.Warn("control api shutdown", "err", err)
	}
	wg.Wait()
	return runErr
}

// startFleet starts every device on the runner, paced by a ticker so a large
// fleet does not open every connection at once.
func startFleet(ctx context.Context, fleet []*emulator.Device, runner *emulator.Runner, perSecond int, wg *sync.WaitGroup) {
	wg.Add(1)
	go func() {
		defer wg.Done()
		ticker := time.NewTicker(time.Second / time.Duration(perSecond))
		defer ticker.Stop()
		for _, d := range fleet {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			if err := runner.Start(d); err != nil {
				slog.Error("fleet device not started", "device", d.ID, "err", err)
			}
		}
	}()
}
