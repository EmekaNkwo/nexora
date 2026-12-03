package protocol

import (
	"errors"
	"math"
	"sort"
	"strings"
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

func TestMetricKeyUnknown(t *testing.T) {
	if k := Metric(0).Key(); k != "" {
		t.Fatalf("Metric(0).Key() = %q, want empty", k)
	}
	if k := Metric(99).Key(); k != "" {
		t.Fatalf("Metric(99).Key() = %q, want empty", k)
	}
}

func TestValidationErrorMessage(t *testing.T) {
	err := invalid(ReasonBadValue, "%s=%v", "battery", 140)
	if got, want := err.Error(), "bad_value: battery=140"; got != want {
		t.Fatalf("Error() = %q, want %q", got, want)
	}
}

func TestValidateHelloRejectsMissingFieldsAndBadLongitude(t *testing.T) {
	base := Hello{Type: "gps-tracker", Model: "NX-GT1", Firmware: "1.0.0"}
	missing := base
	missing.Model = ""
	if ValidateHello(missing) == nil {
		t.Fatal("missing model accepted")
	}
	badLng := base
	badLng.Location.Lng = 181
	if ValidateHello(badLng) == nil {
		t.Fatal("bad longitude accepted")
	}
	if err := ValidateHello(base); err != nil {
		t.Fatalf("valid hello rejected: %v", err)
	}
}

func TestValidateHelloRejectsNaNCoordinates(t *testing.T) {
	base := Hello{Type: "gps-tracker", Model: "NX-GT1", Firmware: "1.0.0"}
	for name, loc := range map[string]Location{
		"nan latitude":  {Lat: math.NaN(), Lng: 3.4},
		"nan longitude": {Lat: 6.5, Lng: math.NaN()},
	} {
		h := base
		h.Location = loc
		if ValidateHello(h) == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestDeviceTypeListIsCopy(t *testing.T) {
	list := DeviceTypeList()
	if len(list) != 10 || !sort.StringsAreSorted(list) {
		t.Fatalf("DeviceTypeList() = %v, want 10 sorted types", list)
	}
	list[0] = "toaster"
	h := Hello{Type: "gps-tracker", Model: "NX-GT1", Firmware: "1.0.0"}
	if err := ValidateHello(h); err != nil {
		t.Fatalf("validation affected by mutating returned slice: %v", err)
	}
	if err := ValidateHello(Hello{Type: "toaster", Model: "m", Firmware: "f"}); err == nil {
		t.Fatal("unknown type accepted after list mutation")
	}
	if got := DeviceTypeList(); got[0] == "toaster" {
		t.Fatal("DeviceTypeList returned shared backing storage")
	}
}

func TestValidateHelloAndStatusRejectOverlongStrings(t *testing.T) {
	good := Hello{Type: "gps-tracker", Model: "NX-GT1", Firmware: "1.0.0",
		Location: Location{Site: "S", City: "C", Region: "R"}}
	long := func(n int) string { return strings.Repeat("x", n) }
	helloCases := map[string]func(*Hello){
		"model":    func(h *Hello) { h.Model = long(MaxIdentLen + 1) },
		"firmware": func(h *Hello) { h.Firmware = long(MaxIdentLen + 1) },
		"city":     func(h *Hello) { h.Location.City = long(MaxIdentLen + 1) },
		"region":   func(h *Hello) { h.Location.Region = long(MaxIdentLen + 1) },
		"site":     func(h *Hello) { h.Location.Site = long(MaxNameLen + 1) },
	}
	for name, mutate := range helloCases {
		h := good
		mutate(&h)
		if ValidateHello(h) == nil {
			t.Errorf("hello with overlong %s accepted", name)
		}
	}
	atCap := good
	atCap.Model, atCap.Location.Site = long(MaxIdentLen), long(MaxNameLen)
	if err := ValidateHello(atCap); err != nil {
		t.Errorf("hello at cap rejected: %v", err)
	}
	for name, s := range map[string]Status{
		"reason":   {State: "offline", Reason: long(MaxIdentLen + 1)},
		"firmware": {State: "online", Firmware: long(MaxIdentLen + 1)},
	} {
		if ValidateStatus(s) == nil {
			t.Errorf("status with overlong %s accepted", name)
		}
	}
	if err := ValidateStatus(Status{State: "offline", Reason: long(MaxIdentLen)}); err != nil {
		t.Errorf("status at cap rejected: %v", err)
	}
}
