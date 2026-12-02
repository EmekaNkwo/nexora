package emulator

// Per-device-type metric profiles, ported from buildMetricProfile in
// frontend/src/services/simulator/profiles.ts. Draw order from the Rng is
// part of the contract: do not reorder statements.

func coldStorageProfile(r *Rng, indoor SignalConfig, boost float64) []metricConfig {
	// Refrigerated: narrow band, strong control loop, barely feels ambient.
	setPoint := Pick(r, []float64{2.5, 3.0, 4.0, -18.0})
	temperature := newConfig(func(c *SignalConfig) {
		c.Baseline = setPoint
		c.Min, c.Max = setPoint-14, setPoint+46
		c.MeanReversion = 0.45
		c.Noise = 0.11
		c.AmbientCoupling = 0.035
		c.SpikeChance = 0.0008 + boost*0.012
		c.SpikeMagnitude = 1.4 + boost*4.5
		c.SpikeDecay = 0.6
		c.Decimals = 1
		c.FaultCeiling = 26
		c.FaultRampPerSecond = 0.75
	})
	humidity := newConfig(func(c *SignalConfig) {
		c.Baseline = r.Range(58, 72)
		c.Min, c.Max = 20, 100
		c.MeanReversion = 0.2
		c.Noise = 0.5
		c.AmbientCoupling = 0.08
		c.Decimals = 0
		c.FaultCeiling = 22
	})
	discharge := r.Range(0.35, 1.1)
	start := r.Range(62, 100)
	return []metricConfig{
		{"temperature", temperature},
		{"humidity", humidity},
		{"battery", batteryConfig(discharge, start)},
		{"signalStrength", indoor},
	}
}

func temperatureSensorProfile(s Site, r *Rng, indoor, outdoor SignalConfig, boost float64) []metricConfig {
	isOutdoor := s.ID == "site-nairobi-agri"
	tempBaseline := s.AmbientMean
	if !isOutdoor {
		tempBaseline = r.Range(19.5, 24.5)
	}
	temperature := newConfig(func(c *SignalConfig) {
		c.Baseline = tempBaseline
		c.Min, c.Max = -30, 85
		c.MeanReversion = either(isOutdoor, 0.05, 0.14)
		c.Noise = either(isOutdoor, 0.22, 0.1)
		c.AmbientCoupling = either(isOutdoor, 0.92, 0.28)
		c.SpikeChance = 0.0012 + boost*0.014
		c.SpikeMagnitude = 2.2 + boost*5.5
		c.Decimals = 1
		c.FaultCeiling = 24
		c.FaultRampPerSecond = 0.7
	})
	humBaseline := s.HumidityMean
	if !isOutdoor {
		humBaseline = r.Range(38, 56)
	}
	humidity := newConfig(func(c *SignalConfig) {
		c.Baseline = humBaseline
		c.Min, c.Max = 5, 100
		c.MeanReversion = 0.1
		c.Noise = 0.6
		c.AmbientCoupling = either(isOutdoor, 0.85, 0.2)
		c.Decimals = 0
	})
	discharge := r.Range(0.25, 0.85)
	start := r.Range(55, 100)
	signal := indoor
	if isOutdoor {
		signal = outdoor
	}
	return []metricConfig{
		{"temperature", temperature},
		{"humidity", humidity},
		{"battery", batteryConfig(discharge, start)},
		{"signalStrength", signal},
	}
}

func humiditySensorProfile(s Site, r *Rng, indoor SignalConfig, boost float64) []metricConfig {
	humidity := newConfig(func(c *SignalConfig) {
		c.Baseline = s.HumidityMean + r.Range(-8, 8)
		c.Min, c.Max = 0, 100
		c.MeanReversion = 0.09
		c.Noise = 0.75
		c.AmbientCoupling = 0.7
		c.SpikeChance = 0.001 + boost*0.01
		c.SpikeMagnitude = 7 + boost*14
		c.Decimals = 0
		c.FaultCeiling = 30
	})
	temperature := newConfig(func(c *SignalConfig) {
		c.Baseline = s.AmbientMean
		c.Min, c.Max = -30, 70
		c.MeanReversion = 0.06
		c.Noise = 0.16
		c.AmbientCoupling = 0.8
		c.Decimals = 1
		c.FaultCeiling = 16
	})
	discharge := r.Range(0.3, 0.9)
	start := r.Range(50, 100)
	return []metricConfig{
		{"humidity", humidity},
		{"temperature", temperature},
		{"battery", batteryConfig(discharge, start)},
		{"signalStrength", indoor},
	}
}

func gpsTrackerProfile(s Site, r *Rng, outdoor SignalConfig) []metricConfig {
	discharge := r.Range(1.4, 3.2)
	start := r.Range(28, 100)
	temperature := newConfig(func(c *SignalConfig) {
		c.Baseline = s.AmbientMean
		c.Min, c.Max = -30, 80
		c.MeanReversion = 0.05
		c.Noise = 0.3
		c.AmbientCoupling = 0.9
		c.Decimals = 1
		c.FaultCeiling = 18
	})
	return []metricConfig{
		{"battery", batteryConfig(discharge, start)},
		{"signalStrength", outdoor},
		{"temperature", temperature},
	}
}

func vehicleTrackerProfile(s Site, r *Rng, outdoor SignalConfig, boost float64) []metricConfig {
	discharge := r.Range(0.9, 2.4)
	start := r.Range(32, 100)
	// Cabin temperature: warmer than ambient, engine heat included.
	temperature := newConfig(func(c *SignalConfig) {
		c.Baseline = s.AmbientMean + r.Range(3, 9)
		c.Min, c.Max = -25, 95
		c.MeanReversion = 0.07
		c.Noise = 0.35
		c.AmbientCoupling = 0.62
		c.SpikeChance = 0.002 + boost*0.015
		c.SpikeMagnitude = 4 + boost*7
		c.Decimals = 1
		c.FaultCeiling = 30
		c.FaultRampPerSecond = 0.9
	})
	power := newConfig(func(c *SignalConfig) {
		c.Baseline = r.Range(0.4, 1.3)
		c.Min, c.Max = 0, 6
		c.MeanReversion = 0.2
		c.Noise = 0.07
		c.AmbientCoupling = 0.35
		c.Decimals = 2
	})
	return []metricConfig{
		{"battery", batteryConfig(discharge, start)},
		{"signalStrength", outdoor},
		{"temperature", temperature},
		{"powerConsumption", power},
	}
}

func meterProfile(deviceType string, r *Rng, indoor SignalConfig, boost float64) []metricConfig {
	var scale float64
	if deviceType == "smart-meter" {
		scale = r.Range(4, 14)
	} else {
		scale = r.Range(9, 26)
	}
	// Coupled to the site activity curve, so load peaks in work hours.
	power := newConfig(func(c *SignalConfig) {
		c.Baseline = scale
		c.Min, c.Max = 0, scale*3.5
		c.MeanReversion = 0.11
		c.Noise = scale * 0.03
		c.AmbientCoupling = 0.55
		c.SpikeChance = 0.003 + boost*0.01
		c.SpikeMagnitude = scale * 0.5
		c.Decimals = 2
		c.FaultCeiling = scale * 1.4
	})
	temperature := newConfig(func(c *SignalConfig) {
		c.Baseline = r.Range(26, 36)
		c.Min, c.Max = -10, 110
		c.MeanReversion = 0.1
		c.Noise = 0.2
		c.AmbientCoupling = 0.3
		c.Decimals = 1
		c.FaultCeiling = 34
		c.FaultRampPerSecond = 1.1
	})
	return []metricConfig{
		{"powerConsumption", power},
		{"temperature", temperature},
		{"signalStrength", indoor},
	}
}

func gatewayProfile(r *Rng, boost float64) []metricConfig {
	// Enclosure temperature: runs hot and is a genuine failure mode.
	temperature := newConfig(func(c *SignalConfig) {
		c.Baseline = r.Range(31, 42)
		c.Min, c.Max = -5, 115
		c.MeanReversion = 0.1
		c.Noise = 0.3
		c.AmbientCoupling = 0.35
		c.SpikeChance = 0.002 + boost*0.016
		c.SpikeMagnitude = 3.5 + boost*8
		c.Decimals = 1
		c.FaultCeiling = 38
		c.FaultRampPerSecond = 1.2
	})
	power := newConfig(func(c *SignalConfig) {
		c.Baseline = r.Range(1.6, 4.2)
		c.Min, c.Max = 0, 14
		c.MeanReversion = 0.15
		c.Noise = 0.1
		c.AmbientCoupling = 0.4
		c.Decimals = 2
	})
	pressure := newConfig(func(c *SignalConfig) {
		c.Baseline = r.Range(1004, 1018)
		c.Min, c.Max = 940, 1060
		c.MeanReversion = 0.03
		c.Noise = 0.18
		c.Decimals = 0
		c.FaultCeiling = -40
	})
	signal := signalConfig(r.Gaussian(-64, 5))
	return []metricConfig{
		{"temperature", temperature},
		{"powerConsumption", power},
		{"pressure", pressure},
		{"signalStrength", signal},
	}
}

func motionSensorProfile(r *Rng, indoor SignalConfig) []metricConfig {
	// Occupancy: event counts, floored at zero, driven by the activity curve
	// so corridors are busy at noon and empty at 03:00.
	motion := newConfig(func(c *SignalConfig) {
		c.Baseline = r.Range(0.4, 1.6)
		c.Min, c.Max = 0, 12
		c.MeanReversion = 0.35
		c.Noise = 0.5
		c.AmbientCoupling = 0.75
		c.SpikeChance = 0.02
		c.SpikeMagnitude = 3
		c.SpikeDecay = 0.25
		c.Decimals = 0
		c.FaultCeiling = 7
	})
	discharge := r.Range(0.2, 0.7)
	start := r.Range(48, 100)
	temperature := newConfig(func(c *SignalConfig) {
		c.Baseline = r.Range(19, 25)
		c.Min, c.Max = -10, 60
		c.MeanReversion = 0.12
		c.Noise = 0.1
		c.AmbientCoupling = 0.25
		c.Decimals = 1
	})
	return []metricConfig{
		{"motion", motion},
		{"battery", batteryConfig(discharge, start)},
		{"signalStrength", indoor},
		{"temperature", temperature},
	}
}

func airQualityProfile(s Site, r *Rng, outdoor SignalConfig, boost float64) []metricConfig {
	airQuality := newConfig(func(c *SignalConfig) {
		c.Baseline = r.Range(32, 78)
		c.Min, c.Max = 0, 500
		c.MeanReversion = 0.045
		c.Noise = 1.6
		c.AmbientCoupling = 0.4
		c.SpikeChance = 0.0035 + boost*0.012
		c.SpikeMagnitude = 55 + boost*90
		c.SpikeDecay = 0.72
		c.Decimals = 0
		c.FaultCeiling = 180
		c.FaultRampPerSecond = 5
	})
	temperature := newConfig(func(c *SignalConfig) {
		c.Baseline = s.AmbientMean
		c.Min, c.Max = -30, 70
		c.MeanReversion = 0.05
		c.Noise = 0.2
		c.AmbientCoupling = 0.88
		c.Decimals = 1
	})
	humidity := newConfig(func(c *SignalConfig) {
		c.Baseline = s.HumidityMean
		c.Min, c.Max = 0, 100
		c.MeanReversion = 0.07
		c.Noise = 0.7
		c.AmbientCoupling = 0.8
		c.Decimals = 0
	})
	discharge := r.Range(0.4, 1.2)
	start := r.Range(45, 100)
	return []metricConfig{
		{"airQuality", airQuality},
		{"temperature", temperature},
		{"humidity", humidity},
		{"battery", batteryConfig(discharge, start)},
		{"signalStrength", outdoor},
	}
}

// either returns a when cond holds, else b.
func either(cond bool, a, b float64) float64 {
	if cond {
		return a
	}
	return b
}
