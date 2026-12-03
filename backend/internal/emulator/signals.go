package emulator

import "math"

// Telemetry signal generation.
//
// Random numbers per tick look nothing like a sensor. A real reading is a
// continuous physical quantity sampled discretely, so the model here is an
// Ornstein–Uhlenbeck process — mean-reverting drift plus Brownian noise —
// layered with the things that actually make operations interesting:
//
//	target  <- baseline, optionally coupled to site ambient conditions
//	drift   <- deterministic trend (battery discharge, sensor ageing)
//	noise   <- Gaussian, scaled by sqrt(dt) so the walk is sample-rate independent
//	spike   <- rare impulse that decays back, not a permanent step
//	fault   <- progressive escalation for devices seeded as faulty
//	actuate <- external influence, e.g. a fan the rule engine switched on
//
// Every function here is pure: state in, state out.

// Monotonic directions for SignalConfig.Monotonic.
const (
	MonotonicNone = ""
	MonotonicDown = "down"
	MonotonicUp   = "up"
)

// SignalConfig describes how one metric of one device behaves.
type SignalConfig struct {
	// Baseline is the resting value the signal reverts toward.
	Baseline float64
	Min, Max float64
	// MeanReversion is the reversion rate per second. 0 = free random walk
	// (battery), 0.5 = snaps back within a couple of seconds (tightly
	// controlled cold store).
	MeanReversion float64
	// Noise is the Gaussian noise standard deviation per sqrt(second).
	Noise float64
	// AmbientCoupling is how strongly site ambient conditions pull the target,
	// 0-1. An outdoor sensor is ~0.9; a cold store is ~0.04 because
	// refrigeration isolates it.
	AmbientCoupling float64
	// DriftPerHour is a deterministic trend per hour, e.g. -1.8 %/h for
	// battery discharge.
	DriftPerHour float64
	// SpikeChance is the probability per second of an impulse.
	SpikeChance float64
	// SpikeMagnitude is the impulse size in signal units.
	SpikeMagnitude float64
	// SpikeDecay is the fraction of the spike that remains after one second.
	SpikeDecay float64
	// FaultRampPerSecond is the escalation per second once a fault is active.
	FaultRampPerSecond float64
	// FaultCeiling caps the fault contribution.
	FaultCeiling float64
	Decimals     int
	// Monotonic prevents noise from pushing the value back up ("down", as
	// with a battery that never refills) or down ("up"). "" disables it.
	Monotonic string
}

// SignalState is the evolving state of one signal.
type SignalState struct {
	// Value is the underlying process value, before spike and fault
	// contributions.
	Value     float64
	Spike     float64
	FaultRamp float64
}

// StepContext carries the per-tick inputs to StepSignal.
type StepContext struct {
	// DT is the elapsed time in seconds.
	DT float64
	// Rng supplies randomness; it must be non-nil whenever DT > 0 and noise or
	// spikes are enabled.
	Rng *Rng
	// Ambient is the site ambient value for this metric at this instant, or
	// nil when unknown.
	Ambient *float64
	// Actuation is external influence in units per second: negative while a
	// cooling fan runs. This is the hook that closes the
	// rule -> command -> telemetry loop.
	Actuation float64
	// FaultActive makes the fault ramp grow; when false it decays away.
	FaultActive bool
	// Recalibrate collapses the value toward the baseline (calibration
	// command).
	Recalibrate bool
}

// DefaultSignalConfig is the baseline configuration other configs are derived
// from by copying and overriding fields.
var DefaultSignalConfig = SignalConfig{
	Baseline:      0,
	Min:           math.Inf(-1),
	Max:           math.Inf(1),
	MeanReversion: 0.08,
	Noise:         0.1,
	SpikeDecay:    0.4,
	Decimals:      1,
}

// NewSignalState starts each device at a slightly different point in its
// range so a fresh fleet does not render as one flat line.
func NewSignalState(c SignalConfig, r *Rng) SignalState {
	spread := math.Max(math.Max(c.Noise*6, math.Abs(c.Baseline)*0.02), 0.4)
	return SignalState{Value: clamp(c.Baseline+r.Gaussian(0, spread), c.Min, c.Max)}
}

// resolveTarget is the value the process reverts toward, after ambient
// coupling.
func resolveTarget(c SignalConfig, ambient *float64) float64 {
	if ambient == nil || c.AmbientCoupling <= 0 {
		return c.Baseline
	}
	return c.Baseline*(1-c.AmbientCoupling) + *ambient*c.AmbientCoupling
}

// StepSignal advances s by ctx.DT seconds and returns the new state. A
// non-positive DT returns s unchanged without consuming randomness.
func StepSignal(c SignalConfig, s SignalState, ctx StepContext) SignalState {
	dt := math.Max(ctx.DT, 0)
	if dt == 0 {
		return s
	}

	target := resolveTarget(c, ctx.Ambient)

	// Exponential pull toward the target. Using 1 - e^(-k*dt) rather than k*dt
	// keeps behaviour stable even when ticks are long or irregular.
	reversion := 1 - math.Exp(-c.MeanReversion*dt)
	next := s.Value + (target-s.Value)*reversion

	if c.Noise > 0 {
		next += ctx.Rng.Gaussian(0, c.Noise*math.Sqrt(dt))
	}

	next += (c.DriftPerHour * dt) / 3600

	if ctx.Actuation != 0 {
		next += ctx.Actuation * dt
	}

	if ctx.Recalibrate {
		// Calibration pulls hard toward baseline and discards accumulated fault.
		next += (c.Baseline - next) * math.Min(1, dt*0.8)
	}

	switch c.Monotonic {
	case MonotonicDown:
		next = math.Min(next, s.Value)
	case MonotonicUp:
		next = math.Max(next, s.Value)
	}

	next = clamp(next, c.Min, c.Max)

	// Spikes: Poisson-ish arrival, exponential decay back to zero.
	spike := s.Spike * math.Pow(c.SpikeDecay, dt)
	if math.Abs(spike) < 1e-4 {
		spike = 0
	}
	if c.SpikeChance > 0 && ctx.Rng.Chance(1-math.Exp(-c.SpikeChance*dt)) {
		direction := -1.0
		if ctx.Rng.Chance(0.78) {
			direction = 1
		}
		spike += direction * c.SpikeMagnitude * ctx.Rng.Range(0.55, 1.35)
	}

	// Faults escalate while active and heal once cleared, which is what gives
	// the 31.2 -> 31.5 -> 38.9 -> 42.4 -> 47.8 shape of a failing sensor.
	faultRamp := s.FaultRamp
	if ctx.FaultActive && c.FaultCeiling != 0 {
		rate := c.FaultRampPerSecond
		if rate == 0 {
			rate = c.FaultCeiling / 20
		}
		limit := math.Abs(c.FaultCeiling)
		faultRamp = clamp(faultRamp+rate*dt, -limit, limit)
	} else if faultRamp != 0 {
		healed := faultRamp * math.Pow(0.82, dt)
		if math.Abs(healed) < 1e-3 {
			healed = 0
		}
		faultRamp = healed
	}
	if ctx.Recalibrate {
		faultRamp = 0
	}

	return SignalState{Value: next, Spike: spike, FaultRamp: faultRamp}
}

// ReadSignal is the value a device actually reports, after all contributions
// and rounding.
func ReadSignal(c SignalConfig, s SignalState) float64 {
	raw := s.Value + s.Spike + s.FaultRamp
	return roundTo(clamp(raw, c.Min, c.Max), c.Decimals)
}
