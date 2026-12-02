// Package emulator is a byte-exact Go port of the frontend's seeded PRNG and
// Ornstein–Uhlenbeck telemetry signal model, so a given seed produces the
// same numbers in the browser simulator and in the backend.
package emulator

import (
	"math"
	"unicode/utf16"
)

// Seeded pseudo-randomness.
//
// The simulator must be reproducible: the same seed has to produce the same
// fleet and the same telemetry sequence, otherwise the behaviour can't be
// asserted in tests. Everything in the emulator draws from one of these
// generators rather than math/rand.

const (
	zeroSeedReplacement = 0x9e3779b9
	mulberryIncrement   = 0x6d2b79f5
	fnvPrime            = 0x01000193
	uint32Range         = 4294967296.0
)

// Rng is a mulberry32 generator with a Box–Muller normal sampler. It is small,
// fast and statistically good enough for simulation.
//
// An Rng is not safe for concurrent use; give each goroutine its own.
type Rng struct {
	state uint32
	// spare caches the second Box–Muller sample; nil when none is pending.
	spare *float64
}

// NewRng returns a generator for seed. Seed 0 is remapped to 0x9e3779b9, as in
// the TypeScript implementation.
func NewRng(seed uint32) *Rng {
	if seed == 0 {
		seed = zeroSeedReplacement
	}
	return &Rng{state: seed}
}

// Next returns a uniform sample in [0, 1).
func (r *Rng) Next() float64 {
	r.state += mulberryIncrement
	t := r.state
	t = (t ^ (t >> 15)) * (t | 1)
	t ^= t + (t^(t>>7))*(t|61)
	return float64(t^(t>>14)) / uint32Range
}

// Range returns a uniform sample in [min, max).
func (r *Rng) Range(min, max float64) float64 {
	return min + r.Next()*(max-min)
}

// Int returns a uniform integer in [min, max].
func (r *Rng) Int(min, max int) int {
	return int(math.Floor(float64(min) + r.Next()*float64(max-min+1)))
}

// Chance reports true with probability p.
func (r *Rng) Chance(p float64) bool {
	return r.Next() < p
}

// Normal returns a standard normal sample, via Box–Muller.
//
// Box–Muller produces two independent samples per pair of uniforms; the spare
// is cached so Normal costs one uniform draw on average.
func (r *Rng) Normal() float64 {
	if r.spare != nil {
		value := *r.spare
		r.spare = nil
		return value
	}
	u, v := 0.0, 0.0
	for u == 0 {
		u = r.Next()
	}
	for v == 0 {
		v = r.Next()
	}
	radius := math.Sqrt(-2 * math.Log(u))
	theta := 2 * math.Pi * v
	spare := radius * math.Sin(theta)
	r.spare = &spare
	return radius * math.Cos(theta)
}

// Gaussian returns a normal sample with the given mean and standard deviation.
func (r *Rng) Gaussian(mean, sd float64) float64 {
	return mean + r.Normal()*sd
}

// Pick returns a uniformly chosen element of items. It panics if items is
// empty, mirroring the TypeScript implementation's throw.
func Pick[T any](r *Rng, items []T) T {
	if len(items) == 0 {
		panic("emulator.Pick called with an empty slice")
	}
	return items[int(math.Floor(r.Next()*float64(len(items))))]
}

// DeriveSeed derives a stable child seed from a parent seed and a string key,
// so each device gets its own independent stream without threading counters
// around. The key is hashed per UTF-16 code unit to match JavaScript's
// String.charCodeAt.
func DeriveSeed(parent uint32, key string) uint32 {
	hash := parent
	for _, unit := range utf16.Encode([]rune(key)) {
		hash = (hash^uint32(unit))*fnvPrime + zeroSeedReplacement
	}
	return hash
}

func clamp(value, min, max float64) float64 {
	if value < min {
		return min
	}
	if value > max {
		return max
	}
	return value
}

// roundTo rounds half toward +Infinity, matching JavaScript's Math.round
// (math.Round would round half away from zero).
func roundTo(value float64, decimals int) float64 {
	factor := math.Pow(10, float64(decimals))
	return math.Floor(value*factor+0.5) / factor
}
