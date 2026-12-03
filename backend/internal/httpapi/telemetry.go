package httpapi

import (
	"net/http"
	"strconv"
	"time"

	"github.com/EmekaNkwo/nexora/backend/internal/store"
	"github.com/EmekaNkwo/nexora/backend/internal/telemetry"
	"github.com/EmekaNkwo/nexora/backend/pkg/protocol"
)

const (
	defaultRange   = time.Hour
	maxRange       = 31 * 24 * time.Hour
	defaultBuckets = 144
	maxBuckets     = 1000
)

type telemetryResponse struct {
	DeviceID string `json:"deviceId"`
	Metric   string `json:"metric"`
	Source   string `json:"source"`
	// BucketMs is the bucket width the server actually used. Point timestamps
	// are bucket START times; clients need the width to align them.
	BucketMs int64             `json:"bucketMs"`
	Points   []telemetry.Point `json:"points"`
}

func sourceName(s store.Source) string {
	switch s {
	case store.Source1m:
		return "1m"
	case store.Source1h:
		return "1h"
	default:
		return "raw"
	}
}

// parseMillis reads an optional Unix-millisecond query value.
func parseMillis(r *http.Request, name string, def time.Time) (time.Time, bool) {
	s := r.URL.Query().Get(name)
	if s == "" {
		return def, true
	}
	ms, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return time.Time{}, false
	}
	return time.UnixMilli(ms), true
}

func (a *api) deviceTelemetry(w http.ResponseWriter, r *http.Request) {
	dev, ok := a.deviceFromPath(w, r)
	if !ok {
		return
	}
	qs := r.URL.Query()
	key := qs.Get("metric")
	if key == "" {
		invalidParam(w, "metric", "is required")
		return
	}
	metric, ok := protocol.MetricFromKey(key)
	if !ok {
		invalidParam(w, "metric", "unknown metric")
		return
	}
	to, ok := parseMillis(r, "to", a.Now())
	if !ok {
		invalidParam(w, "to", "must be Unix milliseconds")
		return
	}
	from, ok := parseMillis(r, "from", to.Add(-defaultRange))
	if !ok {
		invalidParam(w, "from", "must be Unix milliseconds")
		return
	}
	span := to.Sub(from)
	if span <= 0 {
		invalidParam(w, "from", "must be before to")
		return
	}
	if span > maxRange {
		invalidParam(w, "from", "range must not exceed 31 days")
		return
	}
	buckets := defaultBuckets
	if s := qs.Get("buckets"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > maxBuckets {
			invalidParam(w, "buckets", "must be an integer between 1 and 1000")
			return
		}
		buckets = n
	}
	src := telemetry.SourceFor(span)
	width := telemetry.BucketWidth(span, buckets, src)
	rows, err := a.History.History(r.Context(), src, dev.ID, metric, from, to, width)
	if err != nil {
		internalError(w, r, err)
		return
	}
	respondOK(w, telemetryResponse{DeviceID: dev.ID, Metric: metric.Key(), Source: sourceName(src), BucketMs: width.Milliseconds(), Points: telemetry.ToPoints(rows)}, nil)
}
