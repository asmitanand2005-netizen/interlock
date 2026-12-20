package reduce

import (
	"context"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/asmitanand2005-netizen/interlock/internal/oracle"
	"github.com/asmitanand2005-netizen/interlock/internal/pg"
	"github.com/asmitanand2005-netizen/interlock/internal/workload"
)

func units(n int) []Unit {
	var out []Unit
	for i := 1; i <= n; i++ {
		out = append(out, Unit{"s", i})
	}
	return out
}

func has(keep []Unit, ns ...int) bool {
	for _, n := range ns {
		if !slices.Contains(keep, Unit{"s", n}) {
			return false
		}
	}
	return true
}

func TestDDMinFindsTheNeededUnits(t *testing.T) {
	got, st, err := DDMin(units(12), func(keep []Unit) (Outcome, error) {
		if has(keep, 3, 7) {
			return Kept, nil
		}
		return Gone, nil
	})
	if err != nil || !slices.Equal(got, []Unit{{"s", 3}, {"s", 7}}) {
		t.Fatalf("%v, %v", got, err)
	}
	if st.Tests == 0 || st.Unresolved != 0 {
		t.Errorf("stats %+v", st)
	}
}

// Units 5 and 6 are a BEGIN and its COMMIT: a candidate with one and not
// the other is not a workload. ddmin must still get through.
func TestDDMinGetsPastUnresolvedCandidates(t *testing.T) {
	got, st, err := DDMin(units(10), func(keep []Unit) (Outcome, error) {
		if has(keep, 5) != has(keep, 6) {
			return Unresolved, nil
		}
		if has(keep, 2, 5, 6) {
			return Kept, nil
		}
		return Gone, nil
	})
	if err != nil || !slices.Equal(got, []Unit{{"s", 2}, {"s", 5}, {"s", 6}}) {
		t.Fatalf("%v, %v", got, err)
	}
	if st.Unresolved == 0 {
		t.Errorf("no candidate was unresolved: %+v", st)
	}
}

// Over random needed sets, the result keeps the finding and is 1-minimal:
// dropping any one unit loses it.
func TestDDMinIsOneMinimal(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	for range 200 {
		n := 1 + rng.IntN(15)
		// The finding needs every unit of one of two random sets.
		var a, b []int
		for i := 1; i <= n; i++ {
			if rng.IntN(3) == 0 {
				a = append(a, i)
			}
			if rng.IntN(3) == 0 {
				b = append(b, i)
			}
		}
		if len(a) == 0 {
			a = []int{1}
		}
		test := func(keep []Unit) (Outcome, error) {
			if has(keep, a...) || (len(b) > 0 && has(keep, b...)) {
				return Kept, nil
			}
			return Gone, nil
		}
		got, _, err := DDMin(units(n), test)
		if err != nil {
			t.Fatal(err)
		}
		if o, _ := test(got); o != Kept {
			t.Fatalf("n=%d a=%v b=%v: %v does not keep it", n, a, b, got)
		}
		for i := range got {
			less := slices.Delete(slices.Clone(got), i, i+1)
			if o, _ := test(less); o == Kept {
				t.Fatalf("n=%d a=%v b=%v: %v is not 1-minimal, %v keeps it too", n, a, b, got, less)
			}
		}
	}
}

func TestDDMinNeedsTheWholeToKeepIt(t *testing.T) {
	if _, _, err := DDMin(units(3), func([]Unit) (Outcome, error) { return Gone, nil }); err == nil {
		t.Error("no error when the whole workload loses the finding")
	}
}

func sample() *workload.Workload {
	return &workload.Workload{
		Version: 1, Name: "w",
		Migration: workload.Migration{
			Statements: []workload.MigrationStmt{
				{SQL: "ALTER TABLE a ADD COLUMN x int", Hold: "brief"},
				{SQL: "ALTER TABLE a ADD COLUMN y int", Hold: "brief"},
				{SQL: "ALTER TABLE b ADD COLUMN z int", Hold: "brief"},
			},
			Group: []int{2, 3},
		},
		Sessions: map[string]workload.Session{
			"a": {Statements: []string{"BEGIN", "SELECT 1 FROM a", "COMMIT"}},
			"b": {Statements: []string{"INSERT INTO b VALUES (1)"}},
		},
	}
}

func TestUnits(t *testing.T) {
	// a.3 closes a.1's transaction, so it goes with a.1.
	want := []Unit{{"migration", 1}, {"migration", 2}, {"migration", 3}, {"a", 1}, {"a", 2}, {"b", 1}}
	if got := Units(sample()); !slices.Equal(got, want) {
		t.Errorf("%v", got)
	}
}

func TestBuildRenumbersAndProjects(t *testing.T) {
	w := sample()
	c := Build(w, []Unit{{"migration", 1}, {"migration", 3}, {"a", 1}, {"a", 3}})
	m := c.Workload.Migration
	if len(m.Statements) != 2 || m.Statements[1].SQL != "ALTER TABLE b ADD COLUMN z int" || !slices.Equal(m.Group, []int{2}) {
		t.Errorf("migration %+v", m)
	}
	if got := c.Workload.Sessions["a"].Statements; !slices.Equal(got, []string{"BEGIN", "COMMIT"}) {
		t.Errorf("a: %v", got)
	}
	if _, ok := c.Workload.Sessions["b"]; ok {
		t.Error("the empty session b was kept")
	}
	if _, err := workload.Compile(c.Workload); err != nil {
		t.Errorf("not a workload: %v", err)
	}
	got := c.Project([]string{"a.1", "migration.1", "migration.group.begin", "migration.2", "b.1", "migration.3", "a.2", "a.3", "migration.group.commit"})
	want := []string{"a.1", "migration.1", "migration.group.begin", "migration.2", "a.2", "migration.group.commit"}
	if !slices.Equal(got, want) {
		t.Errorf("projected %v, want %v", got, want)
	}
	if c.ToOld["a.2"] != "a.3" || c.ToOld["migration.2"] != "migration.3" {
		t.Errorf("toOld %v", c.ToOld)
	}
	// The original is untouched.
	if len(w.Migration.Statements) != 3 || len(w.Sessions) != 2 {
		t.Errorf("original changed: %+v", w)
	}
}

// Dropping a BEGIN without its COMMIT is not a workload: Compile refuses it.
func TestBuildCanBeInvalid(t *testing.T) {
	c := Build(sample(), []Unit{{"migration", 1}, {"a", 2}, {"a", 3}})
	if _, err := workload.Compile(c.Workload); err == nil {
		t.Error("a COMMIT without BEGIN compiled")
	}
}

func TestMatches(t *testing.T) {
	p := func(session, step, rel, mode string, granted bool) oracle.Party {
		return oracle.Party{Session: session, Step: step, Relation: rel, Mode: mode, Granted: granted}
	}
	victim := p("writer", "writer.3", "orders", "RowExclusiveLock", false)
	blocker := p("migration", "migration.1", "orders", "AccessExclusiveLock", false)
	holder1 := p("report", "report.2", "orders", "AccessShareLock", true)
	holder2 := p("audit", "audit.1", "orders", "AccessShareLock", true)
	orig := oracle.Event{Kind: oracle.QueueStall, Victim: &victim, Blocker: &blocker, Holders: []oracle.Party{holder1, holder2}}
	toOld := map[string]string{"writer.1": "writer.3", "migration.1": "migration.1", "report.1": "report.2", "audit.1": "audit.1"}

	nv := p("writer", "writer.1", "orders", "RowExclusiveLock", false)
	nh := p("report", "report.1", "orders", "AccessShareLock", true)
	got := oracle.Event{Kind: oracle.QueueStall, Victim: &nv, Blocker: &blocker, Holders: []oracle.Party{nh}}
	if !Matches(orig, got, toOld) {
		t.Error("one of two holders, renamed: should match")
	}
	other := p("writer", "writer.2", "orders", "RowExclusiveLock", false)
	if g := got; true {
		g.Victim = &other
		if Matches(orig, g, toOld) {
			t.Error("another victim step matched")
		}
	}
	if g := got; true {
		g.Holders = nil
		if Matches(orig, g, toOld) {
			t.Error("no holder matched")
		}
	}
	if g := got; true {
		g.Kind = oracle.HeldLock
		if Matches(orig, g, toOld) {
			t.Error("another kind matched")
		}
	}
	if g := got; true {
		b := blocker
		b.Mode = "ShareLock"
		g.Blocker = &b
		if Matches(orig, g, toOld) {
			t.Error("another blocker mode matched")
		}
	}
	dl := oracle.Event{Kind: oracle.Deadlock, Cycle: []string{"migration", "report"}}
	if !Matches(dl, oracle.Event{Kind: oracle.Deadlock, Cycle: []string{"migration", "report"}}, nil) ||
		Matches(dl, oracle.Event{Kind: oracle.Deadlock, Cycle: []string{"migration", "writer"}}, nil) {
		t.Error("a deadlock is matched by its cycle")
	}
}

func TestSame(t *testing.T) {
	a := sample()
	if ok, why := Same(a, sample()); !ok {
		t.Error(why)
	}
	b := sample()
	b.Sessions["noise"] = workload.Session{Statements: []string{"SELECT 1"}}
	if ok, why := Same(b, a); ok || why != "kept session noise (1 statements)" {
		t.Errorf("%v %q", ok, why)
	}
	c := sample()
	c.Sessions["a"] = workload.Session{Statements: []string{"BEGIN", "COMMIT"}}
	if ok, _ := Same(c, a); ok {
		t.Error("a dropped statement went unseen")
	}
}

// A transaction's boundaries go together: keeping its BEGIN keeps its
// COMMIT, dropping it drops both, and the statements inside stay.
func TestBuildMovesBoundariesTogether(t *testing.T) {
	with := Build(sample(), []Unit{{"migration", 1}, {"a", 1}, {"b", 1}})
	if got := with.Workload.Sessions["a"].Statements; !slices.Equal(got, []string{"BEGIN", "COMMIT"}) {
		t.Errorf("kept BEGIN: %v", got)
	}
	without := Build(sample(), []Unit{{"migration", 1}, {"a", 2}})
	if got := without.Workload.Sessions["a"].Statements; !slices.Equal(got, []string{"SELECT 1 FROM a"}) {
		t.Errorf("dropped BEGIN: %v", got)
	}
	for _, c := range []*Candidate{with, without} {
		if _, err := workload.Compile(c.Workload); err != nil {
			t.Error(err)
		}
	}
	if Statements(sample()) != 7 || Statements(with.Workload) != 4 {
		t.Errorf("statements %d and %d", Statements(sample()), Statements(with.Workload))
	}
}

// A retried CREATE INDEX CONCURRENTLY has a cleanup step before its retry;
// it keeps its statement's new name, or the schedule cannot be followed.
func TestBuildKeepsCleanupSteps(t *testing.T) {
	w := sample()
	w.Migration.Group = nil
	c := Build(w, []Unit{{"migration", 3}, {"b", 1}})
	got := c.Project([]string{"migration.3", "migration.timeout", "migration.3.cleanup", "migration.3", "b.1"})
	want := []string{"migration.1", "migration.timeout", "migration.1.cleanup", "migration.1", "b.1"}
	if !slices.Equal(got, want) {
		t.Errorf("projected %v, want %v", got, want)
	}
}

// Which session PostgreSQL aborts in a deadlock depends on timing, so a
// deadlock candidate gets three attempts before it counts as lost; any other
// finding gets one.
func TestDeadlockCandidatesGetThreeTries(t *testing.T) {
	defer func(f func(context.Context, *pg.Server, *pg.Template, *workload.Plan, *Candidate, []string, oracle.Event) (Outcome, error)) {
		tryOnce = f
	}(tryOnce)
	w := sample()
	w.Migration.Group = nil
	for _, c := range []struct {
		name     string
		kind     oracle.Kind
		results  []Outcome
		want     Outcome
		attempts int
	}{
		{"deadlock shown on the third try", oracle.Deadlock, []Outcome{Gone, Gone, Kept}, Kept, 3},
		{"deadlock lost three times", oracle.Deadlock, []Outcome{Gone, Gone, Gone}, Gone, 3},
		{"deadlock shown at once", oracle.Deadlock, []Outcome{Kept}, Kept, 1},
		{"other finding lost once", oracle.QueueStall, []Outcome{Gone, Kept}, Gone, 1},
	} {
		attempts := 0
		tryOnce = func(context.Context, *pg.Server, *pg.Template, *workload.Plan, *Candidate, []string, oracle.Event) (Outcome, error) {
			o := c.results[attempts]
			attempts++
			return o, nil
		}
		test := NewTest(context.Background(), nil, nil, w, []string{"a.1"}, oracle.Event{Kind: c.kind, Step: 0})
		got, err := test(Units(w))
		if err != nil || got != c.want || attempts != c.attempts {
			t.Errorf("%s: %v after %d attempts (%v), want %v after %d", c.name, got, attempts, err, c.want, c.attempts)
		}
	}
}
