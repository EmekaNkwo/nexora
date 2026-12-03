package httpapi

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/EmekaNkwo/nexora/backend/internal/device"
	"github.com/EmekaNkwo/nexora/backend/internal/store"
	"github.com/EmekaNkwo/nexora/backend/pkg/protocol"
)

type fakeDevices struct{ views []device.View }

func (fakeDevices) Register(context.Context, device.Registration) (device.View, error) {
	return device.View{}, errors.New("fakeDevices: Register not supported")
}

func (f fakeDevices) List() []device.View {
	return append([]device.View(nil), f.views...)
}

func (f fakeDevices) Get(id string) (device.View, bool) {
	for _, v := range f.views {
		if v.ID == id {
			return v, true
		}
	}
	return device.View{}, false
}

type histCall struct {
	src   store.Source
	id    string
	m     protocol.Metric
	from  time.Time
	to    time.Time
	width time.Duration
}

type fakeHistory struct {
	calls   []histCall
	buckets []store.Bucket
	err     error
}

func (f *fakeHistory) History(_ context.Context, src store.Source, id string, m protocol.Metric, from, to time.Time, w time.Duration) ([]store.Bucket, error) {
	f.calls = append(f.calls, histCall{src, id, m, from, to, w})
	return f.buckets, f.err
}

type fakeReady struct{ err error }

func (f fakeReady) Ready(context.Context) error { return f.err }

var fixedNow = time.UnixMilli(1_800_000_000_000)

func fleet() []device.View {
	mk := func(id, name, typ, status, region, site string, seen int64) device.View {
		return device.View{ID: id, Name: name, Type: typ, Status: status, LastSeen: seen,
			Location: protocol.Location{Region: region, Site: site}}
	}
	return []device.View{
		mk("LAG-1", "Alpha", "sensor", "online", "west", "Ikeja Hub", 500),
		mk("LAG-2", "bravo", "gateway", "offline", "west", "Lekki", 100),
		mk("LAG-3", "Charlie", "sensor", "online", "east", "Ikeja Annex", 300),
		mk("LAG-4", "delta", "sensor", "online", "east", "Abuja", 200),
		mk("LAG-5", "Echo", "sensor", "offline", "east", "Kano", 400),
	}
}

func newTestRouter(t *testing.T, mutate func(*Deps)) (http.Handler, *fakeHistory) {
	t.Helper()
	h := &fakeHistory{}
	d := Deps{
		Devices:        fakeDevices{views: fleet()},
		History:        h,
		Ready:          fakeReady{},
		Now:            func() time.Time { return fixedNow },
		AllowedOrigins: []string{"http://localhost:3000"},
	}
	if mutate != nil {
		mutate(&d)
	}
	return NewRouter(d), h
}

type respEnv struct {
	Data  json.RawMessage `json:"data"`
	Error *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
	Meta map[string]any `json:"meta"`
}

func do(t *testing.T, h http.Handler, method, target string, hdr map[string]string) (*httptest.ResponseRecorder, respEnv) {
	t.Helper()
	req := httptest.NewRequest(method, target, nil)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var env respEnv
	if rec.Body.Len() > 0 {
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
			t.Fatalf("body not JSON: %v: %s", err, rec.Body.String())
		}
		for _, k := range []string{"data", "error", "meta"} {
			if _, ok := raw[k]; !ok {
				t.Fatalf("respEnv missing %q: %s", k, rec.Body.String())
			}
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
			t.Fatal(err)
		}
	}
	return rec, env
}

func ids(t *testing.T, env respEnv) []string {
	t.Helper()
	var items []device.View
	if err := json.Unmarshal(env.Data, &items); err != nil {
		t.Fatal(err)
	}
	out := make([]string, len(items))
	for i, v := range items {
		out[i] = v.ID
	}
	return out
}

func TestListDevices(t *testing.T) {
	h, _ := newTestRouter(t, nil)
	tests := []struct {
		name  string
		query string
		want  []string
	}{
		{"all by id", "", []string{"LAG-1", "LAG-2", "LAG-3", "LAG-4", "LAG-5"}},
		{"status", "?status=offline", []string{"LAG-2", "LAG-5"}},
		{"type", "?type=gateway", []string{"LAG-2"}},
		{"region", "?region=east", []string{"LAG-3", "LAG-4", "LAG-5"}},
		{"q matches name case-insensitively", "?q=BRAV", []string{"LAG-2"}},
		{"q matches site", "?q=ikeja", []string{"LAG-1", "LAG-3"}},
		{"q matches id", "?q=lag-4", []string{"LAG-4"}},
		{"sort name", "?sort=name", []string{"LAG-1", "LAG-2", "LAG-3", "LAG-4", "LAG-5"}},
		{"sort -lastSeen", "?sort=-lastSeen", []string{"LAG-1", "LAG-5", "LAG-3", "LAG-4", "LAG-2"}},
		{"sort status then id", "?sort=status", []string{"LAG-2", "LAG-5", "LAG-1", "LAG-3", "LAG-4"}},
		{"no match is empty list", "?status=nope", []string{}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rec, env := do(t, h, "GET", "/api/v1/devices"+tc.query, nil)
			if rec.Code != 200 {
				t.Fatalf("status %d: %s", rec.Code, rec.Body)
			}
			if env.Error != nil {
				t.Fatalf("error should be null, got %+v", env.Error)
			}
			if got := ids(t, env); strings.Join(got, ",") != strings.Join(tc.want, ",") {
				t.Fatalf("got %v want %v", got, tc.want)
			}
			if string(env.Data) == "null" {
				t.Fatal("data must be [] not null")
			}
		})
	}
}

func TestListDevicesPagination(t *testing.T) {
	for _, sort := range []string{"id", "-id", "name", "-lastSeen", "status"} {
		t.Run(sort, func(t *testing.T) {
			h, _ := newTestRouter(t, nil)
			var seen []string
			cursor := ""
			for page := 0; page < 10; page++ {
				q := "/api/v1/devices?limit=2&sort=" + sort
				if cursor != "" {
					q += "&cursor=" + cursor
				}
				rec, env := do(t, h, "GET", q, nil)
				if rec.Code != 200 {
					t.Fatalf("page %d: %d %s", page, rec.Code, rec.Body)
				}
				if env.Meta["total"].(float64) != 5 {
					t.Fatalf("total = %v", env.Meta["total"])
				}
				seen = append(seen, ids(t, env)...)
				next, _ := env.Meta["nextCursor"].(string)
				if next == "" {
					if len(ids(t, env)) == 2 && len(seen) < 5 {
						t.Fatal("missing nextCursor before the end")
					}
					break
				}
				cursor = next
			}
			if len(seen) != 5 {
				t.Fatalf("walked %v", seen)
			}
			uniq := map[string]bool{}
			for _, id := range seen {
				uniq[id] = true
			}
			if len(uniq) != 5 {
				t.Fatalf("duplicates in %v", seen)
			}
			_, full := do(t, h, "GET", "/api/v1/devices?sort="+sort, nil)
			if strings.Join(seen, ",") != strings.Join(ids(t, full), ",") {
				t.Fatalf("paged %v != unpaged %v", seen, ids(t, full))
			}
		})
	}
}

func TestListDevicesTotalIsPrePagination(t *testing.T) {
	h, _ := newTestRouter(t, nil)
	_, env := do(t, h, "GET", "/api/v1/devices?status=online&limit=1", nil)
	if env.Meta["total"].(float64) != 3 {
		t.Fatalf("total = %v", env.Meta["total"])
	}
	if next, _ := env.Meta["nextCursor"].(string); next == "" {
		t.Fatal("expected nextCursor")
	}
	_, last := do(t, h, "GET", "/api/v1/devices?limit=5", nil)
	if v, ok := last.Meta["nextCursor"]; ok && v != nil {
		t.Fatalf("last page nextCursor = %v", v)
	}
}

func TestListDevicesInvalidParams(t *testing.T) {
	h, _ := newTestRouter(t, nil)
	_, first := do(t, h, "GET", "/api/v1/devices?limit=2&sort=name", nil)
	nameCursor := first.Meta["nextCursor"].(string)
	tests := []struct{ name, query, contains string }{
		{"limit too big", "?limit=500", "limit"},
		{"limit zero", "?limit=0", "limit"},
		{"limit nan", "?limit=abc", "limit"},
		{"bad sort", "?sort=bogus", "sort"},
		{"garbage cursor", "?cursor=!!!", "cursor"},
		{"valid base64 junk cursor", "?cursor=aGVsbG8", "cursor"},
		{"cursor from other sort", "?sort=id&cursor=" + nameCursor, "cursor"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rec, env := do(t, h, "GET", "/api/v1/devices"+tc.query, nil)
			if rec.Code != 400 {
				t.Fatalf("status %d", rec.Code)
			}
			if env.Error == nil || env.Error.Code != "invalid_param" || !strings.HasPrefix(env.Error.Message, tc.contains+": ") {
				t.Fatalf("error = %+v", env.Error)
			}
			if string(env.Data) != "null" {
				t.Fatalf("data = %s", env.Data)
			}
		})
	}
}

func TestGetDevice(t *testing.T) {
	h, _ := newTestRouter(t, nil)
	rec, env := do(t, h, "GET", "/api/v1/devices/LAG-3", nil)
	if rec.Code != 200 || env.Error != nil {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	var v device.View
	if err := json.Unmarshal(env.Data, &v); err != nil || v.ID != "LAG-3" {
		t.Fatalf("data %s err %v", env.Data, err)
	}
	rec, env = do(t, h, "GET", "/api/v1/devices/NOPE-1", nil)
	if rec.Code != 404 || env.Error == nil || env.Error.Code != "not_found" || env.Error.Message == "" {
		t.Fatalf("%d %+v", rec.Code, env.Error)
	}
	if string(env.Data) != "null" {
		t.Fatalf("data = %s", env.Data)
	}
	rec, env = do(t, h, "GET", "/api/v1/devices/bad%20id", nil)
	if rec.Code != 400 || env.Error.Code != "invalid_param" || !strings.HasPrefix(env.Error.Message, "id: ") {
		t.Fatalf("%d %+v", rec.Code, env.Error)
	}
}

func telemetryURL(id, extra string) string {
	return "/api/v1/devices/" + id + "/telemetry?" + extra
}

func TestTelemetryValidation(t *testing.T) {
	h, _ := newTestRouter(t, nil)
	to := strconv.FormatInt(fixedNow.UnixMilli(), 10)
	tests := []struct {
		name, id, query string
		code            int
		errCode, prefix string
	}{
		{"missing metric", "LAG-1", "", 400, "invalid_param", "metric: "},
		{"unknown metric", "LAG-1", "metric=voltage", 400, "invalid_param", "metric: "},
		{"bad id", "bad%20id", "metric=temperature", 400, "invalid_param", "id: "},
		{"unknown device", "NOPE-1", "metric=temperature", 404, "not_found", ""},
		{"from after to", "LAG-1", "metric=temperature&from=" + to + "&to=1", 400, "invalid_param", "from: "},
		{"from equals to", "LAG-1", "metric=temperature&from=5&to=5", 400, "invalid_param", "from: "},
		{"from nan", "LAG-1", "metric=temperature&from=x", 400, "invalid_param", "from: "},
		{"to nan", "LAG-1", "metric=temperature&to=x", 400, "invalid_param", "to: "},
		{"span too long", "LAG-1", "metric=temperature&from=0&to=" + strconv.FormatInt(32*24*3600*1000, 10), 400, "invalid_param", "from: "},
		{"buckets zero", "LAG-1", "metric=temperature&buckets=0", 400, "invalid_param", "buckets: "},
		{"buckets too many", "LAG-1", "metric=temperature&buckets=1001", 400, "invalid_param", "buckets: "},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rec, env := do(t, h, "GET", telemetryURL(tc.id, tc.query), nil)
			if rec.Code != tc.code || env.Error == nil || env.Error.Code != tc.errCode || !strings.HasPrefix(env.Error.Message, tc.prefix) {
				t.Fatalf("%d %+v", rec.Code, env.Error)
			}
		})
	}
}

func TestTelemetrySourceAndWidth(t *testing.T) {
	to := fixedNow.UnixMilli()
	tests := []struct {
		name      string
		query     string
		src       store.Source
		srcName   string
		width     time.Duration
		wantFrom  time.Time
		wantTo    time.Time
		wantEmpty bool
	}{
		{"defaults: 1h raw, 144 buckets", "metric=temperature", store.SourceRaw, "raw", 25 * time.Second, fixedNow.Add(-time.Hour), fixedNow, true},
		{"1 day uses 1m", "metric=humidity&from=" + strconv.FormatInt(to-24*3600*1000, 10), store.Source1m, "1m", 10 * time.Minute, fixedNow.Add(-24 * time.Hour), fixedNow, true},
		{"7 days uses 1h", "metric=battery&from=" + strconv.FormatInt(to-7*24*3600*1000, 10), store.Source1h, "1h", 2 * time.Hour, fixedNow.Add(-7 * 24 * time.Hour), fixedNow, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h, hist := newTestRouter(t, nil)
			rec, env := do(t, h, "GET", telemetryURL("LAG-1", tc.query), nil)
			if rec.Code != 200 || env.Error != nil {
				t.Fatalf("%d %s", rec.Code, rec.Body)
			}
			if len(hist.calls) != 1 {
				t.Fatalf("calls = %d", len(hist.calls))
			}
			c := hist.calls[0]
			if c.src != tc.src || c.width != tc.width || c.id != "LAG-1" || !c.from.Equal(tc.wantFrom) || !c.to.Equal(tc.wantTo) {
				t.Fatalf("call = %+v", c)
			}
			var data struct {
				DeviceID string          `json:"deviceId"`
				Metric   string          `json:"metric"`
				Source   string          `json:"source"`
				BucketMs int64           `json:"bucketMs"`
				Points   json.RawMessage `json:"points"`
			}
			if err := json.Unmarshal(env.Data, &data); err != nil {
				t.Fatal(err)
			}
			if data.DeviceID != "LAG-1" || data.Source != tc.srcName || data.Metric != strings.TrimPrefix(strings.Split(tc.query, "&")[0], "metric=") {
				t.Fatalf("data = %s", env.Data)
			}
			if data.BucketMs != tc.width.Milliseconds() {
				t.Fatalf("bucketMs = %d, want %d", data.BucketMs, tc.width.Milliseconds())
			}
			if string(data.Points) != "[]" {
				t.Fatalf("points = %s, want []", data.Points)
			}
		})
	}
}

func TestTelemetryPointsAndBuckets(t *testing.T) {
	h, hist := newTestRouter(t, nil)
	hist.buckets = []store.Bucket{{TS: time.UnixMilli(1000), Avg: 2, Min: 1, Max: 3, Count: 4}}
	_, env := do(t, h, "GET", telemetryURL("LAG-1", "metric=temperature&buckets=60"), nil)
	if hist.calls[0].width != 60*time.Second {
		t.Fatalf("width = %v", hist.calls[0].width)
	}
	var data struct {
		Points []struct {
			Timestamp int64   `json:"timestamp"`
			Value     float64 `json:"value"`
			Count     int64   `json:"count"`
		} `json:"points"`
	}
	if err := json.Unmarshal(env.Data, &data); err != nil || len(data.Points) != 1 || data.Points[0].Timestamp != 1000 || data.Points[0].Value != 2 || data.Points[0].Count != 4 {
		t.Fatalf("data %s err %v", env.Data, err)
	}
}

func TestTelemetryErrorIsNotLeaked(t *testing.T) {
	h, hist := newTestRouter(t, nil)
	hist.err = errors.New("pq: secret-table-name exploded")
	rec, env := do(t, h, "GET", telemetryURL("LAG-1", "metric=temperature"), nil)
	if rec.Code != 500 || env.Error == nil || env.Error.Code != "internal" || env.Error.Message != "internal error" {
		t.Fatalf("%d %+v", rec.Code, env.Error)
	}
	if strings.Contains(rec.Body.String(), "secret-table-name") {
		t.Fatal("underlying error leaked")
	}
}

func TestHealth(t *testing.T) {
	h, _ := newTestRouter(t, nil)
	rec, env := do(t, h, "GET", "/healthz", nil)
	if rec.Code != 200 || env.Error != nil || !strings.Contains(string(env.Data), `"ok"`) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	rec, _ = do(t, h, "GET", "/readyz", nil)
	if rec.Code != 200 {
		t.Fatalf("readyz ok = %d", rec.Code)
	}
	h, _ = newTestRouter(t, func(d *Deps) { d.Ready = fakeReady{err: errors.New("db down: secret")} })
	rec, env = do(t, h, "GET", "/readyz", nil)
	if rec.Code != 503 || env.Error == nil || env.Error.Code != "not_ready" || strings.Contains(rec.Body.String(), "secret") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestUnknownRouteIsEnvelope404(t *testing.T) {
	h, _ := newTestRouter(t, nil)
	rec, env := do(t, h, "GET", "/api/v1/nope", nil)
	if rec.Code != 404 || env.Error == nil || env.Error.Code != "not_found" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestOptionalHandlersMounted(t *testing.T) {
	stream := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ws")) })
	metricsH := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("m")) })
	h, _ := newTestRouter(t, func(d *Deps) { d.Stream = stream; d.Metrics = metricsH })
	for path, want := range map[string]string{"/ws": "ws", "/metrics": "m"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		if rec.Body.String() != want {
			t.Fatalf("%s = %q", path, rec.Body)
		}
	}
	h, _ = newTestRouter(t, nil)
	rec, _ := do(t, h, "GET", "/ws", nil)
	if rec.Code != 404 {
		t.Fatalf("unmounted /ws = %d", rec.Code)
	}
}

func TestRecoverMiddleware(t *testing.T) {
	boom := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("kaboom secret") })
	h := recoverer(boom)
	rec, env := do(t, h, "GET", "/x", nil)
	if rec.Code != 500 || env.Error == nil || env.Error.Message != "internal error" || strings.Contains(rec.Body.String(), "kaboom") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestCORS(t *testing.T) {
	h, _ := newTestRouter(t, nil)
	t.Run("allowed origin echoed", func(t *testing.T) {
		rec, _ := do(t, h, "GET", "/api/v1/devices", map[string]string{"Origin": "http://localhost:3000"})
		if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "http://localhost:3000" {
			t.Fatalf("ACAO = %q", got)
		}
		if rec.Header().Get("Vary") != "Origin" {
			t.Fatalf("Vary = %q", rec.Header().Get("Vary"))
		}
	})
	t.Run("denied origin gets no header but Vary", func(t *testing.T) {
		for _, o := range []string{"http://evil.example", "http://localhost:3000.evil.example", "http://localhost"} {
			rec, _ := do(t, h, "GET", "/api/v1/devices", map[string]string{"Origin": o})
			if rec.Header().Get("Access-Control-Allow-Origin") != "" {
				t.Fatalf("origin %q allowed", o)
			}
			if rec.Header().Get("Vary") != "Origin" {
				t.Fatalf("Vary = %q", rec.Header().Get("Vary"))
			}
		}
	})
	t.Run("preflight", func(t *testing.T) {
		rec, _ := do(t, h, "OPTIONS", "/api/v1/devices", map[string]string{
			"Origin": "http://localhost:3000", "Access-Control-Request-Method": "GET"})
		if rec.Code != 204 {
			t.Fatalf("status %d", rec.Code)
		}
		hd := rec.Header()
		if hd.Get("Access-Control-Allow-Origin") != "http://localhost:3000" ||
			!strings.Contains(hd.Get("Access-Control-Allow-Methods"), "GET") ||
			!strings.Contains(hd.Get("Access-Control-Allow-Headers"), "Content-Type") {
			t.Fatalf("headers %v", hd)
		}
	})
	t.Run("preflight from denied origin", func(t *testing.T) {
		rec, _ := do(t, h, "OPTIONS", "/api/v1/devices", map[string]string{"Origin": "http://evil.example"})
		if rec.Code != 204 || rec.Header().Get("Access-Control-Allow-Origin") != "" {
			t.Fatalf("%d %v", rec.Code, rec.Header())
		}
	})
	t.Run("not applied outside /api", func(t *testing.T) {
		rec, _ := do(t, h, "GET", "/healthz", map[string]string{"Origin": "http://localhost:3000"})
		if rec.Header().Get("Access-Control-Allow-Origin") != "" {
			t.Fatal("CORS on /healthz")
		}
	})
	t.Run("no wildcard with empty allow list", func(t *testing.T) {
		h2, _ := newTestRouter(t, func(d *Deps) { d.AllowedOrigins = nil })
		rec, _ := do(t, h2, "GET", "/api/v1/devices", map[string]string{"Origin": "http://localhost:3000"})
		if rec.Header().Get("Access-Control-Allow-Origin") != "" {
			t.Fatal("origin allowed with empty list")
		}
	})
}

func TestStatusRecorderSupportsHijackAndFlush(t *testing.T) {
	var w http.ResponseWriter = &statusRecorder{ResponseWriter: httptest.NewRecorder()}
	if _, ok := w.(http.Hijacker); !ok {
		t.Fatal("statusRecorder must implement http.Hijacker")
	}
	if _, ok := w.(http.Flusher); !ok {
		t.Fatal("statusRecorder must implement http.Flusher")
	}
	if _, _, err := w.(http.Hijacker).Hijack(); err == nil {
		t.Fatal("Hijack on a non-hijackable writer must error, not panic")
	}
}

func TestRequestLogOmitsQuery(t *testing.T) {
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(old)
	h := requestLog(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/x?secret=1", nil))
	out := buf.String()
	if !strings.Contains(out, "path=/x ") || !strings.Contains(out, "status=200") || strings.Contains(out, "secret") {
		t.Fatalf("log = %q", out)
	}
}

type hijackWriter struct {
	*httptest.ResponseRecorder
	conn net.Conn
}

func (h hijackWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) { return h.conn, nil, nil }

func TestRequestLogHijack(t *testing.T) {
	c1, c2 := net.Pipe()
	defer func() { _ = c1.Close() }()
	defer func() { _ = c2.Close() }()
	var got net.Conn
	var hijackErr error
	h := requestLog(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		got, _, hijackErr = w.(http.Hijacker).Hijack()
	}))
	h.ServeHTTP(hijackWriter{httptest.NewRecorder(), c1}, httptest.NewRequest("GET", "/ws", nil))
	if hijackErr != nil || got != c1 {
		t.Fatalf("hijack = %v, %v", got, hijackErr)
	}
	// Plain recorder cannot hijack: error, no panic.
	hijackErr = nil
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/ws", nil))
	if hijackErr == nil {
		t.Fatal("expected error from non-hijackable writer")
	}
}

func TestRecoverAfterPartialWrite(t *testing.T) {
	h := recoverer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("partial"))
		panic("late")
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/x", nil))
	if rec.Code != 200 || rec.Body.String() != "partial" {
		t.Fatalf("%d %q", rec.Code, rec.Body)
	}
}

func TestPaginationWithTiesAndCaseVariants(t *testing.T) {
	views := []device.View{
		{ID: "A-1", Name: "charlie", LastSeen: 300},
		{ID: "A-2", Name: "Charlie", LastSeen: 300},
		{ID: "A-3", Name: "CHARLIE", LastSeen: 300},
		{ID: "A-4", Name: "bravo", LastSeen: 100},
		{ID: "A-5", Name: "Delta", LastSeen: 100},
	}
	h, _ := newTestRouter(t, func(d *Deps) { d.Devices = fakeDevices{views: views} })
	for _, sort := range []string{"name", "-name", "lastSeen", "-lastSeen"} {
		_, full := do(t, h, "GET", "/api/v1/devices?sort="+sort, nil)
		want := ids(t, full)
		var got []string
		cursor := ""
		for range 10 {
			q := "/api/v1/devices?limit=1&sort=" + sort
			if cursor != "" {
				q += "&cursor=" + cursor
			}
			_, env := do(t, h, "GET", q, nil)
			got = append(got, ids(t, env)...)
			cursor, _ = env.Meta["nextCursor"].(string)
			if cursor == "" {
				break
			}
		}
		if strings.Join(got, ",") != strings.Join(want, ",") || len(got) != 5 {
			t.Fatalf("%s: paged %v unpaged %v", sort, got, want)
		}
	}
}
