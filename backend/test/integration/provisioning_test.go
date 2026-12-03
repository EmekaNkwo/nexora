package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/EmekaNkwo/nexora/backend/internal/bus"
	"github.com/EmekaNkwo/nexora/backend/internal/device"
	"github.com/EmekaNkwo/nexora/backend/internal/emulator"
)

const (
	provisionedID   = "PRV-900001"
	provisionedName = "Provisioned Cold Chain"
)

// postJSON sends body as JSON and returns the status code and response body.
func postJSON(ctx context.Context, t *testing.T, url string, body any) (int, []byte) {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST %s: %v", url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	out, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("POST %s: read body: %v", url, err)
	}
	return resp.StatusCode, out
}

func TestProvisionRegisterThenPowerOn(t *testing.T) {
	s := startStack(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*stepDeadline)
	defer cancel()
	site := emulator.Sites[0]

	// 1. Registering a new id creates it, offline, with origin api.
	register := map[string]any{
		"id": provisionedID, "name": provisionedName, "type": "temperature-sensor",
		"model": "NX-T100", "firmwareVersion": "v2.4.0",
		"location": map[string]any{"lat": site.Lat, "lng": site.Lng, "site": site.Name, "city": site.City, "region": site.Region},
	}
	if status, body := postJSON(ctx, t, s.base+"/api/v1/devices", register); status != http.StatusCreated {
		t.Fatalf("POST /api/v1/devices = %d, want 201: %s", status, body)
	}
	s.feed.waitFor(t, "device.provisioned for "+provisionedID, func(e wireEnvelope) bool {
		return e.Name == bus.EventProvisioned && decode[device.ProvisionedEvent](t, e.Payload).Device.ID == provisionedID
	})

	// 2. Registering the same id again conflicts.
	if status, body := postJSON(ctx, t, s.base+"/api/v1/devices", register); status != http.StatusConflict {
		t.Fatalf("second POST = %d, want 409: %s", status, body)
	}

	// 3. Powering it on through the emulator's control endpoint brings it online.
	runCtx, cancelRun := context.WithCancel(context.Background())
	var running sync.WaitGroup
	runner := emulator.NewRunner(runCtx, &running, emulator.ClientConfig{BrokerURL: s.broker, Interval: 200 * time.Millisecond}, s.faults, fleetSeed)
	srv := httptest.NewServer(emulator.ControlHandlerWithRunner(s.faults, nil, runner))
	t.Cleanup(func() {
		srv.Close()
		cancelRun()
		done := make(chan struct{})
		go func() { running.Wait(); close(done) }()
		waitOrLog(t, "provisioned device", done)
	})
	powerOn := map[string]any{
		"id": provisionedID, "type": "temperature-sensor", "model": "NX-T100",
		"firmwareVersion": "v2.4.0", "siteId": site.ID,
	}
	if status, body := postJSON(ctx, t, srv.URL+"/devices", powerOn); status != http.StatusCreated {
		t.Fatalf("emulator POST /devices = %d, want 201: %s", status, body)
	}
	s.feed.waitFor(t, "device.online for "+provisionedID, func(e wireEnvelope) bool {
		return e.Name == bus.EventDeviceOnline && decode[device.OnlineEvent](t, e.Payload).DeviceID == provisionedID
	})
	if status, _ := postJSON(ctx, t, srv.URL+"/devices", powerOn); status != http.StatusConflict {
		t.Errorf("second emulator POST /devices = %d, want 409", status)
	}

	// 4. The origin filter lists it with the registered name, online, and the fleet is excluded.
	eventually(t, "api-origin listing", func(ctx context.Context) error {
		var views []device.View
		if err := getJSON(ctx, s.base+"/api/v1/devices?origin=api&limit=200", &views); err != nil {
			return err
		}
		if len(views) != 1 || views[0].ID != provisionedID {
			return fmt.Errorf("origin=api lists %d devices, want only %s", len(views), provisionedID)
		}
		if v := views[0]; v.Name != provisionedName || v.Origin != "api" || v.Status != "online" {
			return fmt.Errorf("device = name %q origin %q status %q", v.Name, v.Origin, v.Status)
		}
		return nil
	})
}
