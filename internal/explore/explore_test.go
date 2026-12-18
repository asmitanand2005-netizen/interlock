package explore

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
