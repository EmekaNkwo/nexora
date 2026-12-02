package emulator

import (
	"math"
	"strconv"
	"strings"
	"time"
)

// deviceTypeInfo is the part of DEVICE_TYPE_DESCRIPTORS in
// frontend/src/types/device.ts the emulator needs.
type deviceTypeInfo struct {
	Models []string
	Mobile bool
}

var deviceTypeInfos = map[string]deviceTypeInfo{
	"temperature-sensor":  {Models: []string{"NX-T100", "NX-T220", "ThermoLink 3"}},
	"humidity-sensor":     {Models: []string{"NX-H80", "HygroSense 2"}},
	"gps-tracker":         {Models: []string{"NX-GPS4", "TrackPoint Mini"}, Mobile: true},
	"smart-meter":         {Models: []string{"NX-M500", "GridSense E2"}},
	"industrial-gateway":  {Models: []string{"NX-GW900", "NX-GW910", "EdgeCore X"}},
	"cold-storage-sensor": {Models: []string{"NX-CS40", "CryoWatch 5"}},
	"vehicle-tracker":     {Models: []string{"NX-VT7", "FleetBeacon Pro"}, Mobile: true},
	"motion-sensor":       {Models: []string{"NX-PIR2", "MoveGuard 1"}},
	"air-quality-sensor":  {Models: []string{"NX-AQ30", "AeroSense 4"}},
	"energy-monitor":      {Models: []string{"NX-E200", "WattWatch 3"}},
}

var cityCodes = map[string]string{
	"Lagos": "LAG", "Ikeja": "IKJ", "Rotterdam": "ROT", "Munich": "MUC",
	"Nairobi": "NBO", "Singapore": "SIN", "Austin": "AUS",
}

const (
	settleSteps = 12
	settleDT    = 5.0
	// A spike injected through the control API is this multiple of the
	// metric's configured spike magnitude.
	injectedSpikeFactor = 1.35
)

// settleAnchor is the fixed instant initial signal states are settled at, so
// NewFleet is a pure function of (seed, n).
var settleAnchor = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

// Device is one emulated piece of hardware and its evolving signal state.
//
// Device is deliberately mutable, as in the TypeScript simulator: Step advances
// State and Rng in place so a large fleet does not allocate per tick. A Device
// must be driven from one goroutine at a time.
type Device struct {
	ID, Type, Model, Firmware string
	Site                      Site
	Lat, Lng                  float64
	Profile                   MetricProfile
	// Metrics lists the profile's metric keys in the order they are stepped.
	Metrics []string
	State   map[string]SignalState
	Rng     *Rng
	// Faulty marks a device seeded with elevated spike rates.
	Faulty bool

	mobile   bool
	heading  float64
	speedKmh float64
}

// NewFleet builds the first n devices of the fleet for seed. Each device
// draws only from its own stream derived from (seed, index), so the first n
// devices of a larger fleet are identical to a smaller one.
func NewFleet(seed uint32, n int) []*Device {
	if n < 0 {
		n = 0
	}
	fleet := make([]*Device, n)
	for i := range fleet {
		fleet[i] = newDevice(seed, i)
	}
	return fleet
}

func cityCode(city string) string {
	if code, ok := cityCodes[city]; ok {
		return code
	}
	if len(city) > 3 {
		city = city[:3]
	}
	return strings.ToUpper(city)
}

func pickSite(r *Rng) Site {
	total := 0.0
	for _, s := range Sites {
		total += s.Weight
	}
	target := r.Next() * total
	running := 0.0
	for _, s := range Sites {
		running += s.Weight
		if target < running {
			return s
		}
	}
	return Sites[len(Sites)-1]
}

// newDevice ports createSimState from deviceFactory.ts. The order of Rng
// draws mirrors the original so ids, types, models and profiles agree.
func newDevice(seed uint32, index int) *Device {
	r := NewRng(DeriveSeed(seed, "device:"+strconv.Itoa(index)))
	site := pickSite(r)
	deviceType := Pick(r, site.DeviceTypes)
	info := deviceTypeInfos[deviceType]
	faulty := r.Chance(faultyDeviceShare)
	entries := buildMetricEntries(deviceType, site, r, faulty)
	model := Pick(r, info.Models)

	north := r.Gaussian(0, site.SpreadKm/2)
	east := r.Gaussian(0, site.SpreadKm/2)
	lat, lng := offsetByKm(site.Lat, site.Lng, north, east)

	d := &Device{
		ID:      cityCode(site.City) + "-" + strconv.Itoa(1000+index),
		Type:    deviceType,
		Model:   model,
		Site:    site,
		Lat:     lat,
		Lng:     lng,
		Profile: make(MetricProfile, len(entries)),
		Metrics: make([]string, 0, len(entries)),
		State:   make(map[string]SignalState, len(entries)),
		Rng:     r,
		Faulty:  faulty,
		mobile:  info.Mobile,
	}
	for _, e := range entries {
		d.Profile[e.Key] = e.Config
		d.Metrics = append(d.Metrics, e.Key)
		d.State[e.Key] = NewSignalState(e.Config, r)
	}
	d.heading = r.Range(0, 360)
	if info.Mobile {
		d.speedKmh = r.Range(12, 72)
	}
	// The browser may start a device offline; consume the same draws so the
	// stream stays aligned, even though an emulated device always connects.
	if r.Chance(0.035) {
		r.Range(30_000, 600_000)
	}
	for step := 0; step < settleSteps; step++ {
		at := settleAnchor.Add(-time.Duration(settleSteps-step) * 5 * time.Second)
		d.advance(at, settleDT, false, 0)
	}
	r.Chance(0.012) // maintenance flag; not modelled here
	d.Firmware = Pick(r, firmwarePool)
	return d
}

// Step advances every metric by dt seconds at wall-clock time now and returns
// the readings keyed by wire metric name. faults may be nil.
func (d *Device) Step(now time.Time, dt float64, faults *Faults) map[string]float64 {
	faultActive, spike := false, false
	if faults != nil {
		faultActive = faults.Active(d.ID)
		spike = faults.TakeSpike(d.ID)
	}
	d.advance(now, dt, faultActive, boolToFloat(spike))

	readings := make(map[string]float64, len(d.Metrics))
	for _, key := range d.Metrics {
		readings[key] = ReadSignal(d.Profile[key], d.State[key])
	}
	return readings
}

func boolToFloat(b bool) float64 {
	if b {
		return injectedSpikeFactor
	}
	return 0
}

// advance steps every signal. spikeFactor, when non-zero, adds an impulse of
// that multiple of each metric's spike magnitude.
func (d *Device) advance(now time.Time, dt float64, faultActive bool, spikeFactor float64) {
	for _, key := range d.Metrics {
		cfg := d.Profile[key]
		next := StepSignal(cfg, d.State[key], StepContext{
			DT:          dt,
			Rng:         d.Rng,
			Ambient:     ambientForMetric(key, d.Site, now, cfg),
			FaultActive: faultActive,
		})
		next.Spike += spikeFactor * cfg.SpikeMagnitude
		d.State[key] = next
	}
	if d.mobile && d.speedKmh > 0 {
		d.advanceLocation(dt)
	}
}

// advanceLocation moves a mobile asset along a gently curving heading,
// steering it back toward its depot when it strays.
func (d *Device) advanceLocation(dt float64) {
	d.heading = math.Mod(d.heading+d.Rng.Gaussian(0, 6)*dt*0.1, 360)
	distanceKm := d.speedKmh / 3600 * dt
	radians := d.heading * math.Pi / 180
	lat, lng := offsetByKm(d.Lat, d.Lng, math.Cos(radians)*distanceKm, math.Sin(radians)*distanceKm)
	if haversineKm(lat, lng, d.Site.Lat, d.Site.Lng) > d.Site.SpreadKm*2.5 {
		d.heading = math.Mod(bearingTo(lat, lng, d.Site.Lat, d.Site.Lng)+d.Rng.Range(-25, 25)+360, 360)
	}
	d.Lat, d.Lng = lat, lng
}
