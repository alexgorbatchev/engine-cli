package analysis

import "testing"

func TestCombSkipsBeatsBeforeSegment(t *testing.T) {
	// Fine fitting searches up to one frame before the best coarse phase.
	env := []float64{20, 2, 4, 6, 8, 10}
	for _, tc := range []struct {
		lo          int
		phase, want float64
	}{
		{0, -1, 4},   // frames 1 and 3
		{0, -0.5, 5}, // frames 1.5 and 3.5
		{1, -1, 6},   // frames 2 and 4, excluding the preceding segment
		{1, 0, 4},    // frames 1 and 3, including the boundary
	} {
		if got := comb(env, tc.lo, len(env), tc.phase, 2); got != tc.want {
			t.Errorf("lo=%d phase=%g: got %g, want %g", tc.lo, tc.phase, got, tc.want)
		}
	}
}
