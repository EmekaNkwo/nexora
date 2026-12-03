package emulator

import (
	"reflect"
	"regexp"
	"sort"
	"testing"
	"time"

	"github.com/EmekaNkwo/nexora/backend/pkg/protocol"
)

var idPattern = regexp.MustCompile(`^[A-Z]{3}-\d{4}$`)

// descriptorMetrics mirrors DEVICE_TYPE_DESCRIPTORS in frontend/src/types/device.ts.
var descriptorMetrics = map[string][]string{
	"temperature-sensor":  {"temperature", "humidity", "battery", "signalStrength"},
	"humidity-sensor":     {"humidity", "temperature", "battery", "signalStrength"},
	"gps-tracker":         {"battery", "signalStrength", "temperature"},
	"smart-meter":         {"powerConsumption", "temperature", "signalStrength"},
	"industrial-gateway":  {"temperature", "powerConsumption", "signalStrength", "pressure"},
	"cold-storage-sensor": {"temperature", "humidity", "battery", "signalStrength"},
	"vehicle-tracker":     {"battery", "signalStrength", "temperature", "powerConsumption"},
	"motion-sensor":       {"motion", "battery", "signalStrength", "temperature"},
	"air-quality-sensor":  {"airQuality", "temperature", "humidity", "battery", "signalStrength"},
	"energy-monitor":      {"powerConsumption", "temperature", "signalStrength"},
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func TestNewFleetIDsUniqueAndWellFormed(t *testing.T) {
	seen := map[string]bool{}
	for _, d := range NewFleet(1, 50) {
		if !idPattern.MatchString(d.ID) {
			t.Errorf("id %q does not match pattern", d.ID)
		}
		if seen[d.ID] {
			t.Errorf("duplicate id %q", d.ID)
		}
		seen[d.ID] = true
		if !protocol.ValidDeviceID(d.ID) {
			t.Errorf("id %q rejected by protocol", d.ID)
		}
	}
}

func TestNewFleetPrefixStable(t *testing.T) {
	small, large := NewFleet(1, 10), NewFleet(1, 50)
	if len(small) != 10 || len(large) != 50 {
		t.Fatalf("lengths %d, %d", len(small), len(large))
	}
	for i, d := range small {
		o := large[i]
		if d.ID != o.ID || d.Type != o.Type || d.Model != o.Model || d.Firmware != o.Firmware ||
			d.Faulty != o.Faulty || d.Lat != o.Lat || d.Lng != o.Lng {
			t.Errorf("device %d differs: %+v vs %+v", i, d.ID, o.ID)
		}
		if !reflect.DeepEqual(d.State, o.State) {
			t.Errorf("device %d initial state differs", i)
		}
	}
}

func TestNewFleetDeterministicAndSeedSensitive(t *testing.T) {
	ids := func(seed uint32) []string {
		var out []string
		for _, d := range NewFleet(seed, 20) {
			out = append(out, d.ID+d.Type)
		}
		return out
	}
	if !reflect.DeepEqual(ids(7), ids(7)) {
		t.Fatal("same seed produced different fleets")
	}
	if reflect.DeepEqual(ids(7), ids(8)) {
		t.Fatal("different seeds produced identical fleets")
	}
}

func TestProfilesMatchDescriptors(t *testing.T) {
	seen := map[string]bool{}
	for _, d := range NewFleet(3, 400) {
		want, ok := descriptorMetrics[d.Type]
		if !ok {
			t.Fatalf("unknown type %q", d.Type)
		}
		seen[d.Type] = true
		wantSorted := append([]string(nil), want...)
		sort.Strings(wantSorted)
		if got := sortedKeys(d.Profile); !reflect.DeepEqual(got, wantSorted) {
			t.Errorf("%s metrics = %v, want %v", d.Type, got, wantSorted)
		}
		if gotOrder := append([]string(nil), d.Metrics...); !sameSet(gotOrder, want) {
			t.Errorf("%s Metrics = %v, want same set as %v", d.Type, d.Metrics, want)
		}
		if len(d.State) != len(want) {
			t.Errorf("%s state has %d metrics", d.Type, len(d.State))
		}
	}
	if len(seen) != len(descriptorMetrics) {
		t.Errorf("only %d of %d device types generated", len(seen), len(descriptorMetrics))
	}
}

func TestStepReadingsValidate(t *testing.T) {
	now := time.UnixMilli(1_700_000_000_000)
	faults := NewFaults()
	for _, d := range NewFleet(5, 60) {
		for i := 0; i < 20; i++ {
			at := now.Add(time.Duration(i) * 2 * time.Second)
			values := d.Step(at, 2, faults)
			if _, err := protocol.ValidateTelemetry(protocol.Telemetry{Seq: 1, TS: at.UnixMilli(), Values: values}, at); err != nil {
				t.Fatalf("%s (%s) step %d: %v (%v)", d.ID, d.Type, i, err, values)
			}
		}
	}
}

func TestStepColdStorageStaysInBand(t *testing.T) {
	var dev *Device
	for _, d := range NewFleet(1, 500) {
		if d.Type == "cold-storage-sensor" && !d.Faulty {
			dev = d
			break
		}
	}
	if dev == nil {
		t.Fatal("no healthy cold-storage device in fleet")
	}
	setPoint := dev.Profile["temperature"].Baseline
	now := time.UnixMilli(1_700_000_000_000)
	faults := NewFaults()
	for i := 0; i < 300; i++ {
		v := dev.Step(now.Add(time.Duration(i)*2*time.Second), 2, faults)["temperature"]
		if v < setPoint-6 || v > setPoint+6 {
			t.Fatalf("step %d: temperature %v outside %v +/- 6", i, v, setPoint)
		}
	}
}

func TestStepFaultRaisesTemperature(t *testing.T) {
	var dev *Device
	for _, d := range NewFleet(1, 500) {
		if d.Type == "industrial-gateway" {
			dev = d
			break
		}
	}
	if dev == nil {
		t.Fatal("no industrial-gateway device in fleet")
	}
	faults := NewFaults()
	faults.Set(dev.ID, true)
	now := time.UnixMilli(1_700_000_000_000)
	baseline := dev.Profile["temperature"].Baseline
	var last float64
	for i := 0; i < 60; i++ {
		last = dev.Step(now.Add(time.Duration(i)*2*time.Second), 2, faults)["temperature"]
	}
	if last < baseline+10 {
		t.Fatalf("faulted temperature %v did not escalate above baseline %v", last, baseline)
	}
}

func TestSiteAmbientIsDiurnal(t *testing.T) {
	lagos := Sites[0]
	noon := time.Date(2026, 6, 1, 14, 0, 0, 0, time.UTC) // 15:00 local, peak
	night := time.Date(2026, 6, 1, 2, 0, 0, 0, time.UTC)
	if AmbientTemperature(lagos, noon) <= AmbientTemperature(lagos, night) {
		t.Fatal("ambient temperature should peak in the afternoon")
	}
	if AmbientHumidity(lagos, noon) >= AmbientHumidity(lagos, night) {
		t.Fatal("humidity should dip in the afternoon")
	}
	if len(Sites) != 8 {
		t.Fatalf("Sites = %d, want 8", len(Sites))
	}
}

func TestFaultsConcurrentUse(t *testing.T) {
	f := NewFaults()
	f.Spike("A-1")
	if !f.TakeSpike("A-1") || f.TakeSpike("A-1") {
		t.Fatal("spike should be consumed exactly once")
	}
	f.Outage(time.Minute)
	if !f.InOutage(time.Now()) || f.InOutage(time.Now().Add(2*time.Minute)) {
		t.Fatal("outage window wrong")
	}
	done := make(chan struct{})
	for i := 0; i < 8; i++ {
		go func() {
			defer func() { done <- struct{}{} }()
			for j := 0; j < 200; j++ {
				f.Set("X-1", j%2 == 0)
				f.Active("X-1")
				f.Spike("X-1")
				f.TakeSpike("X-1")
				f.InOutage(time.Now())
			}
		}()
	}
	for i := 0; i < 8; i++ {
		<-done
	}
}

func sameSet(a, b []string) bool {
	a, b = append([]string(nil), a...), append([]string(nil), b...)
	sort.Strings(a)
	sort.Strings(b)
	return reflect.DeepEqual(a, b)
}

// TestNewFleetMatchesTypeScript pins ids, types, models and firmware to the
// output of generateFleet(8, 24301) in the frontend simulator.
func TestNewFleetMatchesTypeScript(t *testing.T) {
	want := [][4]string{
		{"LAG-1000", "cold-storage-sensor", "CryoWatch 5", "v2.4.0"},
		{"LAG-1001", "energy-monitor", "NX-E200", "v2.4.0"},
		{"NBO-1002", "temperature-sensor", "NX-T220", "v2.4.0"},
		{"MUC-1003", "smart-meter", "GridSense E2", "v2.3.4"},
		{"SIN-1004", "motion-sensor", "MoveGuard 1", "v2.1.4"},
		{"LAG-1005", "temperature-sensor", "NX-T100", "v2.4.0"},
		{"NBO-1006", "temperature-sensor", "NX-T100", "v2.3.4"},
		{"LAG-1007", "humidity-sensor", "NX-H80", "v2.3.4"},
	}
	for i, d := range NewFleet(24301, 8) {
		got := [4]string{d.ID, d.Type, d.Model, d.Firmware}
		if got != want[i] {
			t.Errorf("device %d = %v, want %v", i, got, want[i])
		}
	}
}

// TestFleetPayloadsWithinProtocolCaps guards the emulator against the protocol's length caps on
// device-supplied strings (hello fields, status reason and firmware).
func TestFleetPayloadsWithinProtocolCaps(t *testing.T) {
	for _, d := range NewFleet(24301, 500) {
		h := protocol.Hello{Type: d.Type, Model: d.Model, Firmware: d.Firmware,
			Location: protocol.Location{Lat: d.Lat, Lng: d.Lng, Site: d.Site.Name, City: d.Site.City, Region: d.Site.Region}}
		if err := protocol.ValidateHello(h); err != nil {
			t.Fatalf("device %s hello: %v", d.ID, err)
		}
		for _, s := range []protocol.Status{
			{State: stateOnline, Firmware: d.Firmware},
			{State: stateOffline, Reason: reasonPower},
		} {
			if err := protocol.ValidateStatus(s); err != nil {
				t.Fatalf("device %s status %+v: %v", d.ID, s, err)
			}
		}
	}
}
