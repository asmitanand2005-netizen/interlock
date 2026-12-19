package explore

import (
	"slices"
	"strings"
	"testing"

	"github.com/asmitanand2005-netizen/interlock/internal/exec"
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

// Explore asks for the next schedule before it checks the budget, so a
// schedule can be picked and never run. Its prefix was not replayed.
func TestDFSCountsOnlyReplaysThatRan(t *testing.T) {
	m := model{sessions: []string{"a", "b"}, steps: map[string]int{"a": 2, "b": 2}}
	d := NewDFS(2)
	// The first two schedules (a then b, b then a) share no prefix.
	for range 2 {
		if !d.Next() {
			t.Fatal("no schedule")
		}
		pos := map[string]int{}
		var last *exec.StepResult
		for {
			id, err := d.Choose(last, m.enabled(pos))
			if err != nil {
				t.Fatal(err)
			}
			if id == "" {
				break
			}
			pos[sessionOf(id)]++
			last = &exec.StepResult{Step: id, Outcome: exec.Done}
		}
		d.End(Pass)
	}
	// The budget would stop here: the third schedule, which would replay
	// a.1, is picked and never run.
	if !d.Next() {
		t.Fatal("no third schedule")
	}
	if d.Replays != 0 || d.Checked != 0 {
		t.Errorf("%d replays, %d steps checked, for a schedule that never ran", d.Replays, d.Checked)
	}
}
