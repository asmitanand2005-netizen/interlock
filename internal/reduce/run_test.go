package reduce

import (
	"context"
	"testing"
	"time"

	"github.com/asmitanand2005-netizen/interlock/internal/corpus"
	"github.com/asmitanand2005-netizen/interlock/internal/explore"
	"github.com/asmitanand2005-netizen/interlock/internal/oracle"
	"github.com/asmitanand2005-netizen/interlock/internal/pg"
	"github.com/asmitanand2005-netizen/interlock/internal/probe"
	"github.com/asmitanand2005-netizen/interlock/internal/workload"
)

// The noisy add-column variant reduces to the catalog case it was made
// from, and a fresh search of the result finds the same stall.
func TestReduceRecoversTheMinimalCase(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	srv, err := pg.Open(ctx, pg.DSN())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = srv.Close(context.WithoutCancel(ctx)) }()
	cases, err := corpus.Load("../../corpus/stall/noisy/01_add_column.yaml")
	if err != nil {
		t.Fatal(err)
	}
	r := corpus.Evaluate(ctx, srv, cases[0], 2, 1000)
	if r.Err != nil || r.Match == nil || r.MatchRun == nil {
		t.Fatalf("no finding to reduce: %v", r.Err)
	}
	w := probe.Apply(cases[0].Workload, r.Holds)
	tpl, err := srv.NewTemplate(ctx, w.Setup)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tpl.Drop(context.WithoutCancel(ctx)) }()
	res, err := Reduce(ctx, srv, tpl, w, r.MatchRun.Schedule, *r.Match)
	if err != nil {
		t.Fatal(err)
	}
	base, err := workload.Load("../../corpus/stall/catalog/01_add_column.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if ok, why := Same(res.Candidate.Workload, base); !ok || res.Before <= res.After || res.After != Statements(base) {
		t.Errorf("%d to %d statements, kept %v: %s", res.Before, res.After, res.Kept, why)
	}
	found, n, err := Rediscover(ctx, srv, tpl, res, *r.Match, 2, 1000)
	if err != nil || !found {
		t.Errorf("not found again in %d schedules: %v", n, err)
	}
}

// A candidate whose projected schedule names a step that cannot run is
// unresolved: it neither keeps nor loses the finding.
func TestUnresolvedWhenTheScheduleCannotBeFollowed(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	srv, err := pg.Open(ctx, pg.DSN())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = srv.Close(context.WithoutCancel(ctx)) }()
	w, err := workload.Load("testdata/two_statements.yaml")
	if err != nil {
		t.Fatal(err)
	}
	tpl, err := srv.NewTemplate(ctx, w.Setup)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tpl.Drop(context.WithoutCancel(ctx)) }()
	// migration.1 waits for the report's lock, so migration.2 is not
	// enabled after it.
	schedule := []string{"report.1", "report.2", "migration.1", "migration.2"}
	test := NewTest(ctx, srv, tpl, w, schedule, oracle.Event{Kind: oracle.QueueStall, Step: 3})
	if o, err := test(Units(w)); err != nil || o != Unresolved {
		t.Errorf("%v, %v; want unresolved", o, err)
	}
}

// A candidate in which an app statement fails is unresolved, not a loss of
// the finding: here the ROLLBACK TO, once its SAVEPOINT is gone, aborts the
// transaction, so the read never locks.
func TestUnresolvedWhenAnAppStatementFails(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	srv, err := pg.Open(ctx, pg.DSN())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = srv.Close(context.WithoutCancel(ctx)) }()
	w, err := workload.Load("testdata/savepoint.yaml")
	if err != nil {
		t.Fatal(err)
	}
	tpl, err := srv.NewTemplate(ctx, w.Setup)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tpl.Drop(context.WithoutCancel(ctx)) }()
	plan, err := workload.Compile(w)
	if err != nil {
		t.Fatal(err)
	}
	res, err := explore.Explore(ctx, srv, tpl, plan, explore.NewDFS(2), explore.Options{})
	if err != nil || res.Stopped == nil || len(res.Stopped.Report.Findings()) == 0 {
		t.Fatalf("no stall to reduce: %+v, %v", res, err)
	}
	test := NewTest(ctx, srv, tpl, w, res.Stopped.Schedule, res.Stopped.Report.Findings()[0])
	if o, err := test(Units(w)); err != nil || o != Kept {
		t.Fatalf("the whole workload: %v, %v; want kept", o, err)
	}
	var keep []Unit
	for _, u := range Units(w) {
		if u.String() != "report.2" {
			keep = append(keep, u)
		}
	}
	if o, err := test(keep); err != nil || o != Unresolved {
		t.Errorf("without the SAVEPOINT: %v, %v; want unresolved", o, err)
	}
}

// A search that never meets the finding reports a miss, with the schedules
// it ran, not a find.
func TestRediscoverReportsAMiss(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	srv, err := pg.Open(ctx, pg.DSN())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = srv.Close(context.WithoutCancel(ctx)) }()
	w, err := workload.Load("testdata/two_statements.yaml")
	if err != nil {
		t.Fatal(err)
	}
	tpl, err := srv.NewTemplate(ctx, w.Setup)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tpl.Drop(context.WithoutCancel(ctx)) }()
	r := &Result{Candidate: Build(w, Units(w))}
	// No app session waits for the migration here, so no queue stall can
	// show up in any schedule.
	never := oracle.Event{Kind: oracle.QueueStall, Victim: &oracle.Party{Session: "report", Step: "report.2"}, Blocker: &oracle.Party{Session: "migration", Step: "migration.1"}}
	found, n, err := Rediscover(ctx, srv, tpl, r, never, 2, 1000)
	if err != nil || found || n == 0 {
		t.Errorf("found %v after %d schedules (%v), want a miss after a complete search", found, n, err)
	}
}
