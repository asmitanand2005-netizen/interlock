package eval

import (
	"math"
	"slices"
)

// Wilson returns the Wilson score interval at 95% for k successes in n
// trials. It stays inside [0, 1] and is not degenerate at k = 0 or k = n,
// where the plain normal interval collapses to a point.
func Wilson(k, n int) (lo, hi float64) {
	if n == 0 {
		return 0, 1
	}
	const z = 1.959963984540054
	p := float64(k) / float64(n)
	nf := float64(n)
	d := 1 + z*z/nf
	center := (p + z*z/(2*nf)) / d
	half := z * math.Sqrt(p*(1-p)/nf+z*z/(4*nf*nf)) / d
	lo, hi = max(0, center-half), min(1, center+half)
	// Rounding can leave a bound a hair on the wrong side of p at k = 0 or
	// k = n; the interval always contains p.
	switch k {
	case 0:
		lo = 0
	case n:
		hi = 1
	}
	return min(lo, p), max(hi, p)
}

// Median returns the median of xs (the mean of the middle two when there
// is an even number), or 0 for none.
func Median(xs []int) float64 {
	if len(xs) == 0 {
		return 0
	}
	s := slices.Clone(xs)
	slices.Sort(s)
	m := len(s) / 2
	if len(s)%2 == 1 {
		return float64(s[m])
	}
	return float64(s[m-1]+s[m]) / 2
}
