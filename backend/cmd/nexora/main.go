// Command nexora is the Nexora backend: MQTT ingest, REST API and WebSocket stream.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/EmekaNkwo/nexora/backend/internal/config"
)

func main() {
	os.Exit(run())
}

func run() int {
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		fmt.Fprintf(os.Stderr, "nexora: invalid configuration: %v\n", err)
		return 2
	}
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: cfg.LogLevel})))

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	app, err := NewApp(ctx, cfg, prometheus.NewRegistry())
	if err != nil {
		slog.Error("startup failed", "err", err)
		return 1
	}
	slog.Info("nexora listening", "addr", app.Addr())
	if err := app.Run(ctx); err != nil {
		slog.Error("server stopped with error", "err", err)
		return 1
	}
	return 0
}
