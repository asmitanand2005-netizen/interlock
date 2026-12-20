package exec

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/asmitanand2005-netizen/interlock/internal/pg"
	"github.com/asmitanand2005-netizen/interlock/internal/workload"
)

// fixture loads testdata/<name>.yaml, compiles it and builds its template.
func fixture(t *testing.T, name string) (context.Context, *pg.Server, *pg.Template, *workload.Plan) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	t.Cleanup(cancel)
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
	t.Cleanup(func() { mustClose(t, srv.Close(context.Background())) })
	tpl, err := srv.NewTemplate(ctx, w.Setup)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { mustClose(t, tpl.Drop(context.Background())) })
	return ctx, srv, tpl, plan
}

// The example stall reproduces 20 times out of 20.
func TestQueueStallReproduces20Of20(t *testing.T) {
	ctx, srv, tpl, plan := fixture(t, "queue_stall")
	schedule := []string{"report.1", "report.2", "migration.1", "writer.1", "report.3"}

	var first *Trace
	for i := 0; i < 20; i++ {
		trace, err := Run(ctx, srv, tpl, plan, schedule, Options{})
		if err != nil {
			t.Fatalf("run %d: %v", i, err)
		}
		if i == 0 {
			first = trace
			checkQueueStall(t, trace)
			continue
		}
		if trace.String() != first.String() {
			t.Fatalf("run %d differs from run 0:\n%s\nvs\n%s", i, trace, first)
		}
		if trace.Fingerprint != first.Fingerprint {
			t.Fatalf("run %d left a different database", i)
		}
	}
	t.Logf("trace (identical in all 20 runs):\n%s", first)
}

func checkQueueStall(t *testing.T, tr *Trace) {
	t.Helper()
	mig, writer, commit := tr.Steps[2], tr.Steps[3], tr.Steps[4]
	if mig.Outcome != Blocked || writer.Outcome != Blocked {
		t.Fatalf("migration.1 = %s, writer.1 = %s; want both blocked", mig.Outcome, writer.Outcome)
	}
	snap := writer.Snapshot
	if got := snap.Session("writer").BlockedBy; !reflect.DeepEqual(got, []string{"migration"}) {
		t.Errorf("writer blocked by %v, want [migration] (queued behind the ALTER)", got)
	}
	if got := snap.Session("migration").BlockedBy; !reflect.DeepEqual(got, []string{"report"}) {
		t.Errorf("migration blocked by %v, want [report]", got)
	}
	if !snap.HasLock("report", "orders", "AccessShareLock", true) ||
		!snap.HasLock("migration", "orders", "AccessExclusiveLock", false) ||
		!snap.HasLock("writer", "orders", "RowExclusiveLock", false) {
		t.Errorf("locks = %+v", snap.Locks)
	}
	// The report's COMMIT releases everything: the ALTER runs, then the insert.
	for _, id := range []string{"report.3", "migration.1", "writer.1"} {
		if f, ok := commit.Finish(id); !ok || f.Outcome != Done {
			t.Errorf("after report.3, %s = %+v, want done", id, f)
		}
	}
	if !strings.Contains(tr.Fingerprint, "column status text") || !strings.Contains(tr.Fingerprint, "rows 10001 ") {
		t.Errorf("final database:\n%s", tr.Fingerprint)
	}
}

// A CREATE INDEX blocks an insert between its DDL and COMMIT steps, the same
// way 20 times out of 20.
func TestHeldIndexLockBlocksInsert(t *testing.T) {
	ctx, srv, tpl, plan := fixture(t, "held_index")
	schedule := []string{"migration.1.begin", "migration.1", "writer.1", "migration.1.commit"}

	var first string
	for i := 0; i < 20; i++ {
		trace, err := Run(ctx, srv, tpl, plan, schedule, Options{})
		if err != nil {
			t.Fatalf("run %d: %v", i, err)
		}
		if i == 0 {
			first = trace.String()
			ddl, writer, commit := trace.Steps[1], trace.Steps[2], trace.Steps[3]
			if ddl.Outcome != Done {
				t.Fatalf("CREATE INDEX = %s, want done (it holds its lock until COMMIT)", ddl.Outcome)
			}
			if writer.Outcome != Blocked {
				t.Fatalf("writer.1 = %s, want blocked", writer.Outcome)
			}
			snap := writer.Snapshot
			if got := snap.Session("writer").BlockedBy; !reflect.DeepEqual(got, []string{"migration"}) {
				t.Errorf("writer blocked by %v, want [migration]", got)
			}
			if !snap.HasLock("migration", "orders", "ShareLock", true) || !snap.HasLock("writer", "orders", "RowExclusiveLock", false) {
				t.Errorf("locks = %+v", snap.Locks)
			}
			if snap.Session("migration").Tx != "in-transaction" {
				t.Errorf("migration state = %+v, want in-transaction", snap.Session("migration"))
			}
			if f, ok := commit.Finish("writer.1"); !ok || f.Outcome != Done {
				t.Errorf("after COMMIT, writer.1 = %+v, want done", f)
			}
			continue
		}
		if trace.String() != first {
			t.Fatalf("run %d differs from run 0:\n%s\nvs\n%s", i, trace, first)
		}
	}
}

// A real 200 ms lock_timeout and the played migration.timeout step
// (pg_cancel_backend) leave the same database state.
func TestTimeoutStepMatchesRealLockTimeout(t *testing.T) {
	ctx, srv, tpl, plan := fixture(t, "timeout")

	// Played: the timeout is a step.
	played, err := Run(ctx, srv, tpl, plan,
		[]string{"report.1", "report.2", "migration.1", workload.TimeoutStep, "writer.1", "report.3"}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	f, ok := played.Steps[3].Finish("migration.1")
	if !ok || f.Code != "57014" || !f.Timeout {
		t.Fatalf("played timeout: migration.1 = %+v, want 57014 marked as timeout", f)
	}

	// Real: lock_timeout = 200ms is set on the migration session and fires on its own.
	e, err := Start(ctx, srv, tpl, plan, Options{RealLockTimeout: true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { mustClose(t, e.Close(context.Background())) }()
	for _, id := range []string{"report.1", "report.2", "migration.1"} {
		if _, err := e.Step(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	if slices.Contains(e.Enabled(), workload.TimeoutStep) {
		t.Fatal("migration.timeout must not be offered when the real timer is used")
	}
	start := time.Now()
	got, err := e.Wait(ctx, "migration")
	if err != nil {
		t.Fatal(err)
	}
	waited := time.Since(start)
	if len(got) == 0 || got[0].Code != "55P03" || !got[0].Timeout {
		t.Fatalf("real timeout: got %+v, want 55P03", got)
	}
	if waited > 2*time.Second {
		t.Errorf("real lock_timeout took %v", waited)
	}
	for _, id := range []string{"writer.1", "report.3"} {
		if _, err := e.Step(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	real, err := e.Fingerprint(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if real != played.Fingerprint {
		t.Fatalf("database differs:\nreal timeout:\n%s\nplayed timeout:\n%s", real, played.Fingerprint)
	}
	if strings.Contains(real, "status") {
		t.Errorf("the timed-out ALTER left its column behind:\n%s", real)
	}
}

// The timeout step is offered only while the migration waits for a lock and
// only when its fixture sets lock_timeout.
func TestTimeoutStepIsOfferedOnlyWhenItApplies(t *testing.T) {
	ctx, srv, tpl, plan := fixture(t, "timeout")
	e, err := Start(ctx, srv, tpl, plan, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { mustClose(t, e.Close(context.Background())) }()
	for _, id := range []string{"report.1", "report.2"} {
		if _, err := e.Step(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	if slices.Contains(e.Enabled(), workload.TimeoutStep) {
		t.Fatal("timeout offered before the migration waits")
	}
	if _, err := e.Step(ctx, workload.TimeoutStep); !errors.Is(err, ErrNotEnabled) {
		t.Fatalf("Step(timeout) = %v, want ErrNotEnabled", err)
	}
	if _, err := e.Step(ctx, "migration.1"); err != nil {
		t.Fatal(err)
	}
	if want := []string{"report.3", "writer.1", workload.TimeoutStep}; !reflect.DeepEqual(e.Enabled(), want) {
		t.Fatalf("Enabled = %v, want %v", e.Enabled(), want)
	}

	// Without lock_timeout in the fixture there is no timeout step.
	ctx2, srv2, tpl2, plan2 := fixture(t, "queue_stall")
	e2, err := Start(ctx2, srv2, tpl2, plan2, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { mustClose(t, e2.Close(context.Background())) }()
	for _, id := range []string{"report.1", "report.2", "migration.1"} {
		if _, err := e2.Step(ctx2, id); err != nil {
			t.Fatal(err)
		}
	}
	if slices.Contains(e2.Enabled(), workload.TimeoutStep) {
		t.Fatal("timeout offered for a fixture without lock_timeout")
	}
}

// A timeout inside a hold: long transaction rolls the transaction back and
// skips its COMMIT step. With no retry left the migration stops there, as a
// migration tool stops at its first error: its next statement never runs.
func TestTimeoutInLongHoldRollsBack(t *testing.T) {
	ctx, srv, tpl, plan := fixture(t, "long_timeout")
	trace, err := Run(ctx, srv, tpl, plan, []string{
		"report.1", "report.2", "migration.1.begin", "migration.1", workload.TimeoutStep, "report.3",
	}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	f, _ := trace.Steps[4].Finish("migration.1")
	if !f.Timeout || !reflect.DeepEqual(f.Skipped, []string{"migration.1.commit"}) || !reflect.DeepEqual(f.NotRun, []string{"migration.2"}) {
		t.Fatalf("migration.1 = %+v, want a timeout that skips migration.1.commit and stops before migration.2", f)
	}
	if st := trace.Steps[4].Snapshot.Session("migration"); st.Tx != "idle" {
		t.Fatalf("migration after timeout = %+v, want idle (rolled back)", st)
	}
	if !reflect.DeepEqual(trace.MigrationIncomplete, []string{"migration.1"}) || !reflect.DeepEqual(trace.MigrationNotRun, []string{"migration.2"}) {
		t.Fatalf("incomplete %v, not run %v", trace.MigrationIncomplete, trace.MigrationNotRun)
	}
	if !strings.Contains(trace.Fingerprint, "column total numeric") || strings.Contains(trace.Fingerprint, "column note text") {
		t.Fatalf("want total unchanged and no note column:\n%s", trace.Fingerprint)
	}
}

// group: BEGIN, each statement and COMMIT are separate steps, and the
// ACCESS EXCLUSIVE lock from the first statement is held across the gap.
func TestGroupHoldsLockAcrossStatements(t *testing.T) {
	ctx, srv, tpl, plan := fixture(t, "group")
	trace, err := Run(ctx, srv, tpl, plan, []string{
		"migration.group.begin", "migration.1", "writer.1", "migration.2", "migration.group.commit",
	}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	w := trace.Steps[2]
	if w.Outcome != Blocked || !w.Snapshot.HasLock("migration", "orders", "AccessExclusiveLock", true) {
		t.Fatalf("writer.1 step:\n%s", w)
	}
	if f, ok := trace.Steps[4].Finish("writer.1"); !ok || f.Outcome != Done {
		t.Fatalf("writer.1 did not finish after COMMIT:\n%s", trace.Steps[4])
	}
	if !strings.Contains(trace.Fingerprint, "column amount numeric") {
		t.Fatalf("rename missing:\n%s", trace.Fingerprint)
	}
}

// A deadlock is resolved by PostgreSQL within the step that closes the cycle
// (deadlock_timeout is 200ms). The cycle is the same every run; which session
// is aborted is not compared.
func TestDeadlockIsResolvedWithinTheStep(t *testing.T) {
	ctx, srv, tpl, plan := fixture(t, "deadlock")
	schedule := []string{"a.1", "a.2", "b.1", "b.2", "a.3", "b.3", "a.4", "b.4"}
	for i := 0; i < 5; i++ {
		start := time.Now()
		trace, err := Run(ctx, srv, tpl, plan, schedule, Options{})
		if err != nil {
			t.Fatalf("run %d: %v", i, err)
		}
		closing := trace.Steps[5]
		if !reflect.DeepEqual(closing.Cycle, []string{"a", "b"}) {
			t.Fatalf("run %d: cycle = %v, want [a b]\n%s", i, closing.Cycle, closing)
		}
		var victims, done int
		for _, id := range []string{"a.3", "b.3"} {
			f, ok := closing.Finish(id)
			if !ok {
				t.Fatalf("run %d: %s did not return in the closing step", i, id)
			}
			if f.Deadlock {
				// The error's DETAIL names the same cycle the poll saw.
				waits := []Lock{
					{Session: "a", LockType: "relation", Relation: "t2", Mode: "AccessExclusiveLock"},
					{Session: "b", LockType: "relation", Relation: "t1", Mode: "AccessExclusiveLock"},
				}
				if !reflect.DeepEqual(f.Cycle, closing.Cycle) || !reflect.DeepEqual(f.Waits, waits) {
					t.Fatalf("run %d: DETAIL cycle %v waits %+v, polled cycle %v", i, f.Cycle, f.Waits, closing.Cycle)
				}
				victims++
			} else if f.Outcome == Done {
				done++
			}
		}
		if victims != 1 || done != 1 {
			t.Fatalf("run %d: want one deadlock victim and one winner:\n%s", i, closing)
		}
		if d := time.Since(start); d > 3*time.Second {
			t.Errorf("run %d took %v", i, d)
		}
	}
}

func TestStepRejectsOutOfOrderSteps(t *testing.T) {
	ctx, srv, tpl, plan := fixture(t, "queue_stall")
	e, err := Start(ctx, srv, tpl, plan, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { mustClose(t, e.Close(context.Background())) }()
	if _, err := e.Step(ctx, "report.2"); !errors.Is(err, ErrNotEnabled) {
		t.Fatalf("report.2 before report.1: %v, want ErrNotEnabled", err)
	}
	if _, err := e.Step(ctx, "nobody.1"); !errors.Is(err, ErrNotEnabled) {
		t.Fatalf("unknown session: %v, want ErrNotEnabled", err)
	}
	for _, id := range []string{"report.1", "report.2", "migration.1", "writer.1"} {
		if _, err := e.Step(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	// writer and migration are waiting, so only the report can move.
	if want := []string{"report.3"}; !reflect.DeepEqual(e.Enabled(), want) {
		t.Fatalf("Enabled = %v, want %v", e.Enabled(), want)
	}
	if e.Finished() {
		t.Fatal("Finished while statements wait")
	}
}

func TestRunRejectsUnfinishedSchedule(t *testing.T) {
	ctx, srv, tpl, plan := fixture(t, "queue_stall")
	_, err := Run(ctx, srv, tpl, plan, []string{"report.1"}, Options{})
	if err == nil || !strings.Contains(err.Error(), "before the workload finished") {
		t.Fatalf("Run = %v", err)
	}
}

// With the server busy, a cancel signal can land
// a moment after pg_cancel_backend returns. The timeout step must still end
// with the migration returned, every time. Sixteen queries burn the server's
// CPU while 30 runs execute.
func TestTimeoutStepUnderLoad(t *testing.T) {
	if testing.Short() {
		t.Skip("loads the database server")
	}
	ctx, srv, tpl, plan := fixture(t, "timeout")
	stop := burnCPU(t, 16)
	defer stop()

	schedule := []string{"report.1", "report.2", "migration.1", "writer.1", workload.TimeoutStep, "report.3"}
	var first string
	for i := 0; i < 30; i++ {
		trace, err := Run(ctx, srv, tpl, plan, schedule, Options{})
		if err != nil {
			t.Fatalf("run %d: %v", i, err)
		}
		step := trace.Steps[4]
		if f, ok := step.Finish("migration.1"); !ok || !f.Timeout || step.Outcome != Failed {
			t.Fatalf("run %d: timeout step did not end the migration's wait:\n%s", i, step)
		}
		if i == 0 {
			first = trace.String()
		} else if trace.String() != first {
			t.Fatalf("run %d differs from run 0:\n%s\nvs\n%s", i, trace, first)
		}
	}
}

// burnCPU runs n long CPU-bound queries on the server until stop is called.
func burnCPU(t *testing.T, n int) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{}, n)
	for i := 0; i < n; i++ {
		go func() {
			defer func() { done <- struct{}{} }()
			conn, err := pgx.Connect(ctx, pg.DSN())
			if err != nil {
				return
			}
			defer conn.Close(context.WithoutCancel(ctx))
			for ctx.Err() == nil {
				_, _ = conn.Exec(ctx, "SELECT count(*) FROM generate_series(1, 20000000)") // cancelled by stop
			}
		}()
	}
	return func() {
		cancel()
		for i := 0; i < n; i++ {
			<-done
		}
	}
}

// Close must work while a statement is still waiting for a lock: it drops
// the run database with FORCE, which ends the waiting backend.
func TestCloseWithStatementInFlight(t *testing.T) {
	ctx, srv, tpl, plan := fixture(t, "queue_stall")
	e, err := Start(ctx, srv, tpl, plan, Options{})
	if err != nil {
		t.Fatal(err)
	}
	db := e.db
	for _, id := range []string{"report.1", "report.2", "migration.1", "writer.1"} {
		if _, err := e.Step(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	start := time.Now()
	if err := e.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("Close took %v", d)
	}
	conn, err := pgx.Connect(ctx, pg.DSN())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var n int
	if err := conn.QueryRow(ctx, "SELECT count(*) FROM pg_database WHERE datname = $1", db).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("run database %s still exists", db)
	}
}

// mustClose reports a failed cleanup. A run database left behind would
// quietly change later tests, so it is an error, not something to ignore.
func mustClose(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Errorf("cleanup: %v", err)
	}
}

// Server, database or role defaults cannot add a real timer: every session
// runs with statement_timeout and the idle timers at 0. The DSN below sets
// them as connection defaults.
func TestTimersAreSwitchedOff(t *testing.T) {
	ctx, _, tpl, plan := fixture(t, "queue_stall")
	sep := "?"
	if strings.Contains(pg.DSN(), "?") {
		sep = "&"
	}
	srv, err := pg.Open(ctx, pg.DSN()+sep+"statement_timeout=1ms&idle_in_transaction_session_timeout=1ms&idle_session_timeout=1ms")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { mustClose(t, srv.Close(context.Background())) }()
	e, err := Start(ctx, srv, tpl, plan, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { mustClose(t, e.Close(context.Background())) }()
	for _, s := range e.order {
		for _, name := range []string{"statement_timeout", "idle_in_transaction_session_timeout", "idle_session_timeout"} {
			var v string
			if err := s.conn.QueryRow(ctx, "SELECT current_setting($1)", name).Scan(&v); err != nil {
				t.Fatal(err)
			}
			if v != "0" {
				t.Errorf("%s: %s = %s, want 0", s.name, name, v)
			}
		}
	}
}

// Close twice is safe, and Wait after an engine error returns that error.
func TestCloseTwiceAndWaitAfterError(t *testing.T) {
	ctx, srv, tpl, plan := fixture(t, "queue_stall")
	e, err := Start(ctx, srv, tpl, plan, Options{})
	if err != nil {
		t.Fatal(err)
	}
	broken := e.fail(errors.New("test"))
	if _, err := e.Wait(ctx, "migration"); !errors.Is(err, broken) {
		t.Fatalf("Wait = %v, want the engine error", err)
	}
	mustClose(t, e.Close(context.Background()))
	mustClose(t, e.Close(context.Background()))
}

// A granted lock on an uncommitted relation that nobody waits for (the new
// table's own toast table or index) takes no label; one that someone waits
// for keeps one.
func TestNamedLocksDropsUnwaitedUncommitted(t *testing.T) {
	e := &Executor{byPID: map[uint32]*session{1: {name: "ddl"}, 2: {name: "app"}}}
	got := e.namedLocks([]pg.Lock{
		{PID: 1, LockType: "relation", Relation: "oid:900", Mode: "AccessExclusiveLock", Granted: true},
		{PID: 1, LockType: "relation", Relation: "oid:901", Mode: "AccessExclusiveLock", Granted: true},
		{PID: 1, LockType: "relation", Relation: "orders", Mode: "RowExclusiveLock", Granted: true},
		{PID: 2, LockType: "relation", Relation: "oid:901", Mode: "AccessShareLock"},
	})
	want := []Lock{
		{Session: "app", LockType: "relation", Relation: "uncommitted#1", Mode: "AccessShareLock"},
		{Session: "ddl", LockType: "relation", Relation: "orders", Mode: "RowExclusiveLock", Granted: true},
		{Session: "ddl", LockType: "relation", Relation: "uncommitted#1", Mode: "AccessExclusiveLock", Granted: true},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("namedLocks = %+v\nwant %+v", got, want)
	}
}

// When the poll misses a deadlock that PostgreSQL has already broken, the
// step still has the cycle, from the error, and says where it came from.
func TestMissedCycleComesFromTheError(t *testing.T) {
	forgetPolledCycles = true
	defer func() { forgetPolledCycles = false }()
	ctx, srv, tpl, plan := fixture(t, "deadlock")
	trace, err := Run(ctx, srv, tpl, plan, []string{"a.1", "a.2", "b.1", "b.2", "a.3", "b.3", "a.4", "b.4"}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	closing := trace.Steps[5]
	if !reflect.DeepEqual(closing.Cycle, []string{"a", "b"}) || closing.CycleFrom != "error" || len(closing.CycleLocks) != 0 {
		t.Fatalf("cycle %v from %q, %d cycle locks\n%s", closing.Cycle, closing.CycleFrom, len(closing.CycleLocks), closing)
	}
}

// The poll itself sees the cycle, not only the fallback from the error. A
// starved poll can miss one, so it must see it in at least one of five runs.
func TestPollSeesTheCycle(t *testing.T) {
	ctx, srv, tpl, plan := fixture(t, "deadlock")
	seen := 0
	for i := 0; i < 5; i++ {
		trace, err := Run(ctx, srv, tpl, plan, []string{"a.1", "a.2", "b.1", "b.2", "a.3", "b.3", "a.4", "b.4"}, Options{})
		if err != nil {
			t.Fatalf("run %d: %v", i, err)
		}
		if s := trace.Steps[5]; s.CycleFrom == "poll" && reflect.DeepEqual(s.Cycle, []string{"a", "b"}) && len(s.CycleLocks) > 0 {
			seen++
		}
	}
	if seen == 0 {
		t.Fatal("the poll saw the cycle in none of 5 runs")
	}
	t.Logf("the poll saw the cycle in %d of 5 runs", seen)
}
