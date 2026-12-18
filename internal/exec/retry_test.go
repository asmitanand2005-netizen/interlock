package exec

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/asmitanand2005-netizen/interlock/internal/workload"
)

// A timed-out brief ALTER with retries left is queued again under the same
// step ID; once the report commits, the retry succeeds and the asserts pass.
func TestTimeoutWithRetryCompletes(t *testing.T) {
	ctx, srv, tpl, plan := fixture(t, "retry")
	trace, err := Run(ctx, srv, tpl, plan, []string{
		"report.1", "report.2", "migration.1", workload.TimeoutStep,
		"writer.1", "report.3", "migration.1",
	}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	f, ok := trace.Steps[3].Finish("migration.1")
	if !ok || !f.Timeout || !f.Retry {
		t.Fatalf("timeout step: migration.1 = %+v, want a timeout marked retry", f)
	}
	// With the ALTER gone from the queue, the writer is not stuck behind it.
	if trace.Steps[4].Outcome != Done {
		t.Fatalf("writer.1 after the timeout:\n%s", trace.Steps[4])
	}
	if last := trace.Steps[6]; last.Outcome != Done {
		t.Fatalf("retried migration.1:\n%s", last)
	}
	if len(trace.MigrationIncomplete) != 0 {
		t.Fatalf("incomplete = %v, want none", trace.MigrationIncomplete)
	}
	if len(trace.Asserts) != 1 || !trace.Asserts[0].Passed {
		t.Fatalf("asserts = %+v, want one passing", trace.Asserts)
	}
	if !strings.Contains(trace.Fingerprint, "column status text") {
		t.Fatalf("column missing:\n%s", trace.Fingerprint)
	}
}

// Retries run out: the second timeout of a long-hold unit is final, the
// migration is incomplete and the asserts are not run.
func TestRetriesExhaustedLeaveMigrationIncomplete(t *testing.T) {
	ctx, srv, tpl, plan := fixture(t, "retry_long")
	trace, err := Run(ctx, srv, tpl, plan, []string{
		"report.1", "report.2",
		"migration.1.begin", "migration.1", workload.TimeoutStep,
		"migration.1.begin", "migration.1", workload.TimeoutStep,
		"report.3",
	}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	first, _ := trace.Steps[4].Finish("migration.1")
	second, _ := trace.Steps[7].Finish("migration.1")
	if !first.Retry || second.Retry || !second.Timeout {
		t.Fatalf("first = %+v, second = %+v; want only the first retried", first, second)
	}
	if !reflect.DeepEqual(second.Skipped, []string{"migration.1.commit"}) {
		t.Fatalf("second timeout skipped %v, want [migration.1.commit]", second.Skipped)
	}
	if !reflect.DeepEqual(trace.MigrationIncomplete, []string{"migration.1"}) {
		t.Fatalf("incomplete = %v, want [migration.1]", trace.MigrationIncomplete)
	}
	if trace.Asserts != nil {
		t.Fatalf("asserts ran on an incomplete migration: %+v", trace.Asserts)
	}
	if !strings.Contains(trace.Fingerprint, "column total numeric") {
		t.Fatalf("type change leaked:\n%s", trace.Fingerprint)
	}
}

// A retried long-hold unit replays BEGIN, the DDL and COMMIT.
func TestRetryReplaysWholeTransaction(t *testing.T) {
	ctx, srv, tpl, plan := fixture(t, "retry_long")
	e, err := Start(ctx, srv, tpl, plan, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { mustClose(t, e.Close(context.Background())) }()
	for _, id := range []string{"report.1", "report.2", "migration.1.begin", "migration.1", workload.TimeoutStep} {
		if _, err := e.Step(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	if !slices.Contains(e.Enabled(), "migration.1.begin") {
		t.Fatalf("Enabled = %v, want the retry's migration.1.begin", e.Enabled())
	}
	for _, id := range []string{"report.3", "migration.1.begin", "migration.1", "migration.1.commit"} {
		r, err := e.Step(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if r.Outcome != Done {
			t.Fatalf("%s:\n%s", id, r)
		}
	}
	if !e.Finished() || len(e.MigrationIncomplete()) != 0 {
		t.Fatalf("finished = %v, incomplete = %v", e.Finished(), e.MigrationIncomplete())
	}
	asserts, err := e.CheckAsserts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(asserts) != 1 || !asserts[0].Passed {
		t.Fatalf("asserts = %+v", asserts)
	}
}

// CREATE INDEX CONCURRENTLY cancelled while it waits for a writer leaves an
// INVALID index. The retry drops it first (migration.1.cleanup), then builds
// a valid one.
func TestConcurrentIndexRetryDropsInvalidIndex(t *testing.T) {
	ctx, srv, tpl, plan := fixture(t, "retry_cic")
	e, err := Start(ctx, srv, tpl, plan, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { mustClose(t, e.Close(context.Background())) }()
	step := func(id string) StepResult {
		t.Helper()
		r, err := e.Step(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	step("writer.1")
	step("writer.2")
	if r := step("migration.1"); r.Outcome != Blocked {
		t.Fatalf("CIC should wait for the open writer:\n%s", r)
	}
	r := step(workload.TimeoutStep)
	f, _ := r.Finish("migration.1")
	if !f.Timeout || !f.Retry {
		t.Fatalf("migration.1 = %+v", f)
	}
	step("writer.3")
	fp, err := e.Fingerprint(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(fp, "orders_user_idx") || !strings.Contains(fp, "INVALID") {
		t.Fatalf("want an INVALID orders_user_idx after the cancel:\n%s", fp)
	}
	if got, want := e.Enabled(), []string{"migration.1.cleanup"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Enabled = %v, want %v", got, want)
	}
	if r := step("migration.1.cleanup"); r.Outcome != Done {
		t.Fatalf("cleanup:\n%s", r)
	}
	if r := step("migration.1"); r.Outcome != Done {
		t.Fatalf("retried CIC:\n%s", r)
	}
	asserts, err := e.CheckAsserts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(asserts) != 1 || !asserts[0].Passed {
		t.Fatalf("asserts = %+v, want the index valid", asserts)
	}
}

// An assert that errors or returns false does not pass, and neither is an
// engine error.
func TestAssertFailuresAreResults(t *testing.T) {
	ctx, srv, tpl, plan := fixture(t, "retry")
	plan.Workload.Assert = []string{
		"SELECT false",
		"SELECT count(*) FROM no_such_table",
		"SELECT NULL::bool",
		"SELECT true",
	}
	e, err := Start(ctx, srv, tpl, plan, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { mustClose(t, e.Close(context.Background())) }()
	got, err := e.CheckAsserts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	passed := []bool{got[0].Passed, got[1].Passed, got[2].Passed, got[3].Passed}
	if !reflect.DeepEqual(passed, []bool{false, false, false, true}) || got[1].Error == "" {
		t.Fatalf("asserts = %+v", got)
	}
}

// The cleanup for a table outside public names the index with the table's
// schema; the retry then builds a valid index. The assert ends in a
// semicolon and a comment, which must not break it.
func TestConcurrentIndexRetryInSchema(t *testing.T) {
	ctx, srv, tpl, plan := fixture(t, "retry_cic_schema")
	trace, err := Run(ctx, srv, tpl, plan, []string{
		"writer.1", "writer.2", "migration.1", workload.TimeoutStep, "writer.3",
		"migration.1.cleanup", "migration.1",
	}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(trace.MigrationIncomplete) != 0 || len(trace.Asserts) != 1 || !trace.Asserts[0].Passed {
		t.Fatalf("incomplete = %v, asserts = %+v\n%s", trace.MigrationIncomplete, trace.Asserts, trace)
	}
	if strings.Contains(trace.Fingerprint, "INVALID") {
		t.Fatalf("an invalid index was left behind:\n%s", trace.Fingerprint)
	}
}

// The check above can fail: without the retry, the cancelled build's
// INVALID index in app shows in the fingerprint.
func TestFingerprintShowsLeftoverIndexInSchema(t *testing.T) {
	ctx, srv, tpl, plan := fixture(t, "retry_cic_schema")
	plan.Workload.Migration.Retry = 0
	trace, err := Run(ctx, srv, tpl, plan, []string{
		"writer.1", "writer.2", "migration.1", workload.TimeoutStep, "writer.3",
	}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(trace.Fingerprint, "orders_user_idx ON app.orders USING btree (user_id) INVALID") {
		t.Fatalf("want the leftover INVALID index:\n%s", trace.Fingerprint)
	}
}

// The index name also exists in public, on another table. Whichever order
// the search_path lists the schemas in, the check looks in app (the table's
// schema), so the leftover is cleaned up, the retry succeeds and public's
// index is untouched.
func TestConcurrentIndexRetryBesideSameNameInPublic(t *testing.T) {
	for _, path := range []string{"app, public", "public, app"} {
		t.Run(path, func(t *testing.T) {
			ctx, srv, tpl, plan := fixture(t, "retry_cic_shadowed")
			plan.Settings["search_path"] = path
			trace, err := Run(ctx, srv, tpl, plan, []string{
				"writer.1", "writer.2", "migration.1", workload.TimeoutStep, "writer.3",
				"migration.1.cleanup", "migration.1",
			}, Options{})
			if err != nil {
				t.Fatalf("%v\n%s", err, trace)
			}
			if len(trace.MigrationIncomplete) != 0 || len(trace.Asserts) != 2 || !trace.Asserts[0].Passed || !trace.Asserts[1].Passed {
				t.Fatalf("incomplete = %v, asserts = %+v\n%s", trace.MigrationIncomplete, trace.Asserts, trace)
			}
			if strings.Contains(trace.Fingerprint, "INVALID") {
				t.Fatalf("an invalid index was left behind:\n%s", trace.Fingerprint)
			}
		})
	}
}

// REFRESH MATERIALIZED VIEW CONCURRENTLY held long keeps EXCLUSIVE on the
// view until its COMMIT step: a read goes through, a second refresh waits
// until the COMMIT.
func TestRefreshConcurrentlyHoldsUntilCommit(t *testing.T) {
	ctx, srv, tpl, plan := fixture(t, "refresh_concurrently")
	trace, err := Run(ctx, srv, tpl, plan, []string{
		"migration.1.begin", "migration.1", "job.1", "reader.1", "migration.1.commit",
	}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	held := trace.Steps[2]
	if held.Outcome != Blocked || !held.Snapshot.HasLock("migration", "totals", "ExclusiveLock", true) ||
		!reflect.DeepEqual(held.Snapshot.Session("job").BlockedBy, []string{"migration"}) {
		t.Fatalf("job.1 should wait for the migration's EXCLUSIVE lock:\n%s", held)
	}
	if trace.Steps[3].Outcome != Done {
		t.Fatalf("a read should go through:\n%s", trace.Steps[3])
	}
	if f, ok := trace.Steps[4].Finish("job.1"); !ok || f.Outcome != Done {
		t.Fatalf("job.1 should finish at the COMMIT:\n%s", trace.Steps[4])
	}
}

// An index that existed before the attempt is not dropped: no cleanup step,
// and IF NOT EXISTS keeps the original definition.
func TestConcurrentIndexRetryKeepsExistingIndex(t *testing.T) {
	ctx, srv, tpl, plan := fixture(t, "retry_cic_existing")
	e, err := Start(ctx, srv, tpl, plan, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { mustClose(t, e.Close(context.Background())) }()
	for _, id := range []string{"vacuum.1", "vacuum.2", "migration.1", workload.TimeoutStep, "vacuum.3"} {
		if _, err := e.Step(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	if got, want := e.Enabled(), []string{"migration.1"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Enabled = %v, want %v (no cleanup)", got, want)
	}
	if r, err := e.Step(ctx, "migration.1"); err != nil || r.Outcome != Done {
		t.Fatalf("retry: %v\n%s", err, r)
	}
	fp, err := e.Fingerprint(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(fp, "orders_user_idx ON public.orders USING btree (total)") {
		t.Fatalf("the original index was replaced:\n%s", fp)
	}
}

// A cycle that forms while another released statement is still running
// (longer than deadlock_timeout) is still recorded.
func TestCycleSeenBesideSlowStatement(t *testing.T) {
	ctx, srv, tpl, plan := fixture(t, "deadlock_beside_slow")
	e, err := Start(ctx, srv, tpl, plan, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { mustClose(t, e.Close(context.Background())) }()
	for _, id := range []string{
		"migration.1.begin", "migration.1", "a.1", "a.2", "b.1", "b.2", "a.3", "b.3", "c.1",
	} {
		if _, err := e.Step(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	r, err := e.Step(ctx, "migration.1.commit")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(r.Cycle, []string{"a", "b"}) {
		t.Fatalf("cycle = %v, want [a b]\n%s", r.Cycle, r)
	}
	if f, ok := r.Finish("c.1"); !ok || f.Outcome != Done {
		t.Fatalf("c.1 = %+v, want done in the same step\n%s", f, r)
	}
}

// The existence check follows the migration's search_path: the index in
// app already exists, so no cleanup step is queued and it survives.
func TestConcurrentIndexRetryFollowsSearchPath(t *testing.T) {
	ctx, srv, tpl, plan := fixture(t, "retry_cic_search_path")
	e, err := Start(ctx, srv, tpl, plan, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { mustClose(t, e.Close(context.Background())) }()
	for _, id := range []string{"vacuum.1", "vacuum.2", "migration.1", workload.TimeoutStep, "vacuum.3"} {
		if _, err := e.Step(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	if got, want := e.Enabled(), []string{"migration.1"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Enabled = %v, want %v (no cleanup)", got, want)
	}
	if r, err := e.Step(ctx, "migration.1"); err != nil || r.Outcome != Done {
		t.Fatalf("retry: %v\n%s", err, r)
	}
	asserts, err := e.CheckAsserts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(asserts) != 2 || !asserts[0].Passed || !asserts[1].Passed {
		t.Fatalf("the original index was replaced, or the bare name did not resolve: %+v", asserts)
	}
}

// NOWAIT's 55P03 is a failure, not a timeout: no retry.
func TestNowaitIsNotATimeout(t *testing.T) {
	ctx, srv, tpl, plan := fixture(t, "nowait")
	trace, err := Run(ctx, srv, tpl, plan, []string{"report.1", "report.2", "migration.1.begin", "migration.1", "report.3"}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	f, _ := trace.Steps[3].Finish("migration.1")
	if f.Code != "55P03" || f.Timeout || f.Retry {
		t.Fatalf("migration.1 = %+v, want a plain 55P03 failure", f)
	}
	if !reflect.DeepEqual(trace.MigrationIncomplete, []string{"migration.1"}) {
		t.Fatalf("incomplete = %v", trace.MigrationIncomplete)
	}
}

// Taking the migration out is not a lock_timeout: it is never retried, its
// later steps are gone, and the app goes on.
func TestRemoveMigration(t *testing.T) {
	for _, c := range []struct {
		name, file string
		steps      []string
		released   string
	}{
		{"while it waits", "retry", []string{"report.1", "report.2", "migration.1", "writer.1"}, "writer.1"},
		{"idle in its transaction", "group", []string{"migration.group.begin", "migration.1", "writer.1"}, "writer.1"},
		{"before it starts", "group", nil, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx, srv, tpl, plan := fixture(t, c.file)
			e, err := Start(ctx, srv, tpl, plan, Options{})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { mustClose(t, e.Close(context.Background())) }()
			for _, id := range c.steps {
				if _, err := e.Step(ctx, id); err != nil {
					t.Fatal(err)
				}
			}
			r, err := e.RemoveMigration(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if f, ok := r.Finish(c.released); c.released != "" && (!ok || f.Outcome != Done) {
				t.Errorf("%s was not released: %s", c.released, r)
			}
			for _, f := range r.Finished {
				if f.Timeout || f.Retry {
					t.Errorf("%s is recorded as a lock_timeout", f.Step)
				}
			}
			if m := r.Snapshot.Session("migration"); m.Pending != "" || m.Tx != "idle" {
				t.Errorf("migration = %+v", m)
			}
			for _, id := range e.Enabled() {
				if strings.HasPrefix(id, "migration.") {
					t.Errorf("%s can still run", id)
				}
			}
		})
	}
}
