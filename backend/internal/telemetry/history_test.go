package telemetry

import (
	"testing"
	"time"

	"github.com/EmekaNkwo/nexora/backend/internal/store"
)

func TestSourceFor(t *testing.T) {
	cases := map[time.Duration]store.Source{
		time.Hour: store.SourceRaw, 2 * time.Hour: store.SourceRaw, 2*time.Hour + time.Second: store.Source1m,
		72 * time.Hour: store.Source1m, 73 * time.Hour: store.Source1h, 30 * 24 * time.Hour: store.Source1h,
	}
	for span, want := range cases {
		if got := SourceFor(span); got != want {
			t.Errorf("SourceFor(%v) = %v, want %v", span, got, want)
		}
	}
}

func TestBucketWidth(t *testing.T) {
	if w := BucketWidth(time.Hour, 120, store.SourceRaw); w != 30*time.Second {
		t.Errorf("1H/120 = %v", w)
	}
	if w := BucketWidth(time.Hour, 10000, store.SourceRaw); w != time.Second {
		t.Errorf("floor raw = %v", w)
	}
	if w := BucketWidth(6*time.Hour, 1000, store.Source1m); w != time.Minute {
		t.Errorf("floor 1m = %v", w)
	}
	if w := BucketWidth(30*24*time.Hour, 180, store.Source1h); w != 4*time.Hour {
		t.Errorf("30D/180 = %v", w)
	}
}

func TestBucketWidthRoundsUpToWholeGrains(t *testing.T) {
	// 1h/7 = 514.28s, which is not a whole second multiple; must round up to 515s.
	if w := BucketWidth(time.Hour, 7, store.SourceRaw); w != 515*time.Second {
		t.Errorf("1H/7 raw = %v, want 515s", w)
	}
	// 6h/7 = 51.43min, must round up to a whole minute: 52m.
	if w := BucketWidth(6*time.Hour, 7, store.Source1m); w != 52*time.Minute {
		t.Errorf("6H/7 1m = %v, want 52m", w)
	}
	// 30d/7 = 4.28d, must round up to a whole hour.
	if w := BucketWidth(30*24*time.Hour, 7, store.Source1h); w%time.Hour != 0 {
		t.Errorf("30D/7 1h = %v, not a whole number of hours", w)
	}
}

func TestBucketWidthNonPositiveBucketsTreatedAsOne(t *testing.T) {
	for _, n := range []int{0, -5} {
		if w := BucketWidth(time.Hour, n, store.SourceRaw); w != time.Hour {
			t.Errorf("buckets=%d: BucketWidth = %v, want 1h", n, w)
		}
	}
}

func TestToPoints(t *testing.T) {
	ts := time.UnixMilli(5000)
	p := ToPoints([]store.Bucket{{TS: ts, Avg: 4, Min: 3, Max: 48, Count: 60}})
	if len(p) != 1 || p[0] != (Point{Timestamp: 5000, Value: 4, Min: 3, Max: 48, Count: 60}) {
		t.Fatalf("%+v", p)
	}
}
