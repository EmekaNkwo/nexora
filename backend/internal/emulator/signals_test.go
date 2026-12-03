package emulator

import (
	"math"
	"reflect"
	"testing"
)

type runOpts struct {
	dt      float64
	seed    uint32
	ambient *float64
}

// run advances a signal and collects the reported values.
func run(c SignalConfig, steps int, o runOpts) []float64 {
	if o.dt == 0 {
		o.dt = 5
	}
	if o.seed == 0 {
		o.seed = 42
	}
	rng := NewRng(o.seed)
	s := NewSignalState(c, rng)
	out := make([]float64, 0, steps)
	for i := 0; i < steps; i++ {
		s = StepSignal(c, s, StepContext{DT: o.dt, Rng: rng, Ambient: o.ambient})
		out = append(out, ReadSignal(c, s))
	}
	return out
}

func stats(v []float64) (mean, std, lo, hi float64) {
	lo, hi = math.Inf(1), math.Inf(-1)
	for _, x := range v {
		mean += x
		lo, hi = math.Min(lo, x), math.Max(hi, x)
	}
	mean /= float64(len(v))
	for _, x := range v {
		std += (x - mean) * (x - mean)
	}
	return mean, math.Sqrt(std / float64(len(v))), lo, hi
}

func withDefaults(f func(*SignalConfig)) SignalConfig {
	c := DefaultSignalConfig
	f(&c)
	return c
}

func near(got, want, tol float64) bool { return math.Abs(got-want) <= tol }

func TestDefaultSignalConfig(t *testing.T) {
	if !math.IsInf(DefaultSignalConfig.Min, -1) || !math.IsInf(DefaultSignalConfig.Max, 1) {
		t.Fatal("default bounds must be infinite")
	}
	if DefaultSignalConfig.MeanReversion != 0.08 || DefaultSignalConfig.Noise != 0.1 ||
		DefaultSignalConfig.SpikeDecay != 0.4 || DefaultSignalConfig.Decimals != 1 {
		t.Fatalf("unexpected defaults: %+v", DefaultSignalConfig)
	}
}

func TestStepSignal(t *testing.T) {
	t.Run("temporal continuity", func(t *testing.T) {
		c := withDefaults(func(c *SignalConfig) {
			c.Baseline, c.Min, c.Max, c.MeanReversion, c.Noise, c.Decimals = 28, -20, 60, 0.1, 0.12, 1
		})
		v := run(c, 400, runOpts{})
		var total float64
		for i := 1; i < len(v); i++ {
			total += math.Abs(v[i] - v[i-1])
		}
		_, _, lo, hi := stats(v)
		if mean := total / float64(len(v)-1); !(mean < (hi-lo)/4) || !(hi-lo > 0) {
			t.Fatalf("mean step %v spread %v", mean, hi-lo)
		}
	})

	t.Run("reverts to baseline", func(t *testing.T) {
		c := withDefaults(func(c *SignalConfig) {
			c.Baseline, c.Min, c.Max, c.MeanReversion, c.Noise, c.Decimals = 10, -50, 100, 0.4, 0, 2
		})
		rng := NewRng(7)
		s := SignalState{Value: 60}
		for i := 0; i < 60; i++ {
			s = StepSignal(c, s, StepContext{DT: 1, Rng: rng})
		}
		if got := ReadSignal(c, s); !near(got, 10, 0.05) {
			t.Fatalf("got %v", got)
		}
	})

	t.Run("deterministic for a given seed", func(t *testing.T) {
		c := withDefaults(func(c *SignalConfig) {
			c.Baseline, c.Min, c.Max, c.Noise, c.SpikeChance, c.SpikeMagnitude = 5, 0, 10, 0.3, 0.05, 2
		})
		a := run(c, 500, runOpts{dt: 1, seed: 99})
		if !reflect.DeepEqual(a, run(c, 500, runOpts{dt: 1, seed: 99})) {
			t.Fatal("same seed diverged")
		}
		if reflect.DeepEqual(a, run(c, 500, runOpts{dt: 1, seed: 100})) {
			t.Fatal("different seeds identical")
		}
	})

	t.Run("sample-rate independent noise", func(t *testing.T) {
		c := withDefaults(func(c *SignalConfig) {
			c.Baseline, c.Min, c.Max, c.MeanReversion, c.Noise, c.Decimals = 20, -50, 90, 0.05, 0.4, 3
		})
		_, fine, _, _ := stats(run(c, 600, runOpts{dt: 1, seed: 11}))
		_, coarse, _, _ := stats(run(c, 120, runOpts{dt: 5, seed: 11}))
		if !(coarse > fine*0.4) || !(coarse < fine*2.5) {
			t.Fatalf("fine %v coarse %v", fine, coarse)
		}
	})

	t.Run("spike decays", func(t *testing.T) {
		c := withDefaults(func(c *SignalConfig) {
			c.Baseline, c.Min, c.Max, c.MeanReversion, c.Noise, c.SpikeDecay, c.Decimals = 30, 0, 90, 0.15, 0, 0.4, 2
		})
		rng := NewRng(3)
		s := SignalState{Value: 30, Spike: 18}
		if peak := ReadSignal(c, s); peak <= 45 {
			t.Fatalf("peak %v", peak)
		}
		for i := 0; i < 20; i++ {
			s = StepSignal(c, s, StepContext{DT: 1, Rng: rng})
		}
		if got := ReadSignal(c, s); !near(got, 30, 0.5) {
			t.Fatalf("recovered %v", got)
		}
	})

	t.Run("spike below 5% within 10s", func(t *testing.T) {
		c := withDefaults(func(c *SignalConfig) { c.SpikeChance = 0; c.SpikeDecay = 0.4 })
		rng := NewRng(3)
		s := SignalState{Spike: 18}
		for i := 0; i < 10; i++ {
			s = StepSignal(c, s, StepContext{DT: 1, Rng: rng})
		}
		if math.Abs(s.Spike) >= 0.05*18 {
			t.Fatalf("spike %v", s.Spike)
		}
	})

	t.Run("fault escalates and heals", func(t *testing.T) {
		c := withDefaults(func(c *SignalConfig) {
			c.Baseline, c.Min, c.Max, c.MeanReversion, c.Noise = 31, 0, 120, 0.1, 0
			c.FaultCeiling, c.FaultRampPerSecond, c.Decimals = 20, 1, 1
		})
		rng := NewRng(5)
		s := NewSignalState(c, rng)
		var esc []float64
		for i := 0; i < 25; i++ {
			s = StepSignal(c, s, StepContext{DT: 1, Rng: rng, FaultActive: true})
			esc = append(esc, ReadSignal(c, s))
		}
		if esc[len(esc)-1] <= esc[0]+10 {
			t.Fatalf("no escalation: %v -> %v", esc[0], esc[len(esc)-1])
		}
		if s.FaultRamp > 20 {
			t.Fatalf("ramp above ceiling: %v", s.FaultRamp)
		}
		for i := 0; i < 60; i++ {
			s = StepSignal(c, s, StepContext{DT: 1, Rng: rng})
		}
		if got := ReadSignal(c, s); !near(got, 31, 0.5) {
			t.Fatalf("healed %v", got)
		}
	})

	t.Run("fault with zero ramp rate defaults to ceiling/20", func(t *testing.T) {
		c := withDefaults(func(c *SignalConfig) { c.Noise, c.FaultCeiling = 0, 20 })
		s := StepSignal(c, SignalState{}, StepContext{DT: 1, Rng: NewRng(1), FaultActive: true})
		if s.FaultRamp != 1 {
			t.Fatalf("ramp %v", s.FaultRamp)
		}
	})

	t.Run("actuator cools", func(t *testing.T) {
		c := withDefaults(func(c *SignalConfig) {
			c.Baseline, c.Min, c.Max, c.MeanReversion, c.Noise, c.Decimals = 38, 0, 90, 0.02, 0, 1
		})
		rng := NewRng(8)
		s := SignalState{Value: 38}
		start := ReadSignal(c, s)
		for i := 0; i < 30; i++ {
			s = StepSignal(c, s, StepContext{DT: 1, Rng: rng, Actuation: -0.5})
		}
		if got := ReadSignal(c, s); got >= start-5 {
			t.Fatalf("got %v start %v", got, start)
		}
	})

	t.Run("recalibrate clears fault ramp", func(t *testing.T) {
		c := withDefaults(func(c *SignalConfig) { c.Baseline, c.Noise = 10, 0 })
		s := StepSignal(c, SignalState{Value: 50, FaultRamp: 9}, StepContext{DT: 1, Rng: NewRng(1), Recalibrate: true})
		if s.FaultRamp != 0 || s.Value >= 50 {
			t.Fatalf("state %+v", s)
		}
	})

	t.Run("never leaves bounds", func(t *testing.T) {
		c := withDefaults(func(c *SignalConfig) {
			c.Baseline, c.Min, c.Max, c.MeanReversion, c.Noise = 50, 0, 100, 0.01, 8
			c.SpikeChance, c.SpikeMagnitude, c.Decimals = 0.2, 60, 1
		})
		for i, v := range run(c, 2000, runOpts{seed: 21}) {
			if v < 0 || v > 100 {
				t.Fatalf("step %d out of bounds: %v", i, v)
			}
		}
	})

	// With ambient 30 and coupling 0.035 the process target is 4.91 (not 4),
	// so the reading is held within 1 of that target (and 1.5 of baseline).
	t.Run("cold storage stays tight around its target", func(t *testing.T) {
		c := SignalConfig{Baseline: 4, MeanReversion: 0.45, Noise: 0.11, AmbientCoupling: 0.035,
			Min: -10, Max: 50, Decimals: 1, SpikeDecay: 0.4}
		amb := 30.0
		for i, v := range run(c, 2000, runOpts{dt: 1, ambient: &amb}) {
			if i < 5 {
				continue // initial offset from NewSignalState settles first
			}
			if math.Abs(v-4.91) > 1 || math.Abs(v-4) > 1.5 {
				t.Fatalf("step %d: %v", i, v)
			}
		}
	})

	t.Run("DT zero returns identical state", func(t *testing.T) {
		c := withDefaults(func(c *SignalConfig) { c.Baseline = 5 })
		rng := NewRng(1)
		s := SignalState{Value: 7, Spike: 1, FaultRamp: 2}
		if got := StepSignal(c, s, StepContext{DT: 0, Rng: rng}); got != s {
			t.Fatalf("got %+v", got)
		}
		if got := StepSignal(c, s, StepContext{DT: -3, Rng: rng}); got != s {
			t.Fatalf("negative dt: %+v", got)
		}
		if rng.Next() != NewRng(1).Next() {
			t.Fatal("rng consumed on DT=0")
		}
	})

	t.Run("monotonic down never increases", func(t *testing.T) {
		c := withDefaults(func(c *SignalConfig) {
			c.Baseline, c.Min, c.Max, c.MeanReversion, c.Noise = 100, 0, 100, 0, 0.5
			c.DriftPerHour, c.Decimals, c.Monotonic = -1.8, 0, "down"
		})
		v := run(c, 1000, runOpts{dt: 60, seed: 555})
		for i := 1; i < len(v); i++ {
			if v[i] > v[i-1] {
				t.Fatalf("increased at %d: %v -> %v", i, v[i-1], v[i])
			}
		}
		if v[len(v)-1] >= v[0] {
			t.Fatal("never discharged")
		}
	})

	t.Run("monotonic up never decreases", func(t *testing.T) {
		c := withDefaults(func(c *SignalConfig) {
			c.Baseline, c.Noise, c.MeanReversion, c.Monotonic, c.Decimals = 0, 0.5, 0, "up", 3
		})
		v := run(c, 200, runOpts{dt: 1})
		for i := 1; i < len(v); i++ {
			if v[i] < v[i-1] {
				t.Fatalf("decreased at %d", i)
			}
		}
	})
}

func TestResolveTargetViaAmbient(t *testing.T) {
	c := withDefaults(func(c *SignalConfig) { c.Baseline, c.AmbientCoupling = 10, 0.5 })
	amb := 30.0
	if got := resolveTarget(c, &amb); !near(got, 20, 1e-9) {
		t.Fatalf("got %v", got)
	}
	c.AmbientCoupling = 0
	if got := resolveTarget(c, &amb); got != 10 {
		t.Fatalf("zero coupling: %v", got)
	}
	if got := resolveTarget(c, nil); got != 10 {
		t.Fatalf("nil ambient: %v", got)
	}
}

func TestRoundToHalfUp(t *testing.T) {
	if got := roundTo(-2.5, 0); got != -2 { // JS Math.round rounds half toward +Inf
		t.Fatalf("got %v", got)
	}
	if got := roundTo(2.5, 0); got != 3 {
		t.Fatalf("got %v", got)
	}
}

func TestSeriesGoldenDeterminism(t *testing.T) {
	c := withDefaults(func(c *SignalConfig) { c.Baseline, c.Noise = 20, 0.3 })
	if !reflect.DeepEqual(run(c, 500, runOpts{seed: 7}), run(c, 500, runOpts{seed: 7})) {
		t.Fatal("500-step series differ")
	}
}
