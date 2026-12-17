package oracle

import (
	"reflect"
	"testing"

	"github.com/asmitanand2005-netizen/interlock/internal/exec"
	"github.com/asmitanand2005-netizen/interlock/internal/workload"
)

// holder holds SHARE on orders; the migration queues for ACCESS EXCLUSIVE
// behind it; the writer asks for ROW EXCLUSIVE. SHARE conflicts with ROW
// EXCLUSIVE, so the writer would wait without the migration: not a queue
// stall.
func TestAppHeldLockIsNotAQueueStall(t *testing.T) {
	snap := exec.Snapshot{
		Sessions: []exec.SessionState{
			{Name: "holder", Tx: "in-transaction", Last: "holder.2"},
			{Name: "migration", Pending: "migration.1", BlockedBy: []string{"holder"}, Hold: workload.HoldBrief},
			{Name: "writer", Pending: "writer.1", BlockedBy: []string{"holder", "migration"}},
		},
		Locks: []exec.Lock{
			lock("holder", "orders", Share, true),
			lock("migration", "orders", AccessExclusive, false),
			lock("writer", "orders", RowExclusive, false),
		},
	}
	got := Edges(snap, false, nil)
	if len(got) != 1 || got[0].Kind != AppBlocked || got[0].Kind.Finding() {
		t.Fatalf("events = %+v, want one app-blocked", got)
	}
	want := []Party{{Session: "holder", Step: "holder.2", Relation: "orders", Mode: Share, Granted: true}}
	if !reflect.DeepEqual(got[0].Holders, want) {
		t.Fatalf("holders = %+v", got[0].Holders)
	}
	// The classic stall (the holder's ACCESS SHARE does not block a write)
	// is still a queue stall.
	if got := Edges(classic(workload.HoldBrief), false, nil); len(got) != 1 || got[0].Kind != QueueStall {
		t.Fatalf("classic = %+v", got)
	}
}

// A group's CREATE INDEX holds SHARE and its next statement queues for
// ACCESS EXCLUSIVE, with lock_timeout set. The writer is blocked by the
// lock the group holds, whatever is queued: a held lock, not a bounded
// stall.
func TestHeldLockWinsOverQueued(t *testing.T) {
	snap := exec.Snapshot{
		Sessions: []exec.SessionState{
			{Name: "migration", Pending: "migration.2", BlockedBy: []string{"report"}, Hold: workload.HoldGroup, Last: "migration.1"},
			{Name: "report", Tx: "in-transaction", Last: "report.2"},
			{Name: "writer", Pending: "writer.1", BlockedBy: []string{"migration"}},
		},
		Locks: []exec.Lock{
			lock("migration", "orders", Share, true),
			lock("migration", "orders", AccessExclusive, false),
			lock("report", "orders", AccessShare, true),
			lock("writer", "orders", RowExclusive, false),
		},
	}
	got := Edges(snap, true, nil)
	if len(got) != 1 || got[0].Kind != HeldLock || got[0].Blocker.Mode != Share || !got[0].Blocker.Granted {
		t.Fatalf("events = %+v, want a held lock on SHARE", got)
	}
}

// b holds ACCESS EXCLUSIVE on customers; a and the migration hold locks on
// orders and wait for customers; b then asks for orders. Two cycles, (a, b)
// and (b, migration), and PostgreSQL may abort one statement in each.
// A polled cycle none of whose sessions was aborted ended without an error
// (PostgreSQL reordered a wait queue): it is not a deadlock, even in a step
// where an unrelated cycle was broken by a 40P01.
func TestSoftCycleBesideADeadlockIsNotAFinding(t *testing.T) {
	plan := &workload.Plan{}
	prev := step("a.3", exec.Snapshot{Sessions: []exec.SessionState{
		{Name: "a", Pending: "a.3"}, {Name: "b", Last: "b.2"}, {Name: "migration", Pending: "migration.1"}, {Name: "c", Pending: "c.1"},
	}})
	aWait := lock("a", "customers", AccessShare, false)
	bWait := lock("b", "orders", AccessExclusive, false)
	r := step("b.3", exec.Snapshot{}, exec.Statement{Step: "b.3", Outcome: exec.Failed, Code: "40P01", Deadlock: true,
		Cycle: []string{"a", "b"}, Waits: []exec.Lock{aWait, bWait}})
	r.Cycles = [][]string{{"a", "b"}, {"c", "migration"}}
	r.CycleLocks = []exec.Lock{aWait, bWait}
	rep := Analyze(plan, &exec.Trace{Steps: []exec.StepResult{prev, r}})
	if rep.Count(Deadlock) != 0 || rep.Count(AppDeadlock) != 1 {
		t.Fatalf("events = %+v", rep.Events)
	}
}

func TestTwoDeadlocksInOneStep(t *testing.T) {
	plan := &workload.Plan{}
	prev := step("a.3", exec.Snapshot{Sessions: []exec.SessionState{
		{Name: "a", Pending: "a.3"}, {Name: "b", Last: "b.2"}, {Name: "migration", Pending: "migration.2"},
	}})
	detail := func(id string, cycle []string, waits ...exec.Lock) exec.Statement {
		return exec.Statement{Step: id, Outcome: exec.Failed, Code: "40P01", Deadlock: true, Cycle: cycle, Waits: waits}
	}
	aWait := lock("a", "customers", AccessShare, false)
	bWait := lock("b", "orders", AccessExclusive, false)
	mWait := lock("migration", "customers", AccessExclusive, false)

	// Both a and the migration were aborted, each with its own cycle.
	both := step("b.3", exec.Snapshot{},
		detail("a.3", []string{"a", "b"}, aWait, bWait),
		detail("migration.2", []string{"b", "migration"}, bWait, mWait))
	rep := Analyze(plan, &exec.Trace{Steps: []exec.StepResult{prev, both}})
	if len(rep.Events) != 2 || rep.Count(Deadlock) != 1 || rep.Count(AppDeadlock) != 1 || rep.Pass() {
		t.Fatalf("events = %+v", rep.Events)
	}
	for _, e := range rep.Events {
		want := []string{"a.3"}
		if e.Kind == Deadlock {
			want = []string{"migration.2"}
		}
		if !reflect.DeepEqual(e.Victims, want) {
			t.Fatalf("%s victims = %v, want %v", e.Kind, e.Victims, want)
		}
	}

	// Only b was aborted, and its DETAIL names the app cycle. The poll saw
	// both cycles, so the migration's is still a finding.
	onlyB := step("b.3", exec.Snapshot{}, detail("b.3", []string{"a", "b"}, aWait, bWait))
	onlyB.Cycles = [][]string{{"a", "b"}, {"b", "migration"}}
	onlyB.Cycle = onlyB.Cycles[0]
	onlyB.CycleLocks = []exec.Lock{aWait, bWait, mWait}
	rep = Analyze(plan, &exec.Trace{Steps: []exec.StepResult{prev, onlyB}})
	if rep.Count(Deadlock) != 1 || rep.Count(AppDeadlock) != 1 {
		t.Fatalf("events = %+v", rep.Events)
	}
	for _, e := range rep.Events {
		if e.Kind == Deadlock && (len(e.Victims) != 0 || len(e.Waits) != 2) {
			t.Fatalf("migration cycle = %+v", e)
		}
	}
}
