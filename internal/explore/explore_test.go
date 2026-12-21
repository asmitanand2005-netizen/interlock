package explore

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asmitanand2005-netizen/interlock/internal/exec"
	"github.com/asmitanand2005-netizen/interlock/internal/oracle"
	"github.com/asmitanand2005-netizen/interlock/internal/pg"
	"github.com/asmitanand2005-netizen/interlock/internal/workload"
)

// setup loads a fixture and builds its template.
func setup(t *testing.T, name string) (context.Context, *pg.Server, *pg.Template, *workload.Plan) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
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
	t.Cleanup(func() {
		if err := srv.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	tpl, err := srv.NewTemplate(ctx, w.Setup)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := tpl.Drop(context.Background()); err != nil {
			t.Error(err)
		}
	})
	return ctx, srv, tpl, plan
}

func logResult(t *testing.T, res *Result) {
	t.Helper()
	for _, b := range res.Bounds {
		t.Logf("k=%d: %d schedules, complete %v", b.K, b.Schedules, b.Complete)
	}
	t.Logf("runs %d: passed %d, gave up safely %d, failed %d, complete %v, %v",
		res.Runs, res.Passed, res.GaveUp, res.Failed, res.Complete, res.Elapsed.Round(time.Millisecond))
}

// With no schedule given, bounded search finds the example's queue stall,
// at k = 1: k = 0 cannot switch away from the open read.
func TestFindsTheStallWithNoSchedule(t *testing.T) {
	ctx, srv, tpl, plan := setup(t, "pattern1_unsafe")
	res, err := Explore(ctx, srv, tpl, plan, NewDFS(2), Options{})
	if err != nil {
		t.Fatal(err)
	}
	logResult(t, res)
	if res.Failed != 1 || res.First == nil {
		t.Fatalf("want one failing schedule, got %+v", res)
	}
	if res.First.Preemptions != 1 || !res.Bounds[0].Complete || res.Bounds[0].Schedules == 0 {
		t.Fatalf("want the stall found at k = 1 after a complete k = 0: %+v", res.Bounds)
	}
	if res.First.Report.Count(oracle.QueueStall) == 0 {
		t.Fatalf("first failure has no queue stall: %+v", res.First.Report.Events)
	}
	t.Logf("schedule %v", res.First.Schedule)
}

// Pattern 1's safe form passes exhaustive search at k <= 2: no schedule
// stalls, every fair one completes, and the ones where the timeout fired
// more often than retry allows are counted as gave up safely.
func TestSafeFormPassesExhaustiveSearch(t *testing.T) {
	ctx, srv, tpl, plan := setup(t, "pattern1_safe")
	seen := map[string]bool{}
	repeat := ""
	res, err := Explore(ctx, srv, tpl, plan, NewDFS(2), Options{All: true, Budget: 5000, OnSchedule: func(s []string, _ Outcome) {
		k := strings.Join(s, " ")
		if seen[k] && repeat == "" {
			repeat = k
		}
		seen[k] = true
	}})
	if err != nil {
		t.Fatal(err)
	}
	logResult(t, res)
	if repeat != "" || len(seen) != res.Runs {
		t.Fatalf("a schedule ran twice (%q); %d distinct in %d runs", repeat, len(seen), res.Runs)
	}
	if !res.Complete || res.Failed != 0 {
		t.Fatalf("want a complete search with no failure: %+v (first %+v)", res, res.First)
	}
	if res.Passed == 0 || res.GaveUp == 0 {
		t.Fatalf("want both passing and gave-up-safely schedules: %+v", res)
	}
	for _, b := range res.Bounds {
		if !b.Complete {
			t.Errorf("bound %d not complete", b.K)
		}
	}
}

// A budget too small to finish the search leaves it incomplete: never a
// pass.
func TestSmallBudgetIsIncomplete(t *testing.T) {
	ctx, srv, tpl, plan := setup(t, "pattern1_safe")
	res, err := Explore(ctx, srv, tpl, plan, NewDFS(2), Options{All: true, Budget: 2})
	if err != nil {
		t.Fatal(err)
	}
	if res.Complete || res.Runs != 2 || res.Failed != 0 {
		t.Fatalf("want an incomplete search after 2 runs: %+v", res)
	}
}

// StopWhen keeps the search going past failures it is not looking for, and
// never reorders it: the first failure is the one a plain search stops at.
func TestStopWhen(t *testing.T) {
	ctx, srv, tpl, plan := setup(t, "pattern1_unsafe")
	plain, err := Explore(ctx, srv, tpl, plan, NewDFS(2), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if plain.Stopped == nil || plain.Stopped != plain.First || plain.Stopped.Number != plain.Runs {
		t.Fatalf("a plain search stops at its first failure: %+v", plain)
	}
	rest, err := Explore(ctx, srv, tpl, plan, NewDFS(2), Options{StopWhen: func(*Run) (bool, error) { return false, nil }})
	if err != nil {
		t.Fatal(err)
	}
	if rest.First == nil || rest.First.Number != plain.First.Number || rest.Stopped != nil || !rest.Complete || rest.Runs <= plain.Runs {
		t.Fatalf("a search for something else must go on to the end: %+v", rest)
	}
}

// An app statement that fails on its own (here a misspelt table) takes no
// lock, so the search stops with an error instead of passing.
func TestAppStatementErrorStopsTheSearch(t *testing.T) {
	ctx, srv, tpl, plan := setup(t, "app_typo")
	res, err := Explore(ctx, srv, tpl, plan, NewDFS(2), Options{})
	if !errors.Is(err, ErrAppStatement) || !strings.Contains(err.Error(), "report.2") || !strings.Contains(err.Error(), "42P01") {
		t.Fatalf("got %v", err)
	}
	if res.Passed != 0 || res.Runs != 1 {
		t.Errorf("want it stopped at the first schedule: %+v", res)
	}
}

// A finding stands when an app statement fails later in the schedule,
// unless a timer cancelled it; with no finding, any failure ends the search.
func TestScheduleAppError(t *testing.T) {
	plan := &workload.Plan{Sessions: []workload.SessionPlan{{Name: "w", Steps: []workload.Step{{ID: "w.1", Session: "w", SQL: "INSERT INTO t VALUES (1)"}}}}}
	trace := func(st exec.Statement) *exec.Trace {
		return &exec.Trace{Steps: []exec.StepResult{{Finished: []exec.Statement{st}}}}
	}
	dup := exec.Statement{Step: "w.1", Outcome: exec.Failed, Code: "23505"}
	timer := exec.Statement{Step: "w.1", Outcome: exec.Failed, Code: "57014", Message: "canceling statement due to statement timeout"}
	found := oracle.Report{Events: []oracle.Event{{Kind: oracle.QueueStall}}}
	two := &workload.Plan{Sessions: []workload.SessionPlan{
		{Name: "w", Steps: []workload.Step{{ID: "w.1", Session: "w", SQL: "INSERT INTO t VALUES (1)"}, {ID: "w.2", Session: "w", SQL: "COMMIT"}}},
		{Name: "x", Steps: []workload.Step{{ID: "x.1", Session: "x", SQL: "SELECT pg_sleep(1)"}}},
	}}
	later := &exec.Trace{Steps: []exec.StepResult{{Finished: []exec.Statement{dup, {Step: "x.1", Outcome: exec.Failed, Code: "57014"}}}}}
	if err := ScheduleAppError(two, later, found); err == nil || !strings.Contains(err.Error(), "x.1") || !strings.Contains(err.Error(), "timer") {
		t.Errorf("a timer after an accepted error, with a finding: %v", err)
	}
	for _, c := range []struct {
		st      exec.Statement
		rep     oracle.Report
		wantErr bool
	}{
		{dup, found, false},
		{dup, oracle.Report{}, true},
		{timer, found, true},
		{exec.Statement{Step: "w.1", Outcome: exec.Failed, Code: "57P05"}, found, true},
		{exec.Statement{Step: "w.1", Outcome: exec.Failed, Code: "25P03"}, found, true},
		{exec.Statement{Step: "w.1", Outcome: exec.Done}, oracle.Report{}, false},
	} {
		if err := ScheduleAppError(plan, trace(c.st), c.rep); (err != nil) != c.wantErr {
			t.Errorf("%+v with %d findings: %v", c.st, len(c.rep.Findings()), err)
		}
	}
}

// A timer set where the loader cannot see it, inside a DO block, still
// stops the run: the statement it cancels is reported.
func TestHiddenTimerStopsTheSearch(t *testing.T) {
	ctx, srv, tpl, plan := setup(t, "app_hidden_timer")
	_, err := Explore(ctx, srv, tpl, plan, NewDFS(2), Options{})
	if !errors.Is(err, ErrAppStatement) || !strings.Contains(err.Error(), "57014") {
		t.Fatalf("got %v", err)
	}
}

// An insert that may hit a duplicate key, inside a savepoint the session
// rolls back to, is the app's own error handling: the run goes on and finds
// the stall the open read makes.
func TestHandledAppErrorIsAccepted(t *testing.T) {
	ctx, srv, tpl, plan := setup(t, "app_handled_error")
	res, err := Explore(ctx, srv, tpl, plan, NewDFS(2), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Stopped == nil || len(res.Stopped.Report.Findings()) == 0 {
		t.Fatalf("want the stall: %+v", res)
	}
}

// Lock and concurrency errors in app sessions are outcomes, not broken
// workloads, and so is an error the session rolls back after; anything
// else is reported, the first one found. A cancel is reported: only the
// migration is ever cancelled by the engine.
func TestAppFailure(t *testing.T) {
	fail := func(step, code string) exec.Statement {
		return exec.Statement{Step: step, Outcome: exec.Failed, Code: code}
	}
	steps := func(session string, sqls ...string) workload.SessionPlan {
		sp := workload.SessionPlan{Name: session}
		for i, sql := range sqls {
			sp.Steps = append(sp.Steps, workload.Step{ID: fmt.Sprintf("%s.%d", session, i+1), Session: session, SQL: sql})
		}
		return sp
	}
	plan := &workload.Plan{Sessions: []workload.SessionPlan{
		steps("a", "BEGIN", "INSERT INTO t VALUES (1)", "SELECT 1", "COMMIT"),
		steps("b", "SELECT 1", "SELECT 2", "SELECT 3"),
		steps("c", "BEGIN", "SAVEPOINT s", "INSERT INTO t VALUES (1)", "ROLLBACK TO SAVEPOINT s", "COMMIT"),
		steps("d", "BEGIN", "INSERT INTO t VALUES (1)", "abort"),
		steps("e", "BEGIN", "SELECT count(*) FROM ordrs", "ROLLBACK"),
	}}
	timeout := func(step string) exec.Statement {
		return exec.Statement{Step: step, Outcome: exec.Failed, Code: "55P03", Message: "canceling statement due to lock timeout"}
	}
	nowait := exec.Statement{Step: "b.1", Outcome: exec.Failed, Code: "55P03", Message: `could not obtain lock on relation "t"`}
	for _, c := range []struct {
		finished []exec.Statement
		want     string
	}{
		{[]exec.Statement{fail("a.2", "40P01"), fail("a.3", "25P02")}, ""},
		{[]exec.Statement{fail("a.2", "40001"), nowait}, ""},
		{[]exec.Statement{timeout("b.1")}, "b.1"},
		{[]exec.Statement{timeout("d.2")}, "d.2"},
		{[]exec.Statement{fail("d.2", "57014")}, "d.2"},
		{[]exec.Statement{fail("e.2", "42P01")}, "e.2"},
		{[]exec.Statement{fail("d.2", "22012")}, ""},
		{[]exec.Statement{fail("d.2", "P0001"), fail("c.3", "44000")}, ""},
		{[]exec.Statement{fail("d.2", "21000")}, ""},
		{[]exec.Statement{fail("b.1", "57P05")}, "b.1"},
		{[]exec.Statement{fail("b.1", "25P03")}, "b.1"},
		{[]exec.Statement{fail("migration.1", "42P01")}, ""},
		{[]exec.Statement{fail("c.3", "23505"), fail("d.2", "23505")}, ""},
		{[]exec.Statement{fail("b.2", "57014")}, "b.2"},
		{[]exec.Statement{{Step: "a.1", Outcome: exec.Done}, fail("a.2", "23505")}, "a.2"},
		{[]exec.Statement{fail("a.2", "40P01"), fail("b.1", "42703")}, "b.1"},
	} {
		got := AppFailure(plan, &exec.Trace{Steps: []exec.StepResult{{Finished: c.finished}}})
		if (got == nil) != (c.want == "") || got != nil && got.Step != c.want {
			t.Errorf("%+v: got %+v, want %q", c.finished, got, c.want)
		}
	}
}
