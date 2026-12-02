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

// snapshot returns a copy of the written batches, read under the lock.
func (f *fakeWriter) snapshot() [][]store.Row {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([][]store.Row, len(f.batches))
	copy(out, f.batches)
	return out
}

// blockingWriter blocks its first call until that call's ctx is done and then returns ctx.Err().
// Later calls behave like fakeWriter.
type blockingWriter struct {
	fakeWriter
	entered chan struct{}
	blocked bool
}

func (w *blockingWriter) CopyRows(ctx context.Context, rows []store.Row) (int64, error) {
	w.fakeWriter.mu.Lock()
	first := !w.blocked
	w.blocked = true
	w.fakeWriter.mu.Unlock()
	if first {
		close(w.entered)
		<-ctx.Done()
		return 0, ctx.Err()
	}
	return w.fakeWriter.CopyRows(ctx, rows)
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

func newTestBatcher(t *testing.T, w RowWriter, c BatcherConfig) *Batcher {
	t.Helper()
	b, err := NewBatcher(w, c)
	if err != nil {
		t.Fatalf("NewBatcher: %v", err)
	}
	return b
}

// startRun runs b in a goroutine. The returned stop func cancels Run's context and waits for
// Run to return; it is also registered as a cleanup, so no goroutine outlives the test.
func startRun(t *testing.T, b *Batcher) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		if err := b.Run(ctx); err != nil {
			t.Errorf("Run: %v", err)
		}
		close(done)
	}()
	var once sync.Once
	stop = func() {
		once.Do(func() {
			cancel()
			<-done
		})
	}
	t.Cleanup(stop)
	return stop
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
	b := newTestBatcher(t, w, cfg())
	startRun(t, b)
	b.Enqueue(rows(10))
	waitFor(t, func() bool { return w.total() == 10 })
}

func TestBatchesNeverExceedMax(t *testing.T) {
	w := &fakeWriter{}
	b := newTestBatcher(t, w, cfg())
	startRun(t, b)
	b.Enqueue(rows(350))
	waitFor(t, func() bool { return w.total() == 350 })
	for _, batch := range w.snapshot() {
		if len(batch) > 100 {
			t.Fatalf("batch of %d", len(batch))
		}
	}
}

func TestKickFlushesFullBatchWithoutTicker(t *testing.T) {
	w := &fakeWriter{}
	c := cfg()
	c.FlushInterval = time.Hour
	b := newTestBatcher(t, w, c)
	startRun(t, b)
	b.Enqueue(rows(c.MaxBatch))
	waitFor(t, func() bool { return w.total() == c.MaxBatch })
}

func TestDropsNewestWhenFull(t *testing.T) {
	b := newTestBatcher(t, &fakeWriter{}, cfg()) // not running: nothing drains
	if got := b.Enqueue(rows(1500)); got != 1000 {
		t.Fatalf("accepted %d", got)
	}
	if s := b.Stats(); s.Dropped != 500 || s.QueueDepth != 1000 {
		t.Fatalf("stats %+v", s)
	}
}

func TestRetriesThenSucceeds(t *testing.T) {
	w := &fakeWriter{failN: 3}
	b := newTestBatcher(t, w, cfg())
	startRun(t, b)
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
	b := newTestBatcher(t, w, c)
	stop := startRun(t, b)
	b.Enqueue(rows(42))
	stop()
	if w.total() != 42 {
		t.Fatalf("flushed %d", w.total())
	}
}

func TestShutdownMidWriteLosesNothing(t *testing.T) {
	w := &blockingWriter{entered: make(chan struct{})}
	c := cfg()
	c.FlushInterval = time.Hour
	c.MaxBatch = 10
	b := newTestBatcher(t, w, c)
	stop := startRun(t, b)
	b.Enqueue(rows(42)) // queue reaches MaxBatch, so the first 10-row write starts and blocks
	select {
	case <-w.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("write never started")
	}
	stop()
	if got := w.total(); got != 42 {
		t.Fatalf("written %d, want 42", got)
	}
	if s := b.Stats(); s.Dropped != 0 || s.Lost != 0 || s.Written != 42 {
		t.Fatalf("stats %+v", s)
	}
}

func TestShutdownWithDownDBReportsLoss(t *testing.T) {
	w := &fakeWriter{failN: 1 << 30}
	b := newTestBatcher(t, w, cfg())
	stop := startRun(t, b)
	b.Enqueue(rows(7))
	start := time.Now()
	stop()
	if elapsed := time.Since(start); elapsed > 6*time.Second {
		t.Fatalf("shutdown took %v", elapsed)
	}
	if s := b.Stats(); s.Lost != 7 || s.Written != 0 || s.Dropped != 0 || s.QueueDepth != 0 {
		t.Fatalf("stats %+v", s)
	}
}

func TestNewBatcherRejectsInvalidConfig(t *testing.T) {
	if _, err := NewBatcher(&fakeWriter{}, cfg()); err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}
	cases := map[string]func(*BatcherConfig){
		"zero flush interval":       func(c *BatcherConfig) { c.FlushInterval = 0 },
		"zero max batch":            func(c *BatcherConfig) { c.MaxBatch = 0 },
		"queue cap below max batch": func(c *BatcherConfig) { c.QueueCap = c.MaxBatch - 1 },
		"zero retry base":           func(c *BatcherConfig) { c.RetryBase = 0 },
		"retry max below base":      func(c *BatcherConfig) { c.RetryMax = c.RetryBase - 1 },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			c := cfg()
			mutate(&c)
			if _, err := NewBatcher(&fakeWriter{}, c); !errors.Is(err, ErrInvalidConfig) {
				t.Fatalf("err = %v, want ErrInvalidConfig", err)
			}
		})
	}
}
