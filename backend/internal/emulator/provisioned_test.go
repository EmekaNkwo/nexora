package emulator

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"sync"
	"testing"
	"time"
)

func siteByID(t *testing.T, id string) Site {
	t.Helper()
	s, ok := SiteByID(id)
	if !ok {
		t.Fatalf("site %q not found", id)
	}
	return s
}

func TestNewProvisionedDeviceDeterministic(t *testing.T) {
	site := siteByID(t, "site-lagos-cold")
	a, err := NewProvisionedDevice(7, "LAG-9001", "temperature-sensor", "NX-T100", "v1.0.0", site)
	if err != nil {
		t.Fatal(err)
	}
	b, err := NewProvisionedDevice(7, "LAG-9001", "temperature-sensor", "NX-T100", "v1.0.0", site)
	if err != nil {
		t.Fatal(err)
	}
	ts := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	if ra, rb := a.Step(ts, 2, nil), b.Step(ts, 2, nil); !reflect.DeepEqual(ra, rb) {
		t.Fatalf("same (seed,id) diverged: %v vs %v", ra, rb)
	}
	c, err := NewProvisionedDevice(7, "LAG-9002", "temperature-sensor", "NX-T100", "v1.0.0", site)
	if err != nil {
		t.Fatal(err)
	}
	if reflect.DeepEqual(a.Step(ts, 2, nil), c.Step(ts, 2, nil)) {
		t.Fatal("different ids produced identical readings")
	}
}

func TestNewProvisionedDeviceShape(t *testing.T) {
	site := siteByID(t, "site-munich-factory")
	d, err := NewProvisionedDevice(1, "MUC-5000", "industrial-gateway", "NX-GW900", "v9", site)
	if err != nil {
		t.Fatal(err)
	}
	if d.ID != "MUC-5000" || d.Type != "industrial-gateway" || d.Model != "NX-GW900" || d.Firmware != "v9" {
		t.Fatalf("identity wrong: %+v", d)
	}
	if d.Faulty {
		t.Fatal("provisioned device must not be faulty")
	}
	if d.Lat != site.Lat || d.Lng != site.Lng || d.Site.ID != site.ID {
		t.Fatalf("not at site centre: %v,%v", d.Lat, d.Lng)
	}
	if len(d.Metrics) == 0 || len(d.State) != len(d.Metrics) {
		t.Fatalf("profile not built: %v", d.Metrics)
	}
}

func TestNewProvisionedDeviceRejectsUnknown(t *testing.T) {
	site := siteByID(t, "site-lagos-cold")
	if _, err := NewProvisionedDevice(1, "X-1", "toaster", "m", "v", site); err == nil {
		t.Fatal("unknown type accepted")
	}
	if _, err := NewProvisionedDevice(1, "X-1", "temperature-sensor", "nope", "v", site); err == nil {
		t.Fatal("unknown model accepted")
	}
}

func TestNewFleetUnchangedByProvisioning(t *testing.T) {
	before := NewFleet(24301, 3)[2]
	site := siteByID(t, "site-lagos-cold")
	if _, err := NewProvisionedDevice(24301, "LAG-1002", "temperature-sensor", "NX-T100", "v", site); err != nil {
		t.Fatal(err)
	}
	after := NewFleet(24301, 3)[2]
	if before.ID != after.ID || before.Type != after.Type || before.Lat != after.Lat {
		t.Fatal("fleet changed")
	}
}

// newTestRunner returns a Runner whose devices block until ctx ends.
func newTestRunner(t *testing.T) (*Runner, *sync.WaitGroup, context.CancelFunc) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	rn := NewRunner(ctx, &wg, ClientConfig{}, NewFaults(), 5)
	rn.run = func(ctx context.Context, _ *Device, _ ClientConfig, _ *Faults) error {
		<-ctx.Done()
		return nil
	}
	t.Cleanup(func() { cancel(); wg.Wait() })
	return rn, &wg, cancel
}

func TestRunnerDetectsDuplicates(t *testing.T) {
	rn, _, _ := newTestRunner(t)
	site := siteByID(t, "site-lagos-cold")
	d, _ := NewProvisionedDevice(1, "LAG-7000", "temperature-sensor", "NX-T100", "v", site)
	if err := rn.Start(d); err != nil {
		t.Fatal(err)
	}
	if !rn.Running("LAG-7000") {
		t.Fatal("not running")
	}
	if err := rn.Start(d); !errors.Is(err, ErrAlreadyRunning) {
		t.Fatalf("got %v, want ErrAlreadyRunning", err)
	}
}

func TestRunnerStartAfterCancel(t *testing.T) {
	rn, _, cancel := newTestRunner(t)
	cancel()
	site := siteByID(t, "site-lagos-cold")
	d, _ := NewProvisionedDevice(1, "LAG-7001", "temperature-sensor", "NX-T100", "v", site)
	if err := rn.Start(d); err == nil {
		t.Fatal("start after shutdown must fail")
	}
}

func TestRunnerFreesIDWhenDeviceStops(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var wg sync.WaitGroup
	rn := NewRunner(ctx, &wg, ClientConfig{}, NewFaults(), 5)
	rn.run = func(context.Context, *Device, ClientConfig, *Faults) error { return nil }
	d, _ := NewProvisionedDevice(1, "LAG-7002", "temperature-sensor", "NX-T100", "v", siteByID(t, "site-lagos-cold"))
	if err := rn.Start(d); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	if rn.Running("LAG-7002") {
		t.Fatal("id still held after device stopped")
	}
}

const validPower = `{"id":"LAG-8000","type":"temperature-sensor","model":"NX-T100","firmwareVersion":"v1","siteId":"site-lagos-cold"}`

func TestPowerOnHandler(t *testing.T) {
	rn, _, _ := newTestRunner(t)
	h := ControlHandlerWithRunner(NewFaults(), []string{testOrigin}, rn)

	rec := doPost(h, "/devices", validPower)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	if got := rec.Body.String(); got != `{"id":"LAG-8000"}`+"\n" && got != `{"id":"LAG-8000"}` {
		t.Fatalf("body %q", got)
	}
	if rec2 := doPost(h, "/devices", validPower); rec2.Code != http.StatusConflict {
		t.Fatalf("duplicate: %d", rec2.Code)
	}
	if !rn.Running("LAG-8000") {
		t.Fatal("device not started")
	}
}

func TestPowerOnHandlerValidation(t *testing.T) {
	rn, _, _ := newTestRunner(t)
	h := ControlHandlerWithRunner(NewFaults(), []string{testOrigin}, rn)
	cases := map[string]string{
		"bad id":        `{"id":"bad id","type":"temperature-sensor","model":"NX-T100","firmwareVersion":"v1","siteId":"site-lagos-cold"}`,
		"unknown type":  `{"id":"A-1","type":"toaster","model":"NX-T100","firmwareVersion":"v1","siteId":"site-lagos-cold"}`,
		"unknown model": `{"id":"A-1","type":"temperature-sensor","model":"zzz","firmwareVersion":"v1","siteId":"site-lagos-cold"}`,
		"unknown site":  `{"id":"A-1","type":"temperature-sensor","model":"NX-T100","firmwareVersion":"v1","siteId":"nowhere"}`,
		"no firmware":   `{"id":"A-1","type":"temperature-sensor","model":"NX-T100","firmwareVersion":"","siteId":"site-lagos-cold"}`,
		"long firmware": `{"id":"A-1","type":"temperature-sensor","model":"NX-T100","firmwareVersion":"xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx","siteId":"site-lagos-cold"}`,
		"unknown field": `{"id":"A-1","type":"temperature-sensor","model":"NX-T100","firmwareVersion":"v1","siteId":"site-lagos-cold","x":1}`,
		"malformed":     `{`,
	}
	for name, body := range cases {
		if rec := doPost(h, "/devices", body); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", name, rec.Code)
		}
	}
}

func TestPowerOnHandlerControlBehaviour(t *testing.T) {
	rn, _, _ := newTestRunner(t)
	h := ControlHandlerWithRunner(NewFaults(), []string{testOrigin}, rn)

	rec := doRequest(h, http.MethodPost, "/devices", validPower, map[string]string{"Content-Type": "text/plain"})
	if rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("non-JSON: %d", rec.Code)
	}
	rec = doRequest(h, http.MethodOptions, "/devices", "", map[string]string{
		"Origin": testOrigin, "Access-Control-Request-Method": "POST",
	})
	if rec.Code != http.StatusNoContent || rec.Header().Get("Access-Control-Allow-Origin") != testOrigin {
		t.Fatalf("preflight: %d %v", rec.Code, rec.Header())
	}
	rec = doRequest(h, http.MethodPost, "/devices", validPower, map[string]string{
		"Content-Type": "application/json", "Origin": testOrigin,
	})
	if rec.Header().Get("Access-Control-Allow-Origin") != testOrigin {
		t.Fatal("CORS header missing on POST")
	}
}

func TestControlHandlerWithoutRunnerHasNoDevicesRoute(t *testing.T) {
	if rec := doPost(newHandler(NewFaults()), "/devices", validPower); rec.Code == http.StatusCreated {
		t.Fatal("route must not exist without a runner")
	}
}

func TestRunnerReservedFleetIDsRejectProvisioning(t *testing.T) {
	rn, _, _ := newTestRunner(t)
	rn.Reserve("LAG-1000")
	h := ControlHandlerWithRunner(NewFaults(), []string{testOrigin}, rn)
	body := `{"id":"LAG-1000","type":"temperature-sensor","model":"NX-T100","firmwareVersion":"v1","siteId":"site-lagos-cold"}`
	if rec := doPost(h, "/devices", body); rec.Code != http.StatusConflict {
		t.Fatalf("status %d, want 409 for reserved fleet id", rec.Code)
	}
	d, _ := NewProvisionedDevice(1, "LAG-1000", "temperature-sensor", "NX-T100", "v", siteByID(t, "site-lagos-cold"))
	if err := rn.Start(d); err != nil {
		t.Fatalf("fleet start of a reserved id must succeed: %v", err)
	}
}

func TestPowerOnTrimsFirmware(t *testing.T) {
	rn, _, _ := newTestRunner(t)
	gotCh := make(chan string, 1)
	rn.run = func(ctx context.Context, d *Device, _ ClientConfig, _ *Faults) error {
		gotCh <- d.Firmware
		<-ctx.Done()
		return nil
	}
	err := rn.PowerOn(PowerOnRequest{ID: "LAG-8100", Type: "temperature-sensor", Model: "NX-T100", Firmware: "  v1.2 ", SiteID: "site-lagos-cold"})
	if err != nil {
		t.Fatal(err)
	}
	var got string
	select {
	case got = <-gotCh:
	case <-time.After(2 * time.Second):
		t.Fatal("device never started")
	}
	if got != "v1.2" {
		t.Fatalf("firmware %q", got)
	}
	if err := rn.PowerOn(PowerOnRequest{ID: "LAG-8101", Type: "temperature-sensor", Model: "NX-T100", Firmware: "   ", SiteID: "site-lagos-cold"}); err == nil {
		t.Fatal("blank firmware accepted")
	}
}

func TestProvisionedMobileDeviceStartsAtSiteCentre(t *testing.T) {
	site := siteByID(t, "site-ikeja-fleet")
	d, err := NewProvisionedDevice(9, "IKJ-8200", "vehicle-tracker", "NX-VT7", "v1", site)
	if err != nil {
		t.Fatal(err)
	}
	if d.Lat != site.Lat || d.Lng != site.Lng {
		t.Fatalf("drifted to %v,%v", d.Lat, d.Lng)
	}
	d.Step(time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC), 2, nil)
	if d.Lat == site.Lat && d.Lng == site.Lng {
		t.Fatal("mobile device never moves after start")
	}
}
