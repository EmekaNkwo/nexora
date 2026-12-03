package app

import (
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/EmekaNkwo/nexora/backend/internal/config"
	"github.com/EmekaNkwo/nexora/backend/internal/mqtttest"
	"github.com/EmekaNkwo/nexora/backend/internal/store"
	"github.com/EmekaNkwo/nexora/backend/internal/store/storetest"
	"github.com/EmekaNkwo/nexora/backend/pkg/protocol"
)

func TestNewAppRejectsUnreachableDatabase(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cfg := config.Config{DatabaseURL: "postgres://u:p@127.0.0.1:1/none?connect_timeout=1", HTTPAddr: "127.0.0.1:0"} //nolint:gosec // G101: fake DSN for an unreachable database
	if _, err := NewApp(ctx, cfg, prometheus.NewRegistry()); err == nil {
		t.Fatal("NewApp succeeded against an unreachable database")
	}
}

func TestAppServesLoadedDevicesAndShutsDownCleanly(t *testing.T) {
	dsn := storetest.StartDSN(t)
	broker := mqtttest.Start(t)
	ctx := context.Background()

	// Persist a device before the app starts: it must survive the restart.
	seed, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Migrate(ctx, seed); err != nil {
		t.Fatal(err)
	}
	err = store.NewDeviceRepo(seed).Upsert(ctx, store.Device{
		ID: "LAG-1003", Name: "Cold room", Type: "temperature", Model: "T1", Firmware: "1.0",
		Location: protocol.Location{Site: "Lagos", City: "Lagos", Region: "NG"}, Status: "offline",
	})
	seed.Close()
	if err != nil {
		t.Fatal(err)
	}

	cfg := config.Config{
		DatabaseURL: dsn, MQTTURL: broker, HTTPAddr: "127.0.0.1:0",
		AllowedOrigins: []string{"http://localhost:3000"}, LogLevel: slog.LevelInfo, ReportInterval: 2 * time.Second,
	}
	app, err := NewApp(ctx, cfg, prometheus.NewRegistry())
	if err != nil {
		t.Fatalf("NewApp: %v", err)
	}
	if err := app.Ready(ctx); err == nil {
		t.Fatal("Ready before Run reported nil; the MQTT subscription cannot be active yet")
	}
	runCtx, cancel := context.WithCancel(ctx)
	runErr := make(chan error, 1)
	runDone := make(chan struct{})
	go func() { defer close(runDone); runErr <- app.Run(runCtx) }()
	t.Cleanup(func() { // bounded teardown even when an assertion fails early
		cancel()
		select {
		case <-runDone:
		case <-time.After(shutdownTimeout):
		}
	})

	base := "http://" + app.Addr()
	waitStatus(t, base+"/readyz", http.StatusOK, 60*time.Second)

	resp, err := http.Get(base + "/api/v1/devices/LAG-1003")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var env struct {
		Data struct{ ID string } `json:"data"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&env) != nil || env.Data.ID != "LAG-1003" {
		t.Fatalf("device not served after restart: status %d, body id %q", resp.StatusCode, env.Data.ID)
	}
	waitStatus(t, base+"/metrics", http.StatusOK, time.Second)

	cancel()
	select {
	case err := <-runErr:
		if err != nil {
			t.Fatalf("Run returned %v, want nil on clean shutdown", err)
		}
	case <-time.After(shutdownTimeout):
		t.Fatal("Run did not return within 15s of cancellation")
	}
}

func TestStageDeadlinesGiveEachStageItsOwnSlice(t *testing.T) {
	parent, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	parentDeadline, _ := parent.Deadline()
	httpCtx, cancelHTTP := stageContext(parent, httpStageReserve)
	defer cancelHTTP()
	mqttCtx, cancelMQTT := stageContext(parent, mqttStageReserve)
	defer cancelMQTT()
	httpDeadline, ok1 := httpCtx.Deadline()
	mqttDeadline, ok2 := mqttCtx.Deadline()
	if !ok1 || !ok2 {
		t.Fatal("stage contexts need deadlines")
	}
	if !httpDeadline.Before(mqttDeadline) || !mqttDeadline.Before(parentDeadline) {
		t.Fatalf("want http < mqtt < overall deadline, got %s, %s, %s", httpDeadline, mqttDeadline, parentDeadline)
	}
	if got := mqttDeadline.Sub(httpDeadline); got != mqttDisconnectBudget {
		t.Fatalf("mqtt slice = %s, want %s", got, mqttDisconnectBudget)
	}
	if got := parentDeadline.Sub(mqttDeadline); got != registryWaitBudget+batcherFlushBudget {
		t.Fatalf("later stages reserve = %s, want %s", got, registryWaitBudget+batcherFlushBudget)
	}
	if httpSlice := time.Until(httpDeadline); httpSlice < time.Second {
		t.Fatalf("http slice too small: %s", httpSlice)
	}
}

// A SIGTERM while the broker connection is still being established must not wait out the connect timeout.
func TestRunHonoursCancelWhileConnectingToBroker(t *testing.T) {
	dsn := storetest.StartDSN(t)
	blackhole, err := net.Listen("tcp", "127.0.0.1:0") // accepts TCP, never speaks MQTT
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = blackhole.Close() }()
	go func() {
		var conns []net.Conn
		defer func() {
			for _, c := range conns {
				_ = c.Close()
			}
		}()
		for {
			c, err := blackhole.Accept()
			if err != nil {
				return
			}
			conns = append(conns, c)
		}
	}()
	cfg := config.Config{
		DatabaseURL: dsn, MQTTURL: "mqtt://" + blackhole.Addr().String(), HTTPAddr: "127.0.0.1:0",
		AllowedOrigins: []string{"http://localhost:3000"}, LogLevel: slog.LevelInfo, ReportInterval: 2 * time.Second,
	}
	app, err := NewApp(context.Background(), cfg, prometheus.NewRegistry())
	if err != nil {
		t.Fatalf("NewApp: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	runErr := make(chan error, 1)
	go func() { runErr <- app.Run(ctx) }()
	time.Sleep(300 * time.Millisecond)
	cancel()
	select {
	case err := <-runErr:
		if err != nil {
			t.Fatalf("Run returned %v, want nil after cancellation while connecting", err)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("Run ignored cancellation while connecting to the broker")
	}
}

// waitStatus polls url until it answers want or the timeout passes.
func waitStatus(t *testing.T, url string, want int, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	last := 0
	for time.Now().Before(deadline) {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, url, nil)
		if err != nil {
			t.Fatalf("build request for %s: %v", url, err)
		}
		if resp, err := http.DefaultClient.Do(req); err == nil {
			last = resp.StatusCode
			_ = resp.Body.Close()
			if last == want {
				return
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("GET %s: want %d within %s, last status %d", url, want, timeout, last)
}

// A connection that is dialled but never sends a request (browser preconnect, TCP probe) must not
// make a routine shutdown fail or burn the http stage's slice.
func TestRunShutsDownCleanlyWithSilentClientConnection(t *testing.T) {
	dsn := storetest.StartDSN(t)
	broker := mqtttest.Start(t)
	cfg := config.Config{
		DatabaseURL: dsn, MQTTURL: broker, HTTPAddr: "127.0.0.1:0",
		AllowedOrigins: []string{"http://localhost:3000"}, LogLevel: slog.LevelInfo, ReportInterval: 2 * time.Second,
	}
	a, err := NewApp(context.Background(), cfg, prometheus.NewRegistry())
	if err != nil {
		t.Fatalf("NewApp: %v", err)
	}
	runCtx, cancel := context.WithCancel(context.Background())
	runErr := make(chan error, 1)
	go func() { runErr <- a.Run(runCtx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-runErr:
			if err != nil {
				t.Errorf("Run returned %v, want nil on cleanup shutdown", err)
			}
		case <-time.After(shutdownTimeout):
		}
	})
	waitStatus(t, "http://"+a.Addr()+"/readyz", http.StatusOK, 60*time.Second)

	silent, err := net.Dial("tcp", a.Addr())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = silent.Close() }()
	time.Sleep(200 * time.Millisecond) // let the server accept it

	start := time.Now()
	cancel()
	select {
	case err := <-runErr:
		if err != nil {
			t.Fatalf("Run returned %v, want nil with only a silent connection open", err)
		}
		if took := time.Since(start); took > 3*time.Second {
			t.Fatalf("shutdown took %s with a silent connection, want < 3s", took)
		}
	case <-time.After(shutdownTimeout):
		t.Fatal("Run did not return within 15s of cancellation")
	}
}
