// Package ingest turns device MQTT messages into registry updates, telemetry rows and stream frames.
package ingest

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/EmekaNkwo/nexora/backend/internal/bus"
	"github.com/EmekaNkwo/nexora/backend/internal/store"
	"github.com/EmekaNkwo/nexora/backend/pkg/protocol"
)

const (
	// ReasonPanic counts messages whose handling panicked and was recovered.
	ReasonPanic protocol.DropReason = "panic"
	// ReasonStreamOverflow counts frames dropped because the stream buffer was full.
	ReasonStreamOverflow protocol.DropReason = "stream_overflow"
	// MaxBufferedFrames bounds the frames held between two Drain calls.
	MaxBufferedFrames = 50_000
)

// Registry is the device registry operations the handler needs.
type Registry interface {
	// Hello registers or refreshes a device.
	Hello(ctx context.Context, id string, h protocol.Hello) error
	// Status records a device online/offline state.
	Status(ctx context.Context, id string, s protocol.Status)
	// Observe validates and records a telemetry observation.
	Observe(id string, seq uint64, ts time.Time, rs []protocol.Reading) error
}

// Enqueuer accepts telemetry rows for asynchronous persistence without blocking.
type Enqueuer interface{ Enqueue(rows []store.Row) int }

// Counter records ingest outcomes.
type Counter interface {
	// Drop counts a discarded message by reason.
	Drop(reason protocol.DropReason)
	// Frame counts a successfully ingested telemetry frame.
	Frame()
}

// Handler processes device messages; it is safe for concurrent use.
type Handler struct {
	reg   Registry
	q     Enqueuer
	count Counter
	now   func() time.Time

	mu     sync.Mutex
	frames []bus.Frame
}

// NewHandler builds a Handler; now supplies the clock used for skew validation.
func NewHandler(reg Registry, q Enqueuer, count Counter, now func() time.Time) *Handler {
	return &Handler{reg: reg, q: q, count: count, now: now}
}

// Handle processes one MQTT message; it never panics and never blocks on the database.
func (h *Handler) Handle(ctx context.Context, topic string, payload []byte) {
	defer func() {
		if r := recover(); r != nil {
			slog.Error("ingest handler panic", "topic", topic, "panic", r)
			h.count.Drop(ReasonPanic)
		}
	}()
	id, kind, err := protocol.ParseTopic(topic)
	if err != nil {
		h.count.Drop(protocol.ReasonBadTopic)
		return
	}
	switch kind {
	case protocol.KindHello:
		h.handleHello(ctx, id, payload)
	case protocol.KindStatus:
		h.handleStatus(ctx, id, payload)
	case protocol.KindTelemetry:
		h.handleTelemetry(id, payload)
	}
}

func (h *Handler) handleHello(ctx context.Context, id string, payload []byte) {
	var hello protocol.Hello
	if err := json.Unmarshal(payload, &hello); err != nil {
		h.count.Drop(protocol.ReasonBadJSON)
		return
	}
	if err := protocol.ValidateHello(hello); err != nil {
		h.count.Drop(protocol.ReasonBadValue)
		return
	}
	if err := h.reg.Hello(ctx, id, hello); err != nil {
		slog.Warn("ingest hello rejected", "device", id, "err", err)
		h.count.Drop(protocol.ReasonBadValue)
	}
}

// handleStatus deliberately skips clock-skew checks: a last-will status is
// published by the broker with ts 0.
func (h *Handler) handleStatus(ctx context.Context, id string, payload []byte) {
	var status protocol.Status
	if err := json.Unmarshal(payload, &status); err != nil {
		h.count.Drop(protocol.ReasonBadJSON)
		return
	}
	if err := protocol.ValidateStatus(status); err != nil {
		h.count.Drop(protocol.ReasonBadValue)
		return
	}
	h.reg.Status(ctx, id, status)
}

func (h *Handler) handleTelemetry(id string, payload []byte) {
	var t protocol.Telemetry
	if err := json.Unmarshal(payload, &t); err != nil {
		h.count.Drop(protocol.ReasonBadJSON)
		return
	}
	readings, err := protocol.ValidateTelemetry(t, h.now())
	if err != nil {
		h.count.Drop(dropReason(err))
		return
	}
	ts := time.UnixMilli(t.TS)
	if err := h.reg.Observe(id, t.Seq, ts, readings); err != nil {
		h.count.Drop(dropReason(err))
		return
	}
	rows := make([]store.Row, len(readings))
	for i, r := range readings {
		rows[i] = store.Row{DeviceID: id, TS: ts, Metric: r.Metric, Value: float32(r.Value)}
	}
	h.q.Enqueue(rows)
	values := make(map[string]float64, len(t.Values))
	for k, v := range t.Values {
		values[k] = v
	}
	h.appendFrame(bus.Frame{DeviceID: id, Timestamp: t.TS, Values: values, Connected: true, Sequence: t.Seq})
}

func (h *Handler) appendFrame(f bus.Frame) {
	h.mu.Lock()
	if len(h.frames) >= MaxBufferedFrames {
		h.mu.Unlock()
		h.count.Drop(ReasonStreamOverflow)
		return
	}
	h.frames = append(h.frames, f)
	h.mu.Unlock()
	h.count.Frame()
}

// Drain returns the frames buffered since the previous call; the caller owns the result.
func (h *Handler) Drain() []bus.Frame {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := h.frames
	h.frames = nil
	return out
}

// dropReason maps a validation error to its reason; anything else counts as a bad value.
func dropReason(err error) protocol.DropReason {
	var ve *protocol.ValidationError
	if errors.As(err, &ve) {
		return ve.Reason
	}
	return protocol.ReasonBadValue
}
