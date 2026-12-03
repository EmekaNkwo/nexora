// Package bus is the in-process event bus. Its Envelope is the wire format of the WebSocket stream.
package bus

import (
	"log/slog"
	"sync"
	"time"
)

// Event names used in Phase 1.
const (
	// EventTelemetryBatch carries a TelemetryBatch of device readings.
	EventTelemetryBatch = "device.telemetry.batch"
	// EventDevicePatch carries a partial device update.
	EventDevicePatch = "device.patch"
	// EventDeviceOnline signals a device came online.
	EventDeviceOnline = "device.online"
	// EventDeviceOffline signals a device went offline.
	EventDeviceOffline = "device.offline"
	// EventStatusChanged signals a device status transition.
	EventStatusChanged = "device.status.changed"
	// EventProvisioned signals a device was provisioned.
	EventProvisioned = "device.provisioned"
	// EventStreamSnapshot carries a full stream snapshot.
	EventStreamSnapshot = "stream.snapshot"
	// EventStreamLagged signals a stream consumer fell behind.
	EventStreamLagged = "stream.lagged"
)

// Frame is one device reading on the wire; identical to the frontend TelemetryFrame.
type Frame struct {
	DeviceID  string             `json:"deviceId"`
	Timestamp int64              `json:"timestamp"`
	Values    map[string]float64 `json:"values"`
	Connected bool               `json:"connected"`
	Sequence  uint64             `json:"sequence"`
}

// TelemetryBatch is the payload of EventTelemetryBatch.
type TelemetryBatch struct {
	Frames    []Frame `json:"frames"`
	Tick      uint64  `json:"tick"`
	EmittedAt int64   `json:"emittedAt"`
}

// Envelope is a named, sequenced event as delivered to listeners and over the WebSocket.
type Envelope struct {
	Name    string `json:"name"`
	Payload any    `json:"payload"`
	At      int64  `json:"at"`
	Seq     uint64 `json:"seq"`
}

type subscriber struct {
	id uint64
	fn func(Envelope)
}

// Bus dispatches Envelopes synchronously to subscribed listeners. It is safe for concurrent use.
type Bus struct {
	now    func() time.Time
	mu     sync.Mutex // guards seq + subs; held during seq assignment so seq order == dispatch order per publisher
	seq    uint64
	nextID uint64
	subs   []subscriber
}

// New returns a Bus that stamps envelopes with now().
func New(now func() time.Time) *Bus { return &Bus{now: now} }

// Subscribe registers fn for every published event and returns an idempotent unsubscribe func.
func (b *Bus) Subscribe(fn func(Envelope)) func() {
	b.mu.Lock()
	b.nextID++
	id := b.nextID
	b.subs = append(append([]subscriber(nil), b.subs...), subscriber{id: id, fn: fn})
	b.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			b.mu.Lock()
			next := make([]subscriber, 0, len(b.subs))
			for _, s := range b.subs {
				if s.id != id {
					next = append(next, s)
				}
			}
			b.subs = next
			b.mu.Unlock()
		})
	}
}

// Publish assigns the next Seq and the current time in unix ms, then dispatches to all listeners.
func (b *Bus) Publish(name string, payload any) {
	b.mu.Lock()
	b.seq++
	env := Envelope{Name: name, Payload: payload, At: b.now().UnixMilli(), Seq: b.seq}
	subs := b.subs // copy-on-write slice: safe to iterate after unlock
	b.mu.Unlock()
	for _, s := range subs {
		dispatch(s.fn, env)
	}
}

// Seq returns the last assigned sequence number (0 if nothing was published).
func (b *Bus) Seq() uint64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.seq
}

func dispatch(fn func(Envelope), env Envelope) {
	defer func() {
		if r := recover(); r != nil {
			slog.Error("bus listener panicked", "event", env.Name, "panic", r)
		}
	}()
	fn(env)
}
