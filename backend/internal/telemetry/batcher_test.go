package telemetry

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/EmekaNkwo/nexora/backend/internal/store"
)

type fakeWriter struct {
	mu      sync.Mutex
	batches [][]store.Row
	failN   int
}

func (f *fakeWriter) CopyRows(_ context.Context, rows []store.Row) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failN > 0 {
		f.failN--
		return 0, errors.New("db down")
	}
	f.batches = append(f.batches, append([]store.Row(nil), rows...))
	return int64(len(rows)), nil
}

func (f *fakeWriter) total() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, b := range f.batches {
		n += len(b)
	}
	return n
}

func rows(n int) []store.Row {
	out := make([]store.Row, n)
	for i := range out {
		out[i] = store.Row{DeviceID: "D", TS: time.UnixMilli(int64(i)), Metric: 1, Value: float32(i)}
	}
	return out
}

func cfg() BatcherConfig {
	return BatcherConfig{FlushInterval: 20 * time.Millisecond, MaxBatch: 100, QueueCap: 1000, RetryBase: time.Millisecond, RetryMax: 5 * time.Millisecond}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met")
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func TestFlushOnInterval(t *testing.T) {
	w := &fakeWriter{}
	b := NewBatcher(w, cfg())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go b.Run(ctx)
	b.Enqueue(rows(10))
	waitFor(t, func() bool { return w.total() == 10 })
}

func TestBatchesNeverExceedMax(t *testing.T) {
	w := &fakeWriter{}
	b := NewBatcher(w, cfg())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go b.Run(ctx)
	b.Enqueue(rows(350))
	waitFor(t, func() bool { return w.total() == 350 })
	for _, batch := range w.batches {
		if len(batch) > 100 {
			t.Fatalf("batch of %d", len(batch))
		}
	}
}

func TestDropsNewestWhenFull(t *testing.T) {
	b := NewBatcher(&fakeWriter{}, cfg()) // not running: nothing drains
	if got := b.Enqueue(rows(1500)); got != 1000 {
		t.Fatalf("accepted %d", got)
	}
	if s := b.Stats(); s.Dropped != 500 || s.QueueDepth != 1000 {
		t.Fatalf("stats %+v", s)
	}
}

func TestRetriesThenSucceeds(t *testing.T) {
	w := &fakeWriter{failN: 3}
	b := NewBatcher(w, cfg())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go b.Run(ctx)
	b.Enqueue(rows(5))
	waitFor(t, func() bool { return w.total() == 5 })
	if s := b.Stats(); s.Failures != 3 || s.Written != 5 {
		t.Fatalf("stats %+v", s)
	}
}

func TestFinalFlushOnShutdown(t *testing.T) {
	w := &fakeWriter{}
	c := cfg()
	c.FlushInterval = time.Hour
	b := NewBatcher(w, c)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = b.Run(ctx); close(done) }()
	b.Enqueue(rows(42))
	cancel()
	<-done
	if w.total() != 42 {
		t.Fatalf("flushed %d", w.total())
	}
}
