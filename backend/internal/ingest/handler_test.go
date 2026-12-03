package ingest

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/EmekaNkwo/nexora/backend/internal/store"
	"github.com/EmekaNkwo/nexora/backend/pkg/protocol"
)

type fakeReg struct {
	mu         sync.Mutex
	hellos     []string
	statuses   []protocol.Status
	observeErr error
	helloErr   error
	observed   int
}

func (f *fakeReg) Hello(_ context.Context, id string, _ protocol.Hello) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hellos = append(f.hellos, id)
	return f.helloErr
}

func (f *fakeReg) Status(_ context.Context, _ string, s protocol.Status) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.statuses = append(f.statuses, s)
}

func (f *fakeReg) Observe(string, uint64, time.Time, []protocol.Reading) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.observed++
	return f.observeErr
}

type fakeQueue struct {
	mu   sync.Mutex
	rows []store.Row
}

func (f *fakeQueue) Enqueue(rows []store.Row) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rows = append(f.rows, rows...)
	return len(rows)
}

type fakeCounter struct {
	mu      sync.Mutex
	reasons []protocol.DropReason
	frames  int
}

func (f *fakeCounter) Drop(r protocol.DropReason) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reasons = append(f.reasons, r)
}

func (f *fakeCounter) Frame() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.frames++
}

var testNow = time.UnixMilli(1_700_000_000_000)

func newTestHandler() (*Handler, *fakeReg, *fakeQueue, *fakeCounter) {
	reg, q, c := &fakeReg{}, &fakeQueue{}, &fakeCounter{}
	return NewHandler(reg, q, c, func() time.Time { return testNow }), reg, q, c
}

func telemetryPayload(seq int) []byte {
	return []byte(fmt.Sprintf(`{"seq":%d,"ts":%d,"values":{"temperature":4.2,"battery":88}}`, seq, testNow.UnixMilli()))
}

func TestTelemetryEnqueuesAndBuffersFrame(t *testing.T) {
	h, _, q, c := newTestHandler()
	h.Handle(context.Background(), protocol.Topic("LAG-1000", protocol.KindTelemetry), telemetryPayload(1))
	if len(q.rows) != 2 {
		t.Fatalf("rows %v", q.rows)
	}
	for _, r := range q.rows {
		if !r.TS.Equal(testNow) || r.DeviceID != "LAG-1000" {
			t.Fatalf("row %+v", r)
		}
	}
	frames := h.Drain()
	if len(frames) != 1 || frames[0].DeviceID != "LAG-1000" || !frames[0].Connected ||
		frames[0].Values["battery"] != 88 || frames[0].Timestamp != testNow.UnixMilli() || frames[0].Sequence != 1 {
		t.Fatalf("frames %+v", frames)
	}
	if len(h.Drain()) != 0 {
		t.Fatal("Drain returned frames twice")
	}
	if len(c.reasons) != 0 || c.frames != 1 {
		t.Fatalf("drops %v frames %d", c.reasons, c.frames)
	}
}

func TestDrainReturnsFreshSlice(t *testing.T) {
	h, _, _, _ := newTestHandler()
	topic := protocol.Topic("LAG-1000", protocol.KindTelemetry)
	h.Handle(context.Background(), topic, telemetryPayload(1))
	first := h.Drain()
	h.Handle(context.Background(), topic, telemetryPayload(2))
	second := h.Drain()
	if len(first) != 1 || first[0].Sequence != 1 || len(second) != 1 || second[0].Sequence != 2 {
		t.Fatalf("first %+v second %+v", first, second)
	}
}

func TestDropCases(t *testing.T) {
	tests := []struct {
		name    string
		topic   string
		payload string
		setup   func(*fakeReg)
		want    protocol.DropReason
	}{
		{"bad topic", "other/topic", `{}`, nil, protocol.ReasonBadTopic},
		{"bad json telemetry", protocol.Topic("D1", protocol.KindTelemetry), `{nope`, nil, protocol.ReasonBadJSON},
		{"bad json hello", protocol.Topic("D1", protocol.KindHello), `[`, nil, protocol.ReasonBadJSON},
		{"bad json status", protocol.Topic("D1", protocol.KindStatus), `x`, nil, protocol.ReasonBadJSON},
		{"unknown device", protocol.Topic("D1", protocol.KindTelemetry), string(telemetryPayload(1)),
			func(r *fakeReg) { r.observeErr = &protocol.ValidationError{Reason: protocol.ReasonUnknownDevice} },
			protocol.ReasonUnknownDevice},
		{"stale seq", protocol.Topic("D1", protocol.KindTelemetry), string(telemetryPayload(1)),
			func(r *fakeReg) { r.observeErr = &protocol.ValidationError{Reason: protocol.ReasonStaleSeq} },
			protocol.ReasonStaleSeq},
		{"clock skew", protocol.Topic("D1", protocol.KindTelemetry), `{"seq":1,"ts":1,"values":{"battery":1}}`, nil, protocol.ReasonClockSkew},
		{"bad hello type", protocol.Topic("D1", protocol.KindHello), `{"type":"nope","model":"m","fw":"1"}`, nil, protocol.ReasonBadValue},
		{"bad status state", protocol.Topic("D1", protocol.KindStatus), `{"state":"weird"}`, nil, protocol.ReasonBadValue},
		{"registry hello error", protocol.Topic("D1", protocol.KindHello), `{"type":"temperature-sensor","model":"m","fw":"1","location":{}}`,
			func(r *fakeReg) { r.helloErr = fmt.Errorf("invalid id") }, protocol.ReasonBadValue},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h, reg, q, c := newTestHandler()
			if tt.setup != nil {
				tt.setup(reg)
			}
			h.Handle(context.Background(), tt.topic, []byte(tt.payload))
			if len(c.reasons) != 1 || c.reasons[0] != tt.want {
				t.Fatalf("drops %v want %v", c.reasons, tt.want)
			}
			if len(q.rows) != 0 || len(h.Drain()) != 0 || c.frames != 0 {
				t.Fatal("nothing should be enqueued or buffered")
			}
		})
	}
}

func TestInvalidHelloDoesNotReachRegistry(t *testing.T) {
	h, reg, _, _ := newTestHandler()
	h.Handle(context.Background(), protocol.Topic("D1", protocol.KindHello), []byte(`{"type":"nope"}`))
	if len(reg.hellos) != 0 {
		t.Fatal("registry called")
	}
}

func TestValidHelloReachesRegistry(t *testing.T) {
	h, reg, _, c := newTestHandler()
	h.Handle(context.Background(), protocol.Topic("D1", protocol.KindHello),
		[]byte(`{"type":"temperature-sensor","model":"m","fw":"1.0","location":{"lat":1,"lng":2}}`))
	if len(reg.hellos) != 1 || reg.hellos[0] != "D1" || len(c.reasons) != 0 {
		t.Fatalf("hellos %v drops %v", reg.hellos, c.reasons)
	}
}

func TestStatusRoutedWithoutClockCheck(t *testing.T) {
	h, reg, _, c := newTestHandler()
	// Last-will: ts 0, no fw.
	h.Handle(context.Background(), protocol.Topic("D1", protocol.KindStatus), []byte(`{"state":"offline","reason":"lwt","ts":0}`))
	if len(reg.statuses) != 1 || reg.statuses[0].State != "offline" || len(c.reasons) != 0 {
		t.Fatalf("statuses %+v drops %v", reg.statuses, c.reasons)
	}
}

func TestRegistryErrorNonValidationDropsBadValue(t *testing.T) {
	h, reg, q, c := newTestHandler()
	reg.observeErr = fmt.Errorf("boom")
	h.Handle(context.Background(), protocol.Topic("D1", protocol.KindTelemetry), telemetryPayload(1))
	if len(c.reasons) != 1 || len(q.rows) != 0 {
		t.Fatalf("drops %v rows %d", c.reasons, len(q.rows))
	}
}

func TestPanicIsRecovered(t *testing.T) {
	reg, c := &fakeReg{}, &fakeCounter{}
	h := NewHandler(reg, nil, c, func() time.Time { return testNow }) // nil queue panics
	h.Handle(context.Background(), protocol.Topic("D1", protocol.KindTelemetry), telemetryPayload(1))
	if len(c.reasons) != 1 || c.reasons[0] != ReasonPanic {
		t.Fatalf("drops %v", c.reasons)
	}
}

func TestStreamOverflowDropsNewest(t *testing.T) {
	h, _, _, c := newTestHandler()
	topic := protocol.Topic("D1", protocol.KindTelemetry)
	for i := 0; i < MaxBufferedFrames+3; i++ {
		h.Handle(context.Background(), topic, telemetryPayload(i+1))
	}
	frames := h.Drain()
	if len(frames) != MaxBufferedFrames || frames[len(frames)-1].Sequence != MaxBufferedFrames {
		t.Fatalf("len %d", len(frames))
	}
	if len(c.reasons) != 3 || c.reasons[0] != ReasonStreamOverflow || c.frames != MaxBufferedFrames {
		t.Fatalf("drops %d frames %d", len(c.reasons), c.frames)
	}
}

func TestFrameValuesAreCopied(t *testing.T) {
	h, _, _, _ := newTestHandler()
	h.Handle(context.Background(), protocol.Topic("D1", protocol.KindTelemetry), telemetryPayload(1))
	f := h.Drain()
	f[0].Values["battery"] = 1
	h.Handle(context.Background(), protocol.Topic("D1", protocol.KindTelemetry), telemetryPayload(2))
	if g := h.Drain(); g[0].Values["battery"] != 88 {
		t.Fatalf("aliasing: %v", g[0].Values)
	}
}
