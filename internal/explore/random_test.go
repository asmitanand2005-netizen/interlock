package explore

import (
	"slices"
	"strings"
	"testing"
)

// limit stops a scheduler that never runs out after n schedules.
type limit struct {
	Scheduler
	n int
}

func (l *limit) Next() bool {
	l.n--
	return l.n >= 0 && l.Scheduler.Next()
}

func TestRandomRepeatsWithItsSeed(t *testing.T) {
	m := model{sessions: []string{"a", "b", "c"}, steps: map[string]int{"a": 2, "b": 2, "c": 2}}
	one := drive(t, &limit{NewRandom(7), 50}, m, done)
	two := drive(t, &limit{NewRandom(7), 50}, m, done)
	other := drive(t, &limit{NewRandom(8), 50}, m, done)
	if len(one) != 50 || !slices.Equal(one, two) {
		t.Fatalf("seed 7 gave different schedules:\n%s\n\n%s", strings.Join(one, "\n"), strings.Join(two, "\n"))
	}
	if slices.Equal(one, other) {
		t.Error("seeds 7 and 8 gave the same schedules")
	}
}

// Every schedule keeps each session's order and runs every step, and the
// preemption count follows the rule DFS bounds.
func TestRandomSchedulesAreInterleavings(t *testing.T) {
	m := model{sessions: []string{"a", "b"}, steps: map[string]int{"a": 2, "b": 2}}
	all := map[string]bool{}
	for _, s := range drive(t, NewDFS(2), m, done) {
		all[s] = true
	}
	r := NewRandom(1)
	seen := map[string]bool{}
	for _, s := range drive(t, &limit{r, 200}, m, done) {
		if !all[s] {
			t.Errorf("%q is not one of the interleavings with its preemption count", s)
		}
		seen[s] = true
	}
	// 200 draws over 6 schedules: all 6 come up.
	if len(seen) != len(all) || r.Distinct != len(all) {
		t.Errorf("%d different schedules seen, Distinct %d, want %d", len(seen), r.Distinct, len(all))
	}
}

// A session order changes which schedule comes first, not which ones run.
func TestDFSOrderedRunsTheSameSchedules(t *testing.T) {
	m := model{sessions: []string{"a", "b", "c"}, steps: map[string]int{"a": 2, "b": 1, "c": 2}}
	plain := drive(t, NewDFS(2), m, done)
	d := NewDFSOrdered(2, []string{"c", "a", "b"})
	ordered := drive(t, d, m, done)
	if ordered[0] != "0 c.1 c.2 a.1 a.2 b.1" {
		t.Errorf("first schedule %q, want c first", ordered[0])
	}
	if slices.Equal(plain, ordered) {
		t.Error("the order changed nothing")
	}
	slices.Sort(plain)
	slices.Sort(ordered)
	if !slices.Equal(plain, ordered) {
		t.Errorf("different schedules:\n%s\n\n%s", strings.Join(plain, "\n"), strings.Join(ordered, "\n"))
	}
}

// Every schedule after the first replays a prefix, and each replayed step is
// checked.
func TestDFSCountsReplays(t *testing.T) {
	d := NewDFS(2)
	got := drive(t, d, model{sessions: []string{"a", "b"}, steps: map[string]int{"a": 2, "b": 2}}, done)
	// The six schedules of TestDFSRunsEachScheduleOnceInBoundOrder: four
	// share a first step with an earlier one; the replayed steps are a.1,
	// b.1, a.1 b.1 and b.1 a.1.
	if len(got) != 6 || d.Replays != 4 || d.Checked != 6 {
		t.Errorf("%d schedules, %d replays, %d steps checked; want 6, 4, 6", len(got), d.Replays, d.Checked)
	}
}
