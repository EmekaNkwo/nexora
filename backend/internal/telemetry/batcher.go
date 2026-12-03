// Package telemetry owns the write path (batcher) and read-path helpers (history) for telemetry.
package telemetry

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/EmekaNkwo/nexora/backend/internal/store"
)

// finalFlushTimeout bounds the flush performed after the context passed to Run is cancelled.
const finalFlushTimeout = 5 * time.Second

// ErrInvalidConfig is wrapped by the error NewBatcher returns for an unusable BatcherConfig.
var ErrInvalidConfig = errors.New("invalid batcher config")

// RowWriter persists a batch of telemetry rows and returns how many were written.
type RowWriter interface {
	CopyRows(ctx context.Context, rows []store.Row) (int64, error)
}

// BatcherConfig tunes flush cadence, batch and queue sizes, and retry backoff.
type BatcherConfig struct {
	FlushInterval       time.Duration
	MaxBatch, QueueCap  int
	RetryBase, RetryMax time.Duration
}

// DefaultBatcherConfig returns the production batcher settings.
func DefaultBatcherConfig() BatcherConfig {
	return BatcherConfig{FlushInterval: 500 * time.Millisecond, MaxBatch: 5000, QueueCap: 50000, RetryBase: 200 * time.Millisecond, RetryMax: 10 * time.Second}
}

// validate reports whether c can drive a Batcher.
func (c BatcherConfig) validate() error {
	switch {
	case c.FlushInterval <= 0:
		return fmt.Errorf("%w: FlushInterval must be positive", ErrInvalidConfig)
	case c.MaxBatch <= 0:
		return fmt.Errorf("%w: MaxBatch must be positive", ErrInvalidConfig)
	case c.QueueCap < c.MaxBatch:
		return fmt.Errorf("%w: QueueCap must be at least MaxBatch", ErrInvalidConfig)
	case c.RetryBase <= 0:
		return fmt.Errorf("%w: RetryBase must be positive", ErrInvalidConfig)
	case c.RetryMax < c.RetryBase:
		return fmt.Errorf("%w: RetryMax must be at least RetryBase", ErrInvalidConfig)
	}
	return nil
}

// BatcherStats is a point-in-time snapshot of batcher counters.
// Dropped counts rows rejected by Enqueue because the queue was full; Lost counts rows
// still unwritten when shutdown's final flush gave up.
type BatcherStats struct {
	Enqueued, Dropped, Written, Failures, Lost uint64
	QueueDepth                                 int
}

// Batcher buffers telemetry rows in a bounded queue and flushes them to a RowWriter.
type Batcher struct {
	w     RowWriter
	cfg   BatcherConfig
	mu    sync.Mutex
	queue []store.Row
	stats BatcherStats
	kick  chan struct{}
}

// NewBatcher returns a Batcher that writes to w using cfg. Call Run to start flushing.
// It returns an error wrapping ErrInvalidConfig if cfg is unusable.
func NewBatcher(w RowWriter, cfg BatcherConfig) (*Batcher, error) {
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	return &Batcher{w: w, cfg: cfg, kick: make(chan struct{}, 1)}, nil
}

// Enqueue adds rows without blocking and returns how many were accepted; rows beyond QueueCap are dropped.
func (b *Batcher) Enqueue(rows []store.Row) (accepted int) {
	b.mu.Lock()
	room := b.cfg.QueueCap - len(b.queue)
	accepted = min(max(room, 0), len(rows))
	b.queue = append(b.queue, rows[:accepted]...)
	b.stats.Enqueued += uint64(accepted)
	b.stats.Dropped += uint64(len(rows) - accepted) //nolint:gosec // G115: 0 <= accepted <= len(rows), so the difference is non-negative
	full := len(b.queue) >= b.cfg.MaxBatch
	b.mu.Unlock()
	if full {
		select {
		case b.kick <- struct{}{}:
		default:
		}
	}
	return accepted
}

// Stats returns a snapshot of the batcher counters and current queue depth.
func (b *Batcher) Stats() BatcherStats {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.stats
	s.QueueDepth = len(b.queue)
	return s
}

func (b *Batcher) take() []store.Row {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := min(len(b.queue), b.cfg.MaxBatch)
	if n == 0 {
		return nil
	}
	batch := append([]store.Row(nil), b.queue[:n]...)
	b.queue = append(b.queue[:0:0], b.queue[n:]...)
	return batch
}

// requeueFront puts an unwritten batch back at the head of the queue so it is retried first.
// This may leave the queue up to one batch over QueueCap; Enqueue then drops until it drains.
func (b *Batcher) requeueFront(batch []store.Row) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.queue = append(append([]store.Row(nil), batch...), b.queue...)
}

// Run flushes on each interval or when a full batch is queued. When ctx is done it runs
// a final flush and returns nil; rows that cannot be written by then are counted in Lost.
func (b *Batcher) Run(ctx context.Context) error {
	ticker := time.NewTicker(b.cfg.FlushInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			//nolint:contextcheck // deliberate: ctx is already cancelled; the final flush needs a fresh deadline
			b.finalFlush()
			return nil
		case <-ticker.C:
		case <-b.kick:
		}
		for batch := b.take(); batch != nil; batch = b.take() {
			if !b.write(ctx, batch) {
				b.requeueFront(batch)
				break
			}
		}
	}
}

// finalFlush drains the queue with a fresh deadline. Whatever it cannot write is counted as Lost.
func (b *Batcher) finalFlush() {
	final, cancel := context.WithTimeout(context.Background(), finalFlushTimeout)
	defer cancel()
	for batch := b.take(); batch != nil; batch = b.take() {
		if !b.write(final, batch) {
			b.requeueFront(batch)
			break
		}
	}
	b.abandon()
}

// abandon moves every still-queued row into Lost and logs the loss.
func (b *Batcher) abandon() {
	b.mu.Lock()
	n := len(b.queue)
	b.queue = nil
	b.stats.Lost += uint64(n)
	b.mu.Unlock()
	if n > 0 {
		slog.Error("telemetry rows lost at shutdown", "rows", n)
	}
}

// write retries with backoff until success or ctx is done; returns false if it gave up.
// A cancelled attempt is not counted as a failure.
func (b *Batcher) write(ctx context.Context, batch []store.Row) bool {
	delay := b.cfg.RetryBase
	for {
		n, err := b.w.CopyRows(ctx, batch)
		if err == nil {
			b.mu.Lock()
			b.stats.Written += uint64(n) //nolint:gosec // G115: CopyRows returns a row count, never negative on success
			b.mu.Unlock()
			return true
		}
		if ctx.Err() != nil {
			return false
		}
		b.mu.Lock()
		b.stats.Failures++
		b.mu.Unlock()
		slog.Warn("telemetry flush failed; retrying", "rows", len(batch), "retry_in", delay, "err", err)
		select {
		case <-ctx.Done():
			return false
		case <-time.After(delay):
		}
		delay = min(delay*2, b.cfg.RetryMax)
	}
}
