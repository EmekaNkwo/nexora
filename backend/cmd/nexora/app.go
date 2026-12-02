package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/EmekaNkwo/nexora/backend/internal/bus"
	"github.com/EmekaNkwo/nexora/backend/internal/config"
	"github.com/EmekaNkwo/nexora/backend/internal/device"
	"github.com/EmekaNkwo/nexora/backend/internal/httpapi"
	"github.com/EmekaNkwo/nexora/backend/internal/ingest"
	"github.com/EmekaNkwo/nexora/backend/internal/metrics"
	"github.com/EmekaNkwo/nexora/backend/internal/store"
	"github.com/EmekaNkwo/nexora/backend/internal/stream"
	"github.com/EmekaNkwo/nexora/backend/internal/telemetry"
)

const (
	shutdownTimeout   = 15 * time.Second
	readHeaderTimeout = 5 * time.Second
)

// App is the wired Nexora server. Create it with NewApp and run it once with Run.
type App struct {
	cfg      config.Config
	pool     *pgxpool.Pool
	registry *device.Registry
	batcher  *telemetry.Batcher
	handler  *ingest.Handler
	hub      *stream.Hub
	server   *http.Server
	listener net.Listener
	sub      atomic.Pointer[ingest.Subscription]
}

// NewApp connects to the database, migrates the schema, warm-starts the device registry and
// wires every component. Nothing is served or subscribed until Run. reg receives the metrics
// and backs /metrics. Call Run (which closes the pool) or the resources leak.
func NewApp(ctx context.Context, cfg config.Config, reg *prometheus.Registry) (app *App, err error) {
	pool, err := pgxpool.New(ctx, cfg.DatabaseURL)
	if err != nil {
		return nil, fmt.Errorf("connect database: %w", err)
	}
	defer func() {
		if err != nil {
			pool.Close()
		}
	}()
	if err := pool.Ping(ctx); err != nil {
		return nil, fmt.Errorf("ping database: %w", err)
	}
	if err := store.Migrate(ctx, pool); err != nil {
		return nil, fmt.Errorf("migrate: %w", err)
	}

	devices := store.NewDeviceRepo(pool)
	telemetryRepo := store.NewTelemetryRepo(pool)
	eventBus := bus.New(time.Now)
	registry := device.NewRegistry(eventBus, devices, time.Now)
	known, err := devices.All(ctx)
	if err != nil {
		return nil, fmt.Errorf("load devices: %w", err)
	}
	registry.Load(known)

	batcher, err := telemetry.NewBatcher(telemetryRepo, telemetry.DefaultBatcherConfig())
	if err != nil {
		return nil, fmt.Errorf("create batcher: %w", err)
	}
	handler := ingest.NewHandler(registry, batcher, metrics.NewIngest(reg), time.Now)
	hub := stream.NewHub(eventBus, handler, registry, stream.DefaultConfig(cfg.AllowedOrigins))
	metrics.RegisterBatcher(reg, batcher.Stats)
	metrics.RegisterHub(reg, hub.ClientCount)

	a := &App{cfg: cfg, pool: pool, registry: registry, batcher: batcher, handler: handler, hub: hub}
	a.server = &http.Server{
		Handler: httpapi.NewRouter(httpapi.Deps{
			Devices:        registry,
			History:        telemetryRepo,
			Ready:          a,
			Stream:         hub,
			Metrics:        promhttp.HandlerFor(reg, promhttp.HandlerOpts{}),
			Now:            time.Now,
			AllowedOrigins: cfg.AllowedOrigins,
		}),
		ReadHeaderTimeout: readHeaderTimeout, // no other timeouts: they would kill WebSocket streams
	}
	a.listener, err = net.Listen("tcp", cfg.HTTPAddr)
	if err != nil {
		return nil, fmt.Errorf("listen %s: %w", cfg.HTTPAddr, err)
	}
	return a, nil
}

// Addr is the address the HTTP server is listening on (resolves a ":0" HTTPAddr).
func (a *App) Addr() string { return a.listener.Addr().String() }

// Ready reports nil when the database answers a ping and the MQTT topic subscription is active.
func (a *App) Ready(ctx context.Context) error {
	if err := a.pool.Ping(ctx); err != nil {
		return fmt.Errorf("database: %w", err)
	}
	if sub := a.sub.Load(); sub == nil || !sub.Subscribed() {
		return errors.New("mqtt subscription not active")
	}
	return nil
}

// running holds the cancel funcs and completion signals of the components Run starts.
type running struct {
	cancelHub, cancelSweeper, cancelBatcher, cancelMQTT context.CancelFunc
	hubDone, sweeperDone, batcherDone                   chan struct{}
}

// Run starts every component and blocks until ctx is cancelled or a component fails, then shuts
// down in order within 15 s. It returns nil after a clean, requested shutdown.
func (a *App) Run(ctx context.Context) error {
	// Components get their own contexts so shutdown can stop them in dependency order.
	hubCtx, cancelHub := context.WithCancel(context.Background())
	sweeperCtx, cancelSweeper := context.WithCancel(context.Background())
	batcherCtx, cancelBatcher := context.WithCancel(context.Background())
	mqttCtx, cancelMQTT := context.WithCancel(context.Background())
	r := &running{
		cancelHub: cancelHub, cancelSweeper: cancelSweeper, cancelBatcher: cancelBatcher, cancelMQTT: cancelMQTT,
		hubDone: make(chan struct{}), sweeperDone: make(chan struct{}), batcherDone: make(chan struct{}),
	}
	failed := make(chan error, 2)

	go func() { defer close(r.batcherDone); report(failed, "batcher", a.batcher.Run(batcherCtx)) }()
	go func() { defer close(r.hubDone); a.hub.Run(hubCtx) }()
	go func() {
		defer close(r.sweeperDone)
		device.RunSweeper(sweeperCtx, a.registry, a.cfg.ReportInterval, a.cfg.ReportInterval, time.Now)
	}()
	go func() {
		if err := a.server.Serve(a.listener); !errors.Is(err, http.ErrServerClosed) {
			report(failed, "http server", err)
		}
	}()

	// Subscribe last: the registry is loaded and consumers are running before messages arrive.
	var runErr error
	sub, err := ingest.Subscribe(mqttCtx, a.cfg.MQTTURL, a.handler)
	if err != nil {
		runErr = fmt.Errorf("mqtt subscribe: %w", err)
	} else {
		a.sub.Store(sub)
		select {
		case <-ctx.Done():
		case runErr = <-failed:
		}
	}

	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
	defer cancel()
	return errors.Join(runErr, a.shutdown(shutdownCtx, r))
}

// report forwards a component's unexpected error to failed without blocking.
func report(failed chan<- error, name string, err error) {
	if err == nil {
		return
	}
	select {
	case failed <- fmt.Errorf("%s: %w", name, err):
	default:
	}
}

// shutdown stops components in dependency order. A failing stage is logged and the next still runs.
func (a *App) shutdown(ctx context.Context, r *running) error {
	var errs []error
	stage := func(name string, fn func() error) {
		start := time.Now()
		err := fn()
		slog.Info("shutdown stage", "stage", name, "duration", time.Since(start), "err", err)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", name, err))
		}
	}

	// Closing WebSocket clients first: Server.Shutdown does not wait for hijacked connections.
	stage("http", func() error {
		r.cancelHub()
		hubErr := waitDone(ctx, r.hubDone)
		return errors.Join(hubErr, a.server.Shutdown(ctx))
	})
	// Disconnect stops every Hello/Status/Observe producer.
	stage("mqtt", func() error {
		defer r.cancelMQTT()
		sub := a.sub.Load()
		if sub == nil {
			return nil
		}
		return sub.Disconnect(ctx)
	})
	// Registry.Wait must follow every producer, or WaitGroup Add races with Wait.
	stage("registry", func() error {
		r.cancelSweeper()
		return errors.Join(waitDone(ctx, r.sweeperDone), a.registry.Wait(ctx))
	})
	stage("batcher", func() error {
		r.cancelBatcher()
		return waitDone(ctx, r.batcherDone)
	})
	stage("database", func() error {
		a.pool.Close()
		return nil
	})
	return errors.Join(errs...)
}

// waitDone blocks until done is closed or ctx ends.
func waitDone(ctx context.Context, done <-chan struct{}) error {
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
