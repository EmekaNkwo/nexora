// Package metrics exposes Prometheus instrumentation for the ingest pipeline, batcher and hub.
package metrics

import (
	"github.com/prometheus/client_golang/prometheus"

	"github.com/EmekaNkwo/nexora/backend/internal/telemetry"
	"github.com/EmekaNkwo/nexora/backend/pkg/protocol"
)

// Ingest counts ingest outcomes. It satisfies ingest.Counter.
type Ingest struct {
	dropped *prometheus.CounterVec
	frames  prometheus.Counter
}

// NewIngest creates the ingest counters and registers them on reg.
// It panics if the metrics are already registered (programmer error at startup).
func NewIngest(reg prometheus.Registerer) *Ingest {
	m := &Ingest{
		dropped: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "nexora_ingest_dropped_total",
			Help: "Messages discarded by the ingest pipeline, by reason.",
		}, []string{"reason"}),
		frames: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "nexora_ingest_frames_total",
			Help: "Telemetry frames accepted by the ingest pipeline.",
		}),
	}
	reg.MustRegister(m.dropped, m.frames)
	return m
}

// Drop counts a discarded message by reason.
func (m *Ingest) Drop(reason protocol.DropReason) { m.dropped.WithLabelValues(string(reason)).Inc() }

// Frame counts an accepted telemetry frame.
func (m *Ingest) Frame() { m.frames.Inc() }

// RegisterBatcher exposes batcher queue depth, rows written/dropped/lost and write failures, read from
// stats at scrape time. Written, dropped, lost and failures only ever increase, so they are counters.
func RegisterBatcher(reg prometheus.Registerer, stats func() telemetry.BatcherStats) {
	reg.MustRegister(
		prometheus.NewGaugeFunc(prometheus.GaugeOpts{
			Name: "nexora_batcher_queue_depth",
			Help: "Telemetry rows waiting to be written.",
		}, func() float64 { return float64(stats().QueueDepth) }),
		prometheus.NewCounterFunc(prometheus.CounterOpts{
			Name: "nexora_batcher_rows_written_total",
			Help: "Telemetry rows written to the database.",
		}, func() float64 { return float64(stats().Written) }),
		prometheus.NewCounterFunc(prometheus.CounterOpts{
			Name: "nexora_batcher_rows_dropped_total",
			Help: "Telemetry rows rejected because the queue was full.",
		}, func() float64 { return float64(stats().Dropped) }),
		prometheus.NewCounterFunc(prometheus.CounterOpts{
			Name: "nexora_batcher_rows_lost_total",
			Help: "Telemetry rows abandoned because they could not be written before shutdown.",
		}, func() float64 { return float64(stats().Lost) }),
		prometheus.NewCounterFunc(prometheus.CounterOpts{
			Name: "nexora_batcher_write_failures_total",
			Help: "Failed telemetry batch writes.",
		}, func() float64 { return float64(stats().Failures) }),
	)
}

// RegisterHub exposes the connected WebSocket client count, read from clients at scrape time.
func RegisterHub(reg prometheus.Registerer, clients func() int) {
	reg.MustRegister(prometheus.NewGaugeFunc(prometheus.GaugeOpts{
		Name: "nexora_ws_clients",
		Help: "Connected WebSocket clients.",
	}, func() float64 { return float64(clients()) }))
}
