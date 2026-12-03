package stream

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/EmekaNkwo/nexora/backend/internal/bus"
	"github.com/EmekaNkwo/nexora/backend/internal/device"
)

type closeReason struct {
	status websocket.StatusCode
	reason string
}

// client is one WebSocket peer. Envelope sequence numbers are per connection: the snapshot is 1
// and every envelope offered afterwards takes the next number, whether or not it fits the queue,
// so a dropped envelope shows up to the peer as a gap.
type client struct {
	conn     *websocket.Conn
	queue    chan bus.Envelope
	lagLimit time.Duration
	now      func() time.Time

	mu          sync.Mutex // guards the fields below and serialises queue sends
	seq         uint64
	dropped     uint64 // envelopes lost this lag episode: rejected on a full queue, plus those displaced by stream.lagged
	laggedSince time.Time
	laggedSent  bool
	snapWritten bool // the snapshot has reached the socket; until then it must never be displaced

	stopOnce sync.Once
	done     chan struct{}
	closing  closeReason
}

func newClient(conn *websocket.Conn, cfg Config, now func() time.Time) *client {
	return &client{
		conn:     conn,
		queue:    make(chan bus.Envelope, cfg.ClientQueue),
		lagLimit: cfg.LagLimit,
		now:      now,
		done:     make(chan struct{}),
	}
}

// enqueueSnapshot queues the snapshot as seq 1. It runs before the client can receive anything else.
func (c *client) enqueueSnapshot(devices []device.View, at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.seq++
	c.queue <- bus.Envelope{
		Name:    bus.EventStreamSnapshot,
		Payload: map[string]any{"devices": devices, "seq": c.seq},
		At:      at.UnixMilli(),
		Seq:     c.seq,
	}
}

// offer queues env without blocking. When the queue is full the envelope is dropped (its seq
// stays consumed) and, once per lag episode, a stream.lagged envelope replaces the oldest item.
func (c *client) offer(env bus.Envelope, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.seq++
	env.Seq = c.seq
	select {
	case c.queue <- env:
		return
	default:
	}
	c.dropped++
	if c.laggedSince.IsZero() {
		c.laggedSince = now
	}
	if c.laggedSent || !c.snapWritten {
		// Overflow before the snapshot is written only counts the drop; the seq gap makes the peer resync.
		return
	}
	c.laggedSent = true
	c.seq++
	select {
	case <-c.queue: // discard the oldest; its seq becomes a gap too
		c.dropped++
	default:
	}
	lagged := bus.Envelope{
		Name:    bus.EventStreamLagged,
		Payload: map[string]any{"dropped": c.dropped, "since": c.laggedSince.UnixMilli()},
		At:      now.UnixMilli(),
		Seq:     c.seq,
	}
	select {
	case c.queue <- lagged:
	default:
	}
}

// stop asks the writer to close the connection with the given status. Only the first call counts.
func (c *client) stop(status websocket.StatusCode, reason string) {
	c.stopOnce.Do(func() {
		c.closing = closeReason{status, reason}
		close(c.done)
	})
}

// overLagLimit reports whether the client has been lagged for longer than the limit.
func (c *client) overLagLimit() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return !c.laggedSince.IsZero() && c.now().Sub(c.laggedSince) > c.lagLimit
}

// clearLagIfDrained ends the lag episode once the queue is empty.
func (c *client) clearLagIfDrained() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.queue) == 0 {
		c.laggedSince = time.Time{}
		c.laggedSent = false
		c.dropped = 0
	}
}

func (c *client) markSnapshotWritten() {
	c.mu.Lock()
	c.snapWritten = true
	c.mu.Unlock()
}

// serve writes queued envelopes until the peer goes away, the hub stops it, or it lags too long.
// peerGone is cancelled when the reader sees the connection close.
func (c *client) serve(peerGone context.Context) {
	ctx, cancel := context.WithCancel(peerGone)
	defer cancel()
	go func() {
		select {
		case <-c.done:
			cancel() // abort an in-flight write so the close is not delayed
		case <-ctx.Done():
		}
	}()
	first := true
	for {
		select {
		case <-c.done:
			_ = c.conn.Close(c.closing.status, c.closing.reason)
			return
		default:
		}
		select {
		case <-peerGone.Done():
			_ = c.conn.CloseNow()
			return
		case <-c.done:
			continue
		case env := <-c.queue:
			if err := c.write(ctx, env); err != nil {
				slog.Debug("websocket write failed", "err", err)
				_ = c.conn.CloseNow()
				return
			}
			if first {
				first = false
				c.markSnapshotWritten()
			}
			c.clearLagIfDrained()
			// 1008 is only checked between writes; a write blocked for the whole writeTimeout
			// ends in CloseNow above instead.
			if c.overLagLimit() {
				_ = c.conn.Close(websocket.StatusPolicyViolation, "client too slow")
				return
			}
		}
	}
}

func (c *client) write(ctx context.Context, env bus.Envelope) error {
	wctx, cancel := context.WithTimeout(ctx, writeTimeout)
	defer cancel()
	return wsjson.Write(wctx, c.conn, env)
}
