package eval

import (
	"math"
	"testing"
)

// Reference values from the Wilson formula, worked out by hand with
// z = 1.96: 0 of 10 gives [0, 0.2775], 5 of 10 [0.2366, 0.7634], 10 of 10
// [0.7225, 1], and 3 of 300 [0.0034, 0.0290].
func TestWilson(t *testing.T) {
	for _, c := range []struct {
		k, n   int
		lo, hi float64
	}{
		{0, 10, 0, 0.2775},
		{5, 10, 0.2366, 0.7634},
		{10, 10, 0.7225, 1},
		{3, 300, 0.0034, 0.0290},
		{0, 0, 0, 1},
	} {
		lo, hi := Wilson(c.k, c.n)
		if math.Abs(lo-c.lo) > 0.0001 || math.Abs(hi-c.hi) > 0.0001 {
			t.Errorf("Wilson(%d, %d) = [%.4f, %.4f], want [%.4f, %.4f]", c.k, c.n, lo, hi, c.lo, c.hi)
		}
	}
}

// The interval contains p for every k and n, including the ends where
// rounding pushed a bound past it.
func TestWilsonContainsP(t *testing.T) {
	for n := 1; n <= 300; n++ {
		for k := 0; k <= n; k++ {
			p := float64(k) / float64(n)
			if lo, hi := Wilson(k, n); lo > p || hi < p || lo < 0 || hi > 1 {
				t.Fatalf("Wilson(%d, %d) = [%v, %v] for p = %v", k, n, lo, hi, p)
			}
		}
	}
	if lo, hi := Wilson(30, 30); hi != 1 || lo >= 1 {
		t.Errorf("30 of 30: [%v, %v]", lo, hi)
	}
}

func TestMedian(t *testing.T) {
	for _, c := range []struct {
		xs   []int
		want float64
	}{{nil, 0}, {[]int{3}, 3}, {[]int{9, 1, 4}, 4}, {[]int{4, 1, 9, 2}, 3}} {
		if got := Median(c.xs); got != c.want {
			t.Errorf("Median(%v) = %v, want %v", c.xs, got, c.want)
		}
	}
}
