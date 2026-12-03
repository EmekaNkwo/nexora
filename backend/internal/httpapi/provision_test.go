package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/EmekaNkwo/nexora/backend/internal/device"
	"github.com/EmekaNkwo/nexora/backend/internal/store"
	"github.com/EmekaNkwo/nexora/backend/pkg/protocol"
)

type pubRecorder struct {
	mu     sync.Mutex
	events []string
}

func (p *pubRecorder) Publish(name string, _ any) {
	p.mu.Lock()
	p.events = append(p.events, name)
	p.mu.Unlock()
}

// memWriter is an in-memory device store whose Insert rejects duplicates like the real one.
type memWriter struct {
	mu   sync.Mutex
	rows map[string]store.Device
}

func (w *memWriter) UpdateStatus(context.Context, string, string, time.Time) error { return nil }
func (w *memWriter) Upsert(context.Context, store.Device) error                    { return nil }
func (w *memWriter) Insert(_ context.Context, d store.Device) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if _, ok := w.rows[d.ID]; ok {
		return store.ErrDeviceExists
	}
	w.rows[d.ID] = d
	return nil
}

func provisionRouter(t *testing.T) (http.Handler, *device.Registry, *pubRecorder, *memWriter) {
	t.Helper()
	pub := &pubRecorder{}
	w := &memWriter{rows: map[string]store.Device{}}
	reg := device.NewRegistry(pub, w, func() time.Time { return fixedNow })
	h, _ := newTestRouter(t, func(d *Deps) { d.Devices = reg })
	return h, reg, pub, w
}

const validBody = `{"id":"API-1","name":"Front Door","type":"motion-sensor","model":"NX-M1","firmwareVersion":"1.0.0",
"location":{"lat":6.5,"lng":3.4,"site":"Lagos Cold Storage","city":"Lagos","region":"West Africa"}}`

func post(t *testing.T, h http.Handler, body, contentType string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/devices", strings.NewReader(body))
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var env map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("body not JSON: %v: %s", err, rec.Body.String())
	}
	for _, k := range []string{"data", "error", "meta"} {
		if _, ok := env[k]; !ok {
			t.Fatalf("envelope missing %q: %s", k, rec.Body.String())
		}
	}
	return rec, env
}

func errField(env map[string]any, key string) string {
	e, _ := env["error"].(map[string]any)
	s, _ := e[key].(string)
	return s
}

func TestPostDeviceCreated(t *testing.T) {
	h, reg, pub, w := provisionRouter(t)
	rec, env := post(t, h, validBody, "application/json")
	if rec.Code != http.StatusCreated {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	if env["error"] != nil {
		t.Fatalf("error %v", env["error"])
	}
	data, _ := env["data"].(map[string]any)
	if data["id"] != "API-1" || data["name"] != "Front Door" || data["origin"] != "api" || data["status"] != "offline" || data["firmwareVersion"] != "1.0.0" {
		t.Fatalf("data %v", data)
	}
	if _, ok := data["latest"].(map[string]any); !ok {
		t.Fatalf("latest missing: %v", data)
	}
	if loc, _ := data["location"].(map[string]any); loc["site"] != "Lagos Cold Storage" {
		t.Fatalf("location %v", data["location"])
	}
	if _, ok := reg.Get("API-1"); !ok {
		t.Fatal("not in registry")
	}
	if row := w.rows["API-1"]; row.Origin != store.OriginAPI {
		t.Fatalf("stored %+v", row)
	}
	if len(pub.events) != 1 || pub.events[0] != "device.provisioned" {
		t.Fatalf("events %v", pub.events)
	}
	// Same shape as GET /devices/{id}.
	get, genv := do(t, h, http.MethodGet, "/api/v1/devices/API-1", nil)
	if get.Code != http.StatusOK {
		t.Fatalf("get %d", get.Code)
	}
	var got map[string]any
	if err := json.Unmarshal(genv.Data, &got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(data, got) {
		t.Fatalf("shape differs: post %v get %v", data, got)
	}
}

func TestPostDeviceTrimsName(t *testing.T) {
	h, _, _, _ := provisionRouter(t)
	body := strings.Replace(validBody, `"Front Door"`, `"  Front Door  "`, 1)
	rec, env := post(t, h, body, "application/json; charset=utf-8")
	if rec.Code != http.StatusCreated {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	if data, _ := env["data"].(map[string]any); data["name"] != "Front Door" {
		t.Fatalf("name %v", data["name"])
	}
}

func TestPostDeviceDuplicate(t *testing.T) {
	h, _, pub, _ := provisionRouter(t)
	post(t, h, validBody, "application/json")
	rec, env := post(t, h, validBody, "application/json")
	if rec.Code != http.StatusConflict || errField(env, "code") != "device_exists" || errField(env, "message") != "Device API-1 already exists" || errField(env, "field") != "id" {
		t.Fatalf("status %d env %v", rec.Code, env)
	}
	if len(pub.events) != 1 {
		t.Fatalf("events %v", pub.events)
	}
}

func TestPostDeviceValidation(t *testing.T) {
	long := func(n int) string { return strings.Repeat("x", n) }
	mutate := func(from, to string) string { return strings.Replace(validBody, from, to, 1) }
	cases := []struct {
		name, body, field string
	}{
		{"bad id", mutate(`"API-1"`, `"bad id"`), "id"},
		{"empty id", mutate(`"API-1"`, `""`), "id"},
		{"empty name", mutate(`"Front Door"`, `"   "`), "name"},
		{"long name", mutate(`"Front Door"`, `"`+long(129)+`"`), "name"},
		{"long name in runes", mutate(`"Front Door"`, `"`+strings.Repeat("é", 129)+`"`), "name"},
		{"unknown type", mutate(`"motion-sensor"`, `"toaster"`), "type"},
		{"empty model", mutate(`"NX-M1"`, `""`), "model"},
		{"long model", mutate(`"NX-M1"`, `"`+long(65)+`"`), "model"},
		{"empty firmware", mutate(`"1.0.0"`, `""`), "firmwareVersion"},
		{"long firmware", mutate(`"1.0.0"`, `"`+long(65)+`"`), "firmwareVersion"},
		{"empty site", mutate(`"Lagos Cold Storage"`, `""`), "location.site"},
		{"long site", mutate(`"Lagos Cold Storage"`, `"`+long(129)+`"`), "location.site"},
		{"empty city", mutate(`"Lagos"`, `""`), "location.city"},
		{"long city", mutate(`"Lagos"`, `"`+long(65)+`"`), "location.city"},
		{"empty region", mutate(`"West Africa"`, `""`), "location.region"},
		{"long region", mutate(`"West Africa"`, `"`+long(65)+`"`), "location.region"},
		{"lat too high", mutate(`"lat":6.5`, `"lat":90.5`), "location.lat"},
		{"lat too low", mutate(`"lat":6.5`, `"lat":-91`), "location.lat"},
		{"lng too high", mutate(`"lng":3.4`, `"lng":180.1`), "location.lng"},
		{"lng too low", mutate(`"lng":3.4`, `"lng":-181`), "location.lng"},
		{"nul in name", mutate(`"Front Door"`, `"a\u0000b"`), "name"},
		{"control char in model", mutate(`"NX-M1"`, `"NX\nM1"`), "model"},
		{"nul in site", mutate(`"Lagos Cold Storage"`, `"La\u0000gos"`), "location.site"},
		{"invalid utf8 in city", mutate(`"Lagos"`, "\"La\xffgos\""), "location.city"},
		{"missing lat", mutate(`"lat":6.5,`, ``), "location.lat"},
		{"missing lng", mutate(`"lng":3.4,`, ``), "location.lng"},
		{"missing location", `{"id":"API-1","name":"n","type":"motion-sensor","model":"m","firmwareVersion":"1"}`, "location.lat"},
		{"wrong json type", mutate(`"lat":6.5`, `"lat":"north"`), "location.lat"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, reg, pub, _ := provisionRouter(t)
			rec, env := post(t, h, tc.body, "application/json")
			if rec.Code != http.StatusBadRequest || errField(env, "code") != "invalid_request" || errField(env, "field") != tc.field {
				t.Fatalf("status %d env %v", rec.Code, env)
			}
			if !strings.Contains(errField(env, "message"), tc.field) {
				t.Fatalf("message %q does not name %q", errField(env, "message"), tc.field)
			}
			if len(reg.List()) != 0 || len(pub.events) != 0 {
				t.Fatal("invalid request had side effects")
			}
		})
	}
}

func TestPostDeviceNameCountsRunes(t *testing.T) {
	h, _, _, _ := provisionRouter(t)
	body := strings.Replace(validBody, `"Front Door"`, `"`+strings.Repeat("é", 128)+`"`, 1) // 256 bytes, 128 characters
	if rec, _ := post(t, h, body, "application/json"); rec.Code != http.StatusCreated {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
}

func TestPostDeviceBoundaryValuesAccepted(t *testing.T) {
	h, _, _, _ := provisionRouter(t)
	body := strings.NewReplacer(`"lat":6.5`, `"lat":-90`, `"lng":3.4`, `"lng":180`).Replace(validBody)
	if rec, _ := post(t, h, body, "application/json"); rec.Code != http.StatusCreated {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
}

func TestPostDeviceBadBodies(t *testing.T) {
	cases := []struct {
		name, body, contentType string
		status                  int
		code                    string
	}{
		{"unknown field", strings.Replace(validBody, `"id"`, `"extra":1,"id"`, 1), "application/json", 400, "invalid_request"},
		{"malformed json", `{"id":`, "application/json", 400, "invalid_request"},
		{"empty body", ``, "application/json", 400, "invalid_request"},
		{"trailing data", validBody + `{}`, "application/json", 400, "invalid_request"},
		{"too large", `{"name":"` + strings.Repeat("x", 17*1024) + `"}`, "application/json", 413, "payload_too_large"},
		{"missing content type", validBody, "", 415, "unsupported_media_type"},
		{"wrong content type", validBody, "text/plain", 415, "unsupported_media_type"},
		{"unparseable content type", validBody, "application/json; ;;=", 415, "unsupported_media_type"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, reg, _, _ := provisionRouter(t)
			rec, env := post(t, h, tc.body, tc.contentType)
			if rec.Code != tc.status || errField(env, "code") != tc.code {
				t.Fatalf("status %d env %v", rec.Code, env)
			}
			if len(reg.List()) != 0 {
				t.Fatal("device created")
			}
		})
	}
}

type failingDevices struct {
	fakeDevices
	err error
}

func (f failingDevices) Register(context.Context, device.Registration) (device.View, error) {
	return device.View{}, f.err
}

func TestPostDeviceInternalError(t *testing.T) {
	h, _ := newTestRouter(t, func(d *Deps) { d.Devices = failingDevices{err: context.DeadlineExceeded} })
	rec, env := post(t, h, validBody, "application/json")
	if rec.Code != http.StatusInternalServerError || errField(env, "code") != "internal" || strings.Contains(rec.Body.String(), "deadline") {
		t.Fatalf("status %d body %s", rec.Code, rec.Body.String())
	}
}

func TestListDevicesOriginFilter(t *testing.T) {
	h, reg, _, _ := provisionRouter(t)
	if err := reg.Hello(context.Background(), "SELF-1", helloForTest()); err != nil {
		t.Fatal(err)
	}
	post(t, h, validBody, "application/json")
	for target, want := range map[string][]string{
		"/api/v1/devices?origin=api":  {"API-1"},
		"/api/v1/devices?origin=self": {"SELF-1"},
		"/api/v1/devices":             {"API-1", "SELF-1"},
	} {
		rec, env := do(t, h, http.MethodGet, target, nil)
		got := ids(t, env)
		if rec.Code != http.StatusOK || strings.Join(got, ",") != strings.Join(want, ",") {
			t.Fatalf("%s: status %d ids %v want %v", target, rec.Code, got, want)
		}
	}
	rec, env := do(t, h, http.MethodGet, "/api/v1/devices?origin=bogus", nil)
	if rec.Code != http.StatusBadRequest || env.Error == nil || !strings.Contains(env.Error.Message, "origin") {
		t.Fatalf("status %d env %+v", rec.Code, env)
	}
}

func TestCORSAllowsPost(t *testing.T) {
	h, _ := newTestRouter(t, nil)
	rec, _ := do(t, h, http.MethodOptions, "/api/v1/devices", map[string]string{
		"Origin": "http://localhost:3000", "Access-Control-Request-Method": "POST"})
	if got := rec.Header().Get("Access-Control-Allow-Methods"); got != "GET, POST, OPTIONS" {
		t.Fatalf("allow methods %q", got)
	}
}

func helloForTest() protocol.Hello {
	return protocol.Hello{Type: "motion-sensor", Model: "NX-M1", Firmware: "1.0.0", Location: protocol.Location{Site: "Abuja"}}
}

func TestCORSDeniedOriginPostPreflight(t *testing.T) {
	h, _ := newTestRouter(t, nil)
	rec, _ := do(t, h, http.MethodOptions, "/api/v1/devices", map[string]string{
		"Origin": "http://evil.example", "Access-Control-Request-Method": "POST"})
	hd := rec.Header()
	if hd.Get("Access-Control-Allow-Origin") != "" || hd.Get("Access-Control-Allow-Methods") != "" {
		t.Fatalf("denied origin got CORS headers: %v", hd)
	}
}
