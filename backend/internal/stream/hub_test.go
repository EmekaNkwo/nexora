package stream

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/EmekaNkwo/nexora/backend/internal/bus"
	"github.com/EmekaNkwo/nexora/backend/internal/device"
)

type fakeSnap struct{ devices []device.View }

func (f fakeSnap) List() []device.View { return f.devices }

type fakeFrames struct {
	mu     sync.Mutex
	frames []bus.Frame
}

func (f *fakeFrames) Drain() []bus.Frame {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.frames
	f.frames = nil
	return out
}

func (f *fakeFrames) set(fr []bus.Frame) {
	f.mu.Lock()
	f.frames = fr
	f.mu.Unlock()
}

type rig struct {
	hub *Hub
	bus *bus.Bus
	srv *httptest.Server
	url string
}

func newRig(t *testing.T, cfg Config, frames FrameSource) *rig {
	t.Helper()
	b := bus.New(time.Now)
	snap := fakeSnap{devices: []device.View{{ID: "d1", Name: "One"}, {ID: "d2", Name: "Two"}}}
	h := NewHub(b, frames, snap, cfg)
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return &rig{hub: h, bus: b, srv: srv, url: "ws" + strings.TrimPrefix(srv.URL, "http")}
}

func testCfg() Config {
	c := DefaultConfig([]string{"http://localhost:3000"})
	c.Coalesce = 10 * time.Millisecond
	return c
}

func (r *rig) dial(t *testing.T, opts *websocket.DialOptions) *websocket.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, r.url, opts) //nolint:bodyclose // the websocket library owns and closes the handshake response body
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	c.SetReadLimit(1 << 24)
	t.Cleanup(func() { _ = c.CloseNow() })
	return c
}

func read(t *testing.T, c *websocket.Conn) bus.Envelope {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var env bus.Envelope
	if err := wsjson.Read(ctx, c, &env); err != nil {
		t.Fatalf("read: %v", err)
	}
	return env
}

func waitClients(t *testing.T, h *Hub, n int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for h.ClientCount() != n {
		if time.Now().After(deadline) {
			t.Fatalf("ClientCount = %d, want %d", h.ClientCount(), n)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestSnapshotIsFirstMessage(t *testing.T) {
	r := newRig(t, testCfg(), &fakeFrames{})
	c := r.dial(t, nil)
	env := read(t, c)
	if env.Name != bus.EventStreamSnapshot || env.Seq != 1 {
		t.Fatalf("env = %+v", env)
	}
	raw, _ := json.Marshal(env.Payload)
	var p struct {
		Devices []device.View `json:"devices"`
		Seq     uint64        `json:"seq"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		t.Fatal(err)
	}
	if len(p.Devices) != 2 || p.Devices[0].ID != "d1" || p.Seq != 1 {
		t.Fatalf("payload = %+v", p)
	}
}

func TestPublishedEventDelivered(t *testing.T) {
	r := newRig(t, testCfg(), &fakeFrames{})
	c := r.dial(t, nil)
	read(t, c)
	waitClients(t, r.hub, 1)
	r.bus.Publish(bus.EventDeviceOnline, map[string]string{"id": "d1"})
	r.bus.Publish(bus.EventDeviceOffline, map[string]string{"id": "d1"})
	a, b := read(t, c), read(t, c)
	if a.Name != bus.EventDeviceOnline || b.Name != bus.EventDeviceOffline || a.Seq != 2 || b.Seq != 3 {
		t.Fatalf("a=%+v b=%+v", a, b)
	}
}

func TestSeqContiguousUnderConcurrentPublish(t *testing.T) {
	r := newRig(t, testCfg(), &fakeFrames{})
	c := r.dial(t, nil)
	read(t, c)
	waitClients(t, r.hub, 1)
	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 25; i++ {
				r.bus.Publish("x", i)
			}
		}()
	}
	wg.Wait()
	for want := uint64(2); want <= 101; want++ {
		if env := read(t, c); env.Seq != want {
			t.Fatalf("seq = %d, want %d", env.Seq, want)
		}
	}
}

func TestRunPublishesOneBatchPerNonEmptyDrain(t *testing.T) {
	frames := &fakeFrames{}
	r := newRig(t, testCfg(), frames)
	var mu sync.Mutex
	var batches []bus.TelemetryBatch
	r.bus.Subscribe(func(e bus.Envelope) {
		if tb, ok := e.Payload.(bus.TelemetryBatch); ok && e.Name == bus.EventTelemetryBatch {
			mu.Lock()
			batches = append(batches, tb)
			mu.Unlock()
		}
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.hub.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })

	time.Sleep(60 * time.Millisecond) // empty drains publish nothing
	mu.Lock()
	if len(batches) != 0 {
		t.Fatalf("batches on empty drain: %d", len(batches))
	}
	mu.Unlock()

	frames.set([]bus.Frame{{DeviceID: "a"}, {DeviceID: "b"}, {DeviceID: "c"}})
	deadline := time.Now().Add(2 * time.Second)
	for {
		mu.Lock()
		n := len(batches)
		mu.Unlock()
		if n > 0 || time.Now().After(deadline) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(60 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	if len(batches) != 1 || len(batches[0].Frames) != 3 || batches[0].Tick == 0 || batches[0].EmittedAt == 0 {
		t.Fatalf("batches = %+v", batches)
	}
}

// bigPayload makes each envelope large enough to fill socket buffers for an unread client.
func bigPayload() string { return strings.Repeat("x", 256<<10) }

func TestSlowClientIsLaggedThenClosed(t *testing.T) {
	cfg := testCfg()
	cfg.ClientQueue = 4
	cfg.LagLimit = 50 * time.Millisecond
	r := newRig(t, cfg, &fakeFrames{})
	c := r.dial(t, nil)
	read(t, c)
	waitClients(t, r.hub, 1)
	payload := bigPayload()
	deadline := time.Now().Add(300 * time.Millisecond)
	for time.Now().Before(deadline) {
		r.bus.Publish("x", payload)
		time.Sleep(time.Millisecond)
	}
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		var env bus.Envelope
		err := wsjson.Read(ctx, c, &env)
		cancel()
		if err != nil {
			if websocket.CloseStatus(err) != websocket.StatusPolicyViolation {
				t.Fatalf("err = %v, want close 1008", err)
			}
			break
		}
		_ = env
	}
	waitClients(t, r.hub, 0)
}

func TestDroppedMessageLeavesSeqGap(t *testing.T) {
	cfg := testCfg()
	cfg.ClientQueue = 2
	cfg.LagLimit = time.Hour
	r := newRig(t, cfg, &fakeFrames{})
	c := r.dial(t, nil)
	read(t, c)
	waitClients(t, r.hub, 1)
	payload := bigPayload()
	for i := 0; i < 60; i++ {
		r.bus.Publish("x", payload)
	}
	last := uint64(1)
	gap, sawLagged := false, false
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		var env bus.Envelope
		err := wsjson.Read(ctx, c, &env)
		cancel()
		if err != nil {
			break
		}
		if env.Seq != last+1 {
			gap = true
		}
		if env.Name == bus.EventStreamLagged {
			sawLagged = true
		}
		last = env.Seq
	}
	if !gap || !sawLagged {
		t.Fatalf("gap=%v sawLagged=%v last=%d", gap, sawLagged, last)
	}
}

func TestDisallowedOriginGets403(t *testing.T) {
	r := newRig(t, testCfg(), &fakeFrames{})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, resp, err := websocket.Dial(ctx, r.url, &websocket.DialOptions{ //nolint:bodyclose // the websocket library owns and closes the handshake response body
		HTTPHeader: http.Header{"Origin": []string{"http://evil.test"}},
	})
	if err == nil {
		t.Fatal("expected dial failure")
	}
	if resp == nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("resp = %+v err = %v", resp, err)
	}
}

func TestAllowedOriginAccepted(t *testing.T) {
	r := newRig(t, testCfg(), &fakeFrames{})
	c := r.dial(t, &websocket.DialOptions{HTTPHeader: http.Header{"Origin": []string{"http://localhost:3000"}}})
	if env := read(t, c); env.Name != bus.EventStreamSnapshot {
		t.Fatalf("env = %+v", env)
	}
}

func TestRunCancelClosesClientsWithGoingAway(t *testing.T) {
	r := newRig(t, testCfg(), &fakeFrames{})
	c := r.dial(t, nil)
	read(t, c)
	waitClients(t, r.hub, 1)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.hub.Run(ctx); close(done) }()
	cancel()
	rctx, rcancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer rcancel()
	var env bus.Envelope
	err := wsjson.Read(rctx, c, &env)
	if websocket.CloseStatus(err) != websocket.StatusGoingAway {
		t.Fatalf("err = %v, want 1001", err)
	}
	<-done
	waitClients(t, r.hub, 0)

	resp, err := http.Get(r.srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("status after shutdown = %d", resp.StatusCode)
	}
}

// blockingSnap holds List() open so a publish can race the snapshot build.
type blockingSnap struct {
	entered chan struct{}
	release chan struct{}
}

func (b blockingSnap) List() []device.View {
	close(b.entered)
	<-b.release
	return []device.View{{ID: "d1"}}
}

func TestEnvelopePublishedDuringSnapshotFollowsSnapshot(t *testing.T) {
	b := bus.New(time.Now)
	snap := blockingSnap{entered: make(chan struct{}), release: make(chan struct{})}
	h := NewHub(b, &fakeFrames{}, snap, testCfg())
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	url := "ws" + strings.TrimPrefix(srv.URL, "http")

	dialed := make(chan *websocket.Conn, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		c, _, err := websocket.Dial(ctx, url, nil) //nolint:bodyclose // the websocket library owns and closes the handshake response body
		if err != nil {
			t.Error(err)
			close(dialed)
			return
		}
		dialed <- c
	}()
	select {
	case <-snap.entered:
	case <-time.After(3 * time.Second):
		t.Fatal("snapshotter never called")
	}
	published := make(chan struct{})
	go func() { b.Publish(bus.EventDeviceOnline, nil); close(published) }()
	select {
	case <-published:
		t.Fatal("publish returned while snapshot was still being built")
	case <-time.After(50 * time.Millisecond):
	}
	close(snap.release)
	<-published
	c := <-dialed
	if c == nil {
		return
	}
	t.Cleanup(func() { _ = c.CloseNow() })
	first, second := read(t, c), read(t, c)
	if first.Name != bus.EventStreamSnapshot || first.Seq != 1 || second.Name != bus.EventDeviceOnline || second.Seq != 2 {
		t.Fatalf("first=%+v second=%+v", first, second)
	}
}

func TestEnvelopeJSONShape(t *testing.T) {
	r := newRig(t, testCfg(), &fakeFrames{})
	c := r.dial(t, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var raw map[string]json.RawMessage
	if err := wsjson.Read(ctx, c, &raw); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"name", "payload", "at", "seq"} {
		if _, ok := raw[k]; !ok {
			t.Fatalf("missing %q in %v", k, raw)
		}
	}
	if len(raw) != 4 {
		t.Fatalf("unexpected keys: %v", raw)
	}
}

func TestOverflowBeforeSnapshotWrittenKeepsSnapshot(t *testing.T) {
	cfg := testCfg()
	cfg.ClientQueue = 2
	c := newClient(nil, cfg, time.Now)
	c.enqueueSnapshot(nil, time.Now())
	for i := 0; i < 5; i++ {
		c.offer(bus.Envelope{Name: "x"}, time.Now())
	}
	first := <-c.queue
	second := <-c.queue
	if first.Name != bus.EventStreamSnapshot || first.Seq != 1 || second.Seq != 2 {
		t.Fatalf("first=%+v second=%+v", first, second)
	}
	if len(c.queue) != 0 {
		t.Fatalf("queue should be empty, has %d", len(c.queue))
	}
}

func TestLaggedCountsDisplacedEnvelope(t *testing.T) {
	cfg := testCfg()
	cfg.ClientQueue = 2
	c := newClient(nil, cfg, time.Now)
	c.enqueueSnapshot(nil, time.Now())
	<-c.queue
	c.markSnapshotWritten()
	for i := 0; i < 4; i++ { // seq 2,3 queued; 4 dropped and replaces seq 2 with lagged (seq 5); 5 -> seq 6 dropped
		c.offer(bus.Envelope{Name: "x"}, time.Now())
	}
	var names []string
	var lagged bus.Envelope
	for len(c.queue) > 0 {
		e := <-c.queue
		names = append(names, e.Name)
		if e.Name == bus.EventStreamLagged {
			lagged = e
		}
	}
	p, _ := lagged.Payload.(map[string]any)
	if p == nil || p["dropped"] != uint64(2) {
		t.Fatalf("names=%v lagged=%+v", names, lagged)
	}
}

func TestWaitReturnsAfterCloseFrameDelivered(t *testing.T) {
	r := newRig(t, testCfg(), &fakeFrames{})
	c := r.dial(t, nil)
	read(t, c)
	waitClients(t, r.hub, 1)
	readErr := make(chan error, 1)
	go func() { // a live peer: reading lets the close handshake complete
		rctx, rcancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer rcancel()
		var env bus.Envelope
		readErr <- wsjson.Read(rctx, c, &env)
	}()
	ctx, cancel := context.WithCancel(context.Background())
	runDone := make(chan struct{})
	go func() { r.hub.Run(ctx); close(runDone) }()
	cancel()
	<-runDone
	wctx, wcancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer wcancel()
	if err := r.hub.Wait(wctx); err != nil {
		t.Fatalf("Wait: %v", err)
	}
	select {
	case err := <-readErr:
		if websocket.CloseStatus(err) != websocket.StatusGoingAway {
			t.Fatalf("err = %v, want 1001", err)
		}
	case <-time.After(time.Second):
		t.Fatal("client never saw the close frame")
	}
}

func TestWaitHonoursContext(t *testing.T) {
	r := newRig(t, testCfg(), &fakeFrames{})
	c := r.dial(t, nil)
	read(t, c)
	waitClients(t, r.hub, 1) // a live handler, hub never shut down
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := r.hub.Wait(ctx); err == nil {
		t.Fatal("Wait returned nil with a live client")
	}
}
