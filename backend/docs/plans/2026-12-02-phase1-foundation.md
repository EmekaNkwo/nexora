# Nexora Backend Phase 1 (Foundation) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A Go backend that ingests telemetry from MQTT-connected emulated devices into TimescaleDB, serves it over REST, and streams live events to the existing Next.js frontend over a real WebSocket.

**Architecture:** Modular monolith in one Go module at `backend/` with two binaries (`cmd/nexora`, `cmd/emulator`). Domain packages under `internal/` are wired only in `cmd/nexora/main.go`. Devices speak MQTT v5 to Mosquitto; the server subscribes, validates, batches into a Timescale hypertable via COPY, updates an in-memory registry, and fans events out to WebSocket clients as `NexoraEnvelope`s.

**Tech Stack:** Go 1.27, `jackc/pgx/v5`, `pressly/goose/v3`, `eclipse/paho.golang` (autopaho), `coder/websocket`, `log/slog`, `prometheus/client_golang`, `testcontainers-go`, TimescaleDB 2 (pg16), Mosquitto 2, Next.js 16 / Vitest (frontend).

**Spec:** `backend/docs/specs/2026-12-02-phase1-foundation-design.md`

## Global Constraints

- Module path: `github.com/EmekaNkwo/nexora/backend`; `go 1.27` in `go.mod`.
- All Go code lives under `backend/`; all commands below run from `backend/` unless stated.
- MQTT topic prefix: `nexora/v1/devices/{id}/` with suffixes `hello`, `telemetry`, `status`.
- Device id regex: `^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$` (frontend ids look like `LAG-1003`).
- Timestamps on the wire are Unix milliseconds (`int64`).
- Telemetry clock skew window: reject `ts` > now+5 min or < now−24 h.
- Batcher: flush every 500 ms or at 5,000 rows; queue capacity 50,000 rows; full queue drops newest.
- WebSocket coalescing interval 250 ms; per-client queue 256 envelopes; lagged > 10 s → close 1008.
- REST envelope: `{"data":…, "error": null | {"code","message"}, "meta":{…}}`; `limit` ≤ 200; `buckets` default 144, max 1,000.
- History source: range ≤ 2 h → raw; ≤ 3 d → `telemetry_1m`; else `telemetry_1h`.
- Reporting-gap backstop: offline after 3 × report interval with no telemetry (default interval 2 s).
- Graceful shutdown deadline 15 s.
- Env vars: `DATABASE_URL`, `MQTT_URL`, `HTTP_ADDR` (default `127.0.0.1:8080`), `NEXORA_ALLOWED_ORIGINS` (default `http://localhost:3000`), `LOG_LEVEL` (default `info`).
- Coverage ≥ 80% on `internal/` and `pkg/`. Tests run with `-race`.
- No mutation of shared inputs: functions return new values; maps/slices handed across package boundaries are copied.
- Commit format: `<type>: <description>` + trailer `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`. Never use `-n`/`--no-verify`.

## File map

```
backend/
  go.mod, go.sum, Makefile, .golangci.yml, Dockerfile, .dockerignore
  cmd/nexora/main.go                 composition root
  cmd/emulator/main.go               emulator entrypoint
  internal/config/config.go          env → Config, Validate
  internal/bus/bus.go                Envelope, Bus (publish/subscribe, seq)
  internal/store/migrations/*.sql    goose migrations (embedded)
  internal/store/migrate.go          Migrate(ctx, pool)
  internal/store/devices.go          DeviceRepo (pgx)
  internal/store/telemetry.go        TelemetryRepo (pgx: CopyRows, History)
  internal/telemetry/batcher.go      bounded queue + flush loop
  internal/telemetry/history.go      SourceFor, Rebucket
  internal/device/registry.go        in-memory registry + status derivation
  internal/device/sweeper.go         reporting-gap sweep
  internal/ingest/handler.go         pure topic/payload → domain calls
  internal/ingest/mqtt.go            autopaho subscription wiring
  internal/stream/hub.go             WebSocket hub, coalescing, backpressure
  internal/stream/client.go          per-connection writer
  internal/httpapi/router.go         routes + middleware
  internal/httpapi/devices.go        device + telemetry handlers
  internal/httpapi/respond.go        envelope helpers
  internal/metrics/metrics.go        prometheus collectors
  internal/emulator/rng.go           mulberry32 + deriveSeed (byte-exact TS port)
  internal/emulator/signals.go       OU process port
  internal/emulator/profiles.go      per-type SignalConfig
  internal/emulator/sites.go         sites + ambient model
  internal/emulator/fleet.go         device generation
  internal/emulator/client.go        one MQTT client per device
  internal/emulator/control.go       fault-injection HTTP API
  pkg/protocol/protocol.go           topics, payload structs, metric codes, Validate
  test/integration/pipeline_test.go  testcontainers end-to-end
docker-compose.yml                   (repo root)
deploy/mosquitto/mosquitto.conf      (repo root)
.github/workflows/ci.yml             (repo root)
frontend/src/services/websocket/realSocket.ts (+ .test.ts)
frontend/src/services/websocket/transport.ts
frontend/src/services/telemetry/remoteHistory.ts (+ .test.ts)
frontend/src/types/events.ts         (modify)
frontend/src/services/platform/platform.ts (modify)
```

## Waves (for parallel execution)

| Wave | Tasks | Depends on |
| ---- | ----- | ---------- |
| 1 | T1 scaffold+config | — |
| 2 | T2 protocol, T3 bus, T4 store, T11 emulator rng+signals | T1 |
| 3 | T5 batcher, T6 history, T7 registry, T12 emulator fleet+clients, T15 frontend RealSocket | wave 2 |
| 4 | T8 ingest, T9 stream hub, T10 httpapi+metrics, T16 frontend history | wave 3 |
| 5 | T13 composition root, T14 docker/compose | wave 4 |
| 6 | T17 integration test, T18 CI + e2e | wave 5 |

---

### Task 1: Module scaffold and config

**Files:**
- Create: `backend/go.mod`, `backend/Makefile`, `backend/.golangci.yml`, `backend/internal/config/config.go`
- Test: `backend/internal/config/config_test.go`

**Interfaces:**
- Produces:
  ```go
  package config
  type Config struct {
      DatabaseURL    string
      MQTTURL        string        // e.g. mqtt://127.0.0.1:1883
      HTTPAddr       string
      AllowedOrigins []string
      LogLevel       slog.Level
      ReportInterval time.Duration // default 2s
  }
  func Load(getenv func(string) string) (Config, error)
  ```

- [ ] **Step 1: Init module**

```bash
mkdir -p backend && cd backend
go mod init github.com/EmekaNkwo/nexora/backend
go mod edit -go=1.27
```

- [ ] **Step 2: Write the failing test** — `internal/config/config_test.go`

```go
package config

import (
	"log/slog"
	"strings"
	"testing"
	"time"
)

func env(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestLoad(t *testing.T) {
	base := map[string]string{
		"DATABASE_URL": "postgres://u:p@localhost:5432/nexora",
		"MQTT_URL":     "mqtt://127.0.0.1:1883",
	}
	tests := []struct {
		name    string
		extra   map[string]string
		drop    string
		wantErr string
		check   func(t *testing.T, c Config)
	}{
		{name: "defaults", check: func(t *testing.T, c Config) {
			if c.HTTPAddr != "127.0.0.1:8080" {
				t.Errorf("HTTPAddr = %q", c.HTTPAddr)
			}
			if len(c.AllowedOrigins) != 1 || c.AllowedOrigins[0] != "http://localhost:3000" {
				t.Errorf("AllowedOrigins = %v", c.AllowedOrigins)
			}
			if c.LogLevel != slog.LevelInfo {
				t.Errorf("LogLevel = %v", c.LogLevel)
			}
			if c.ReportInterval != 2*time.Second {
				t.Errorf("ReportInterval = %v", c.ReportInterval)
			}
		}},
		{name: "origins split and trimmed", extra: map[string]string{"NEXORA_ALLOWED_ORIGINS": "http://a.test, http://b.test"},
			check: func(t *testing.T, c Config) {
				if strings.Join(c.AllowedOrigins, "|") != "http://a.test|http://b.test" {
					t.Errorf("AllowedOrigins = %v", c.AllowedOrigins)
				}
			}},
		{name: "missing database url", drop: "DATABASE_URL", wantErr: "DATABASE_URL is required"},
		{name: "missing mqtt url", drop: "MQTT_URL", wantErr: "MQTT_URL is required"},
		{name: "bad mqtt scheme", extra: map[string]string{"MQTT_URL": "http://x"}, wantErr: "MQTT_URL must use mqtt:// or mqtts://"},
		{name: "bad log level", extra: map[string]string{"LOG_LEVEL": "loud"}, wantErr: "LOG_LEVEL"},
		{name: "bad report interval", extra: map[string]string{"REPORT_INTERVAL": "-1s"}, wantErr: "REPORT_INTERVAL"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := map[string]string{}
			for k, v := range base {
				m[k] = v
			}
			for k, v := range tt.extra {
				m[k] = v
			}
			delete(m, tt.drop)
			c, err := Load(env(m))
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected err: %v", err)
			}
			tt.check(t, c)
		})
	}
}
```

- [ ] **Step 3: Run to verify it fails**

Run: `go test ./internal/config/...` — Expected: FAIL, `undefined: Load`.

- [ ] **Step 4: Implement** — `internal/config/config.go`

```go
// Package config loads and validates process configuration from the environment.
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"time"
)

type Config struct {
	DatabaseURL    string
	MQTTURL        string
	HTTPAddr       string
	AllowedOrigins []string
	LogLevel       slog.Level
	ReportInterval time.Duration
}

func Load(getenv func(string) string) (Config, error) {
	get := func(key, def string) string {
		if v := strings.TrimSpace(getenv(key)); v != "" {
			return v
		}
		return def
	}
	var errs []error
	cfg := Config{
		DatabaseURL: get("DATABASE_URL", ""),
		MQTTURL:     get("MQTT_URL", ""),
		HTTPAddr:    get("HTTP_ADDR", "127.0.0.1:8080"),
	}
	if cfg.DatabaseURL == "" {
		errs = append(errs, errors.New("DATABASE_URL is required"))
	}
	if cfg.MQTTURL == "" {
		errs = append(errs, errors.New("MQTT_URL is required"))
	} else if u, err := url.Parse(cfg.MQTTURL); err != nil || (u.Scheme != "mqtt" && u.Scheme != "mqtts") {
		errs = append(errs, errors.New("MQTT_URL must use mqtt:// or mqtts://"))
	}
	for _, o := range strings.Split(get("NEXORA_ALLOWED_ORIGINS", "http://localhost:3000"), ",") {
		if o = strings.TrimSpace(o); o != "" {
			cfg.AllowedOrigins = append(cfg.AllowedOrigins, o)
		}
	}
	if err := cfg.LogLevel.UnmarshalText([]byte(get("LOG_LEVEL", "info"))); err != nil {
		errs = append(errs, fmt.Errorf("LOG_LEVEL: %w", err))
	}
	interval, err := time.ParseDuration(get("REPORT_INTERVAL", "2s"))
	if err != nil || interval <= 0 {
		errs = append(errs, fmt.Errorf("REPORT_INTERVAL must be a positive duration, got %q", get("REPORT_INTERVAL", "")))
	}
	cfg.ReportInterval = interval
	if len(errs) > 0 {
		return Config{}, errors.Join(errs...)
	}
	return cfg, nil
}
```

- [ ] **Step 5: Makefile + lint config**

`backend/Makefile`:
```make
.PHONY: test lint cover dev migrate
test:
	go test -race ./...
cover:
	go test -race -coverprofile=cover.out ./internal/... ./pkg/... && go tool cover -func=cover.out | tail -1
lint:
	go vet ./... && (command -v golangci-lint >/dev/null && golangci-lint run || echo "golangci-lint not installed; CI runs it")
dev:
	docker compose -f ../docker-compose.yml up --build
migrate:
	goose -dir internal/store/migrations postgres "$$DATABASE_URL" up
```

`backend/.golangci.yml`:
```yaml
version: "2"
linters:
  enable: [errcheck, govet, staticcheck, unused, ineffassign, bodyclose, contextcheck, errorlint, gosec, revive]
```

- [ ] **Step 6: Run tests** — `go test -race ./internal/config/...` → PASS.

- [ ] **Step 7: Commit** — `git add backend && git commit -m "feat: scaffold Go backend module and env config"`

---

### Task 2: Wire protocol (`pkg/protocol`)

**Files:**
- Create: `backend/pkg/protocol/protocol.go`
- Test: `backend/pkg/protocol/protocol_test.go`

**Interfaces:**
- Produces:
  ```go
  package protocol
  const TopicPrefix = "nexora/v1/devices/"
  type Kind string // KindHello, KindTelemetry, KindStatus
  func Topic(deviceID string, k Kind) string
  func ParseTopic(topic string) (deviceID string, k Kind, err error)
  func ValidDeviceID(id string) bool
  type Metric int16 // MetricTemperature=1 … MetricMotion=8
  func MetricFromKey(key string) (Metric, bool)
  func (m Metric) Key() string
  type Location struct{ Lat, Lng float64; Site, City, Region string }
  type Hello struct{ Type, Model, Firmware string; Location Location } // json: type, model, fw, location
  type Telemetry struct{ Seq uint64; TS int64; Values map[string]float64 } // json: seq, ts, values
  type Status struct{ State string; Reason string; Firmware string; TS int64 } // json: state, reason, fw, ts
  type Reading struct{ Metric Metric; Value float64 }
  type DropReason string // "bad_topic","bad_json","unknown_metric","bad_value","clock_skew","stale_seq","unknown_device"
  type ValidationError struct{ Reason DropReason; Detail string } // implements error
  func ValidateTelemetry(t Telemetry, now time.Time) ([]Reading, error) // error is *ValidationError
  func ValidateHello(h Hello) error
  func ValidateStatus(s Status) error
  ```

- [ ] **Step 1: Write the failing test** — `pkg/protocol/protocol_test.go`

```go
package protocol

import (
	"errors"
	"math"
	"testing"
	"time"
)

func TestTopicRoundTrip(t *testing.T) {
	for _, k := range []Kind{KindHello, KindTelemetry, KindStatus} {
		id, kind, err := ParseTopic(Topic("LAG-1003", k))
		if err != nil || id != "LAG-1003" || kind != k {
			t.Fatalf("round trip %s: id=%q kind=%q err=%v", k, id, kind, err)
		}
	}
}

func TestParseTopicRejects(t *testing.T) {
	for _, topic := range []string{
		"nexora/v1/devices/LAG-1003", "nexora/v1/devices/LAG-1003/unknown",
		"other/v1/devices/X/telemetry", "nexora/v1/devices/bad id/telemetry",
		"nexora/v1/devices//telemetry", "nexora/v1/devices/a/b/telemetry",
	} {
		if _, _, err := ParseTopic(topic); err == nil {
			t.Errorf("ParseTopic(%q) accepted", topic)
		}
	}
}

func TestMetricMapping(t *testing.T) {
	keys := []string{"temperature", "humidity", "battery", "signalStrength", "powerConsumption", "pressure", "airQuality", "motion"}
	for i, k := range keys {
		m, ok := MetricFromKey(k)
		if !ok || int(m) != i+1 || m.Key() != k {
			t.Fatalf("%s → %d ok=%v key=%q", k, m, ok, m.Key())
		}
	}
	if _, ok := MetricFromKey("voltage"); ok {
		t.Fatal("unknown key accepted")
	}
}

func TestValidateTelemetry(t *testing.T) {
	now := time.UnixMilli(1_700_000_000_000)
	ok := Telemetry{Seq: 1, TS: now.UnixMilli(), Values: map[string]float64{"temperature": 4.2, "battery": 88}}
	tests := []struct {
		name   string
		mutate func(Telemetry) Telemetry
		reason DropReason
	}{
		{"valid", func(t Telemetry) Telemetry { return t }, ""},
		{"unknown metric", func(t Telemetry) Telemetry { t.Values = map[string]float64{"voltage": 1}; return t }, ReasonUnknownMetric},
		{"nan", func(t Telemetry) Telemetry { t.Values = map[string]float64{"temperature": math.NaN()}; return t }, ReasonBadValue},
		{"out of bounds", func(t Telemetry) Telemetry { t.Values = map[string]float64{"battery": 140}; return t }, ReasonBadValue},
		{"empty", func(t Telemetry) Telemetry { t.Values = map[string]float64{}; return t }, ReasonBadValue},
		{"future", func(t Telemetry) Telemetry { t.TS = now.Add(6 * time.Minute).UnixMilli(); return t }, ReasonClockSkew},
		{"too old", func(t Telemetry) Telemetry { t.TS = now.Add(-25 * time.Hour).UnixMilli(); return t }, ReasonClockSkew},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			readings, err := ValidateTelemetry(tt.mutate(ok), now)
			if tt.reason == "" {
				if err != nil || len(readings) != 2 {
					t.Fatalf("readings=%v err=%v", readings, err)
				}
				return
			}
			var ve *ValidationError
			if !errors.As(err, &ve) || ve.Reason != tt.reason {
				t.Fatalf("err = %v, want reason %s", err, tt.reason)
			}
		})
	}
}

func TestValidateHelloAndStatus(t *testing.T) {
	good := Hello{Type: "cold-storage-sensor", Model: "NX-CS40", Firmware: "2.4.1",
		Location: Location{Lat: 6.5, Lng: 3.4, Site: "Lagos Cold Storage", City: "Lagos", Region: "West Africa"}}
	if err := ValidateHello(good); err != nil {
		t.Fatal(err)
	}
	bad := good
	bad.Type = "toaster"
	if ValidateHello(bad) == nil {
		t.Fatal("unknown type accepted")
	}
	bad = good
	bad.Location.Lat = 91
	if ValidateHello(bad) == nil {
		t.Fatal("bad latitude accepted")
	}
	if ValidateStatus(Status{State: "online", TS: 1}) != nil {
		t.Fatal("online rejected")
	}
	if ValidateStatus(Status{State: "sleepy", TS: 1}) == nil {
		t.Fatal("bad state accepted")
	}
}
```

- [ ] **Step 2: Run** — `go test ./pkg/protocol/...` → FAIL (undefined symbols).

- [ ] **Step 3: Implement** — `pkg/protocol/protocol.go`

```go
// Package protocol is the MQTT contract shared by the Nexora server and device emulator.
package protocol

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"strings"
	"time"
)

const TopicPrefix = "nexora/v1/devices/"

type Kind string

const (
	KindHello     Kind = "hello"
	KindTelemetry Kind = "telemetry"
	KindStatus    Kind = "status"
)

var deviceIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

func ValidDeviceID(id string) bool { return deviceIDPattern.MatchString(id) }

func Topic(deviceID string, k Kind) string { return TopicPrefix + deviceID + "/" + string(k) }

func ParseTopic(topic string) (string, Kind, error) {
	rest, ok := strings.CutPrefix(topic, TopicPrefix)
	if !ok {
		return "", "", fmt.Errorf("topic %q: missing prefix", topic)
	}
	parts := strings.Split(rest, "/")
	if len(parts) != 2 || !ValidDeviceID(parts[0]) {
		return "", "", fmt.Errorf("topic %q: malformed", topic)
	}
	switch k := Kind(parts[1]); k {
	case KindHello, KindTelemetry, KindStatus:
		return parts[0], k, nil
	default:
		return "", "", fmt.Errorf("topic %q: unknown kind", topic)
	}
}

type Metric int16

const (
	MetricTemperature Metric = iota + 1
	MetricHumidity
	MetricBattery
	MetricSignalStrength
	MetricPowerConsumption
	MetricPressure
	MetricAirQuality
	MetricMotion
)

var metricKeys = [...]string{"", "temperature", "humidity", "battery", "signalStrength", "powerConsumption", "pressure", "airQuality", "motion"}

// Hard physical bounds; anything outside is a broken sensor or a forged frame.
var metricBounds = [...][2]float64{{}, {-60, 150}, {0, 100}, {0, 100}, {-140, 0}, {0, 1000}, {800, 1200}, {0, 1000}, {0, 1000}}

func MetricFromKey(key string) (Metric, bool) {
	for i := 1; i < len(metricKeys); i++ {
		if metricKeys[i] == key {
			return Metric(i), true
		}
	}
	return 0, false
}

func (m Metric) Key() string {
	if m < 1 || int(m) >= len(metricKeys) {
		return ""
	}
	return metricKeys[m]
}

var DeviceTypes = []string{"temperature-sensor", "humidity-sensor", "gps-tracker", "smart-meter", "industrial-gateway",
	"cold-storage-sensor", "vehicle-tracker", "motion-sensor", "air-quality-sensor", "energy-monitor"}

type Location struct {
	Lat    float64 `json:"lat"`
	Lng    float64 `json:"lng"`
	Site   string  `json:"site"`
	City   string  `json:"city"`
	Region string  `json:"region"`
}

type Hello struct {
	Type     string   `json:"type"`
	Model    string   `json:"model"`
	Firmware string   `json:"fw"`
	Location Location `json:"location"`
}

type Telemetry struct {
	Seq    uint64             `json:"seq"`
	TS     int64              `json:"ts"`
	Values map[string]float64 `json:"values"`
}

type Status struct {
	State    string `json:"state"`
	Reason   string `json:"reason,omitempty"`
	Firmware string `json:"fw,omitempty"`
	TS       int64  `json:"ts"`
}

type Reading struct {
	Metric Metric
	Value  float64
}

type DropReason string

const (
	ReasonBadTopic      DropReason = "bad_topic"
	ReasonBadJSON       DropReason = "bad_json"
	ReasonUnknownMetric DropReason = "unknown_metric"
	ReasonBadValue      DropReason = "bad_value"
	ReasonClockSkew     DropReason = "clock_skew"
	ReasonStaleSeq      DropReason = "stale_seq"
	ReasonUnknownDevice DropReason = "unknown_device"
)

type ValidationError struct {
	Reason DropReason
	Detail string
}

func (e *ValidationError) Error() string { return string(e.Reason) + ": " + e.Detail }

func invalid(r DropReason, format string, args ...any) error {
	return &ValidationError{Reason: r, Detail: fmt.Sprintf(format, args...)}
}

const (
	maxFutureSkew = 5 * time.Minute
	maxPastSkew   = 24 * time.Hour
)

func ValidateTelemetry(t Telemetry, now time.Time) ([]Reading, error) {
	ts := time.UnixMilli(t.TS)
	if ts.After(now.Add(maxFutureSkew)) || ts.Before(now.Add(-maxPastSkew)) {
		return nil, invalid(ReasonClockSkew, "ts %d outside window", t.TS)
	}
	if len(t.Values) == 0 {
		return nil, invalid(ReasonBadValue, "no values")
	}
	readings := make([]Reading, 0, len(t.Values))
	for key, v := range t.Values {
		m, ok := MetricFromKey(key)
		if !ok {
			return nil, invalid(ReasonUnknownMetric, "%q", key)
		}
		b := metricBounds[m]
		if math.IsNaN(v) || math.IsInf(v, 0) || v < b[0] || v > b[1] {
			return nil, invalid(ReasonBadValue, "%s=%v", key, v)
		}
		readings = append(readings, Reading{Metric: m, Value: v})
	}
	return readings, nil
}

func ValidateHello(h Hello) error {
	known := false
	for _, t := range DeviceTypes {
		known = known || t == h.Type
	}
	switch {
	case !known:
		return fmt.Errorf("unknown device type %q", h.Type)
	case h.Model == "" || h.Firmware == "":
		return errors.New("model and fw are required")
	case h.Location.Lat < -90 || h.Location.Lat > 90 || h.Location.Lng < -180 || h.Location.Lng > 180:
		return errors.New("location out of range")
	}
	return nil
}

func ValidateStatus(s Status) error {
	if s.State != "online" && s.State != "offline" {
		return fmt.Errorf("unknown state %q", s.State)
	}
	return nil
}
```

- [ ] **Step 4: Run** — `go test -race ./pkg/protocol/...` → PASS.
- [ ] **Step 5: Commit** — `feat: add MQTT wire protocol with payload validation`

---

### Task 3: Event bus (`internal/bus`)

**Files:** Create `backend/internal/bus/bus.go`; Test `backend/internal/bus/bus_test.go`

**Interfaces:**
- Produces:
  ```go
  package bus
  type Envelope struct { Name string `json:"name"`; Payload any `json:"payload"`; At int64 `json:"at"`; Seq uint64 `json:"seq"` }
  type Bus struct{ /* … */ }
  func New(now func() time.Time) *Bus
  func (b *Bus) Publish(name string, payload any)       // assigns Seq (monotonic from 1) and At (unix ms)
  func (b *Bus) Subscribe(fn func(Envelope)) (unsubscribe func())
  func (b *Bus) Seq() uint64                             // last assigned seq
  // One device reading on the wire; identical to the frontend TelemetryFrame.
  type Frame struct { DeviceID string `json:"deviceId"`; Timestamp int64 `json:"timestamp"`; Values map[string]float64 `json:"values"`; Connected bool `json:"connected"`; Sequence uint64 `json:"sequence"` }
  type TelemetryBatch struct { Frames []Frame `json:"frames"`; Tick uint64 `json:"tick"`; EmittedAt int64 `json:"emittedAt"` }
  ```
  Event names used in Phase 1 (constants in `bus`): `EventTelemetryBatch = "device.telemetry.batch"`, `EventDevicePatch = "device.patch"`, `EventDeviceOnline = "device.online"`, `EventDeviceOffline = "device.offline"`, `EventStatusChanged = "device.status.changed"`, `EventProvisioned = "device.provisioned"`, `EventStreamSnapshot = "stream.snapshot"`, `EventStreamLagged = "stream.lagged"`.

Semantics (mirroring the TS bus): listeners run synchronously in subscription order; the listener list is snapshotted before dispatch; a panicking listener is recovered and logged, others still run.

- [ ] **Step 1: Failing test** — `internal/bus/bus_test.go`

```go
package bus

import (
	"sync"
	"testing"
	"time"
)

func fixedNow() time.Time { return time.UnixMilli(1000) }

func TestPublishAssignsSeqAndAt(t *testing.T) {
	b := New(fixedNow)
	var got []Envelope
	b.Subscribe(func(e Envelope) { got = append(got, e) })
	b.Publish("a", 1)
	b.Publish("b", 2)
	if len(got) != 2 || got[0].Seq != 1 || got[1].Seq != 2 || got[0].At != 1000 || got[1].Name != "b" {
		t.Fatalf("got %+v", got)
	}
	if b.Seq() != 2 {
		t.Fatalf("Seq() = %d", b.Seq())
	}
}

func TestPanickingListenerIsIsolated(t *testing.T) {
	b := New(fixedNow)
	b.Subscribe(func(Envelope) { panic("boom") })
	called := false
	b.Subscribe(func(Envelope) { called = true })
	b.Publish("x", nil)
	if !called {
		t.Fatal("second listener not called after first panicked")
	}
}

func TestUnsubscribeDuringDispatch(t *testing.T) {
	b := New(fixedNow)
	var unsub func()
	count := 0
	unsub = b.Subscribe(func(Envelope) { count++; unsub() })
	b.Subscribe(func(Envelope) { b.Subscribe(func(Envelope) {}) }) // subscribing mid-dispatch must not corrupt iteration
	b.Publish("x", nil)
	b.Publish("x", nil)
	if count != 1 {
		t.Fatalf("count = %d", count)
	}
}

func TestConcurrentPublishSeqUnique(t *testing.T) {
	b := New(time.Now)
	var mu sync.Mutex
	seen := map[uint64]bool{}
	b.Subscribe(func(e Envelope) { mu.Lock(); seen[e.Seq] = true; mu.Unlock() })
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); for j := 0; j < 100; j++ { b.Publish("x", j) } }()
	}
	wg.Wait()
	if len(seen) != 5000 {
		t.Fatalf("unique seqs = %d", len(seen))
	}
}
```

- [ ] **Step 2: Run** → FAIL.
- [ ] **Step 3: Implement** — `internal/bus/bus.go`

```go
// Package bus is the in-process event bus. Its Envelope is the wire format of the WebSocket stream.
package bus

import (
	"log/slog"
	"sync"
	"time"
)

const (
	EventTelemetryBatch = "device.telemetry.batch"
	EventDevicePatch    = "device.patch"
	EventDeviceOnline   = "device.online"
	EventDeviceOffline  = "device.offline"
	EventStatusChanged  = "device.status.changed"
	EventProvisioned    = "device.provisioned"
	EventStreamSnapshot = "stream.snapshot"
	EventStreamLagged   = "stream.lagged"
)

type Frame struct {
	DeviceID  string             `json:"deviceId"`
	Timestamp int64              `json:"timestamp"`
	Values    map[string]float64 `json:"values"`
	Connected bool               `json:"connected"`
	Sequence  uint64             `json:"sequence"`
}

type TelemetryBatch struct {
	Frames    []Frame `json:"frames"`
	Tick      uint64  `json:"tick"`
	EmittedAt int64   `json:"emittedAt"`
}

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

type Bus struct {
	now     func() time.Time
	mu      sync.Mutex // guards seq + subs; held during seq assignment so seq order == dispatch order per publisher
	seq     uint64
	nextID  uint64
	subs    []subscriber
}

func New(now func() time.Time) *Bus { return &Bus{now: now} }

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
```

- [ ] **Step 4: Run** `go test -race ./internal/bus/...` → PASS.
- [ ] **Step 5: Commit** — `feat: add typed in-process event bus`

---

### Task 4: Storage — migrations and repositories (`internal/store`)

**Files:**
- Create: `internal/store/migrations/00001_devices.sql`, `00002_telemetry.sql`, `00003_aggregates.sql`, `internal/store/migrate.go`, `internal/store/devices.go`, `internal/store/telemetry.go`, `internal/store/storetest/container.go`
- Test: `internal/store/store_test.go`

**Interfaces:**
- Consumes: `protocol.Metric`, `protocol.Location`
- Produces:
  ```go
  package store
  func Migrate(ctx context.Context, pool *pgxpool.Pool) error
  type Device struct {
      ID, Name, Type, Model, Firmware string
      Location protocol.Location
      Status string
      LastSeenAt *time.Time
      CreatedAt time.Time
  }
  type DeviceRepo struct{ /* pool */ }
  func NewDeviceRepo(pool *pgxpool.Pool) *DeviceRepo
  func (r *DeviceRepo) Upsert(ctx context.Context, d Device) error            // insert or update metadata; preserves created_at
  func (r *DeviceRepo) UpdateStatus(ctx context.Context, id, status string, lastSeen time.Time) error
  func (r *DeviceRepo) All(ctx context.Context) ([]Device, error)             // registry warm start
  type Row struct{ DeviceID string; TS time.Time; Metric protocol.Metric; Value float32 }
  type TelemetryRepo struct{ /* pool */ }
  func NewTelemetryRepo(pool *pgxpool.Pool) *TelemetryRepo
  func (r *TelemetryRepo) CopyRows(ctx context.Context, rows []Row) (int64, error)
  type Source int // SourceRaw, Source1m, Source1h
  type Bucket struct{ TS time.Time; Avg, Min, Max float64; Count int64 }
  func (r *TelemetryRepo) History(ctx context.Context, src Source, deviceID string, m protocol.Metric, from, to time.Time, width time.Duration) ([]Bucket, error)
  // storetest:
  func storetest.Start(t *testing.T) *pgxpool.Pool // timescale container + Migrate; t.Skip if Docker unavailable
  ```

Note on `CopyRows` and duplicates: COPY fails the whole batch on a primary-key conflict. `CopyRows` copies into a temp table then `INSERT … SELECT … ON CONFLICT DO NOTHING`, so a redelivered QoS-0 frame never poisons a batch.

- [ ] **Step 1: Migrations**

`00001_devices.sql`:
```sql
-- +goose Up
CREATE TABLE devices (
  id           text PRIMARY KEY,
  name         text NOT NULL,
  type         text NOT NULL,
  model        text NOT NULL,
  firmware     text NOT NULL,
  site         text NOT NULL DEFAULT '',
  city         text NOT NULL DEFAULT '',
  region       text NOT NULL DEFAULT '',
  lat          double precision NOT NULL,
  lng          double precision NOT NULL,
  status       text NOT NULL DEFAULT 'offline',
  last_seen_at timestamptz,
  created_at   timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX devices_status_idx ON devices (status);
CREATE INDEX devices_region_idx ON devices (region);
-- +goose Down
DROP TABLE devices;
```

`00002_telemetry.sql`:
```sql
-- +goose Up
CREATE EXTENSION IF NOT EXISTS timescaledb;
CREATE TABLE telemetry (
  device_id text        NOT NULL,
  ts        timestamptz NOT NULL,
  metric    smallint    NOT NULL,
  value     real        NOT NULL,
  PRIMARY KEY (device_id, metric, ts)
);
SELECT create_hypertable('telemetry', by_range('ts', INTERVAL '1 day'));
ALTER TABLE telemetry SET (timescaledb.compress, timescaledb.compress_segmentby = 'device_id, metric', timescaledb.compress_orderby = 'ts DESC');
SELECT add_compression_policy('telemetry', INTERVAL '2 days');
SELECT add_retention_policy('telemetry', INTERVAL '30 days');
-- +goose Down
DROP TABLE telemetry;
```

`00003_aggregates.sql` (continuous aggregates cannot run inside a transaction):
```sql
-- +goose NO TRANSACTION
-- +goose Up
CREATE MATERIALIZED VIEW telemetry_1m WITH (timescaledb.continuous) AS
  SELECT device_id, metric, time_bucket(INTERVAL '1 minute', ts) AS bucket,
         avg(value) AS avg, min(value) AS min, max(value) AS max, count(*) AS count, last(value, ts) AS last
  FROM telemetry GROUP BY device_id, metric, bucket WITH NO DATA;
SELECT add_continuous_aggregate_policy('telemetry_1m', start_offset => INTERVAL '3 hours', end_offset => INTERVAL '1 minute', schedule_interval => INTERVAL '1 minute');
CREATE MATERIALIZED VIEW telemetry_1h WITH (timescaledb.continuous) AS
  SELECT device_id, metric, time_bucket(INTERVAL '1 hour', ts) AS bucket,
         avg(value) AS avg, min(value) AS min, max(value) AS max, count(*) AS count, last(value, ts) AS last
  FROM telemetry GROUP BY device_id, metric, bucket WITH NO DATA;
SELECT add_continuous_aggregate_policy('telemetry_1h', start_offset => INTERVAL '3 days', end_offset => INTERVAL '1 hour', schedule_interval => INTERVAL '30 minutes');
-- +goose Down
DROP MATERIALIZED VIEW telemetry_1h;
DROP MATERIALIZED VIEW telemetry_1m;
```

Both aggregates are real-time aggregates (Timescale default `materialized_only=false` on 2.x < 2.13; set explicitly): append after each CREATE: `ALTER MATERIALIZED VIEW telemetry_1m SET (timescaledb.materialized_only = false);` (and for `_1h`) so freshly ingested data appears without waiting for the policy.

- [ ] **Step 2: Test container helper** — `internal/store/storetest/container.go`

```go
// Package storetest starts a disposable TimescaleDB for tests.
package storetest

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/testcontainers/testcontainers-go"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/EmekaNkwo/nexora/backend/internal/store"
)

func Start(t *testing.T) *pgxpool.Pool {
	t.Helper()
	testcontainers.SkipIfProviderIsNotHealthy(t)
	ctx := context.Background()
	c, err := tcpostgres.Run(ctx, "timescale/timescaledb:2.17.2-pg16",
		tcpostgres.WithDatabase("nexora"), tcpostgres.WithUsername("nexora"), tcpostgres.WithPassword("nexora"),
		testcontainers.WithWaitStrategy(wait.ForLog("database system is ready to accept connections").WithOccurrence(2).WithStartupTimeout(60*time.Second)))
	if err != nil {
		t.Fatalf("start timescale: %v", err)
	}
	t.Cleanup(func() { _ = testcontainers.TerminateContainer(c) })
	dsn, err := c.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := store.Migrate(ctx, pool); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return pool
}
```

- [ ] **Step 3: Failing test** — `internal/store/store_test.go` (package `store_test`)

```go
package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/EmekaNkwo/nexora/backend/internal/store"
	"github.com/EmekaNkwo/nexora/backend/internal/store/storetest"
	"github.com/EmekaNkwo/nexora/backend/pkg/protocol"
)

func TestDeviceRepo(t *testing.T) {
	pool := storetest.Start(t)
	ctx := context.Background()
	repo := store.NewDeviceRepo(pool)
	d := store.Device{ID: "LAG-1000", Name: "Lagos Cold Store 1", Type: "cold-storage-sensor", Model: "NX-CS40", Firmware: "2.4.1",
		Location: protocol.Location{Lat: 6.5, Lng: 3.4, Site: "Lagos Cold Storage", City: "Lagos", Region: "West Africa"}, Status: "online"}
	if err := repo.Upsert(ctx, d); err != nil {
		t.Fatal(err)
	}
	d.Firmware = "2.5.0"
	if err := repo.Upsert(ctx, d); err != nil {
		t.Fatal(err)
	}
	seen := time.UnixMilli(1_700_000_000_000).UTC()
	if err := repo.UpdateStatus(ctx, "LAG-1000", "offline", seen); err != nil {
		t.Fatal(err)
	}
	all, err := repo.All(ctx)
	if err != nil || len(all) != 1 {
		t.Fatalf("all=%v err=%v", all, err)
	}
	got := all[0]
	if got.Firmware != "2.5.0" || got.Status != "offline" || got.LastSeenAt == nil || !got.LastSeenAt.Equal(seen) || got.Location.City != "Lagos" {
		t.Fatalf("got %+v", got)
	}
}

func TestTelemetryCopyAndHistory(t *testing.T) {
	pool := storetest.Start(t)
	ctx := context.Background()
	repo := store.NewTelemetryRepo(pool)
	base := time.Now().UTC().Truncate(time.Minute).Add(-30 * time.Minute)
	var rows []store.Row
	for i := 0; i < 600; i++ { // 10 minutes at 1 Hz
		v := float32(4)
		if i == 300 {
			v = 48 // the spike a mean-only downsample would hide
		}
		rows = append(rows, store.Row{DeviceID: "LAG-1000", TS: base.Add(time.Duration(i) * time.Second), Metric: protocol.MetricTemperature, Value: v})
	}
	n, err := repo.CopyRows(ctx, rows)
	if err != nil || n != 600 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	// Redelivery of the same rows must not fail the batch.
	if _, err := repo.CopyRows(ctx, rows[:10]); err != nil {
		t.Fatalf("duplicate copy: %v", err)
	}
	buckets, err := repo.History(ctx, store.SourceRaw, "LAG-1000", protocol.MetricTemperature, base, base.Add(10*time.Minute), 5*time.Minute)
	if err != nil || len(buckets) != 2 {
		t.Fatalf("buckets=%v err=%v", buckets, err)
	}
	if buckets[1].Max != 48 || buckets[1].Min != 4 || buckets[0].Count != 300 {
		t.Fatalf("envelope lost: %+v", buckets)
	}
	agg, err := repo.History(ctx, store.Source1m, "LAG-1000", protocol.MetricTemperature, base, base.Add(10*time.Minute), 5*time.Minute)
	if err != nil || len(agg) != 2 || agg[1].Max != 48 {
		t.Fatalf("1m source: %v err=%v", agg, err)
	}
}
```

- [ ] **Step 4: Run** — `go test ./internal/store/...` → FAIL (undefined).
- [ ] **Step 5: Implement `migrate.go`**

```go
package store

import (
	"context"
	"embed"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
)

//go:embed migrations/*.sql
var migrations embed.FS

func Migrate(ctx context.Context, pool *pgxpool.Pool) error {
	db := stdlib.OpenDBFromPool(pool)
	defer db.Close()
	provider, err := goose.NewProvider(goose.DialectPostgres, db, mustSub(migrations, "migrations"))
	if err != nil {
		return fmt.Errorf("goose provider: %w", err)
	}
	if _, err := provider.Up(ctx); err != nil {
		return fmt.Errorf("migrate up: %w", err)
	}
	return nil
}
```
(`mustSub` = `fs.Sub` that panics on error — the embed path is a compile-time constant.)

- [ ] **Step 6: Implement `devices.go`**

```go
package store

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/EmekaNkwo/nexora/backend/pkg/protocol"
)

type Device struct {
	ID, Name, Type, Model, Firmware string
	Location                        protocol.Location
	Status                          string
	LastSeenAt                      *time.Time
	CreatedAt                       time.Time
}

type DeviceRepo struct{ pool *pgxpool.Pool }

func NewDeviceRepo(pool *pgxpool.Pool) *DeviceRepo { return &DeviceRepo{pool: pool} }

func (r *DeviceRepo) Upsert(ctx context.Context, d Device) error {
	_, err := r.pool.Exec(ctx, `
INSERT INTO devices (id, name, type, model, firmware, site, city, region, lat, lng, status)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)
ON CONFLICT (id) DO UPDATE SET name=EXCLUDED.name, type=EXCLUDED.type, model=EXCLUDED.model,
  firmware=EXCLUDED.firmware, site=EXCLUDED.site, city=EXCLUDED.city, region=EXCLUDED.region,
  lat=EXCLUDED.lat, lng=EXCLUDED.lng, status=EXCLUDED.status`,
		d.ID, d.Name, d.Type, d.Model, d.Firmware, d.Location.Site, d.Location.City, d.Location.Region, d.Location.Lat, d.Location.Lng, d.Status)
	if err != nil {
		return fmt.Errorf("upsert device %s: %w", d.ID, err)
	}
	return nil
}

func (r *DeviceRepo) UpdateStatus(ctx context.Context, id, status string, lastSeen time.Time) error {
	if _, err := r.pool.Exec(ctx, `UPDATE devices SET status=$2, last_seen_at=$3 WHERE id=$1`, id, status, lastSeen); err != nil {
		return fmt.Errorf("update status %s: %w", id, err)
	}
	return nil
}

func (r *DeviceRepo) All(ctx context.Context) ([]Device, error) {
	rows, err := r.pool.Query(ctx, `SELECT id, name, type, model, firmware, site, city, region, lat, lng, status, last_seen_at, created_at FROM devices ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("list devices: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Device, error) {
		var d Device
		err := row.Scan(&d.ID, &d.Name, &d.Type, &d.Model, &d.Firmware, &d.Location.Site, &d.Location.City, &d.Location.Region,
			&d.Location.Lat, &d.Location.Lng, &d.Status, &d.LastSeenAt, &d.CreatedAt)
		return d, err
	})
}
```

- [ ] **Step 7: Implement `telemetry.go`**

```go
package store

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/EmekaNkwo/nexora/backend/pkg/protocol"
)

type Row struct {
	DeviceID string
	TS       time.Time
	Metric   protocol.Metric
	Value    float32
}

type Source int

const (
	SourceRaw Source = iota
	Source1m
	Source1h
)

type Bucket struct {
	TS       time.Time
	Avg      float64
	Min, Max float64
	Count    int64
}

type TelemetryRepo struct{ pool *pgxpool.Pool }

func NewTelemetryRepo(pool *pgxpool.Pool) *TelemetryRepo { return &TelemetryRepo{pool: pool} }

func (r *TelemetryRepo) CopyRows(ctx context.Context, rows []Row) (int64, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `CREATE TEMP TABLE telemetry_in (LIKE telemetry INCLUDING DEFAULTS) ON COMMIT DROP`); err != nil {
		return 0, fmt.Errorf("temp table: %w", err)
	}
	if _, err := tx.CopyFrom(ctx, pgx.Identifier{"telemetry_in"}, []string{"device_id", "ts", "metric", "value"},
		pgx.CopyFromSlice(len(rows), func(i int) ([]any, error) {
			return []any{rows[i].DeviceID, rows[i].TS, int16(rows[i].Metric), rows[i].Value}, nil
		})); err != nil {
		return 0, fmt.Errorf("copy: %w", err)
	}
	tag, err := tx.Exec(ctx, `INSERT INTO telemetry SELECT * FROM telemetry_in ON CONFLICT DO NOTHING`)
	if err != nil {
		return 0, fmt.Errorf("insert: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("commit: %w", err)
	}
	return tag.RowsAffected(), nil
}

// Re-bucketing an aggregate must combine min-of-mins, max-of-maxes and a count-weighted mean.
var historySQL = map[Source]string{
	SourceRaw: `SELECT time_bucket($5::interval, ts) AS b, avg(value), min(value), max(value), count(*)
	            FROM telemetry WHERE device_id=$1 AND metric=$2 AND ts >= $3 AND ts < $4 GROUP BY b ORDER BY b`,
	Source1m: `SELECT time_bucket($5::interval, bucket) AS b, sum(avg*count)/sum(count), min(min), max(max), sum(count)::bigint
	           FROM telemetry_1m WHERE device_id=$1 AND metric=$2 AND bucket >= $3 AND bucket < $4 GROUP BY b ORDER BY b`,
	Source1h: `SELECT time_bucket($5::interval, bucket) AS b, sum(avg*count)/sum(count), min(min), max(max), sum(count)::bigint
	           FROM telemetry_1h WHERE device_id=$1 AND metric=$2 AND bucket >= $3 AND bucket < $4 GROUP BY b ORDER BY b`,
}

func (r *TelemetryRepo) History(ctx context.Context, src Source, deviceID string, m protocol.Metric, from, to time.Time, width time.Duration) ([]Bucket, error) {
	q, ok := historySQL[src]
	if !ok {
		return nil, fmt.Errorf("unknown source %d", src)
	}
	rows, err := r.pool.Query(ctx, q, deviceID, int16(m), from, to, width)
	if err != nil {
		return nil, fmt.Errorf("history query: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Bucket, error) {
		var b Bucket
		err := row.Scan(&b.TS, &b.Avg, &b.Min, &b.Max, &b.Count)
		return b, err
	})
}
```

- [ ] **Step 8: Deps + run** — `go get github.com/jackc/pgx/v5 github.com/pressly/goose/v3 github.com/testcontainers/testcontainers-go github.com/testcontainers/testcontainers-go/modules/postgres && go mod tidy && go test -race ./internal/store/...` → PASS (needs Docker running).
- [ ] **Step 9: Commit** — `feat: add Timescale schema, migrations and pgx repositories`

---

### Task 5: Telemetry batcher (`internal/telemetry/batcher.go`)

**Files:** Create `internal/telemetry/batcher.go`; Test `internal/telemetry/batcher_test.go`

**Interfaces:**
- Consumes: `store.Row`
- Produces:
  ```go
  package telemetry
  type RowWriter interface { CopyRows(ctx context.Context, rows []store.Row) (int64, error) }
  type BatcherConfig struct { FlushInterval time.Duration; MaxBatch, QueueCap int; RetryBase, RetryMax time.Duration }
  func DefaultBatcherConfig() BatcherConfig // 500ms, 5000, 50000, 200ms, 10s
  type BatcherStats struct{ Enqueued, Dropped, Written, Failures uint64; QueueDepth int }
  type Batcher struct{ /* … */ }
  func NewBatcher(w RowWriter, cfg BatcherConfig) *Batcher
  func (b *Batcher) Enqueue(rows []store.Row) (accepted int) // non-blocking; drops newest when full
  func (b *Batcher) Run(ctx context.Context) error           // returns after ctx done AND final flush
  func (b *Batcher) Stats() BatcherStats
  ```

Behaviour: `Run` loops on a ticker; flushes when ticker fires or pending ≥ `MaxBatch`. On write error it retries the *same* batch with exponential backoff (`RetryBase`·2ⁿ capped at `RetryMax`) while `Enqueue` keeps filling the queue up to `QueueCap`. On ctx cancel: drain the queue and do one final flush using a fresh `context.WithTimeout(context.Background(), 5*time.Second)`.

- [ ] **Step 1: Failing test**

```go
package telemetry

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/EmekaNkwo/nexora/backend/internal/store"
)

type fakeWriter struct {
	mu      sync.Mutex
	batches [][]store.Row
	failN   int
}

func (f *fakeWriter) CopyRows(_ context.Context, rows []store.Row) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failN > 0 {
		f.failN--
		return 0, errors.New("db down")
	}
	f.batches = append(f.batches, append([]store.Row(nil), rows...))
	return int64(len(rows)), nil
}

func (f *fakeWriter) total() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, b := range f.batches {
		n += len(b)
	}
	return n
}

func rows(n int) []store.Row {
	out := make([]store.Row, n)
	for i := range out {
		out[i] = store.Row{DeviceID: "D", TS: time.UnixMilli(int64(i)), Metric: 1, Value: float32(i)}
	}
	return out
}

func cfg() BatcherConfig {
	return BatcherConfig{FlushInterval: 20 * time.Millisecond, MaxBatch: 100, QueueCap: 1000, RetryBase: time.Millisecond, RetryMax: 5 * time.Millisecond}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met")
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func TestFlushOnInterval(t *testing.T) {
	w := &fakeWriter{}
	b := NewBatcher(w, cfg())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go b.Run(ctx)
	b.Enqueue(rows(10))
	waitFor(t, func() bool { return w.total() == 10 })
}

func TestBatchesNeverExceedMax(t *testing.T) {
	w := &fakeWriter{}
	b := NewBatcher(w, cfg())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go b.Run(ctx)
	b.Enqueue(rows(350))
	waitFor(t, func() bool { return w.total() == 350 })
	for _, batch := range w.batches {
		if len(batch) > 100 {
			t.Fatalf("batch of %d", len(batch))
		}
	}
}

func TestDropsNewestWhenFull(t *testing.T) {
	b := NewBatcher(&fakeWriter{}, cfg()) // not running: nothing drains
	if got := b.Enqueue(rows(1500)); got != 1000 {
		t.Fatalf("accepted %d", got)
	}
	if s := b.Stats(); s.Dropped != 500 || s.QueueDepth != 1000 {
		t.Fatalf("stats %+v", s)
	}
}

func TestRetriesThenSucceeds(t *testing.T) {
	w := &fakeWriter{failN: 3}
	b := NewBatcher(w, cfg())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go b.Run(ctx)
	b.Enqueue(rows(5))
	waitFor(t, func() bool { return w.total() == 5 })
	if s := b.Stats(); s.Failures != 3 || s.Written != 5 {
		t.Fatalf("stats %+v", s)
	}
}

func TestFinalFlushOnShutdown(t *testing.T) {
	w := &fakeWriter{}
	c := cfg()
	c.FlushInterval = time.Hour
	b := NewBatcher(w, c)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = b.Run(ctx); close(done) }()
	b.Enqueue(rows(42))
	cancel()
	<-done
	if w.total() != 42 {
		t.Fatalf("flushed %d", w.total())
	}
}
```

- [ ] **Step 2: Run** → FAIL.
- [ ] **Step 3: Implement**

```go
// Package telemetry owns the write path (batcher) and read-path helpers (history) for telemetry.
package telemetry

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/EmekaNkwo/nexora/backend/internal/store"
)

type RowWriter interface {
	CopyRows(ctx context.Context, rows []store.Row) (int64, error)
}

type BatcherConfig struct {
	FlushInterval       time.Duration
	MaxBatch, QueueCap  int
	RetryBase, RetryMax time.Duration
}

func DefaultBatcherConfig() BatcherConfig {
	return BatcherConfig{FlushInterval: 500 * time.Millisecond, MaxBatch: 5000, QueueCap: 50000, RetryBase: 200 * time.Millisecond, RetryMax: 10 * time.Second}
}

type BatcherStats struct {
	Enqueued, Dropped, Written, Failures uint64
	QueueDepth                           int
}

type Batcher struct {
	w     RowWriter
	cfg   BatcherConfig
	mu    sync.Mutex
	queue []store.Row
	stats BatcherStats
	kick  chan struct{}
}

func NewBatcher(w RowWriter, cfg BatcherConfig) *Batcher {
	return &Batcher{w: w, cfg: cfg, kick: make(chan struct{}, 1)}
}

func (b *Batcher) Enqueue(rows []store.Row) int {
	b.mu.Lock()
	room := b.cfg.QueueCap - len(b.queue)
	accepted := min(max(room, 0), len(rows))
	b.queue = append(b.queue, rows[:accepted]...)
	b.stats.Enqueued += uint64(accepted)
	b.stats.Dropped += uint64(len(rows) - accepted)
	full := len(b.queue) >= b.cfg.MaxBatch
	b.mu.Unlock()
	if full {
		select {
		case b.kick <- struct{}{}:
		default:
		}
	}
	return accepted
}

func (b *Batcher) Stats() BatcherStats {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.stats
	s.QueueDepth = len(b.queue)
	return s
}

func (b *Batcher) take() []store.Row {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := min(len(b.queue), b.cfg.MaxBatch)
	if n == 0 {
		return nil
	}
	batch := append([]store.Row(nil), b.queue[:n]...)
	b.queue = append(b.queue[:0:0], b.queue[n:]...)
	return batch
}

func (b *Batcher) Run(ctx context.Context) error {
	ticker := time.NewTicker(b.cfg.FlushInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			final, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			for batch := b.take(); batch != nil; batch = b.take() {
				if !b.write(final, batch) {
					break
				}
			}
			return nil
		case <-ticker.C:
		case <-b.kick:
		}
		for batch := b.take(); batch != nil; batch = b.take() {
			if !b.write(ctx, batch) {
				break
			}
		}
	}
}

// write retries with backoff until success or ctx is done; returns false if it gave up.
func (b *Batcher) write(ctx context.Context, batch []store.Row) bool {
	delay := b.cfg.RetryBase
	for {
		n, err := b.w.CopyRows(ctx, batch)
		if err == nil {
			b.mu.Lock()
			b.stats.Written += uint64(n)
			b.mu.Unlock()
			return true
		}
		b.mu.Lock()
		b.stats.Failures++
		b.mu.Unlock()
		slog.Warn("telemetry flush failed; retrying", "rows", len(batch), "retry_in", delay, "err", err)
		select {
		case <-ctx.Done():
			b.mu.Lock()
			b.stats.Dropped += uint64(len(batch))
			b.mu.Unlock()
			return false
		case <-time.After(delay):
		}
		delay = min(delay*2, b.cfg.RetryMax)
	}
}
```

- [ ] **Step 4: Run** `go test -race ./internal/telemetry/...` → PASS.
- [ ] **Step 5: Commit** — `feat: add bounded telemetry batcher with retry and final flush`

---

### Task 6: History source selection (`internal/telemetry/history.go`)

**Files:** Create `internal/telemetry/history.go`; Test `internal/telemetry/history_test.go`

**Interfaces:**
- Produces:
  ```go
  func SourceFor(span time.Duration) store.Source          // ≤2h raw, ≤72h 1m, else 1h
  func BucketWidth(span time.Duration, buckets int, src store.Source) time.Duration // ceil(span/buckets), floored at the source grain (1s raw, 1m, 1h)
  type Point struct { Timestamp int64 `json:"timestamp"`; Value, Min, Max float64; Count int64 } // json: value,min,max,count — matches frontend AggregatedPoint
  func ToPoints(bs []store.Bucket) []Point
  ```

- [ ] **Step 1: Failing test**

```go
package telemetry

import (
	"testing"
	"time"

	"github.com/EmekaNkwo/nexora/backend/internal/store"
)

func TestSourceFor(t *testing.T) {
	cases := map[time.Duration]store.Source{
		time.Hour: store.SourceRaw, 2 * time.Hour: store.SourceRaw, 2*time.Hour + time.Second: store.Source1m,
		72 * time.Hour: store.Source1m, 73 * time.Hour: store.Source1h, 30 * 24 * time.Hour: store.Source1h,
	}
	for span, want := range cases {
		if got := SourceFor(span); got != want {
			t.Errorf("SourceFor(%v) = %v, want %v", span, got, want)
		}
	}
}

func TestBucketWidth(t *testing.T) {
	if w := BucketWidth(time.Hour, 120, store.SourceRaw); w != 30*time.Second {
		t.Errorf("1H/120 = %v", w)
	}
	if w := BucketWidth(time.Hour, 10000, store.SourceRaw); w != time.Second {
		t.Errorf("floor raw = %v", w)
	}
	if w := BucketWidth(6*time.Hour, 1000, store.Source1m); w != time.Minute {
		t.Errorf("floor 1m = %v", w)
	}
	if w := BucketWidth(30*24*time.Hour, 180, store.Source1h); w != 4*time.Hour {
		t.Errorf("30D/180 = %v", w)
	}
}

func TestToPoints(t *testing.T) {
	ts := time.UnixMilli(5000)
	p := ToPoints([]store.Bucket{{TS: ts, Avg: 4, Min: 3, Max: 48, Count: 60}})
	if len(p) != 1 || p[0] != (Point{Timestamp: 5000, Value: 4, Min: 3, Max: 48, Count: 60}) {
		t.Fatalf("%+v", p)
	}
}
```

- [ ] **Step 2: Run** → FAIL. **Step 3: Implement**

```go
package telemetry

import (
	"time"

	"github.com/EmekaNkwo/nexora/backend/internal/store"
)

func SourceFor(span time.Duration) store.Source {
	switch {
	case span <= 2*time.Hour:
		return store.SourceRaw
	case span <= 72*time.Hour:
		return store.Source1m
	default:
		return store.Source1h
	}
}

var grain = map[store.Source]time.Duration{store.SourceRaw: time.Second, store.Source1m: time.Minute, store.Source1h: time.Hour}

func BucketWidth(span time.Duration, buckets int, src store.Source) time.Duration {
	g := grain[src]
	w := (span + time.Duration(buckets) - 1) / time.Duration(buckets)
	if w < g {
		return g
	}
	return (w + g - 1) / g * g // round up to a whole number of grains
}

type Point struct {
	Timestamp int64   `json:"timestamp"`
	Value     float64 `json:"value"`
	Min       float64 `json:"min"`
	Max       float64 `json:"max"`
	Count     int64   `json:"count"`
}

func ToPoints(bs []store.Bucket) []Point {
	out := make([]Point, len(bs))
	for i, b := range bs {
		out[i] = Point{Timestamp: b.TS.UnixMilli(), Value: b.Avg, Min: b.Min, Max: b.Max, Count: b.Count}
	}
	return out
}
```

- [ ] **Step 4: Run** → PASS. **Step 5: Commit** — `feat: add history source selection and bucket sizing`

---

### Task 7: Device registry and gap sweep (`internal/device`)

**Files:** Create `internal/device/registry.go`, `internal/device/sweeper.go`; Test `internal/device/registry_test.go`, `internal/device/sweeper_test.go`

**Interfaces:**
- Consumes: `bus.Bus` (via a `Publisher` interface), `protocol.Hello/Status/Reading`, `store.Device`
- Produces:
  ```go
  package device
  type Publisher interface{ Publish(name string, payload any) }
  type StatusWriter interface{ UpdateStatus(ctx context.Context, id, status string, lastSeen time.Time) error; Upsert(ctx context.Context, d store.Device) error }
  // Wire view of a device; JSON field names match the frontend Device type where they overlap.
  type View struct {
      ID string `json:"id"`; Name string `json:"name"`; Type string `json:"type"`; Model string `json:"model"`
      Firmware string `json:"firmwareVersion"`; Location protocol.Location `json:"location"`
      Status string `json:"status"`; LastSeen int64 `json:"lastSeen"`; Latest map[string]float64 `json:"latest"`; Seq uint64 `json:"-"`
  }
  type Registry struct{ /* … */ }
  func NewRegistry(pub Publisher, w StatusWriter, now func() time.Time) *Registry
  func (r *Registry) Load(devs []store.Device)                                   // warm start, no events
  func (r *Registry) Hello(ctx context.Context, id string, h protocol.Hello) error // upsert; emits device.provisioned if new, else device.patch
  func (r *Registry) Status(ctx context.Context, id string, s protocol.Status)   // emits device.online/offline + device.status.changed
  func (r *Registry) Observe(id string, seq uint64, ts time.Time, rs []protocol.Reading) error // returns *protocol.ValidationError{ReasonUnknownDevice|ReasonStaleSeq}; updates latest+lastSeen; if offline → online
  func (r *Registry) Get(id string) (View, bool)
  func (r *Registry) List() []View                                               // copies, sorted by ID
  func (r *Registry) MarkStale(cutoff time.Time) []string                        // online devices with lastSeen < cutoff → offline("signal-loss"); returns ids
  // sweeper.go
  func RunSweeper(ctx context.Context, r *Registry, interval, reportInterval time.Duration, now func() time.Time) // every interval: MarkStale(now - 3*reportInterval)
  ```
  Event payloads (must match `frontend/src/types/events.ts`):
  - `device.online`: `{deviceId, at}`; `device.offline`: `{deviceId, at, reason}` (reason ∈ `signal-loss|power|network-outage|injected`; map any other status reason to `signal-loss`)
  - `device.status.changed`: `{deviceId, from, to, at, reason}`
  - `device.provisioned`: `{device: View}`
  - `device.patch`: `{patches: [Patch]}` where `type Patch struct { ID string `json:"id"`; Status string `json:"status,omitempty"`; LastSeen int64 `json:"lastSeen,omitempty"`; FirmwareVersion string `json:"firmwareVersion,omitempty"`; Location *protocol.Location `json:"location,omitempty"` }` — a subset of the frontend `DevicePatch` (`frontend/src/types/device.ts:222`), same field names. Telemetry values travel in `device.telemetry.batch`, not in patches.

Status persistence goes through `StatusWriter` on a background goroutine (`go func(){ ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second); … }()` with errors logged) — never on the MQTT handler's path. All registry state is guarded by one `sync.RWMutex`; `List/Get` return deep copies (copy `Latest` map).

- [ ] **Step 1: Failing tests** — `registry_test.go`

```go
package device

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/EmekaNkwo/nexora/backend/internal/store"
	"github.com/EmekaNkwo/nexora/backend/pkg/protocol"
)

type recorder struct {
	mu     sync.Mutex
	events []string
}

func (r *recorder) Publish(name string, _ any) { r.mu.Lock(); r.events = append(r.events, name); r.mu.Unlock() }
func (r *recorder) names() []string        { r.mu.Lock(); defer r.mu.Unlock(); return append([]string(nil), r.events...) }

type nopWriter struct{}

func (nopWriter) UpdateStatus(context.Context, string, string, time.Time) error { return nil }
func (nopWriter) Upsert(context.Context, store.Device) error                    { return nil }

var hello = protocol.Hello{Type: "cold-storage-sensor", Model: "NX-CS40", Firmware: "2.4.1",
	Location: protocol.Location{Lat: 6.5, Lng: 3.4, City: "Lagos"}}

func newReg(now time.Time) (*Registry, *recorder) {
	rec := &recorder{}
	return NewRegistry(rec, nopWriter{}, func() time.Time { return now }), rec
}

func TestHelloProvisionsOnceThenPatches(t *testing.T) {
	r, rec := newReg(time.UnixMilli(1000))
	ctx := context.Background()
	if err := r.Hello(ctx, "LAG-1000", hello); err != nil {
		t.Fatal(err)
	}
	if err := r.Hello(ctx, "LAG-1000", hello); err != nil {
		t.Fatal(err)
	}
	got := rec.names()
	if len(got) != 2 || got[0] != "device.provisioned" || got[1] != "device.patch" {
		t.Fatalf("events %v", got)
	}
}

func TestObserveUnknownAndStale(t *testing.T) {
	r, _ := newReg(time.UnixMilli(1000))
	var ve *protocol.ValidationError
	if err := r.Observe("NOPE", 1, time.UnixMilli(1000), nil); !errors.As(err, &ve) || ve.Reason != protocol.ReasonUnknownDevice {
		t.Fatalf("err %v", err)
	}
	_ = r.Hello(context.Background(), "LAG-1000", hello)
	reading := []protocol.Reading{{Metric: protocol.MetricTemperature, Value: 4.2}}
	if err := r.Observe("LAG-1000", 5, time.UnixMilli(1000), reading); err != nil {
		t.Fatal(err)
	}
	if err := r.Observe("LAG-1000", 5, time.UnixMilli(1001), reading); !errors.As(err, &ve) || ve.Reason != protocol.ReasonStaleSeq {
		t.Fatalf("dup seq err %v", err)
	}
	v, _ := r.Get("LAG-1000")
	if v.Latest["temperature"] != 4.2 || v.LastSeen != 1000 {
		t.Fatalf("view %+v", v)
	}
}

func TestStatusTransitionsEmitOnlyOnChange(t *testing.T) {
	r, rec := newReg(time.UnixMilli(1000))
	ctx := context.Background()
	_ = r.Hello(ctx, "LAG-1000", hello)
	r.Status(ctx, "LAG-1000", protocol.Status{State: "online", TS: 1000})
	r.Status(ctx, "LAG-1000", protocol.Status{State: "online", TS: 1001})
	r.Status(ctx, "LAG-1000", protocol.Status{State: "offline", Reason: "signal-loss", TS: 1002})
	want := []string{"device.provisioned", "device.online", "device.status.changed", "device.offline", "device.status.changed"}
	got := rec.names()
	if len(got) != len(want) {
		t.Fatalf("events %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("events %v", got)
		}
	}
}

func TestMarkStale(t *testing.T) {
	now := time.UnixMilli(100_000)
	r, _ := newReg(now)
	ctx := context.Background()
	for _, id := range []string{"A-1", "B-1"} {
		_ = r.Hello(ctx, id, hello)
		r.Status(ctx, id, protocol.Status{State: "online"})
	}
	_ = r.Observe("A-1", 1, time.UnixMilli(99_000), []protocol.Reading{{Metric: 1, Value: 1}})
	_ = r.Observe("B-1", 1, time.UnixMilli(50_000), []protocol.Reading{{Metric: 1, Value: 1}})
	ids := r.MarkStale(time.UnixMilli(94_000))
	if len(ids) != 1 || ids[0] != "B-1" {
		t.Fatalf("stale %v", ids)
	}
	if v, _ := r.Get("B-1"); v.Status != "offline" {
		t.Fatalf("B-1 status %s", v.Status)
	}
}

func TestListReturnsCopies(t *testing.T) {
	r, _ := newReg(time.UnixMilli(1000))
	_ = r.Hello(context.Background(), "LAG-1000", hello)
	_ = r.Observe("LAG-1000", 1, time.UnixMilli(1000), []protocol.Reading{{Metric: 1, Value: 4}})
	l := r.List()
	l[0].Latest["temperature"] = 99
	if v, _ := r.Get("LAG-1000"); v.Latest["temperature"] != 4 {
		t.Fatal("List leaked internal map")
	}
}
```

`sweeper_test.go`: start `RunSweeper` with `interval=5ms`, `reportInterval=10ms`, a device last seen at t0 and a `now` func returning t0+100ms; assert the device becomes `offline` within 1 s; cancel ctx and assert the goroutine returns.

- [ ] **Step 2: Run** → FAIL. **Step 3: Implement** `registry.go` and `sweeper.go` to the interface above. Names default to `"{Type label} {id}"` — use `h.Location.Site + " " + id` when the site is set, else `id`. **Step 4: Run** `go test -race ./internal/device/...` → PASS. **Step 5: Commit** — `feat: add device registry with status derivation and gap sweep`

---

### Task 8: MQTT ingest (`internal/ingest`)

**Files:** Create `internal/ingest/handler.go`, `internal/ingest/mqtt.go`; Test `internal/ingest/handler_test.go`

**Interfaces:**
- Consumes: `protocol.*`, `device.Registry` (via interface), `telemetry.Batcher.Enqueue`, `bus.Frame`, `metrics.Ingest` (via `DropCounter`)
- Produces:
  ```go
  package ingest
  type Registry interface {
      Hello(ctx context.Context, id string, h protocol.Hello) error
      Status(ctx context.Context, id string, s protocol.Status)
      Observe(id string, seq uint64, ts time.Time, rs []protocol.Reading) error
  }
  type Enqueuer interface{ Enqueue(rows []store.Row) int }
  type DropCounter interface{ Drop(reason protocol.DropReason) }
  type Handler struct{ /* … */ }
  func NewHandler(reg Registry, q Enqueuer, drops DropCounter, now func() time.Time) *Handler
  func (h *Handler) Handle(ctx context.Context, topic string, payload []byte) // never panics; recovers and counts "panic"
  func (h *Handler) Drain() []bus.Frame                                          // frames since last Drain (for the stream coalescer)
  func Subscribe(ctx context.Context, url string, h *Handler) (*autopaho.ConnectionManager, error) // client id "nexora-server-<hostname>", subscriptions: prefix+"+/hello" QoS1, "+/status" QoS1, "+/telemetry" QoS0
  ```
  The handler does **not** publish one bus event per frame. It accumulates `Frame`s; the stream hub (Task 9) calls `Drain` every 250 ms and publishes one `device.telemetry.batch` with a `bus.TelemetryBatch`.

- [ ] **Step 1: Failing test** — cover: valid telemetry → rows enqueued (one per reading, `Value` as float32, `TS` from frame) and one `Frame` in `Drain()`; bad JSON → `Drop("bad_json")`; bad topic → `Drop("bad_topic")`; unknown device (registry returns `*ValidationError{ReasonUnknownDevice}`) → drop counted, nothing enqueued; hello with invalid type → `Drop("bad_value")`, registry not called; status payload routed to `Registry.Status`; `Drain` twice returns frames once. Use fakes for the three interfaces (record calls under a mutex).

```go
func TestTelemetryEnqueuesAndBuffersFrame(t *testing.T) {
	reg, q, drops := &fakeReg{}, &fakeQueue{}, &fakeDrops{}
	now := time.UnixMilli(1_700_000_000_000)
	h := NewHandler(reg, q, drops, func() time.Time { return now })
	payload := fmt.Sprintf(`{"seq":1,"ts":%d,"values":{"temperature":4.2,"battery":88}}`, now.UnixMilli())
	h.Handle(context.Background(), protocol.Topic("LAG-1000", protocol.KindTelemetry), []byte(payload))
	if len(q.rows) != 2 {
		t.Fatalf("rows %v", q.rows)
	}
	frames := h.Drain()
	if len(frames) != 1 || frames[0].DeviceID != "LAG-1000" || !frames[0].Connected || frames[0].Values["battery"] != 88 {
		t.Fatalf("frames %+v", frames)
	}
	if len(h.Drain()) != 0 {
		t.Fatal("Drain returned frames twice")
	}
	if len(drops.reasons) != 0 {
		t.Fatalf("drops %v", drops.reasons)
	}
}
```
(plus one table-driven test for the drop cases listed above).

- [ ] **Step 2: Run** → FAIL.
- [ ] **Step 3: Implement `handler.go`** — `Handle`: `defer recover → drops.Drop("panic")`; `ParseTopic` → on err `Drop(ReasonBadTopic)`; switch kind: decode JSON (`ReasonBadJSON`), validate (`ValidateHello` → `ReasonBadValue`; `ValidateTelemetry` returns `*ValidationError` → `Drop(ve.Reason)`), call registry; for telemetry, on `Observe` error with `*ValidationError` drop by its reason, else build rows and `Frame`, append frame under mutex. `Drain` swaps the slice under the mutex and returns the old one.
- [ ] **Step 4: Implement `mqtt.go`** with `autopaho.NewConnection` (`ServerUrls`, `KeepAlive: 30`, `CleanStartOnInitialConnection: false`, `SessionExpiryInterval: 60`, `OnConnectionUp` → subscribe to the three filters, `ClientConfig.OnPublishReceived` → `h.Handle(ctx, pr.Packet.Topic, pr.Packet.Payload)`). Wait for `AwaitConnection` with a 10 s timeout and return a wrapped error if it fails. This is exercised by the integration test (Task 17), not unit-tested.
- [ ] **Step 5: Run** `go get github.com/eclipse/paho.golang && go test -race ./internal/ingest/...` → PASS. **Step 6: Commit** — `feat: add MQTT ingest handler and subscription`

---

### Task 9: WebSocket stream hub (`internal/stream`)

**Files:** Create `internal/stream/hub.go`, `internal/stream/client.go`; Test `internal/stream/hub_test.go`

**Interfaces:**
- Consumes: `bus.Bus`, `bus.Envelope`, `bus.Frame`, `bus.TelemetryBatch`, `device.View` (via `Snapshotter`)
- Produces:
  ```go
  package stream
  type FrameSource interface{ Drain() []bus.Frame }
  type Snapshotter interface{ List() []device.View }
  type Config struct{ Coalesce time.Duration; ClientQueue int; LagLimit time.Duration; AllowedOrigins []string }
  func DefaultConfig(origins []string) Config // 250ms, 256, 10s
  type Hub struct{ /* … */ }
  func NewHub(b *bus.Bus, frames FrameSource, snap Snapshotter, cfg Config) *Hub
  func (h *Hub) Run(ctx context.Context)                       // ticker: drain frames → b.Publish(EventTelemetryBatch, bus.TelemetryBatch{…}) when non-empty; closes all clients (1001) on ctx done
  func (h *Hub) ServeHTTP(w http.ResponseWriter, r *http.Request) // websocket.Accept with OriginPatterns; register client
  func (h *Hub) ClientCount() int
  ```
  Hub subscribes to the bus in `NewHub`; each bus envelope is offered to every client's buffered channel **non-blocking**. On a full channel: count a drop for that client, mark `laggedSince` if unset, and (once per lag episode) enqueue — replacing the oldest queued item — a `stream.lagged` envelope `{dropped, since}`. The client writer closes the connection with `websocket.StatusPolicyViolation` (1008) once `now - laggedSince > LagLimit`; `laggedSince` resets when the queue drains to empty. On connect the first message written is `{name:"stream.snapshot", payload:{devices: snap.List(), seq: b.Seq()}, at, seq}` built directly (not via the bus, so other clients don't receive it).

- [ ] **Step 1: Failing tests** using `httptest.NewServer(hub)` and `websocket.Dial`:
  1. First message is `stream.snapshot` containing the snapshotter's devices.
  2. After `b.Publish("device.online", …)` the client reads that envelope with increasing `seq`.
  3. `Run` with a `FrameSource` returning 3 frames publishes exactly one `device.telemetry.batch` with 3 frames; an empty drain publishes nothing.
  4. Slow client: `ClientQueue: 4`, `LagLimit: 50ms`; publish 100 envelopes without reading; assert the client eventually receives a `stream.lagged` envelope or a close with status 1008.
  5. Disallowed origin (`Origin: http://evil.test`) → dial fails with 403.
  6. Cancelling `Run`'s ctx closes the client with status 1001 and `ClientCount()` returns 0.

- [ ] **Step 2: Run** → FAIL. **Step 3: Implement** (`go get github.com/coder/websocket`). Writes use `wsjson.Write` with a 5 s per-write timeout; the reader loop only discards client messages (`CloseRead`). **Step 4: Run** `go test -race ./internal/stream/...` → PASS. **Step 5: Commit** — `feat: add WebSocket hub with coalescing and backpressure`

---

### Task 10: REST API (`internal/httpapi`) and metrics (`internal/metrics`)

**Files:** Create `internal/httpapi/router.go`, `devices.go`, `respond.go`, `internal/metrics/metrics.go`; Test `internal/httpapi/devices_test.go`, `internal/metrics/metrics_test.go`

**Interfaces:**
- Consumes: `device.View`, `telemetry.SourceFor/BucketWidth/ToPoints/Point`, `store.Source/Bucket`, `protocol.MetricFromKey`
- Produces:
  ```go
  package httpapi
  type Devices interface{ List() []device.View; Get(id string) (device.View, bool) }
  type History interface{ History(ctx context.Context, src store.Source, id string, m protocol.Metric, from, to time.Time, w time.Duration) ([]store.Bucket, error) }
  type Readiness interface{ Ready(ctx context.Context) error }
  type Deps struct{ Devices Devices; History History; Ready Readiness; Stream http.Handler; Metrics http.Handler; Now func() time.Time }
  func NewRouter(d Deps) http.Handler
  // routes: GET /api/v1/devices, GET /api/v1/devices/{id}, GET /api/v1/devices/{id}/telemetry, GET /healthz, GET /readyz, GET /metrics, GET /ws
  // middleware: recover (500 envelope, logs stack), request log (slog: method, path, status, dur), CORS for AllowedOrigins on /api/*
  package metrics
  type Ingest struct{ /* prometheus counters */ }
  func NewIngest(reg prometheus.Registerer) *Ingest
  func (m *Ingest) Drop(reason protocol.DropReason)   // nexora_ingest_dropped_total{reason}
  func (m *Ingest) Frame()                            // nexora_ingest_frames_total
  func RegisterBatcher(reg prometheus.Registerer, stats func() telemetry.BatcherStats) // GaugeFuncs: queue depth, written, failures
  func RegisterHub(reg prometheus.Registerer, clients func() int)                     // nexora_ws_clients
  ```
  `GET /devices` query: `status`, `type`, `region` (exact), `q` (case-insensitive substring of id/name/site), `sort` ∈ `id|name|status|lastSeen` (prefix `-` for desc, default `id`), `limit` 1–200 (default 50), `cursor` = opaque base64 of the last item's sort key + id. Response `meta: {nextCursor, total}`.
  `GET /devices/{id}/telemetry` query: `metric` (required, a `MetricKey`), `from`/`to` (Unix ms; default `to=now`, `from=to-1h`; `from<to`; span ≤ 31 d), `buckets` 1–1000 (default 144). Response `data: {deviceId, metric, source:"raw"|"1m"|"1h", points: []Point}`.
  Errors: 400 `{code:"invalid_param", message:"<param>: <why>"}`; 404 `{code:"not_found"}`; 500 `{code:"internal", message:"internal error"}` (never the underlying error).

- [ ] **Step 1: Failing tests** — table-driven over `httptest.NewRecorder()` with fakes:
  - list: filtering by status; `limit=2` returns 2 items and a `nextCursor` that yields the next 2; `limit=500` → 400; `sort=bogus` → 400.
  - get: found → 200 with `data.id`; missing → 404 envelope.
  - telemetry: missing metric → 400 mentioning `metric`; `metric=voltage` → 400; `from>to` → 400; 1 h span → fake receives `SourceRaw` and width 25 s for `buckets=144` (`ceil(3600/144)=25s`); 7 d span → `Source1h`; fake error → 500 body without the error text.
  - `/healthz` → 200; `/readyz` with failing `Ready` → 503.
  - recover middleware: a handler that panics → 500 envelope.
- [ ] **Step 2: Run** → FAIL. **Step 3: Implement** (stdlib `http.ServeMux` with `"GET /api/v1/devices/{id}"` patterns; `r.PathValue("id")` validated with `protocol.ValidDeviceID`). **Step 4: Run** `go get github.com/prometheus/client_golang && go test -race ./internal/httpapi/... ./internal/metrics/...` → PASS. **Step 5: Commit** — `feat: add REST API, health endpoints and Prometheus metrics`

---

### Task 11: Emulator core — PRNG and signals (`internal/emulator`)

**Files:** Create `internal/emulator/rng.go`, `internal/emulator/signals.go`; Test `internal/emulator/rng_test.go`, `internal/emulator/signals_test.go`

**Interfaces:**
- Produces (byte-exact ports of `frontend/src/utils/random.ts` and `frontend/src/services/simulator/signals.ts`):
  ```go
  package emulator
  type Rng struct{ /* state uint32, spare *float64 */ }
  func NewRng(seed uint32) *Rng
  func (r *Rng) Next() float64; Range(min, max float64) float64; Int(min, max int) int; Chance(p float64) bool
  func (r *Rng) Normal() float64; Gaussian(mean, sd float64) float64
  func Pick[T any](r *Rng, items []T) T
  func DeriveSeed(parent uint32, key string) uint32
  type SignalConfig struct{ Baseline, Min, Max, MeanReversion, Noise, AmbientCoupling, DriftPerHour, SpikeChance, SpikeMagnitude, SpikeDecay, FaultRampPerSecond, FaultCeiling float64; Decimals int; Monotonic string /* "", "down", "up" */ }
  var DefaultSignalConfig SignalConfig
  type SignalState struct{ Value, Spike, FaultRamp float64 }
  type StepContext struct{ DT float64; Rng *Rng; Ambient *float64; Actuation float64; FaultActive, Recalibrate bool }
  func NewSignalState(c SignalConfig, r *Rng) SignalState
  func StepSignal(c SignalConfig, s SignalState, ctx StepContext) SignalState
  func ReadSignal(c SignalConfig, s SignalState) float64
  ```
  Port notes: JS `Math.imul(a,b)` ≡ Go `uint32(a) * uint32(b)` (wrapping); `>>>` ≡ Go `>>` on `uint32`; JS `(x|1)` ≡ `x|1` on `uint32`. JS `Math.round` rounds half toward +∞: implement `roundTo` as `math.Floor(v*f+0.5)/f`, not `math.Round`. `DeriveSeed` iterates **UTF-16 code units** (`utf16.Encode([]rune(key))`), not bytes.

- [ ] **Step 1: Failing test — golden values computed from the TypeScript implementation**

```go
package emulator

import (
	"math"
	"testing"
)

func TestRngMatchesTypeScript(t *testing.T) {
	r := NewRng(42)
	want := []float64{0.6011037519201636, 0.44829055899754167, 0.8524657934904099}
	for i, w := range want {
		if got := r.Next(); got != w {
			t.Fatalf("draw %d: got %v want %v", i, got, w)
		}
	}
	if got := NewRng(0).Next(); got != 0.3588899802416563 { // seed 0 is remapped to 0x9e3779b9
		t.Fatalf("seed 0: %v", got)
	}
}

func TestDeriveSeedMatchesTypeScript(t *testing.T) {
	if got := DeriveSeed(42, "dev-0001"); got != 2917318245 {
		t.Fatalf("got %d", got)
	}
	if got := DeriveSeed(0x5eed, "temperature"); got != 2503748260 {
		t.Fatalf("got %d", got)
	}
}

func TestNormalIsStandard(t *testing.T) {
	r := NewRng(7)
	var sum, sq float64
	const n = 20000
	for i := 0; i < n; i++ {
		v := r.Normal()
		sum += v
		sq += v * v
	}
	mean, variance := sum/n, sq/n-(sum/n)*(sum/n)
	if math.Abs(mean) > 0.03 || math.Abs(variance-1) > 0.05 {
		t.Fatalf("mean %v var %v", mean, variance)
	}
}
```

`signals_test.go` — port the property assertions from `frontend/src/services/simulator/signals.test.ts` (read that file and translate each `it(...)` into a `t.Run`). At minimum:
  - cold-storage config (`Baseline 4, MeanReversion 0.45, Noise 0.11, AmbientCoupling 0.035, Min -10, Max 50, Decimals 1`, ambient 30) stays within 4 ± 1 over 2,000 steps of `DT=1`;
  - `DT=0` returns the identical state;
  - `Monotonic:"down"` battery never increases over 1,000 steps;
  - a spike decays to < 5% of its magnitude within 10 s with `SpikeChance=0`;
  - `FaultActive` raises the reading toward `FaultCeiling`, and clearing it heals back to within 0.5 of baseline;
  - the same seed produces an identical 500-step series twice (determinism).

- [ ] **Step 2: Run** → FAIL. **Step 3: Implement** by line-by-line translation of `random.ts` and `signals.ts` (keep the comments explaining the model). **Step 4: Run** `go test -race ./internal/emulator/...` → PASS. **Step 5: Commit** — `feat: port seeded PRNG and OU signal model to Go`

---

### Task 12: Emulator fleet, MQTT clients, control API, `cmd/emulator`

**Files:** Create `internal/emulator/sites.go`, `profiles.go`, `fleet.go`, `client.go`, `control.go`, `cmd/emulator/main.go`, `deploy/mosquitto/mosquitto.conf` (repo root; content in Task 14 Step 1 — create it here because this task's broker test mounts it); Test `internal/emulator/fleet_test.go`, `internal/emulator/control_test.go`, `internal/emulator/client_test.go`

**Interfaces:**
- Consumes: Task 11 types, `protocol.*`
- Produces:
  ```go
  type Site struct{ ID, Name, City, Region string; Lat, Lng, AmbientMean, AmbientSwing, HumidityMean float64; Weight float64 }
  var Sites []Site                                     // port SITES from frontend/src/services/simulator/locations.ts (all 8)
  func AmbientTemperature(s Site, ts time.Time) float64 // port ambientTemperature
  func AmbientHumidity(s Site, ts time.Time) float64
  type MetricProfile map[string]SignalConfig
  func BuildMetricProfile(deviceType string, s Site, r *Rng, faulty bool) MetricProfile // port buildMetricProfile, all 10 types
  type Device struct{ ID, Type, Model, Firmware string; Site Site; Lat, Lng float64; Profile MetricProfile; State map[string]SignalState; Rng *Rng; Faulty bool }
  func NewFleet(seed uint32, n int) []*Device           // ids "<CITYCODE>-<1000+index>" as in deviceFactory.ts; first n of a larger fleet are identical
  func (d *Device) Step(now time.Time, dt float64, faults Faults) map[string]float64 // advances all metrics, returns readings
  type Faults struct{ mu sync.RWMutex; /* per-device active fault, spike requests; outage flag */ }
  func (f *Faults) Set(id string, active bool); Spike(id string); Outage(d time.Duration); InOutage(now time.Time) bool; Active(id string) bool; TakeSpike(id string) bool
  type ClientConfig struct{ BrokerURL string; Interval time.Duration }
  func RunDevice(ctx context.Context, d *Device, cfg ClientConfig, faults *Faults) error
  func ControlHandler(f *Faults) http.Handler // POST /faults/{id} body {"active":bool}; POST /faults/{id}/spike; POST /outage body {"seconds":int 1–600}
  ```
  `RunDevice`: autopaho connection with client id = device id, **Will** = retained QoS1 `status` `{"state":"offline","reason":"signal-loss"}`; on connection up publish `hello` (QoS1) and retained `status` online; then a ticker at `cfg.Interval` (±10% jitter from the device rng) publishing telemetry QoS0 with `seq` incrementing from 1. During an outage the device's network connection is closed **without** a DISCONNECT packet (cancel the connection manager's context via a separate cancel and close the underlying `net.Conn` through a custom `ConnectPacketBuilder`/dialer wrapper — simplest: wrap the dialer to keep the `net.Conn` and call `conn.Close()`), so the broker fires the Will; after the outage it reconnects. On ctx done: publish retained `offline` with reason `power`, then disconnect cleanly.
  `cmd/emulator/main.go` flags: `--devices 500`, `--seed 24301`, `--interval 2s`, `--broker mqtt://127.0.0.1:1883`, `--connect-rate 200` (connections/second), `--control 127.0.0.1:8090`. Raises `RLIMIT_NOFILE` soft limit to the hard limit (`syscall.Setrlimit`, build-tagged `//go:build unix`), logs and continues if it fails. Starts devices through a `time.Ticker` rate limiter.

- [ ] **Step 1: Failing tests**
  - `fleet_test.go`: `NewFleet(1, 50)` ids are unique and match `^[A-Z]{3}-\d{4}$`; `NewFleet(1, 10)` equals the first 10 of `NewFleet(1, 50)` (ids, types, initial states); every device's profile has exactly the metrics listed for its type in `DEVICE_TYPE_DESCRIPTORS` (`frontend/src/types/device.ts`); `Step` readings pass `protocol.ValidateTelemetry`; a cold-storage device stays within its band over 300 steps.
  - `control_test.go`: `POST /faults/LAG-1000 {"active":true}` → 204 and `Active` true; bad JSON → 400; `POST /outage {"seconds":0}` → 400; `{"seconds":5}` → 204 and `InOutage(now)` true.
  - `client_test.go` (integration, skip if Docker unavailable): start Mosquitto via testcontainers (`eclipse-mosquitto:2`, mount `deploy/mosquitto/mosquitto.conf`), run one device, subscribe with a raw paho client to `nexora/v1/devices/+/#`, assert `hello`, retained `online` status and ≥ 2 telemetry frames with increasing `seq`; then trigger `Faults.Outage(2s)` and assert an `offline`/`signal-loss` status is received (Will fired).
- [ ] **Step 2: Run** → FAIL. **Step 3: Implement.** **Step 4: Run** `go test -race ./internal/emulator/...` and `go run ./cmd/emulator --devices 5 --broker mqtt://127.0.0.1:1883` against a local broker (`docker run --rm -p 1883:1883 -v $PWD/../deploy/mosquitto:/mosquitto/config eclipse-mosquitto:2`) and watch with `mosquitto_sub -t 'nexora/#' -v` (or skip the manual check if `mosquitto_sub` is not installed; the integration test covers it). **Step 5: Commit** — `feat: add device emulator with per-device MQTT clients and fault control`

---

### Task 13: Composition root (`cmd/nexora`)

**Files:** Create `cmd/nexora/main.go`, `cmd/nexora/app.go`; Test `cmd/nexora/app_test.go`

**Interfaces:**
- Consumes: everything above.
- Produces:
  ```go
  // app.go
  type App struct{ /* pool, bus, registry, batcher, handler, hub, server, mqtt */ }
  func NewApp(ctx context.Context, cfg config.Config, reg prometheus.Registerer) (*App, error) // connect pool (ping), Migrate, load registry from DeviceRepo.All, wire everything
  func (a *App) Run(ctx context.Context) error // starts batcher, hub, sweeper, MQTT subscription, HTTP server; on ctx done performs ordered shutdown within 15s
  func (a *App) Ready(ctx context.Context) error // pool.Ping + MQTT connection up
  ```
  Shutdown order (spec): `server.Shutdown` (stop accept; hub's ws handlers get ctx cancel → 1001) → MQTT `Disconnect` → cancel batcher ctx and wait for its final flush → `pool.Close()`. Each stage logs its duration; overall deadline 15 s via `context.WithTimeout`.
  `main.go`: `signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)`; `config.Load(os.Getenv)` → on error print to stderr and `os.Exit(2)`; `slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: cfg.LogLevel})))`; `NewApp` → `Run`; exit 1 on error.

- [ ] **Step 1: Failing test** — `app_test.go` (skips without Docker): start Timescale (`storetest.Start` gives a pool — expose its DSN via a new `storetest.StartDSN(t) string` helper added in this task) and Mosquitto; `NewApp` with `HTTPAddr: "127.0.0.1:0"`; run in a goroutine; poll `/readyz` until 200; cancel ctx; assert `Run` returns nil within 15 s.
- [ ] **Step 2: Run** → FAIL. **Step 3: Implement.** `HTTPAddr` of `:0` requires creating the listener with `net.Listen` and exposing `App.Addr()` for the test. **Step 4: Run** → PASS. **Step 5: Commit** — `feat: wire Nexora server composition root with graceful shutdown`

---

### Task 14: Docker, Compose, Mosquitto config

**Files:** Create `backend/Dockerfile`, `backend/.dockerignore`, `docker-compose.yml` (root); `deploy/mosquitto/mosquitto.conf` already exists from Task 12 — verify it matches Step 1

- [ ] **Step 1: `deploy/mosquitto/mosquitto.conf`**

```
listener 1883 0.0.0.0
allow_anonymous true
persistence false
max_connections -1
max_queued_messages 1000
```
(The broker port is published on `127.0.0.1` only in Compose — anonymous access is acceptable for Phase 1 because nothing off-host can reach it.)

- [ ] **Step 2: `backend/Dockerfile`** (one Dockerfile, two targets)

```dockerfile
FROM golang:1.27 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/nexora ./cmd/nexora && \
    CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/emulator ./cmd/emulator

FROM gcr.io/distroless/static-debian12:nonroot AS nexora
COPY --from=build /out/nexora /nexora
ENTRYPOINT ["/nexora"]

FROM gcr.io/distroless/static-debian12:nonroot AS emulator
COPY --from=build /out/emulator /emulator
ENTRYPOINT ["/emulator"]
```

- [ ] **Step 3: `docker-compose.yml`**

```yaml
services:
  timescaledb:
    image: timescale/timescaledb:2.17.2-pg16
    environment: { POSTGRES_DB: nexora, POSTGRES_USER: nexora, POSTGRES_PASSWORD: nexora }
    ports: ["127.0.0.1:5432:5432"]
    volumes: [tsdata:/var/lib/postgresql/data]
    healthcheck: { test: ["CMD-SHELL", "pg_isready -U nexora"], interval: 2s, retries: 30 }
  mosquitto:
    image: eclipse-mosquitto:2
    ports: ["127.0.0.1:1883:1883"]
    volumes: ["./deploy/mosquitto/mosquitto.conf:/mosquitto/config/mosquitto.conf:ro"]
    ulimits: { nofile: { soft: 65536, hard: 65536 } }
  nexora:
    build: { context: ./backend, target: nexora }
    environment:
      DATABASE_URL: postgres://nexora:nexora@timescaledb:5432/nexora?sslmode=disable
      MQTT_URL: mqtt://mosquitto:1883
      HTTP_ADDR: 0.0.0.0:8080
      NEXORA_ALLOWED_ORIGINS: http://localhost:3000
    ports: ["127.0.0.1:8080:8080"]
    depends_on: { timescaledb: { condition: service_healthy }, mosquitto: { condition: service_started } }
  emulator:
    build: { context: ./backend, target: emulator }
    command: ["--devices", "500", "--broker", "mqtt://mosquitto:1883", "--control", "0.0.0.0:8090"]
    ports: ["127.0.0.1:8090:8090"]
    ulimits: { nofile: { soft: 65536, hard: 65536 } }
    depends_on: [nexora]
volumes:
  tsdata:
```
(The local DB password is a dev-only default for a localhost-bound container, not a secret; production config comes from env.)

- [ ] **Step 4: Verify** — from repo root: `docker compose up --build -d && sleep 20 && curl -s localhost:8080/readyz && curl -s 'localhost:8080/api/v1/devices?limit=2'` → readyz 200 and two devices. `docker compose down`.
- [ ] **Step 5: Commit** — `feat: add Dockerfile, compose stack and Mosquitto config`

---

### Task 15: Frontend — `RealSocket` and transport switch

**Files:**
- Create: `frontend/src/services/websocket/transport.ts`, `frontend/src/services/websocket/realSocket.ts`, `frontend/src/services/websocket/realSocket.test.ts`
- Modify: `frontend/src/types/events.ts` (add two events), `frontend/src/services/platform/platform.ts` (use `transport` instead of `mockSocket` for state/metrics; don't start the browser simulator in backend mode)

**Interfaces:**
- Produces:
  ```ts
  // transport.ts
  export type SocketState = "disconnected" | "connecting" | "connected";
  export interface Transport {
    readonly connectionState: SocketState;
    readonly connected: boolean;
    readonly metrics: TransportMetrics;
    connect(): void;
    disconnect(reason?: string): void;
    onStateChange(listener: (state: SocketState) => void): () => void;
  }
  export const backendUrl: string | undefined; // process.env.NEXT_PUBLIC_NEXORA_BACKEND, trimmed, undefined if empty
  export function isBackendMode(): boolean;
  // realSocket.ts
  export interface RealSocketOptions { url: string; bus?: EventBus; WebSocketImpl?: typeof WebSocket; random?: () => number; maxBackoffMs?: number }
  export class RealSocket implements Transport { constructor(options: RealSocketOptions) }
  ```
  `events.ts` additions:
  ```ts
  "stream.snapshot": { readonly devices: readonly BackendDeviceView[]; readonly seq: number };
  "stream.lagged": { readonly dropped: number; readonly since: number };
  ```
  with `BackendDeviceView` exported from `types/device.ts` mirroring Go's `device.View` JSON (`id, name, type, model, firmwareVersion, location, status, lastSeen, latest`).
  `RealSocket` behaviour: parse each message as `NexoraEnvelope` (validate `name` is a string and `seq` a number; drop otherwise and `metrics.recordDrop()`); if `seq` ≠ last+1 (and last ≠ 0) and the message is not a snapshot → close and reconnect (a fresh snapshot resynchronises); emit `bus.emit(name, payload)`; record frames/latency in `metrics` like `MockSocket.publish` does (latency = `Date.now() - envelope.at`). Reconnect backoff: `min(maxBackoffMs ?? 15000, 500 · 2^attempt) · (0.5 + random())`, reset on open. Emits `socket.connected` / `socket.disconnected` on the bus. `disconnect()` stops reconnecting.
  Also MockSocket must declare `implements Transport` (no behaviour change).
  `platform.ts`: export `const transport: Transport = isBackendMode() ? new RealSocket({ url: \`${backendUrl}/ws\` }) : mockSocket;` and replace `mockSocket.onStateChange`/`mockSocket.metrics` uses at lines ~312–324 with `transport`. When `isBackendMode()`, skip starting the simulation engine, and subscribe to `stream.snapshot` to seed `deviceStore` (map `BackendDeviceView` → the store's `Device` via a pure `fromBackendView()` function in `services/devices/backendView.ts`, filling simulator-only fields with neutral defaults: `health` computed by the existing `utils/calculations/health.ts`, `actuators: {fan:false, calibrating:false}`, `mode:"normal"`). Read `deviceStore.ts` and `types/device.ts` fully before writing the mapper.

- [ ] **Step 1: Failing tests** (`realSocket.test.ts`, Vitest, with a fake WebSocket class capturing instances):
  1. On `open` → state `connected` and bus receives `socket.connected`.
  2. A message `{name:"device.online", payload:{deviceId:"A",at:1}, at:1, seq:1}` reaches a bus listener with that payload.
  3. A malformed message (`"not json"`, or missing `seq`) is dropped and does not throw.
  4. Seq gap (1 then 3) closes the socket and schedules a reconnect.
  5. `close` from server → state `disconnected`, reconnect timer at the computed backoff (use `vi.useFakeTimers()` and `random: () => 0.5` → 500 ms on first attempt).
  6. `disconnect()` → no reconnect after timers run.
  Plus `backendView.test.ts`: `fromBackendView` maps fields and never returns `undefined` for required `Device` fields.
- [ ] **Step 2: Run** `cd frontend && npx vitest run src/services/websocket src/services/devices` → FAIL.
- [ ] **Step 3: Implement.** **Step 4: Run** the new tests → PASS, then the full suite `npm test`, `npm run typecheck`, `npm run lint` → all green (existing 244 tests unchanged).
- [ ] **Step 5: Commit** — `feat: add RealSocket transport and backend mode switch`

---

### Task 16: Frontend — remote history in backend mode

**Files:**
- Create: `frontend/src/services/telemetry/remoteHistory.ts`, `remoteHistory.test.ts`
- Modify: the history consumer — read `frontend/src/services/telemetry/history.ts` and `frontend/src/hooks/useTelemetry.ts`; route long-range history through `remoteHistory` when `isBackendMode()`; hide the regenerated-history marker in `frontend/src/components/devices/detail/DeviceHistoryPanel.tsx` in backend mode.

**Interfaces:**
- Produces:
  ```ts
  export interface RemoteHistoryResult { readonly source: "raw" | "1m" | "1h"; readonly points: readonly AggregatedPoint[] }
  export async function fetchHistory(
    deviceId: string, metric: MetricKey, range: TimeRange, now: number,
    fetchImpl: typeof fetch = fetch, base = backendUrl,
  ): Promise<RemoteHistoryResult> // GET {base}/api/v1/devices/{id}/telemetry?metric&from&to&buckets=range.buckets; validates the envelope; throws Error with the server's error.message on non-2xx
  ```
- [ ] **Step 1: Failing tests** — URL built correctly (encoded id, `from = now - range.durationMs`); 200 response mapped to `AggregatedPoint[]`; 400 envelope → thrown message equals `error.message`; malformed JSON body → throws `"Invalid history response"`.
- [ ] **Step 2: Run** → FAIL. **Step 3: Implement**; in the hook, show the existing error state component on failure (`components/shared/states.tsx`). **Step 4: Run** `npm test && npm run typecheck && npm run lint` → green. **Step 5: Commit** — `feat: fetch device history from backend in backend mode`

---

### Task 17: End-to-end pipeline integration test

**Files:** Create `backend/test/integration/pipeline_test.go`

- [ ] **Step 1: Write the test** (build tag none; skips without Docker): start Timescale + Mosquitto containers; `NewApp` on `127.0.0.1:0`; start 20 emulator devices in-process via `emulator.NewFleet(7, 20)` + `RunDevice` with `Interval: 200ms`; connect a WebSocket client to `/ws`.
  Assert, each with a 20 s deadline:
  1. First WS message is `stream.snapshot`.
  2. `GET /api/v1/devices` eventually returns 20 devices, all `online`.
  3. WS receives a `device.telemetry.batch` with ≥ 1 frame; envelope `seq` strictly increasing.
  4. `SELECT count(*) FROM telemetry` > 0.
  5. `Faults.Outage(3s)` for the fleet → WS receives `device.offline` with `reason:"signal-loss"` for at least one device, then `device.online` after the outage ends.
  6. `GET /api/v1/devices/{id}/telemetry?metric=<primary>&from=…&to=…` returns non-empty `points` with `min ≤ value ≤ max`.
  7. `GET /metrics` contains `nexora_ingest_frames_total`.
- [ ] **Step 2: Run** `go test -race ./test/integration/... -v -timeout 5m` → PASS. Fix any wiring bugs it exposes in the owning package (with a unit test reproducing the bug first).
- [ ] **Step 3: Coverage gate** — `make cover` → total ≥ 80%. Add unit tests where below.
- [ ] **Step 4: Commit** — `test: add end-to-end MQTT → Timescale → WebSocket pipeline test`

---

### Task 18: CI and browser E2E

**Files:** Create `.github/workflows/ci.yml`, `frontend/e2e/backend-mode.spec.ts`, `frontend/playwright.config.ts` (if absent — check `frontend/package.json` first and reuse any existing Playwright setup)

- [ ] **Step 1: CI workflow**

```yaml
name: CI
on:
  push: { branches: [master] }
  pull_request:
jobs:
  backend:
    runs-on: ubuntu-latest
    defaults: { run: { working-directory: backend } }
    steps:
      - uses: actions/checkout@v4
      - uses: actions/setup-go@v5
        with: { go-version-file: backend/go.mod, cache-dependency-path: backend/go.sum }
      - run: go vet ./...
      - uses: golangci/golangci-lint-action@v8
        with: { working-directory: backend }
      - run: go test -race -coverprofile=cover.out ./...
      - run: go tool cover -func=cover.out | tail -1
  frontend:
    runs-on: ubuntu-latest
    defaults: { run: { working-directory: frontend } }
    steps:
      - uses: actions/checkout@v4
      - uses: actions/setup-node@v4
        with: { node-version: 22, cache: npm, cache-dependency-path: frontend/package-lock.json }
      - run: npm ci
      - run: npm run typecheck
      - run: npm run lint
      - run: npm test
  e2e-backend:
    runs-on: ubuntu-latest
    needs: [backend, frontend]
    steps:
      - uses: actions/checkout@v4
      - run: docker compose up --build -d
      - uses: actions/setup-node@v4
        with: { node-version: 22, cache: npm, cache-dependency-path: frontend/package-lock.json }
      - run: npm ci && npx playwright install --with-deps chromium
        working-directory: frontend
      - run: npx playwright test e2e/backend-mode.spec.ts
        working-directory: frontend
        env: { NEXT_PUBLIC_NEXORA_BACKEND: "http://127.0.0.1:8080" }
      - if: always()
        run: docker compose logs --no-color > compose.log
      - if: failure()
        uses: actions/upload-artifact@v4
        with: { name: compose-logs, path: compose.log }
```

- [ ] **Step 2: Playwright spec** — starts the Next dev server via `webServer` in config with `NEXT_PUBLIC_NEXORA_BACKEND` set; test: open `/devices`, expect at least one table row whose id matches `/^[A-Z]{3}-\d{4}$/` within 30 s; open that device page and expect the history chart container to be visible and no "regenerated" marker text.
- [ ] **Step 3: Verify locally** — `docker compose up --build -d`, then in `frontend/`: `NEXT_PUBLIC_NEXORA_BACKEND=http://127.0.0.1:8080 npx playwright test e2e/backend-mode.spec.ts` → PASS.
- [ ] **Step 4: README** — add a "Running with the Go backend" section to the root `README.md` (compose up, env var, emulator control endpoints) and change the "Frontend-only" line to explain both modes.
- [ ] **Step 5: Commit** — `ci: add backend, frontend and backend-mode e2e jobs`

---

## Spec coverage check

| Spec section | Task(s) |
| --- | --- |
| Layout, libraries | T1, T4, T8, T9, T10 |
| MQTT protocol + validation | T2, T8 |
| Data model, aggregates, compression, retention | T4 |
| Ingest path, batcher, drop-newest | T5, T8 |
| Registry, LWT + gap sweep | T7, T12 |
| WebSocket stream, snapshot, lagged, origin check | T9 |
| REST API + envelope + validation | T10 |
| healthz/readyz/metrics | T10, T13 |
| Emulator (OU port, seed parity, flags, faults, outage → LWT) | T11, T12 |
| Frontend RealSocket, env switch, events additions, history via REST | T15, T16 |
| Error handling + graceful shutdown | T1, T5, T8, T10, T13 |
| Testing: unit, integration, frontend, E2E, CI | every task, T17, T18 |
| Ops: compose, Dockerfiles, Makefile | T1, T14 |
