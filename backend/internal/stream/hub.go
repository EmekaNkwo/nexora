// Package stream serves the bus event stream to browsers over WebSocket.
package stream

import (
	"context"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/EmekaNkwo/nexora/backend/internal/bus"
	"github.com/EmekaNkwo/nexora/backend/internal/device"
)

const (
	defaultCoalesce    = 250 * time.Millisecond
	defaultClientQueue = 256
	defaultLagLimit    = 10 * time.Second
	writeTimeout       = 5 * time.Second
)

// FrameSource yields the telemetry frames accumulated since the previous call.
type FrameSource interface{ Drain() []bus.Frame }

// Snapshotter lists the current device views for a new client's snapshot.
type Snapshotter interface{ List() []device.View }

// Config tunes the hub.
type Config struct {
	// Coalesce is how often accumulated frames are published as one batch.
	Coalesce time.Duration
	// ClientQueue is the per-client buffered envelope capacity.
	ClientQueue int
	// LagLimit is how long a client may stay lagged before it is closed with 1008.
	LagLimit time.Duration
	// AllowedOrigins are passed to websocket.AcceptOptions.OriginPatterns: full origins
	// ("http://host:port", scheme-sensitive) or bare host patterns ("host:port").
	AllowedOrigins []string
}

// DefaultConfig returns the production settings: 250 ms coalescing, 256-envelope queues, 10 s lag limit.
func DefaultConfig(origins []string) Config {
	return Config{
		Coalesce:       defaultCoalesce,
		ClientQueue:    defaultClientQueue,
		LagLimit:       defaultLagLimit,
		AllowedOrigins: append([]string(nil), origins...),
	}
}

// Hub fans bus events out to WebSocket clients.
type Hub struct {
	bus    *bus.Bus
	frames FrameSource
	snap   Snapshotter
	cfg    Config
	now    func() time.Time

	mu      sync.RWMutex
	clients map[*client]struct{}
	closed  bool
	unsub   func()
	wg      sync.WaitGroup // live ServeHTTP client handlers
}

// NewHub builds a hub and subscribes it to b.
func NewHub(b *bus.Bus, frames FrameSource, snap Snapshotter, cfg Config) *Hub {
	if cfg.Coalesce <= 0 {
		cfg.Coalesce = defaultCoalesce
	}
	if cfg.ClientQueue <= 0 {
		cfg.ClientQueue = defaultClientQueue
	}
	if cfg.LagLimit <= 0 {
		cfg.LagLimit = defaultLagLimit
	}
	h := &Hub{
		bus:     b,
		frames:  frames,
		snap:    snap,
		cfg:     cfg,
		now:     time.Now,
		clients: make(map[*client]struct{}),
	}
	h.unsub = b.Subscribe(h.fanOut)
	return h
}

// ClientCount reports the number of registered clients.
func (h *Hub) ClientCount() int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.clients)
}

// Run publishes coalesced telemetry batches until ctx is done, then closes every client with 1001.
func (h *Hub) Run(ctx context.Context) {
	ticker := time.NewTicker(h.cfg.Coalesce)
	defer ticker.Stop()
	var tick uint64
loop:
	for {
		select {
		case <-ctx.Done():
			break loop
		case <-ticker.C:
			frames := h.frames.Drain()
			if len(frames) == 0 {
				continue
			}
			tick++
			h.bus.Publish(bus.EventTelemetryBatch, bus.TelemetryBatch{
				Frames:    frames,
				Tick:      tick,
				EmittedAt: h.now().UnixMilli(),
			})
		}
	}
	h.shutdown()
}

func (h *Hub) shutdown() {
	h.unsub()
	h.mu.Lock()
	h.closed = true
	closing := h.clients
	h.clients = make(map[*client]struct{})
	h.mu.Unlock()
	for c := range closing {
		c.stop(websocket.StatusGoingAway, "server shutting down")
	}
}

// fanOut offers a bus envelope to every client without blocking.
func (h *Hub) fanOut(env bus.Envelope) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	now := h.now()
	for c := range h.clients {
		c.offer(env, now)
	}
}

// ServeHTTP upgrades the request and serves one client until it disconnects.
func (h *Hub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if h.isClosed() {
		http.Error(w, "stream hub is shut down", http.StatusServiceUnavailable)
		return
	}
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{OriginPatterns: h.cfg.AllowedOrigins})
	if err != nil {
		slog.Debug("websocket accept failed", "err", err)
		return
	}
	c := newClient(conn, h.cfg, h.now)
	if !h.register(c) {
		_ = conn.Close(websocket.StatusGoingAway, "server shutting down")
		return
	}
	defer h.wg.Done()
	defer h.unregister(c)
	c.serve(conn.CloseRead(r.Context()))
}

// Wait blocks until every client handler has returned, which means each close frame has been
// written (or the peer is gone), or ctx ends. Call it after Run has returned.
func (h *Hub) Wait(ctx context.Context) error {
	done := make(chan struct{})
	go func() { h.wg.Wait(); close(done) }()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (h *Hub) isClosed() bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.closed
}

// register builds the snapshot and adds c under one lock hold, so no bus envelope can be
// delivered to c before its snapshot or fall in the gap between snapshot and registration.
func (h *Hub) register(c *client) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return false
	}
	devices := h.snap.List()
	if devices == nil {
		devices = []device.View{}
	}
	c.enqueueSnapshot(devices, h.now())
	h.clients[c] = struct{}{}
	h.wg.Add(1) // under h.mu with the closed check, so it cannot race Wait after shutdown
	return true
}

func (h *Hub) unregister(c *client) {
	h.mu.Lock()
	delete(h.clients, c)
	h.mu.Unlock()
}
