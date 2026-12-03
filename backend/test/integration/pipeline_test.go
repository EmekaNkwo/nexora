// Package integration holds end-to-end tests that run the whole backend against real containers.
package integration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/EmekaNkwo/nexora/backend/internal/app"
	"github.com/EmekaNkwo/nexora/backend/internal/bus"
	"github.com/EmekaNkwo/nexora/backend/internal/config"
	"github.com/EmekaNkwo/nexora/backend/internal/device"
	"github.com/EmekaNkwo/nexora/backend/internal/emulator"
	"github.com/EmekaNkwo/nexora/backend/internal/mqtttest"
	"github.com/EmekaNkwo/nexora/backend/internal/store/storetest"
	"github.com/EmekaNkwo/nexora/backend/internal/telemetry"
	"github.com/EmekaNkwo/nexora/backend/pkg/protocol"
)

const (
	fleetSize      = 20
	fleetSeed      = 7
	stepDeadline   = 20 * time.Second
	readyDeadline  = 60 * time.Second
	teardownBudget = 20 * time.Second
	outageLength   = 3 * time.Second
	wsBuffer       = 8192
)

// wireEnvelope is the WebSocket envelope with the payload left raw until its name is known.
type wireEnvelope struct {
	Name    string          `json:"name"`
	Payload json.RawMessage `json:"payload"`
	At      int64           `json:"at"`
	Seq     uint64          `json:"seq"`
}

// wsFeed reads a WebSocket on its own goroutine so the test never lags the server, and checks
// that envelope sequence numbers are contiguous per connection (snapshot = 1, then 2, 3, ...).
type wsFeed struct {
	events chan wireEnvelope
	done   chan struct{}

	mu       sync.Mutex
	problems []string
}

func (f *wsFeed) problem(format string, args ...any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.problems = append(f.problems, fmt.Sprintf(format, args...))
}

func (f *wsFeed) problemList() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.problems...)
}

func startFeed(ctx context.Context, conn *websocket.Conn) *wsFeed {
	f := &wsFeed{events: make(chan wireEnvelope, wsBuffer), done: make(chan struct{})}
	go func() {
		defer close(f.done)
		defer close(f.events)
		var last uint64
		for {
			_, data, err := conn.Read(ctx)
			if err != nil {
				return
			}
			var env wireEnvelope
			if err := json.Unmarshal(data, &env); err != nil {
				f.problem("undecodable envelope: %v", err)
				return
			}
			if last == 0 && (env.Name != bus.EventStreamSnapshot || env.Seq != 1) {
				f.problem("first envelope is %q seq %d, want %s seq 1", env.Name, env.Seq, bus.EventStreamSnapshot)
			} else if last != 0 && env.Seq != last+1 {
				f.problem("seq gap after %d: got %d (%s); the server dropped envelopes", last, env.Seq, env.Name)
			}
			last = env.Seq
			select {
			case f.events <- env:
			default:
				f.problem("test-side buffer of %d envelopes overflowed", wsBuffer)
			}
		}
	}()
	return f
}

// waitFor consumes envelopes in order until match returns true, failing after stepDeadline.
func (f *wsFeed) waitFor(t *testing.T, what string, match func(wireEnvelope) bool) wireEnvelope {
	t.Helper()
	timeout := time.NewTimer(stepDeadline)
	defer timeout.Stop()
	for {
		select {
		case env, ok := <-f.events:
			if !ok {
				t.Fatalf("websocket closed while waiting for %s; stream problems: %v", what, f.problemList())
			}
			if match(env) {
				return env
			}
		case <-timeout.C:
			t.Fatalf("no %s within %s; stream problems: %v", what, stepDeadline, f.problemList())
		}
	}
}

func decode[T any](t *testing.T, raw json.RawMessage) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	return v
}

// getJSON fetches url and decodes the REST envelope's data into out.
func getJSON(ctx context.Context, url string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s: status %d: %s", url, resp.StatusCode, body)
	}
	var env struct {
		Data  json.RawMessage `json:"data"`
		Error *struct{ Code string }
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return fmt.Errorf("GET %s: decode envelope: %w", url, err)
	}
	if env.Error != nil {
		return fmt.Errorf("GET %s: api error %q", url, env.Error.Code)
	}
	return json.Unmarshal(env.Data, out)
}

// eventually polls cond every 100 ms until it returns nil or stepDeadline passes. cond's context
// ends at the step deadline, so a hung request cannot outlive it.
func eventually(t *testing.T, what string, cond func(ctx context.Context) error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), stepDeadline)
	defer cancel()
	var err error
	for ctx.Err() == nil {
		if err = cond(ctx); err == nil {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("%s not reached within %s: %v", what, stepDeadline, err)
}

// primaryMetric is the first metric in the device's profile that the wire protocol knows.
func primaryMetric(t *testing.T, d *emulator.Device) string {
	t.Helper()
	for _, key := range d.Metrics {
		if _, ok := protocol.MetricFromKey(key); ok {
			return key
		}
	}
	t.Fatalf("device %s (%s) has no wire metric in profile %v", d.ID, d.Type, d.Metrics)
	return ""
}

// stack is the running system under test.
type stack struct {
	base   string
	broker string
	dsn    string
	faults *emulator.Faults
	fleet  []*emulator.Device
	feed   *wsFeed
}

// startStack boots containers, the app, the emulated fleet and a WebSocket client. Everything it
// starts is cancelled and joined, with bounded waits, in t.Cleanup.
func startStack(t *testing.T) *stack {
	t.Helper()
	dsn := storetest.StartDSN(t)
	broker := mqtttest.Start(t)

	cfg := config.Config{
		DatabaseURL: dsn, MQTTURL: broker, HTTPAddr: "127.0.0.1:0",
		AllowedOrigins: []string{"http://localhost:3000"}, LogLevel: slog.LevelInfo, ReportInterval: 2 * time.Second,
	}
	setupCtx, cancelSetup := context.WithTimeout(context.Background(), readyDeadline)
	defer cancelSetup()
	a, err := app.NewApp(setupCtx, cfg, prometheus.NewRegistry())
	if err != nil {
		t.Fatalf("NewApp: %v", err)
	}

	appCtx, cancelApp := context.WithCancel(context.Background())
	appDone := make(chan error, 1)
	go func() { appDone <- a.Run(appCtx) }()

	devCtx, cancelDevices := context.WithCancel(context.Background())
	var devices sync.WaitGroup
	deviceErrs := make(chan error, fleetSize)

	wsCtx, cancelWS := context.WithCancel(context.Background())
	var conn *websocket.Conn
	var feed *wsFeed

	t.Cleanup(func() {
		cancelWS()
		if conn != nil {
			_ = conn.CloseNow()
		}
		if feed != nil {
			waitOrLog(t, "websocket reader", feed.done)
		}
		cancelDevices()
		devicesDone := make(chan struct{})
		go func() { devices.Wait(); close(devicesDone) }()
		waitOrLog(t, "emulated devices", devicesDone)
		close(deviceErrs)
		for err := range deviceErrs {
			if err != nil && !errors.Is(err, context.Canceled) {
				t.Errorf("device: %v", err)
			}
		}
		cancelApp()
		select {
		case err := <-appDone:
			if err != nil {
				t.Errorf("app.Run returned %v, want nil on clean shutdown", err)
			}
		case <-time.After(teardownBudget):
			t.Error("app.Run did not return within the teardown budget")
		}
	})

	base := "http://" + a.Addr()
	eventually(t, "readiness", func(ctx context.Context) error {
		var status map[string]string
		return getJSON(ctx, base+"/readyz", &status)
	})

	conn, _, err = websocket.Dial(wsCtx, "ws://"+a.Addr()+"/ws", nil) //nolint:bodyclose // the websocket library owns and closes the handshake response body
	if err != nil {
		t.Fatalf("dial /ws: %v", err)
	}
	conn.SetReadLimit(1 << 20)
	feed = startFeed(wsCtx, conn)

	faults := emulator.NewFaults()
	fleet := emulator.NewFleet(fleetSeed, fleetSize)
	for _, d := range fleet {
		devices.Add(1)
		go func() {
			defer devices.Done()
			deviceErrs <- emulator.RunDevice(devCtx, d, emulator.ClientConfig{BrokerURL: broker, Interval: 200 * time.Millisecond}, faults)
		}()
	}
	return &stack{base: base, broker: broker, dsn: dsn, faults: faults, fleet: fleet, feed: feed}
}

func waitOrLog(t *testing.T, what string, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(teardownBudget):
		t.Errorf("%s did not stop within %s", what, teardownBudget)
	}
}

func TestPipelineMQTTToTimescaleToWebSocket(t *testing.T) {
	s := startStack(t)
	ctx := context.Background()

	// 1. The first message is the snapshot.
	first := s.feed.waitFor(t, "first envelope", func(wireEnvelope) bool { return true })
	if first.Name != bus.EventStreamSnapshot || first.Seq != 1 {
		t.Fatalf("first envelope = %q seq %d, want %s seq 1", first.Name, first.Seq, bus.EventStreamSnapshot)
	}

	// 2. The REST API lists every emulated device as online.
	eventually(t, fmt.Sprintf("%d online devices", fleetSize), func(ctx context.Context) error {
		var views []device.View
		if err := getJSON(ctx, s.base+"/api/v1/devices?limit=200", &views); err != nil {
			return err
		}
		online := 0
		for _, v := range views {
			if v.Status == "online" {
				online++
			}
		}
		if len(views) != fleetSize || online != fleetSize {
			return fmt.Errorf("%d devices, %d online", len(views), online)
		}
		return nil
	})

	// 3. Telemetry arrives as batches with frames.
	s.feed.waitFor(t, "telemetry batch with frames", func(e wireEnvelope) bool {
		return e.Name == bus.EventTelemetryBatch && len(decode[bus.TelemetryBatch](t, e.Payload).Frames) > 0
	})

	// 4. It reaches Timescale.
	pool, err := pgxpool.New(ctx, s.dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	eventually(t, "rows in telemetry", func(ctx context.Context) error {
		var n int64
		if err := pool.QueryRow(ctx, "SELECT count(*) FROM telemetry").Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			return errors.New("telemetry is empty")
		}
		return nil
	})

	// 5. A fleet-wide outage drops connections without DISCONNECT: the broker fires every Will,
	// the app reports signal-loss, and the devices return once the outage ends.
	// Only the broker's Will can satisfy this: the registry's reporting-gap sweeper marks a device
	// offline after 3 x ReportInterval (6 s with the 2 s default), longer than this outage plus the
	// devices' reconnect spread. If ReportInterval or the outage length change so the sweeper could
	// win the race, this check would silently stop testing the MQTT Will path.
	s.faults.Outage(outageLength)
	lost := map[string]bool{}
	s.feed.waitFor(t, "device.offline with reason signal-loss", func(e wireEnvelope) bool {
		if e.Name != bus.EventDeviceOffline {
			return false
		}
		off := decode[device.OfflineEvent](t, e.Payload)
		if off.Reason != "signal-loss" {
			return false
		}
		lost[off.DeviceID] = true
		return true
	})
	s.feed.waitFor(t, "device.online after the outage", func(e wireEnvelope) bool {
		return e.Name == bus.EventDeviceOnline && lost[decode[device.OnlineEvent](t, e.Payload).DeviceID]
	})

	// 6. History for the device's primary metric is bucketed and internally consistent.
	dev := s.fleet[0]
	metric := primaryMetric(t, dev)
	to := time.Now()
	url := fmt.Sprintf("%s/api/v1/devices/%s/telemetry?metric=%s&from=%d&to=%d",
		s.base, dev.ID, metric, to.Add(-time.Hour).UnixMilli(), to.UnixMilli())
	var hist struct {
		DeviceID string            `json:"deviceId"`
		Metric   string            `json:"metric"`
		BucketMs int64             `json:"bucketMs"`
		Points   []telemetry.Point `json:"points"`
	}
	eventually(t, "history points", func(ctx context.Context) error {
		hist.Points = nil
		if err := getJSON(ctx, url, &hist); err != nil {
			return err
		}
		if len(hist.Points) == 0 {
			return errors.New("no points yet")
		}
		return nil
	})
	if hist.DeviceID != dev.ID || hist.Metric != metric || hist.BucketMs <= 0 {
		t.Fatalf("history header = %+v, want device %s metric %s and bucketMs > 0", hist, dev.ID, metric)
	}
	const eps = 1e-9
	for _, p := range hist.Points {
		if p.Value < p.Min-eps || p.Value > p.Max+eps || p.Min > p.Max {
			t.Errorf("point %+v violates min <= value <= max", p)
		}
	}

	// 7. Prometheus metrics expose the ingest counter.
	metricsCtx, cancelMetrics := context.WithTimeout(ctx, stepDeadline)
	defer cancelMetrics()
	req, err := http.NewRequestWithContext(metricsCtx, http.MethodGet, s.base+"/metrics", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /metrics: status %d", resp.StatusCode)
	}
	if got := sampleSum(string(body), "nexora_ingest_frames_total"); got <= 0 {
		t.Errorf("nexora_ingest_frames_total = %v, want > 0", got)
	}

	// The reader checked contiguity of every envelope it saw, so a lag drop surfaces here.
	if problems := s.feed.problemList(); len(problems) > 0 {
		t.Errorf("websocket stream problems: %s", strings.Join(problems, "; "))
	}
}

// sampleSum adds up every sample of the named counter in Prometheus text exposition output
// (the counter may carry labels), and returns 0 when it is absent.
func sampleSum(exposition, name string) float64 {
	var sum float64
	for _, line := range strings.Split(exposition, "\n") {
		rest, ok := strings.CutPrefix(line, name)
		if !ok || (rest != "" && rest[0] != ' ' && rest[0] != '{') {
			continue
		}
		fields := strings.Fields(line)
		if v, err := strconv.ParseFloat(fields[len(fields)-1], 64); err == nil {
			sum += v
		}
	}
	return sum
}
