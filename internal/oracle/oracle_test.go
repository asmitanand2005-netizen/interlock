package oracle

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/asmitanand2005-netizen/interlock/internal/exec"
	"github.com/asmitanand2005-netizen/interlock/internal/workload"
)

func lock(session, rel, mode string, granted bool) exec.Lock {
	return exec.Lock{Session: session, LockType: "relation", Relation: rel, Mode: mode, Granted: granted}
}

// The classic stall: report holds ACCESS SHARE, the ALTER waits for ACCESS
// EXCLUSIVE, and the insert queues behind the ALTER.
func classic(hold string) exec.Snapshot {
	return exec.Snapshot{
		Sessions: []exec.SessionState{
			{Name: "migration", Pending: "migration.1", BlockedBy: []string{"report"}, Hold: hold},
			{Name: "report", Tx: "in-transaction", Last: "report.2"},
			{Name: "writer", Pending: "writer.1", BlockedBy: []string{"migration"}},
		},
		Locks: []exec.Lock{
			lock("migration", "orders", AccessExclusive, false),
			lock("report", "orders", AccessShare, true),
			lock("writer", "orders", RowExclusive, false),
		},
	}
}

func TestQueueStall(t *testing.T) {
	got := Edges(classic(workload.HoldBrief), false, nil)
	want := []Event{{
		Kind:    QueueStall,
		Victim:  &Party{Session: "writer", Step: "writer.1", Relation: "orders", Mode: RowExclusive},
		Blocker: &Party{Session: "migration", Step: "migration.1", Relation: "orders", Mode: AccessExclusive},
		Hold:    workload.HoldBrief,
		Holders: []Party{{Session: "report", Step: "report.2", Relation: "orders", Mode: AccessShare, Granted: true}},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %+v\nwant %+v", got, want)
	}
	if !got[0].Kind.Finding() {
		t.Fatal("a queue stall is a finding")
	}
}

func TestBoundedStallIsNotAFinding(t *testing.T) {
	got := Edges(classic(workload.HoldBrief), true, nil)
	if len(got) != 1 || got[0].Kind != BoundedStall || got[0].Kind.Finding() {
		t.Fatalf("got %+v, want one bounded stall that is not a finding", got)
	}
}

// AcquiredBy names the holder's step when the tracker knows it; otherwise
// the holder's last statement stands in.
func TestHolderStepFromAcquiredBy(t *testing.T) {
	got := Edges(classic(workload.HoldBrief), false, func(s, rel, mode string) string {
		if s == "report" && rel == "orders" && mode == AccessShare {
			return "report.1"
		}
		return ""
	})
	if got[0].Holders[0].Step != "report.1" {
		t.Fatalf("holder step = %s, want report.1", got[0].Holders[0].Step)
	}
}

// A CREATE INDEX between its DDL and COMMIT steps holds SHARE, and the
// insert waits for it.
func TestLongHeldLock(t *testing.T) {
	snap := exec.Snapshot{
		Sessions: []exec.SessionState{
			{Name: "migration", Tx: "in-transaction", Last: "migration.1", Hold: workload.HoldLong},
			{Name: "writer", Pending: "writer.1", BlockedBy: []string{"migration"}},
		},
		Locks: []exec.Lock{
			lock("migration", "orders", Share, true),
			lock("writer", "orders", RowExclusive, false),
		},
	}
	for _, bounded := range []bool{false, true} {
		got := Edges(snap, bounded, nil)
		if len(got) != 1 || got[0].Kind != HeldLock || got[0].Blocker.Step != "migration.1" ||
			!got[0].Blocker.Granted || got[0].Holders != nil {
			t.Fatalf("bounded=%t: got %+v, want a held lock by migration.1", bounded, got)
		}
	}
}

// The migration holds ACCESS EXCLUSIVE on orders while it waits for
// customers. The writer on orders is blocked by a held lock, not queued:
// matching on the victim's relation keeps the two apart. A reader on
// customers is queued behind the migration.
func TestHoldOneTableWaitAnother(t *testing.T) {
	snap := exec.Snapshot{
		Sessions: []exec.SessionState{
			{Name: "migration", Pending: "migration.1", BlockedBy: []string{"report"}, Hold: workload.HoldBrief},
			{Name: "reader", Pending: "reader.1", BlockedBy: []string{"migration"}},
			{Name: "report", Tx: "in-transaction", Last: "report.2"},
			{Name: "writer", Pending: "writer.1", BlockedBy: []string{"migration"}},
		},
		Locks: []exec.Lock{
			lock("migration", "customers", AccessExclusive, false),
			lock("migration", "orders", AccessExclusive, true),
			lock("reader", "customers", AccessShare, false),
			lock("report", "customers", AccessShare, true),
			lock("writer", "orders", RowExclusive, false),
		},
	}
	kinds := func(bounded bool) map[string]Kind {
		out := map[string]Kind{}
		for _, e := range Edges(snap, bounded, nil) {
			out[e.Victim.Session] = e.Kind
			if len(e.Holders) != 1 || e.Holders[0].Relation != "customers" {
				t.Errorf("holders = %+v, want report on customers", e.Holders)
			}
		}
		return out
	}
	if got, want := kinds(false), map[string]Kind{"reader": QueueStall, "writer": HeldLock}; !reflect.DeepEqual(got, want) {
		t.Fatalf("unbounded: %v, want %v", got, want)
	}
	if got, want := kinds(true), map[string]Kind{"reader": BoundedStall, "writer": BriefHeldLock}; !reflect.DeepEqual(got, want) {
		t.Fatalf("bounded: %v, want %v", got, want)
	}
}

func TestAppToAppBlockIsIgnored(t *testing.T) {
	snap := exec.Snapshot{
		Sessions: []exec.SessionState{
			{Name: "migration", Tx: "idle"},
			{Name: "a", Tx: "in-transaction", Last: "a.1"},
			{Name: "b", Pending: "b.1", BlockedBy: []string{"a"}},
		},
		Locks: []exec.Lock{lock("a", "orders", AccessExclusive, true), lock("b", "orders", AccessShare, false)},
	}
	if got := Edges(snap, false, nil); len(got) != 0 {
		t.Fatalf("got %+v, want nothing", got)
	}
}

func TestUnclassified(t *testing.T) {
	row := exec.Snapshot{
		Sessions: []exec.SessionState{
			{Name: "migration", Tx: "in-transaction", Last: "migration.1", Hold: workload.HoldLong},
			{Name: "writer", Pending: "writer.1", BlockedBy: []string{"migration"}},
		},
		Locks: []exec.Lock{{Session: "writer", LockType: "transactionid", Mode: Share}},
	}
	got := Edges(row, false, nil)
	if len(got) != 1 || got[0].Kind != Unclassified || !strings.Contains(got[0].Reason, "transactionid") {
		t.Fatalf("row lock: got %+v", got)
	}
	row.Locks = []exec.Lock{lock("migration", "orders", AccessShare, true), lock("writer", "orders", RowExclusive, false)}
	got = Edges(row, false, nil)
	if len(got) != 1 || got[0].Kind != Unclassified || got[0].Kind.Finding() {
		t.Fatalf("no conflicting lock: got %+v", got)
	}
}

// step builds a StepResult for Analyze tests.
func step(id string, snap exec.Snapshot, finished ...exec.Statement) exec.StepResult {
	return exec.StepResult{Step: id, Finished: finished, Snapshot: snap}
}

// In a group, migration.1 takes ACCESS EXCLUSIVE and migration.2 runs after
// it. The holder is migration.1, the statement that locked, even though
// migration.2 is the session's latest. Seen after two steps, the event is
// reported once, at the first.
func TestAnalyzeNamesTheStepThatLocked(t *testing.T) {
	plan := &workload.Plan{}
	held := func(last string, writer bool) exec.Snapshot {
		s := exec.Snapshot{
			Sessions: []exec.SessionState{{Name: "migration", Tx: "in-transaction", Last: last, Hold: workload.HoldGroup}},
			Locks:    []exec.Lock{lock("migration", "orders", AccessExclusive, true)},
		}
		if writer {
			s.Sessions = append(s.Sessions, exec.SessionState{Name: "writer", Pending: "writer.1", BlockedBy: []string{"migration"}})
			s.Locks = append(s.Locks, lock("writer", "orders", RowExclusive, false))
		}
		return s
	}
	tr := &exec.Trace{Steps: []exec.StepResult{
		step("migration.group.begin", exec.Snapshot{Sessions: []exec.SessionState{{Name: "migration", Tx: "in-transaction"}}}),
		step("migration.1", held("migration.1", false), exec.Statement{Step: "migration.1", Outcome: exec.Done}),
		step("writer.1", held("migration.1", true)),
		step("migration.2", held("migration.2", true), exec.Statement{Step: "migration.2", Outcome: exec.Done}),
		step("migration.group.commit", exec.Snapshot{Sessions: []exec.SessionState{{Name: "migration", Tx: "idle"}, {Name: "writer", Tx: "idle"}}},
			exec.Statement{Step: "migration.group.commit", Outcome: exec.Done}, exec.Statement{Step: "writer.1", Outcome: exec.Done}),
	}}
	rep := Analyze(plan, tr)
	if len(rep.Events) != 1 {
		t.Fatalf("events = %+v, want one", rep.Events)
	}
	e := rep.Events[0]
	if e.Kind != HeldLock || e.Blocker.Step != "migration.1" || e.StepID != "writer.1" || e.Step != 2 {
		t.Fatalf("event = %+v", e)
	}
	if rep.Pass() || !reflect.DeepEqual(rep.Failures(), []string{"held-lock after step writer.1"}) {
		t.Fatalf("failures = %v", rep.Failures())
	}
}

func TestAnalyzeDeadlocks(t *testing.T) {
	plan := &workload.Plan{}
	closing := func(cycle []string, victim string) exec.StepResult {
		r := step(cycle[1]+".3", exec.Snapshot{},
			exec.Statement{Step: cycle[0] + ".3", Outcome: exec.Done},
			exec.Statement{Step: victim + ".3", Outcome: exec.Failed, Code: "40P01", Deadlock: true})
		r.Cycle = cycle
		r.CycleLocks = []exec.Lock{
			lock(cycle[0], "a_t", RowExclusive, true), lock(cycle[0], "b_t", AccessExclusive, false),
			lock(cycle[1], "a_t", AccessExclusive, false), lock(cycle[1], "b_t", RowExclusive, true),
		}
		return r
	}
	prev := step("x.2", exec.Snapshot{Sessions: []exec.SessionState{{Name: "a", Pending: "a.3"}, {Name: "migration", Pending: "migration.3"}}})

	rep := Analyze(plan, &exec.Trace{Steps: []exec.StepResult{prev, closing([]string{"a", "migration"}, "a")}})
	if len(rep.Findings()) != 1 || rep.Events[0].Kind != Deadlock {
		t.Fatalf("events = %+v", rep.Events)
	}
	waits := rep.Events[0].Waits
	want := []Party{
		{Session: "a", Step: "a.3", Relation: "b_t", Mode: AccessExclusive},
		{Session: "migration", Step: "migration.3", Relation: "a_t", Mode: AccessExclusive},
	}
	if !reflect.DeepEqual(waits, want) {
		t.Fatalf("waits = %+v\nwant %+v", waits, want)
	}

	// Same cycle, other victim: the same signature.
	other := Analyze(plan, &exec.Trace{Steps: []exec.StepResult{prev, closing([]string{"a", "migration"}, "migration")}})
	if other.Events[0].Key() != rep.Events[0].Key() {
		t.Fatalf("victim changed the signature:\n%s\n%s", other.Events[0].Key(), rep.Events[0].Key())
	}

	app := Analyze(plan, &exec.Trace{Steps: []exec.StepResult{closing([]string{"a", "b"}, "b")}})
	if len(app.Events) != 1 || app.Events[0].Kind != AppDeadlock || len(app.Findings()) != 0 {
		t.Fatalf("app-only deadlock: %+v", app.Events)
	}
}

// No poll saw the cycle (PostgreSQL broke it within deadlock_timeout,
// before the next poll), so the step has no Cycle or CycleLocks. The
// victim's error still names the cycle and the waits, so the migration's
// part is known whichever session was aborted.
func TestDeadlockFromErrorDetail(t *testing.T) {
	plan := &workload.Plan{}
	prev := step("x.2", exec.Snapshot{Sessions: []exec.SessionState{{Name: "a", Pending: "a.3"}, {Name: "migration", Pending: "migration.3"}}})
	closing := step("a.3", exec.Snapshot{},
		exec.Statement{Step: "a.3", Outcome: exec.Failed, Code: "40P01", Deadlock: true,
			Cycle: []string{"a", "migration"},
			Waits: []exec.Lock{
				lock("a", "b_t", AccessExclusive, false),
				lock("migration", "a_t", AccessExclusive, false),
				{Session: "a", LockType: "transaction", Mode: "ShareLock"},
			}},
		exec.Statement{Step: "migration.3", Outcome: exec.Done})
	if closing.Cycle != nil || closing.CycleLocks != nil {
		t.Fatal("the test needs a step with no polled cycle")
	}
	rep := Analyze(plan, &exec.Trace{Steps: []exec.StepResult{prev, closing}})
	if len(rep.Events) != 1 || rep.Events[0].Kind != Deadlock || rep.Pass() {
		t.Fatalf("events = %+v, want a Deadlock finding", rep.Events)
	}
	e := rep.Events[0]
	want := []Party{
		{Session: "a", Step: "a.3", Relation: "b_t", Mode: AccessExclusive},
		{Session: "migration", Step: "migration.3", Relation: "a_t", Mode: AccessExclusive},
	}
	if !reflect.DeepEqual(e.Cycle, []string{"a", "migration"}) || !reflect.DeepEqual(e.Waits, want) {
		t.Fatalf("cycle %v, waits %+v", e.Cycle, e.Waits)
	}

	// The same deadlock seen by a poll has the same signature.
	seen := closing
	seen.Finished = []exec.Statement{{Step: "a.3", Outcome: exec.Failed, Code: "40P01", Deadlock: true}, closing.Finished[1]}
	seen.Cycle = []string{"a", "migration"}
	seen.CycleLocks = []exec.Lock{lock("a", "b_t", AccessExclusive, false), lock("migration", "a_t", AccessExclusive, false)}
	polled := Analyze(plan, &exec.Trace{Steps: []exec.StepResult{prev, seen}})
	if polled.Events[0].Key() != e.Key() {
		t.Fatalf("polled and DETAIL signatures differ:\n%s\n%s", polled.Events[0].Key(), e.Key())
	}

	// A poll saw the cycle, but PostgreSQL broke it before the poll read its
	// locks: one wait or both are gone, and the waits come from the DETAIL.
	for _, late := range [][]exec.Lock{
		{lock("migration", "b_t", AccessExclusive, true)},
		{lock("a", "b_t", AccessExclusive, false), lock("migration", "b_t", AccessExclusive, true)},
	} {
		raced := closing
		raced.Cycle, raced.CycleLocks = []string{"a", "migration"}, late
		got := Analyze(plan, &exec.Trace{Steps: []exec.StepResult{prev, raced}}).Events
		if len(got) != 1 || !reflect.DeepEqual(got[0].Waits, want) {
			t.Errorf("cycle locks read late (%v): events %+v", late, got)
		}
	}

	// Without the DETAIL and without a poll nothing names the cycle, and an
	// app victim is all that is known: recorded, not a finding.
	bare := closing
	bare.Finished = []exec.Statement{{Step: "a.3", Outcome: exec.Failed, Code: "40P01", Deadlock: true}}
	if got := Analyze(plan, &exec.Trace{Steps: []exec.StepResult{prev, bare}}); got.Events[0].Kind != AppDeadlock {
		t.Fatalf("bare deadlock = %+v", got.Events[0])
	}
}

func TestFailures(t *testing.T) {
	plan := &workload.Plan{LockTimeout: "2s"}
	tr := &exec.Trace{
		Steps: []exec.StepResult{
			step("migration.timeout", classic(workload.HoldBrief),
				exec.Statement{Step: "migration.1", Outcome: exec.Failed, Code: "57014", Timeout: true, Retry: true}),
		},
		MigrationIncomplete: []string{"migration.1"},
		MigrationNotRun:     []string{"migration.2"},
		Asserts:             []exec.AssertResult{{SQL: "SELECT false"}, {SQL: "SELECT x", Error: "column \"x\" does not exist"}, {SQL: "SELECT true", Passed: true}},
	}
	rep := Analyze(plan, tr)
	if rep.Count(BoundedStall) != 1 || len(rep.Timeouts) != 1 || !rep.Timeouts[0].Retry {
		t.Fatalf("report = %+v", rep)
	}
	want := []string{
		"sessions still waiting: migration, writer",
		"migration did not complete: migration.1 failed; not run: migration.2",
		"assert failed: SELECT false",
		`assert failed: SELECT x (column "x" does not exist)`,
	}
	if got := rep.Failures(); !reflect.DeepEqual(got, want) {
		t.Fatalf("failures:\n%q\nwant\n%q", got, want)
	}
}

// With several conflicting modes held on the relation, the blocker is the
// strongest one.
func TestBlockerIsStrongestMode(t *testing.T) {
	snap := exec.Snapshot{
		Sessions: []exec.SessionState{
			{Name: "migration", Tx: "in-transaction", Last: "migration.2", Hold: workload.HoldGroup},
			{Name: "writer", Pending: "writer.1", BlockedBy: []string{"migration"}},
		},
		Locks: []exec.Lock{
			lock("migration", "orders", Share, true),
			lock("migration", "orders", ShareRowExclusive, true),
			lock("writer", "orders", RowExclusive, false),
		},
	}
	got := Edges(snap, false, nil)
	if len(got) != 1 || got[0].Blocker.Mode != ShareRowExclusive {
		t.Fatalf("got %+v, want SHARE ROW EXCLUSIVE as the blocker", got)
	}
}

// Between a group's instant last statement and COMMIT the engine can pause
// and a deploy does not. A lock only that statement took is therefore brief;
// one an earlier statement took is held across the group as before.
func TestGroupsInstantLastStatement(t *testing.T) {
	brief := func(sql string) workload.MigrationStmt {
		return workload.MigrationStmt{SQL: sql, Hold: workload.HoldBrief}
	}
	plan := &workload.Plan{Workload: &workload.Workload{Migration: workload.Migration{Group: []int{1, 2},
		Statements: []workload.MigrationStmt{brief("CREATE TABLE n (id int REFERENCES orders)"), brief("ALTER TABLE orders ADD COLUMN x int")}}}}
	bounded := *plan
	bounded.LockTimeout = "2s"
	first := lock("migration", "orders", ShareRowExclusive, true) // taken by migration.1
	last := lock("migration", "orders", AccessExclusive, true)    // taken by migration.2
	other := lock("migration", "customers", AccessExclusive, false)
	for _, c := range []struct {
		name       string
		plan       *workload.Plan
		early      []exec.Lock // held after migration.1
		waiting    bool        // migration.2 still waits, for customers
		victim     string
		kind       Kind
		hold, step string
	}{
		{"only the last statement's lock is in the way", plan, nil, false, RowExclusive, BriefHeldLock, workload.HoldBrief, "migration.2"},
		{"an earlier lock is in the way too", plan, []exec.Lock{first}, false, RowExclusive, HeldLock, workload.HoldGroup, "migration.1"},
		{"the earlier lock lets the app through", plan, []exec.Lock{first}, false, AccessShare, BriefHeldLock, workload.HoldBrief, "migration.2"},
		{"the last statement waits, with no lock_timeout", plan, nil, true, RowExclusive, HeldLock, workload.HoldGroup, "migration.2"},
		{"the last statement waits, with lock_timeout", &bounded, nil, true, RowExclusive, BriefHeldLock, workload.HoldBrief, "migration.2"},
		{"an earlier lock, with lock_timeout", &bounded, []exec.Lock{first}, true, RowExclusive, HeldLock, workload.HoldGroup, "migration.1"},
	} {
		t.Run(c.name, func(t *testing.T) {
			mig := exec.SessionState{Name: "migration", Tx: "in-transaction", Last: "migration.1", Hold: workload.HoldGroup}
			one := exec.Snapshot{Sessions: []exec.SessionState{mig}, Locks: c.early}
			mig.Last = "migration.2"
			locks := append(slices.Clone(c.early), last)
			if c.waiting {
				mig = exec.SessionState{Name: "migration", Pending: "migration.2", Last: "migration.1", Hold: workload.HoldGroup, BlockedBy: []string{"app"}}
				locks = append(locks, other)
			}
			two := exec.Snapshot{Sessions: []exec.SessionState{mig}, Locks: locks}
			three := exec.Snapshot{
				Sessions: []exec.SessionState{mig, {Name: "writer", Pending: "writer.1", BlockedBy: []string{"migration"}}},
				Locks:    append(slices.Clone(locks), lock("writer", "orders", c.victim, false)),
			}
			rep := Analyze(c.plan, &exec.Trace{Steps: []exec.StepResult{step("migration.1", one), step("migration.2", two), step("writer.1", three)}})
			if len(rep.Events) != 1 {
				t.Fatalf("events = %+v, want one", rep.Events)
			}
			if e := rep.Events[0]; e.Kind != c.kind || e.Hold != c.hold || e.Blocker.Step != c.step {
				t.Errorf("%s, hold %s, lock of %s; want %s, %s, %s", e.Kind, e.Hold, e.Blocker.Step, c.kind, c.hold, c.step)
			}
		})
	}
}
