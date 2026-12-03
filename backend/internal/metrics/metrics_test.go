package metrics_test

import (
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/EmekaNkwo/nexora/backend/internal/ingest"
	"github.com/EmekaNkwo/nexora/backend/internal/metrics"
	"github.com/EmekaNkwo/nexora/backend/internal/telemetry"
	"github.com/EmekaNkwo/nexora/backend/pkg/protocol"
)

var _ ingest.Counter = (*metrics.Ingest)(nil)

func TestIngestCounters(t *testing.T) {
	reg := prometheus.NewRegistry()
	m := metrics.NewIngest(reg)
	m.Frame()
	m.Frame()
	m.Drop(protocol.ReasonBadJSON)
	m.Drop(protocol.ReasonBadJSON)
	m.Drop(protocol.ReasonClockSkew)
	want := `
# HELP nexora_ingest_dropped_total Messages discarded by the ingest pipeline, by reason.
# TYPE nexora_ingest_dropped_total counter
nexora_ingest_dropped_total{reason="bad_json"} 2
nexora_ingest_dropped_total{reason="clock_skew"} 1
# HELP nexora_ingest_frames_total Telemetry frames accepted by the ingest pipeline.
# TYPE nexora_ingest_frames_total counter
nexora_ingest_frames_total 2
`
	if err := testutil.GatherAndCompare(reg, strings.NewReader(want), "nexora_ingest_dropped_total", "nexora_ingest_frames_total"); err != nil {
		t.Fatal(err)
	}
}

func TestRegisterBatcher(t *testing.T) {
	reg := prometheus.NewRegistry()
	stats := telemetry.BatcherStats{QueueDepth: 7, Written: 100, Failures: 3, Dropped: 5, Lost: 2}
	metrics.RegisterBatcher(reg, func() telemetry.BatcherStats { return stats })
	want := `
# HELP nexora_batcher_queue_depth Telemetry rows waiting to be written.
# TYPE nexora_batcher_queue_depth gauge
nexora_batcher_queue_depth 7
# HELP nexora_batcher_rows_written_total Telemetry rows written to the database.
# TYPE nexora_batcher_rows_written_total counter
nexora_batcher_rows_written_total 100
# HELP nexora_batcher_rows_dropped_total Telemetry rows rejected because the queue was full.
# TYPE nexora_batcher_rows_dropped_total counter
nexora_batcher_rows_dropped_total 5
# HELP nexora_batcher_rows_lost_total Telemetry rows abandoned because they could not be written before shutdown.
# TYPE nexora_batcher_rows_lost_total counter
nexora_batcher_rows_lost_total 2
# HELP nexora_batcher_write_failures_total Failed telemetry batch writes.
# TYPE nexora_batcher_write_failures_total counter
nexora_batcher_write_failures_total 3
`
	if err := testutil.GatherAndCompare(reg, strings.NewReader(want)); err != nil {
		t.Fatal(err)
	}
	stats.QueueDepth, stats.Written = 1, 150
	want = strings.NewReplacer("queue_depth 7", "queue_depth 1", "written_total 100", "written_total 150").Replace(want)
	if err := testutil.GatherAndCompare(reg, strings.NewReader(want)); err != nil {
		t.Fatal(err)
	}
}

func TestRegisterHub(t *testing.T) {
	reg := prometheus.NewRegistry()
	n := 4
	metrics.RegisterHub(reg, func() int { return n })
	want := `
# HELP nexora_ws_clients Connected WebSocket clients.
# TYPE nexora_ws_clients gauge
nexora_ws_clients 4
`
	if err := testutil.GatherAndCompare(reg, strings.NewReader(want)); err != nil {
		t.Fatal(err)
	}
	n = 9
	want = strings.Replace(want, "4", "9", 1)
	if err := testutil.GatherAndCompare(reg, strings.NewReader(want)); err != nil {
		t.Fatal(err)
	}
}
