// Package app wires the Nexora components (store, ingest, registry, hub, HTTP API) into one runnable server.
package app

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
	shutdownTimeout = 15 * time.Second
	// readHeaderTimeout also reaps connections that are dialled but never send a request.
	readHeaderTimeout = 2 * time.Second
	// idleTimeout closes keep-alive connections that sit unused; it does not affect WebSockets.
	idleTimeout = 60 * time.Second

	// Budgets held back for the stages after http/hub/mqtt, so a slow client or broker cannot
	// starve them: the batcher's final flush (5 s in telemetry) plus slack, and registry.Wait.
	batcherFlushBudget = 6 * time.Second
	registryWaitBudget = 2 * time.Second
	// mqttDisconnectBudget is the MQTT stage's own slice, so a slow REST drain or WebSocket
	// close cannot starve the Disconnect that stops every registry producer.
	mqttDisconnectBudget = 2 * time.Second

	mqttStageReserve = registryWaitBudget + batcherFlushBudget
	httpStageReserve = mqttDisconnectBudget + mqttStageReserve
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
	conns    *connTracker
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

	a := &App{cfg: cfg, pool: pool, registry: registry, batcher: batcher, handler: handler, hub: hub, conns: newConnTracker()}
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
		ConnState:         a.conns.track,
		ReadHeaderTimeout: readHeaderTimeout, // no read/write timeouts: they would kill WebSocket streams
		IdleTimeout:       idleTimeout,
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
	hubDone, sweeperDone, batcherDone, serveDone        chan struct{}
}

// componentContexts are the per-component contexts. They deliberately do not inherit from Run's
// ctx: each component is cancelled explicitly so shutdown can stop them in dependency order.
type componentContexts struct {
	hub, sweeper, batcher, mqtt                         context.Context
	cancelHub, cancelSweeper, cancelBatcher, cancelMQTT context.CancelFunc
}

func newComponentContexts() componentContexts {
	var c componentContexts
	c.hub, c.cancelHub = context.WithCancel(context.Background())
	c.sweeper, c.cancelSweeper = context.WithCancel(context.Background())
	c.batcher, c.cancelBatcher = context.WithCancel(context.Background())
	c.mqtt, c.cancelMQTT = context.WithCancel(context.Background())
	return c
}

// Run starts every component and blocks until ctx is cancelled or a component fails, then shuts
// down in order within 15 s. It returns nil after a clean, requested shutdown.
//
//nolint:contextcheck // deliberate: component contexts are detached from ctx (see componentContexts); kept to this thin wrapper
func (a *App) Run(ctx context.Context) error {
	return a.run(ctx, newComponentContexts())
}

func (a *App) run(ctx context.Context, cc componentContexts) error {
	cancelMQTT := cc.cancelMQTT
	r := &running{
		cancelHub: cc.cancelHub, cancelSweeper: cc.cancelSweeper, cancelBatcher: cc.cancelBatcher, cancelMQTT: cc.cancelMQTT,
		hubDone: make(chan struct{}), sweeperDone: make(chan struct{}), batcherDone: make(chan struct{}),
	}
	failed := make(chan error, 2)
	serveDone := make(chan struct{})
	r.serveDone = serveDone

	go func() { defer close(r.batcherDone); report(failed, "batcher", a.batcher.Run(cc.batcher)) }()
	go func() { defer close(r.hubDone); a.hub.Run(cc.hub) }()
	go func() {
		defer close(r.sweeperDone)
		device.RunSweeper(cc.sweeper, a.registry, a.cfg.ReportInterval, a.cfg.ReportInterval, time.Now)
	}()
	go func() {
		defer close(serveDone)
		if err := a.server.Serve(a.listener); !errors.Is(err, http.ErrServerClosed) {
			report(failed, "http server", err)
		}
	}()

	// Subscribe last: the registry is loaded and consumers are running before messages arrive.
	// It runs in a goroutine so a shutdown request during the connect wait is honoured at once.
	type subResult struct {
		sub *ingest.Subscription
		err error
	}
	subbed := make(chan subResult, 1)
	go func() {
		sub, err := ingest.Subscribe(cc.mqtt, a.cfg.MQTTURL, a.handler)
		subbed <- subResult{sub, err}
	}()

	var runErr error
	select {
	case res := <-subbed:
		if res.err != nil {
			runErr = fmt.Errorf("mqtt subscribe: %w", res.err)
			runErr = errors.Join(runErr, drain(failed))
			break
		}
		a.sub.Store(res.sub)
		select {
		case <-ctx.Done():
		case runErr = <-failed:
		}
	case <-ctx.Done():
		cancelMQTT() // abort the connect wait
		if res := <-subbed; res.sub != nil {
			a.sub.Store(res.sub)
		}
	case runErr = <-failed:
		cancelMQTT()
		if res := <-subbed; res.sub != nil {
			a.sub.Store(res.sub)
		}
	}

	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
	defer cancel()
	return errors.Join(runErr, a.shutdown(shutdownCtx, r))
}

// drain returns the errors already waiting on failed, without blocking.
func drain(failed <-chan error) error {
	var errs []error
	for {
		select {
		case err := <-failed:
			errs = append(errs, err)
		default:
			return errors.Join(errs...)
		}
	}
}

// stageContext returns ctx with its deadline moved reserve earlier. The deadline is derived from
// the overall one, not from elapsed time, so later stages always keep their slice.
func stageContext(ctx context.Context, reserve time.Duration) (context.Context, context.CancelFunc) {
	deadline, ok := ctx.Deadline()
	if !ok {
		return context.WithCancel(ctx)
	}
	return context.WithDeadline(ctx, deadline.Add(-reserve))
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
		front, cancel := stageContext(ctx, httpStageReserve)
		defer cancel()
		r.cancelHub()
		hubErr := waitDone(front, r.hubDone)
		err := errors.Join(hubErr, a.shutdownServer(front))
		// Once Hub.Run has returned the hub accepts no new handlers; wait for close frames to be
		// written. Skipped if Run has not finished, since Wait could then race a new handler's Add.
		if hubErr == nil {
			err = errors.Join(err, a.hub.Wait(front))
		}
		err = errors.Join(err, waitDone(front, r.serveDone))
		if err != nil {
			_ = a.server.Close() // drop what the graceful path could not drain
		}
		return err
	})
	// Disconnect stops every Hello/Status/Observe producer.
	var mqttErr error
	stage("mqtt", func() error {
		defer r.cancelMQTT()
		sub := a.sub.Load()
		if sub == nil {
			return nil
		}
		stageCtx, cancel := stageContext(ctx, mqttStageReserve)
		defer cancel()
		mqttErr = sub.Disconnect(stageCtx)
		return mqttErr
	})
	// Registry.Wait must follow every producer, or WaitGroup Add races with Wait.
	stage("registry", func() error {
		r.cancelSweeper()
		stageCtx, cancel := context.WithTimeout(ctx, registryWaitBudget)
		defer cancel()
		sweepErr := waitDone(stageCtx, r.sweeperDone)
		if sweepErr != nil {
			// The sweeper is a producer too (it marks devices offline); if it has not stopped,
			// skip registry.Wait rather than race its WaitGroup Add.
			return errors.Join(sweepErr, errors.New("sweeper still running, skipped registry wait"))
		}
		if sub := a.sub.Load(); mqttErr != nil && sub != nil {
			// Disconnect gave up, so handlers may still be running. Wait for the client to be done;
			// if it is not, skip registry.Wait: a producer racing Wait's WaitGroup is worse than
			// leaving a few status writes unflushed, which the shutdown error reports.
			if err := waitDone(stageCtx, sub.Done()); err != nil {
				return errors.Join(sweepErr, fmt.Errorf("mqtt client still running, skipped registry wait: %w", err))
			}
		}
		return errors.Join(sweepErr, a.registry.Wait(stageCtx))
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

// shutdownServer drains the HTTP server. Shutdown also waits for connections that were dialled but
// never sent a request (net/http counts them as active for 5 s), so when it runs out of time with
// no request actually in flight the leftovers are idle: they are closed with a warning instead of
// failing a routine shutdown. A request still running past the slice remains an error.
func (a *App) shutdownServer(ctx context.Context) error {
	err := a.server.Shutdown(ctx)
	if errors.Is(err, context.DeadlineExceeded) && a.conns.active() == 0 {
		slog.Warn("closing idle client connections that blocked graceful shutdown")
		return a.server.Close()
	}
	return err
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
