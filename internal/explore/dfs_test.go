package explore

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/asmitanand2005-netizen/interlock/internal/exec"
)

// model is a workload with no locks: each session runs its steps in order
// and nothing ever blocks. Its schedules are all interleavings.
type model struct {
	sessions []string
	steps    map[string]int
}

func (m model) enabled(pos map[string]int) []string {
	var out []string
	for _, s := range m.sessions {
		if pos[s] < m.steps[s] {
			out = append(out, fmt.Sprintf("%s.%d", s, pos[s]+1))
		}
	}
	return out
}

// drive runs every schedule d chooses on m and returns them, one string per
// schedule, with its preemption count.
func drive(t *testing.T, d Scheduler, m model, observe func(run int, id string) string) []string {
	t.Helper()
	var out []string
	for run := 0; d.Next(); run++ {
		pos := map[string]int{}
		var last *exec.StepResult
		var sched []string
		for {
			id, err := d.Choose(last, m.enabled(pos))
			if err != nil {
				t.Fatal(err)
			}
			if id == "" {
				break
			}
			sched = append(sched, id)
			pos[sessionOf(id)]++
			last = &exec.StepResult{Step: id, Outcome: exec.Outcome(observe(run, id))}
		}
		d.End(Pass)
		out = append(out, fmt.Sprintf("%d %s", d.Preemptions(), strings.Join(sched, " ")))
		if run > 1000 {
			t.Fatal("no end")
		}
	}
	return out
}

func done(int, string) string { return string(exec.Done) }

func TestDFSRunsEachScheduleOnceInBoundOrder(t *testing.T) {
	d := NewDFS(2)
	got := drive(t, d, model{sessions: []string{"a", "b"}, steps: map[string]int{"a": 2, "b": 2}}, done)
	want := []string{
		"0 a.1 a.2 b.1 b.2",
		"0 b.1 b.2 a.1 a.2",
		"1 a.1 b.1 b.2 a.2",
		"1 b.1 a.1 a.2 b.2",
		"2 a.1 b.1 a.2 b.2",
		"2 b.1 a.1 b.2 a.2",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("schedules:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	for k := 0; k <= 2; k++ {
		if !d.Completed(k) {
			t.Errorf("bound %d not complete", k)
		}
	}
}

// Three sessions of two steps: 90 interleavings in all. The count per bound
// is checked against a brute-force count of preemptions.
func TestDFSCountsMatchBruteForce(t *testing.T) {
	m := model{sessions: []string{"a", "b", "c"}, steps: map[string]int{"a": 2, "b": 2, "c": 2}}
	byK := map[int]int{}
	var all func(pos map[string]int, prev string, pre int, n int)
	all = func(pos map[string]int, prev string, pre int, n int) {
		en := m.enabled(pos)
		if len(en) == 0 {
			byK[pre]++
			return
		}
		prevEnabled := slices.ContainsFunc(en, func(id string) bool { return sessionOf(id) == prev })
		for _, id := range en {
			p := pre
			if prev != "" && sessionOf(id) != prev && prevEnabled {
				p++
			}
			pos[sessionOf(id)]++
			all(pos, sessionOf(id), p, n+1)
			pos[sessionOf(id)]--
		}
	}
	all(map[string]int{}, "", 0, 0)

	d := NewDFS(4)
	got := map[int]int{}
	for _, s := range drive(t, d, m, done) {
		var k int
		if _, err := fmt.Sscan(s, &k); err != nil {
			t.Fatal(err)
		}
		got[k]++
	}
	total := 0
	for k := 0; k <= 4; k++ {
		if got[k] != byK[k] {
			t.Errorf("k=%d: DFS ran %d schedules, brute force counts %d", k, got[k], byK[k])
		}
		total += got[k]
	}
	if total != 90 {
		t.Errorf("total %d, want 90", total)
	}
}

// A replayed prefix that observes something else, or finds other steps
// enabled, ends the search with ErrDiverged instead of exploring a
// different tree.
func TestDFSDetectsDivergence(t *testing.T) {
	for _, c := range []struct {
		name    string
		outcome func(run int, id string) exec.Outcome
		extra   func(run int, pos map[string]int) []string
	}{
		{"outcome", func(run int, id string) exec.Outcome {
			if run > 0 && id == "a.1" {
				return exec.Blocked // a.1 blocks on every run after the first
			}
			return exec.Done
		}, nil},
		{"enabled", func(int, string) exec.Outcome { return exec.Done }, func(run int, pos map[string]int) []string {
			if run > 0 && pos["a"] == 1 && pos["b"] == 0 {
				return []string{"c.1"} // after a.1, a step appears that the first run never had
			}
			return nil
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := NewDFS(1)
			m := model{sessions: []string{"a", "b"}, steps: map[string]int{"a": 2, "b": 1}}
			var err error
			for run := 0; d.Next() && err == nil; run++ {
				pos := map[string]int{}
				var last *exec.StepResult
				for {
					en := m.enabled(pos)
					if c.extra != nil {
						en = append(en, c.extra(run, pos)...)
					}
					var id string
					if id, err = d.Choose(last, en); err != nil || id == "" {
						break
					}
					pos[sessionOf(id)]++
					last = &exec.StepResult{Step: id, Outcome: c.outcome(run, id)}
				}
				d.End(Pass)
			}
			if !errors.Is(err, ErrDiverged) {
				t.Fatalf("err = %v, want ErrDiverged", err)
			}
		})
	}
}

// migration.timeout is time passing, not the migration running: switching
// away from a migration that waits for a lock is free, and the timeout
// never counts as continuing the migration.
func TestTimeoutCost(t *testing.T) {
	d := NewDFS(2)
	blocked := &node{session: "migration", enabled: []string{"report.3", "writer.1", "migration.timeout"}}
	if c := d.cost(blocked, "report.3"); c != 0 {
		t.Errorf("switching away from a waiting migration costs %d, want 0", c)
	}
	if got := d.order(blocked)[0]; got != "report.3" {
		t.Errorf("default after a waiting migration is %s, want report.3", got)
	}
	afterReport := &node{session: "report", enabled: []string{"report.3", "migration.timeout"}}
	if c := d.cost(afterReport, "migration.timeout"); c != 1 {
		t.Errorf("firing the timeout while report could go on costs %d, want 1", c)
	}
	retry := &node{session: "migration", enabled: []string{"migration.1", "report.3"}}
	if c := d.cost(retry, "report.3"); c != 1 {
		t.Errorf("switching away from a migration that can retry costs %d, want 1", c)
	}
}
