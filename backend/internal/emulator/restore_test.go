package emulator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/EmekaNkwo/nexora/backend/internal/device"
	"github.com/EmekaNkwo/nexora/backend/internal/httpapi"
	"github.com/EmekaNkwo/nexora/backend/pkg/protocol"
)

func restoreDevice(id, site string) map[string]any {
	return map[string]any{
		"id": id, "name": id, "type": "temperature-sensor", "model": "NX-T100", "firmwareVersion": "v1",
		"origin": "api", "status": "offline",
		"location": map[string]any{"lat": 1, "lng": 2, "site": site, "city": "Lagos", "region": "West Africa"},
	}
}

func page(devs []map[string]any, next any) string {
	b, _ := json.Marshal(map[string]any{"data": devs, "error": nil, "meta": map[string]any{"total": len(devs), "nextCursor": next}})
	return string(b)
}

// restoreRunner returns a Runner recording started ids; devices block until cleanup.
func restoreRunner(t *testing.T) (*Runner, func() []string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	rn := NewRunner(ctx, &wg, ClientConfig{}, NewFaults(), 3)
	var mu sync.Mutex
	var ids []string
	rn.run = func(ctx context.Context, d *Device, _ ClientConfig, _ *Faults) error {
		mu.Lock()
		ids = append(ids, d.ID)
		mu.Unlock()
		<-ctx.Done()
		return nil
	}
	t.Cleanup(func() { cancel(); wg.Wait() })
	return rn, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), ids...)
	}
}

// waitStarted polls until want devices have been recorded or the deadline hits.
func waitStarted(t *testing.T, started func() []string, want int) []string {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for len(started()) < want && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	return started()
}

func fastCfg(url string) RestoreConfig {
	return RestoreConfig{BackendURL: url, MinBackoff: time.Millisecond, MaxBackoff: 4 * time.Millisecond}
}

const siteName = "Lagos Cold Storage"

func TestRestorePagesThroughCursor(t *testing.T) {
	var queries []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		queries = append(queries, r.URL.RawQuery)
		if r.URL.Path != "/api/v1/devices" {
			t.Errorf("path %s", r.URL.Path)
		}
		if r.URL.Query().Get("cursor") == "" {
			_, _ = fmt.Fprint(w, page([]map[string]any{restoreDevice("A-1", siteName)}, "c2"))
			return
		}
		_, _ = fmt.Fprint(w, page([]map[string]any{restoreDevice("A-2", siteName)}, nil))
	}))
	defer srv.Close()
	rn, started := restoreRunner(t)

	if err := Restore(context.Background(), rn, fastCfg(srv.URL)); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(waitStarted(t, started, 2), ","); got != "A-1,A-2" {
		t.Fatalf("started %q", got)
	}
	if len(queries) != 2 || !strings.Contains(queries[0], "origin=api") || !strings.Contains(queries[0], "limit=200") ||
		!strings.Contains(queries[1], "cursor=c2") {
		t.Fatalf("queries %v", queries)
	}
}

func TestRestoreSkipsUnknownSiteAndRunning(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, page([]map[string]any{
			restoreDevice("A-1", "Atlantis"),
			restoreDevice("A-2", siteName),
			restoreDevice("A-3", siteName),
			restoreDevice("bad id!", siteName),
		}, nil))
	}))
	defer srv.Close()
	rn, started := restoreRunner(t)
	pre, err := NewProvisionedDevice(3, "A-2", "temperature-sensor", "NX-T100", "v", Sites[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := rn.Start(pre); err != nil {
		t.Fatal(err)
	}

	if err := Restore(context.Background(), rn, fastCfg(srv.URL)); err != nil {
		t.Fatal(err)
	}
	// A-2 was started by the test (also recorded); restore must add only A-3.
	if got := strings.Join(waitStarted(t, started, 2), ","); got != "A-2,A-3" {
		t.Fatalf("started %q", got)
	}
}

func TestRestoreRetriesOn5xxAndNetworkError(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		switch calls.Add(1) {
		case 1:
			w.WriteHeader(http.StatusServiceUnavailable)
		case 2:
			hj, _ := w.(http.Hijacker)
			conn, _, _ := hj.Hijack()
			_ = conn.Close() // network error
		default:
			_, _ = fmt.Fprint(w, page([]map[string]any{restoreDevice("A-1", siteName)}, nil))
		}
	}))
	defer srv.Close()
	rn, started := restoreRunner(t)
	if err := Restore(context.Background(), rn, fastCfg(srv.URL)); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 3 || len(waitStarted(t, started, 1)) != 1 {
		t.Fatalf("calls=%d started=%v", calls.Load(), started())
	}
}

func TestRestoreStopsWhenContextEnds(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer srv.Close()
	rn, _ := restoreRunner(t)
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	if err := Restore(ctx, rn, fastCfg(srv.URL)); err == nil {
		t.Fatal("want ctx error")
	}
}

func TestRestoreClientErrorDoesNotRetryForever(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer srv.Close()
	rn, _ := restoreRunner(t)
	if err := Restore(context.Background(), rn, fastCfg(srv.URL)); err == nil {
		t.Fatal("4xx must be a permanent error")
	}
	if calls.Load() != 1 {
		t.Fatalf("calls=%d", calls.Load())
	}
}

func TestRestoreRejectsOversizedAndMalformed(t *testing.T) {
	for name, body := range map[string]string{
		"oversized": `{"data":[],"meta":{"nextCursor":null},"pad":"` + strings.Repeat("x", maxRestoreBody+10) + `"}`,
		"malformed": `not json`,
		"error env": `{"data":null,"error":{"code":"x","message":"boom"},"meta":{}}`,
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = fmt.Fprint(w, body) }))
			defer srv.Close()
			rn, started := restoreRunner(t)
			if err := Restore(context.Background(), rn, fastCfg(srv.URL)); err == nil {
				t.Fatal("want error")
			}
			if len(started()) != 0 {
				t.Fatal("started devices from bad response")
			}
		})
	}
}

func TestRestoreNeverDisplacesFleetDevice(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, page([]map[string]any{restoreDevice("LAG-1000", siteName), restoreDevice("A-2", siteName)}, nil))
	}))
	defer srv.Close()
	rn, started := restoreRunner(t)
	rn.Reserve("LAG-1000") // fleet id, fleet has not started it yet

	if err := Restore(context.Background(), rn, fastCfg(srv.URL)); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(waitStarted(t, started, 1), ","); got != "A-2" {
		t.Fatalf("started %q, want only A-2", got)
	}
	fleetDev := NewFleet(1, 1)[0]
	fleetDev.ID = "LAG-1000"
	if err := rn.Start(fleetDev); err != nil {
		t.Fatalf("fleet device must still start: %v", err)
	}
}

func TestRestoreAgainstRealRouter(t *testing.T) {
	views := make([]device.View, 0, 3)
	for _, id := range []string{"A-1", "A-2", "A-3"} {
		views = append(views, device.View{ID: id, Name: id, Type: "temperature-sensor", Model: "NX-T100", Firmware: "v1",
			Location: protocol.Location{Site: siteName, City: "Lagos", Region: "West Africa"}, Status: "offline", Origin: "api", Latest: map[string]float64{}})
	}
	views = append(views, device.View{ID: "SELF-1", Name: "s", Type: "temperature-sensor", Model: "NX-T100", Firmware: "v1",
		Location: protocol.Location{Site: siteName}, Origin: "self", Latest: map[string]float64{}})
	srv := httptest.NewServer(httpapi.NewRouter(httpapi.Deps{Devices: stubDevices{views}}))
	defer srv.Close()
	rn, started := restoreRunner(t)

	if err := Restore(context.Background(), rn, fastCfg(srv.URL+"/")); err != nil {
		t.Fatal(err)
	}
	got := waitStarted(t, started, 3)
	slices.Sort(got)
	if strings.Join(got, ",") != "A-1,A-2,A-3" {
		t.Fatalf("started %v", got)
	}
}

type stubDevices struct{ views []device.View }

func (s stubDevices) List() []device.View { return slices.Clone(s.views) }
func (s stubDevices) Get(id string) (device.View, bool) {
	for _, v := range s.views {
		if v.ID == id {
			return v, true
		}
	}
	return device.View{}, false
}
func (s stubDevices) Register(context.Context, device.Registration) (device.View, error) {
	return device.View{}, errors.New("not supported")
}

func TestRestoreRepeatedCursorFails(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, page(nil, "same"))
	}))
	defer srv.Close()
	rn, _ := restoreRunner(t)
	if err := Restore(context.Background(), rn, fastCfg(srv.URL)); err == nil {
		t.Fatal("want error for non-advancing cursor")
	}
}
