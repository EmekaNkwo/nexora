package telemetry

import (
	"time"

	"github.com/EmekaNkwo/nexora/backend/internal/store"
)

// SourceFor picks the history source for a query span: raw up to 2h, 1m up to 72h, 1h beyond.
func SourceFor(span time.Duration) store.Source {
	switch {
	case span <= 2*time.Hour:
		return store.SourceRaw
	case span <= 72*time.Hour:
		return store.Source1m
	default:
		return store.Source1h
	}
}

// grainOf returns the time resolution of a history source.
func grainOf(src store.Source) time.Duration {
	switch src {
	case store.Source1m:
		return time.Minute
	case store.Source1h:
		return time.Hour
	default:
		return time.Second
	}
}

// BucketWidth returns ceil(span/buckets) rounded up to a whole multiple of the source grain,
// never less than one grain. A non-positive buckets count is treated as 1.
func BucketWidth(span time.Duration, buckets int, src store.Source) time.Duration {
	g := grainOf(src)
	n := max(buckets, 1)
	w := (span + time.Duration(n) - 1) / time.Duration(n)
	if w < g {
		return g
	}
	return (w + g - 1) / g * g
}

// Point is one chart sample; its JSON shape matches the frontend AggregatedPoint.
type Point struct {
	Timestamp int64   `json:"timestamp"`
	Value     float64 `json:"value"`
	Min       float64 `json:"min"`
	Max       float64 `json:"max"`
	Count     int64   `json:"count"`
}

// ToPoints converts store buckets into chart points, preserving order.
func ToPoints(bs []store.Bucket) []Point {
	out := make([]Point, len(bs))
	for i, b := range bs {
		out[i] = Point{Timestamp: b.TS.UnixMilli(), Value: b.Avg, Min: b.Min, Max: b.Max, Count: b.Count}
	}
	return out
}
