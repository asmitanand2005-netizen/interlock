package explain

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/asmitanand2005-netizen/interlock/internal/exec"
	"github.com/asmitanand2005-netizen/interlock/internal/oracle"
	"github.com/asmitanand2005-netizen/interlock/internal/pg"
	"github.com/asmitanand2005-netizen/interlock/internal/workload"
)

// run executes one schedule of testdata/<name>.yaml on PostgreSQL 16 and
// returns the plan and the oracle's report.
func run(t *testing.T, name string, schedule []string) (*workload.Plan, oracle.Report) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	w, err := workload.Load(filepath.Join("testdata", name+".yaml"))
	if err != nil {
		t.Fatal(err)
	}
	plan, err := workload.Compile(w)
	if err != nil {
		t.Fatal(err)
	}
	srv, err := pg.Open(ctx, pg.DSN())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = srv.Close(context.Background()) }()
	tpl, err := srv.NewTemplate(ctx, w.Setup)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { cleanup(t, tpl.Drop(context.Background())) }()
	tr, err := exec.Run(ctx, srv, tpl, plan, schedule, exec.Options{})
	if err != nil {
		t.Fatal(err)
	}
	return plan, oracle.Analyze(plan, tr)
}

// M2 done criterion: pattern 1's unsafe form is a finding, with its chain.
func TestPattern1UnsafeIsAFinding(t *testing.T) {
	plan, rep := run(t, "pattern1_unsafe",
		[]string{"report.1", "report.2", "migration.1", "writer.1", "report.3"})
	f := rep.Findings()
	if len(f) != 1 || f[0].Kind != oracle.QueueStall || rep.Pass() {
		t.Fatalf("findings = %+v, want one queue stall", f)
	}
	if f[0].Holders[0].Step != "report.2" || f[0].Blocker.Step != "migration.1" || f[0].Victim.Step != "writer.1" {
		t.Fatalf("roles = %+v", f[0])
	}
	golden(t, "pattern1_unsafe", Text(plan, rep))
}

// M2 done criterion: the lock_timeout form is recorded as a bounded stall,
// times out, is retried and completes; no finding, and it passes.
func TestPattern1SafeIsBoundedAndCompletesAfterRetry(t *testing.T) {
	plan, rep := run(t, "pattern1_safe", []string{
		"report.1", "report.2", "migration.1", "writer.1", workload.TimeoutStep, "report.3", "migration.1",
	})
	if len(rep.Findings()) != 0 || rep.Count(oracle.BoundedStall) != 1 {
		t.Fatalf("events = %+v, want one bounded stall and no finding", rep.Events)
	}
	if len(rep.Timeouts) != 1 || !rep.Timeouts[0].Retry || len(rep.Incomplete) != 0 {
		t.Fatalf("timeouts = %+v, incomplete = %v", rep.Timeouts, rep.Incomplete)
	}
	if len(rep.Asserts) != 1 || !rep.Asserts[0].Passed || !rep.Pass() {
		t.Fatalf("asserts = %+v, failures = %v", rep.Asserts, rep.Failures())
	}
	golden(t, "pattern1_safe_retry", Text(plan, rep))
}

// The same safe form when the report commits before lock_timeout fires: still
// a bounded stall, no timeout, and it passes.
func TestPattern1SafeWithoutTimeout(t *testing.T) {
	plan, rep := run(t, "pattern1_safe",
		[]string{"report.1", "report.2", "migration.1", "writer.1", "report.3"})
	if len(rep.Findings()) != 0 || len(rep.Timeouts) != 0 || len(rep.Asserts) != 1 || !rep.Pass() {
		t.Fatalf("report = %+v", rep)
	}
	golden(t, "pattern1_safe", Text(plan, rep))
}

// open starts an executor on testdata/<name>.yaml (or another package's
// testdata, by relative path).
func open(t *testing.T, path string) (context.Context, *workload.Plan, *exec.Executor) {
	t.Helper()
	return openWith(t, path, exec.Options{})
}

func openWith(t *testing.T, path string, opts exec.Options) (context.Context, *workload.Plan, *exec.Executor) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	t.Cleanup(cancel)
	w, err := workload.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := workload.Compile(w)
	if err != nil {
		t.Fatal(err)
	}
	srv, err := pg.Open(ctx, pg.DSN())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close(context.Background()) })
	tpl, err := srv.NewTemplate(ctx, w.Setup)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cleanup(t, tpl.Drop(context.Background())) })
	e, err := exec.Start(ctx, srv, tpl, plan, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cleanup(t, e.Close(context.Background())) })
	return ctx, plan, e
}

// withoutVictims drops the line naming the statements PostgreSQL aborted,
// which depends on timing, so a real run's chain can be compared with a
// golden file.
func withoutVictims(text string) string {
	var out []string
	for _, line := range strings.SplitAfter(text, "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), victimsPrefix) {
			out = append(out, line)
		}
	}
	return strings.Join(out, "")
}

// The repro from the review: the holder's SHARE lock blocks the writer
// whether or not the migration is queued, so this is an app block, not a
// queue stall, and the schedule passes once the holder commits.
func TestAppHeldLockIsNotAStall(t *testing.T) {
	plan, rep := run(t, "app_blocked", []string{"holder.1", "holder.2", "migration.1", "writer.1", "holder.3"})
	if rep.Count(oracle.AppBlocked) != 1 || len(rep.Findings()) != 0 || !rep.Pass() {
		t.Fatalf("report = %+v", rep)
	}
	golden(t, "app_blocked_run", Text(plan, rep))
}

// Two cycles break in one step: (a, b) and (b, migration). Whichever
// statements PostgreSQL aborts, the migration's cycle is a Deadlock
// finding and every victim is named.
func TestTwoDeadlocksAtOnce(t *testing.T) {
	for i := 0; i < 3; i++ {
		ctx, plan, e := open(t, filepath.Join("testdata", "two_deadlocks.yaml"))
		tr := steps(t, ctx, e, "b.1", "b.2", "a.1", "a.2", "a.3",
			"migration.group.begin", "migration.1", "migration.2", "b.3")
		rep := oracle.Analyze(plan, tr)
		var victims []string
		found := false
		for _, ev := range rep.Events {
			victims = append(victims, ev.Victims...)
			if ev.Kind == oracle.Deadlock && slices.Equal(ev.Cycle, []string{"b", "migration"}) {
				found = true
			}
		}
		if !found || rep.Pass() || len(victims) == 0 {
			t.Fatalf("run %d: events = %+v\n%s", i, rep.Events, tr)
		}
		t.Logf("run %d: victims %v", i, victims)
	}
}

// cleanup fails the test when closing or dropping fails: a run database
// that survives its run is a leak (Template.Drop reports one).
func cleanup(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Errorf("cleanup: %v", err)
	}
}

// steps runs a schedule prefix and returns it as a trace for the oracle.
func steps(t *testing.T, ctx context.Context, e *exec.Executor, ids ...string) *exec.Trace {
	t.Helper()
	tr := &exec.Trace{}
	for _, id := range ids {
		r, err := e.Step(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		tr.Steps = append(tr.Steps, r)
	}
	return tr
}

// A real deadlock between the migration's group and an app transaction.
// PostgreSQL picks the victim by timing, so the run stops at the step that
// closes the cycle; the chain shows only the cycle and is the same every
// time.
func TestMigrationDeadlockChain(t *testing.T) {
	for i := 0; i < 3; i++ {
		ctx, plan, e := open(t, filepath.Join("testdata", "migration_deadlock.yaml"))
		tr := steps(t, ctx, e, "a.1", "a.2", "migration.group.begin", "migration.1", "migration.2", "a.3")
		rep := oracle.Analyze(plan, tr)
		var dl []oracle.Event
		for _, ev := range rep.Events {
			if ev.Kind == oracle.Deadlock {
				dl = append(dl, ev)
			}
		}
		if len(dl) != 1 || len(dl[0].Waits) != 2 {
			t.Fatalf("run %d: events = %+v", i, rep.Events)
		}
		golden(t, "migration_deadlock", withoutVictims(Event(plan, dl[0])))
	}
}

// The same deadlock with polls 300ms apart, far longer than PostgreSQL's
// 50ms deadlock check, so the cycle is often broken before any poll sees
// it. To force that path every time, the polled cycle is then removed from
// the trace: the victim's error alone (its DETAIL names the cycle and the
// waits) must give the same finding and the same chain.
func TestMigrationDeadlockUnseenByPoll(t *testing.T) {
	unseen := 0
	for i := 0; i < 3; i++ {
		ctx, plan, e := openWith(t, filepath.Join("testdata", "migration_deadlock.yaml"), exec.Options{Poll: 300 * time.Millisecond})
		tr := steps(t, ctx, e, "a.1", "a.2", "migration.group.begin", "migration.1", "migration.2", "a.3")
		if tr.Steps[5].Cycle == nil {
			unseen++
		}
		tr.Steps[5].Cycle, tr.Steps[5].CycleLocks = nil, nil
		rep := oracle.Analyze(plan, tr)
		f := rep.Findings()
		if len(f) != 1 || f[0].Kind != oracle.Deadlock || len(f[0].Waits) != 2 {
			t.Fatalf("run %d: events = %+v\n%s", i, rep.Events, tr)
		}
		golden(t, "migration_deadlock", withoutVictims(Event(plan, f[0])))
	}
	t.Logf("%d of 3 runs had no polled cycle before it was removed", unseen)
}

// M1's held-lock fixture through the oracle: the CREATE INDEX holds SHARE
// between its DDL and COMMIT steps.
func TestHeldIndexChain(t *testing.T) {
	ctx, plan, e := open(t, filepath.Join("..", "exec", "testdata", "held_index.yaml"))
	tr := steps(t, ctx, e, "migration.1.begin", "migration.1", "writer.1", "migration.1.commit")
	rep := oracle.Analyze(plan, tr)
	f := rep.Findings()
	if len(f) != 1 || f[0].Kind != oracle.HeldLock || f[0].Blocker.Step != "migration.1" || f[0].Blocker.Mode != oracle.Share {
		t.Fatalf("findings = %+v", f)
	}
	golden(t, "held_index", Text(plan, rep))
}
