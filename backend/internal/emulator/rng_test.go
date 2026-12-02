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

func TestDeriveSeedUsesUTF16CodeUnits(t *testing.T) {
	// A non-BMP rune is two UTF-16 code units, so it must hash differently
	// from a single-unit rune and deterministically.
	a := DeriveSeed(1, "\U0001F600")
	if a != DeriveSeed(1, "\U0001F600") {
		t.Fatal("not deterministic")
	}
	if a == DeriveSeed(1, "x") {
		t.Fatal("unexpected collision")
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

func TestRngHelpers(t *testing.T) {
	r := NewRng(5)
	for i := 0; i < 1000; i++ {
		if v := r.Range(2, 4); v < 2 || v >= 4 {
			t.Fatalf("Range out of bounds: %v", v)
		}
		if v := r.Int(1, 3); v < 1 || v > 3 {
			t.Fatalf("Int out of bounds: %v", v)
		}
	}
	if NewRng(1).Chance(0) || !NewRng(1).Chance(1) {
		t.Fatal("Chance edge cases")
	}
	if got := r.Gaussian(10, 0); got != 10 {
		t.Fatalf("Gaussian sd 0: %v", got)
	}
	if got := Pick(NewRng(3), []string{"a", "b", "c"}); got == "" {
		t.Fatal("Pick returned zero value")
	}
}

func TestPickEmptyPanics(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("expected panic")
		}
	}()
	Pick(NewRng(1), []int{})
}
