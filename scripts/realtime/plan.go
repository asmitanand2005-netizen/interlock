package main

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"time"
)

// gap separates two events that are to happen in order: long enough for a
// quick statement to be done or waiting, short beside a scan of a big table.
const gap = 20 * time.Millisecond

// timing is when everything of one play starts. The migration's own
// statements follow each other at once.
type timing struct {
	migration time.Duration
	apps      []appTiming
}

type appTiming struct {
	start time.Duration
	// pause is how long the app thinks before each statement.
	pause []time.Duration
}

func (t timing) describe(names []string) string {
	type ev struct {
		at time.Duration
		s  string
	}
	evs := []ev{{t.migration, "migration"}}
	for i, a := range t.apps {
		s := names[i]
		for k, p := range a.pause {
			if p > 0 {
				s += fmt.Sprintf(" (thinks %s before statement %d)", p.Round(time.Millisecond), k+1)
			}
		}
		evs = append(evs, ev{a.start, s})
	}
	slices.SortStableFunc(evs, func(a, b ev) int { return int(a.at - b.at) })
	var out []string
	for _, e := range evs {
		out = append(out, fmt.Sprintf("%s at %s", e.s, e.at.Round(time.Millisecond)))
	}
	return strings.Join(out, ", ")
}

// inTransaction says, for each statement, whether a transaction is open just
// before it: the only place where an app's pause holds locks.
func inTransaction(stmts []string) []bool {
	open, out := false, make([]bool, len(stmts))
	for i, s := range stmts {
		out[i] = open
		f := strings.Fields(strings.ToUpper(strings.TrimRight(strings.TrimSpace(s), ";")))
		if len(f) == 0 {
			continue
		}
		switch f[0] {
		case "BEGIN", "START":
			open = true
		case "COMMIT", "END", "ABORT":
			open = false
		case "ROLLBACK":
			open = slices.Contains(f, "TO")
		}
	}
	return out
}

// directed lists the timings that cover, for the app sessions, every choice of
// starting before the migration or during one of its statements, in every
// order, with no pause or one pause of the given length inside a transaction.
// starts holds when each migration statement starts when the migration runs
// alone. The timings that can show a stall soonest come first.
func directed(sessions [][]string, starts []time.Duration, pause time.Duration, r *rand.Rand) []timing {
	var slots []time.Duration // moments of the migration worth starting at
	for _, s := range starts {
		if len(slots) == 0 || s-slots[len(slots)-1] > 2*gap {
			slots = append(slots, s)
		}
	}
	type think struct{ session, stmt int }
	thinks := []think{{-1, 0}}
	for i, st := range sessions {
		for k, open := range inTransaction(st) {
			if open {
				thinks = append(thinks, think{i, k})
			}
		}
	}
	var first, rest []timing
	seen := map[string]bool{}
	slot := make([]int, len(sessions)) // 0 is before the migration, i is slots[i-1]
	place := func(order []int) {
		before := 0
		for _, s := range slot {
			if s == 0 {
				before++
			}
		}
		for _, th := range thinks {
			t := timing{migration: time.Duration(before) * gap, apps: make([]appTiming, len(sessions))}
			used := map[int]int{}
			for _, i := range order {
				a := appTiming{pause: make([]time.Duration, len(sessions[i]))}
				if s := slot[i]; s == 0 {
					a.start = time.Duration(used[0]) * gap
				} else {
					a.start = t.migration + slots[s-1] + time.Duration(used[s]+1)*gap
				}
				used[slot[i]]++
				if th.session == i {
					a.pause[th.stmt] = pause
				}
				t.apps[i] = a
			}
			key := fmt.Sprint(t)
			if seen[key] {
				continue
			}
			seen[key] = true
			// A session that thinks can hold the migration up only if it came
			// first, and one that does not can be held up only if it came
			// later.
			if th.session >= 0 && slot[th.session] == 0 || th.session < 0 && before < len(sessions) {
				first = append(first, t)
			} else {
				rest = append(rest, t)
			}
		}
	}
	var choose func(i int, orders [][]int)
	choose = func(i int, orders [][]int) {
		if i == len(slot) {
			for _, o := range orders {
				place(o)
			}
			return
		}
		for s := range len(slots) + 1 {
			slot[i] = s
			choose(i+1, orders)
		}
	}
	choose(0, permutations(len(sessions)))
	for _, l := range [][]timing{first, rest} {
		r.Shuffle(len(l), func(a, b int) { l[a], l[b] = l[b], l[a] })
	}
	return append(first, rest...)
}

func permutations(n int) [][]int {
	if n == 0 {
		return [][]int{{}}
	}
	var out [][]int
	for _, p := range permutations(n - 1) {
		for i := range n {
			out = append(out, slices.Insert(slices.Clone(p), i, n-1))
		}
	}
	return out
}

// random is a timing with any start within the migration's length and any
// number of pauses.
func random(sessions [][]string, length, pause time.Duration, r *rand.Rand) timing {
	upTo := func(d time.Duration) time.Duration { return time.Duration(r.Int64N(int64(d) + 1)) }
	t := timing{migration: upTo(4 * gap)}
	for _, st := range sessions {
		a := appTiming{start: upTo(t.migration + length + 4*gap), pause: make([]time.Duration, len(st))}
		for k, open := range inTransaction(st) {
			if open && r.IntN(2) == 0 {
				a.pause[k] = upTo(pause)
			}
		}
		t.apps = append(t.apps, a)
	}
	return t
}
