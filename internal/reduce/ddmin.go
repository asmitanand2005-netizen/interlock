package reduce

import (
	"fmt"
	"strings"
)

// Outcome is what testing one candidate showed.
type Outcome int

const (
	// Gone: the candidate ran, and the finding did not show.
	Gone Outcome = iota
	// Kept: the finding showed with the original's signature.
	Kept
	// Unresolved: not a valid workload, or its projected schedule named a
	// step that could not run.
	Unresolved
)

func (o Outcome) String() string {
	return [...]string{"gone", "kept", "unresolved"}[o]
}

// Test runs the candidate that keeps exactly the units in keep. An error is
// an engine error and ends the reduction; a candidate that cannot be built
// or followed is Unresolved, not an error.
type Test func(keep []Unit) (Outcome, error)

// Stats count the work a reduction did.
type Stats struct {
	Tests      int `json:"tests"`      // candidates run
	Cached     int `json:"cached"`     // candidates asked for again and answered from memory
	Unresolved int `json:"unresolved"` // runs that were unresolved
}

// DDMin returns a subset of units that test says keeps the finding and is
// 1-minimal: removing any one unit more loses it (or leaves it unresolved).
// It is local, not a guaranteed smallest subset. units itself must keep the
// finding. This is Zeller and Hildebrandt's ddmin: split into n parts, try
// each part, then each complement, and refine n when neither keeps it.
func DDMin(units []Unit, test Test) ([]Unit, Stats, error) {
	var st Stats
	seen := map[string]Outcome{}
	run := func(keep []Unit) (Outcome, error) {
		k := key(keep)
		if o, ok := seen[k]; ok {
			st.Cached++
			return o, nil
		}
		o, err := test(keep)
		if err != nil {
			return o, err
		}
		st.Tests++
		if o == Unresolved {
			st.Unresolved++
		}
		seen[k] = o
		return o, nil
	}
	o, err := run(units)
	if err != nil {
		return nil, st, err
	}
	if o != Kept {
		return nil, st, fmt.Errorf("the whole workload does not show the finding (%s)", o)
	}
	n := 2
	for len(units) >= 2 {
		parts := split(units, n)
		reduced := false
		for _, p := range parts {
			if o, err := run(p); err != nil {
				return nil, st, err
			} else if o == Kept {
				units, n, reduced = p, 2, true
				break
			}
		}
		// With two parts, each complement is the other part, already tried.
		if !reduced && n > 2 {
			for i := range parts {
				c := complement(parts, i)
				if o, err := run(c); err != nil {
					return nil, st, err
				} else if o == Kept {
					units, n, reduced = c, max(n-1, 2), true
					break
				}
			}
		}
		if reduced {
			continue
		}
		if n >= len(units) {
			break
		}
		n = min(2*n, len(units))
	}
	return units, st, nil
}

// split cuts units into n parts of nearly equal size, in order.
func split(units []Unit, n int) [][]Unit {
	var parts [][]Unit
	start := 0
	for i := range n {
		end := start + (len(units)-start)/(n-i)
		parts = append(parts, units[start:end])
		start = end
	}
	return parts
}

func complement(parts [][]Unit, skip int) []Unit {
	var out []Unit
	for i, p := range parts {
		if i != skip {
			out = append(out, p...)
		}
	}
	return out
}

func key(units []Unit) string {
	var b strings.Builder
	for _, u := range units {
		b.WriteString(u.String())
		b.WriteByte(' ')
	}
	return b.String()
}
