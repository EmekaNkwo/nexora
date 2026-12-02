// Package httpapi serves the REST API, health endpoints and optional stream/metrics handlers.
package httpapi

import (
	"context"
	"net/http"
	"time"

	"github.com/EmekaNkwo/nexora/backend/internal/device"
	"github.com/EmekaNkwo/nexora/backend/internal/store"
	"github.com/EmekaNkwo/nexora/backend/pkg/protocol"
)

// Devices is the read-side of the device registry.
type Devices interface {
	List() []device.View
	Get(id string) (device.View, bool)
}

// History returns downsampled telemetry buckets.
type History interface {
	History(ctx context.Context, src store.Source, id string, m protocol.Metric, from, to time.Time, w time.Duration) ([]store.Bucket, error)
}

// Readiness reports whether dependencies (database, broker) are usable.
type Readiness interface {
	Ready(ctx context.Context) error
}

// Deps are the router's collaborators. Stream and Metrics are optional; a nil handler
// leaves its route unregistered. AllowedOrigins are full origins such as "http://localhost:3000".
type Deps struct {
	Devices        Devices
	History        History
	Ready          Readiness
	Stream         http.Handler
	Metrics        http.Handler
	Now            func() time.Time
	AllowedOrigins []string
}

type api struct{ Deps }

// NewRouter builds the HTTP handler with recover, request-log and CORS middleware.
func NewRouter(d Deps) http.Handler {
	if d.Now == nil {
		d.Now = time.Now
	}
	a := &api{d}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/devices", a.listDevices)
	mux.HandleFunc("GET /api/v1/devices/{id}", a.getDevice)
	mux.HandleFunc("GET /api/v1/devices/{id}/telemetry", a.deviceTelemetry)
	mux.HandleFunc("GET /healthz", a.healthz)
	mux.HandleFunc("GET /readyz", a.readyz)
	if d.Metrics != nil {
		mux.Handle("GET /metrics", d.Metrics)
	}
	if d.Stream != nil {
		mux.Handle("GET /ws", d.Stream)
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) { notFound(w, "route") })
	return requestLog(recoverer(cors(d.AllowedOrigins, mux)))
}

func (a *api) healthz(w http.ResponseWriter, _ *http.Request) {
	respondOK(w, map[string]string{"status": "ok"}, nil)
}

func (a *api) readyz(w http.ResponseWriter, r *http.Request) {
	if err := a.Ready.Ready(r.Context()); err != nil {
		internalLog(r, "not ready", err)
		respondError(w, http.StatusServiceUnavailable, "not_ready", "service not ready")
		return
	}
	respondOK(w, map[string]string{"status": "ok"}, nil)
}
