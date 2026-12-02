package emulator

import (
	"fmt"
	"math"
	"time"
)

// MetricProfile maps a wire metric key (for example "temperature") to the
// signal configuration of that metric on one device.
type MetricProfile map[string]SignalConfig

// metricConfig is one profile entry. Profiles are built as ordered slices
// because the order metrics are configured and initialised in determines the
// order random numbers are drawn, which must match the TypeScript simulator.
type metricConfig struct {
	Key    string
	Config SignalConfig
}

// Firmware versions a device may report, as in the frontend simulator.
var firmwarePool = []string{"v2.1.4", "v2.2.0", "v2.3.1", "v2.3.4", "v2.4.0"}

// faultyDeviceShare is the share of the fleet seeded as intentionally faulty.
const faultyDeviceShare = 0.022

// newConfig derives a SignalConfig from DefaultSignalConfig.
func newConfig(set func(c *SignalConfig)) SignalConfig {
	c := DefaultSignalConfig
	set(&c)
	return c
}

// signalConfig is radio signal strength; it behaves the same everywhere,
// with indoor sites a little worse.
func signalConfig(baseline float64) SignalConfig {
	return newConfig(func(c *SignalConfig) {
		c.Baseline = baseline
		c.Min, c.Max = -118, -38
		c.MeanReversion = 0.12
		c.Noise = 1.1
		c.SpikeChance = 0.004
		c.SpikeMagnitude = 9
		c.SpikeDecay = 0.55
		c.Decimals = 0
		c.FaultCeiling = -22
		c.FaultRampPerSecond = -0.9
	})
}

// batteryConfig is a monotonic discharge with no upward noise, integer percent.
func batteryConfig(dischargePerHour, startLevel float64) SignalConfig {
	return newConfig(func(c *SignalConfig) {
		c.Baseline = startLevel
		c.Min, c.Max = 0, 100
		c.MeanReversion = 0
		c.Noise = 0.02
		c.DriftPerHour = -math.Abs(dischargePerHour)
		c.Decimals = 0
		c.Monotonic = MonotonicDown
		c.FaultCeiling = -35
		c.FaultRampPerSecond = -2.2
	})
}

// BuildMetricProfile builds the signal configuration for one device. r
// individualises the device so two cold-storage sensors in the same room sit
// at different set points and starting levels; faulty raises spike rates.
// It panics on an unknown device type.
func BuildMetricProfile(deviceType string, s Site, r *Rng, faulty bool) MetricProfile {
	profile := make(MetricProfile)
	for _, e := range buildMetricEntries(deviceType, s, r, faulty) {
		profile[e.Key] = e.Config
	}
	return profile
}

// buildMetricEntries is BuildMetricProfile with metric order preserved. The
// order matches the object literals in frontend/src/services/simulator/profiles.ts.
func buildMetricEntries(deviceType string, s Site, r *Rng, faulty bool) []metricConfig {
	// Both are drawn up front, unused or not, to keep the stream aligned
	// with the TypeScript implementation.
	indoor := signalConfig(r.Gaussian(-72, 7))
	outdoor := signalConfig(r.Gaussian(-82, 9))
	boost := 0.0
	if faulty {
		boost = 1
	}

	switch deviceType {
	case "cold-storage-sensor":
		return coldStorageProfile(r, indoor, boost)
	case "temperature-sensor":
		return temperatureSensorProfile(s, r, indoor, outdoor, boost)
	case "humidity-sensor":
		return humiditySensorProfile(s, r, indoor, boost)
	case "gps-tracker":
		return gpsTrackerProfile(s, r, outdoor)
	case "vehicle-tracker":
		return vehicleTrackerProfile(s, r, outdoor, boost)
	case "smart-meter", "energy-monitor":
		return meterProfile(deviceType, r, indoor, boost)
	case "industrial-gateway":
		return gatewayProfile(r, boost)
	case "motion-sensor":
		return motionSensorProfile(r, indoor)
	case "air-quality-sensor":
		return airQualityProfile(s, r, outdoor, boost)
	default:
		panic(fmt.Sprintf("emulator: unknown device type %q", deviceType))
	}
}

// activityLevel-driven and ambient-driven target for a metric, or nil when the
// metric has no external coupling.
func ambientForMetric(metric string, s Site, ts time.Time, c SignalConfig) *float64 {
	if c.AmbientCoupling <= 0 {
		return nil
	}
	var v float64
	switch metric {
	case "temperature":
		v = AmbientTemperature(s, ts)
	case "humidity":
		v = AmbientHumidity(s, ts)
	case "airQuality":
		// Pollution tracks traffic, which tracks activity.
		v = c.Baseline * (0.55 + activityLevel(s, epochMillis(ts))*1.1)
	case "powerConsumption", "motion":
		v = c.Baseline * (0.25 + activityLevel(s, epochMillis(ts))*1.6)
	default:
		return nil
	}
	return &v
}
