// Package telemetry owns the write path (batcher) and read-path helpers (history) for telemetry.
package telemetry

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/EmekaNkwo/nexora/backend/internal/store"
)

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

// BatcherStats is a point-in-time snapshot of batcher counters.
type BatcherStats struct {
	Enqueued, Dropped, Written, Failures uint64
	QueueDepth                           int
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
func NewBatcher(w RowWriter, cfg BatcherConfig) *Batcher {
	return &Batcher{w: w, cfg: cfg, kick: make(chan struct{}, 1)}
}

// Enqueue adds rows without blocking and returns how many were accepted; rows beyond QueueCap are dropped.
func (b *Batcher) Enqueue(rows []store.Row) (accepted int) {
	b.mu.Lock()
	room := b.cfg.QueueCap - len(b.queue)
	accepted = min(max(room, 0), len(rows))
	b.queue = append(b.queue, rows[:accepted]...)
	b.stats.Enqueued += uint64(accepted)
	b.stats.Dropped += uint64(len(rows) - accepted)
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

// Run flushes on each interval or when a full batch is queued. It returns after ctx is done and a final flush completes.
func (b *Batcher) Run(ctx context.Context) error {
	ticker := time.NewTicker(b.cfg.FlushInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			final, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			for batch := b.take(); batch != nil; batch = b.take() {
				if !b.write(final, batch) {
					break
				}
			}
			return nil
		case <-ticker.C:
		case <-b.kick:
		}
		for batch := b.take(); batch != nil; batch = b.take() {
			if !b.write(ctx, batch) {
				break
			}
		}
	}
}

// write retries with backoff until success or ctx is done; returns false if it gave up.
func (b *Batcher) write(ctx context.Context, batch []store.Row) bool {
	delay := b.cfg.RetryBase
	for {
		n, err := b.w.CopyRows(ctx, batch)
		if err == nil {
			b.mu.Lock()
			b.stats.Written += uint64(n)
			b.mu.Unlock()
			return true
		}
		b.mu.Lock()
		b.stats.Failures++
		b.mu.Unlock()
		slog.Warn("telemetry flush failed; retrying", "rows", len(batch), "retry_in", delay, "err", err)
		select {
		case <-ctx.Done():
			b.mu.Lock()
			b.stats.Dropped += uint64(len(batch))
			b.mu.Unlock()
			return false
		case <-time.After(delay):
		}
		delay = min(delay*2, b.cfg.RetryMax)
	}
}
