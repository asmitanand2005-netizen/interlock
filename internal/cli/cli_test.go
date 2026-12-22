package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/asmitanand2005-netizen/interlock/internal/confirm"
	"github.com/asmitanand2005-netizen/interlock/internal/corpus"
	"github.com/asmitanand2005-netizen/interlock/internal/explore"
	"github.com/asmitanand2005-netizen/interlock/internal/oracle"
	"github.com/asmitanand2005-netizen/interlock/internal/pg"
	"github.com/asmitanand2005-netizen/interlock/internal/reduce"
	"github.com/asmitanand2005-netizen/interlock/internal/repro"
	"github.com/asmitanand2005-netizen/interlock/internal/workload"
)

func run(ctx context.Context, args ...string) (int, string, string) {
	var out, errOut bytes.Buffer
	code := Main(ctx, args, &out, &errOut)
	return code, out.String(), errOut.String()
}

func TestExitCodes(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	for _, c := range []struct {
		name string
		args []string
		code int
		want []string // each in stdout, or stderr for exit 2
	}{
		{"stall found", []string{"explore", "testdata/unsafe.yaml"}, ExitFindings, []string{
			"FAIL: found at k=1", "hold: migration.1 brief (no scan and no rewrite)", "queue-stall: CONFIRMED"}},
		{"safe form passes", []string{"explore", "-all", "testdata/safe.yaml"}, ExitPass, []string{"PASS: no failure in any schedule with at most 2 preemptions"}},
		{"budget too small", []string{"explore", "-budget", "2", "testdata/safe.yaml"}, ExitIncomplete, []string{"INCOMPLETE"}},
		{"a lock the engine cannot pause in", []string{"explore", "testdata/vacuum_full.yaml"}, ExitError, []string{"cannot be explored"}},
		{"explore with only a refuted finding passes", []string{"explore", "testdata/only_row_wait.yaml"}, ExitPass, []string{"No finding was confirmed (1 not confirmed)", "do not count"}},
		{"explore says it ran out after a refuted finding", []string{"explore", "-budget", "12", "testdata/only_row_wait.yaml"}, ExitIncomplete, []string{"the budget of 12 schedules ran out"}},
		{"check fails on the unsafe migration", []string{"check", "../../examples/add_column_unsafe.yaml"}, ExitFindings, []string{"queue-stall: CONFIRMED"}},
		{"check passes on the fixed one", []string{"check", "../../examples/add_column_safe.yaml"}, ExitPass, []string{"search complete (80 schedules)"}},
		{"check with too small a budget", []string{"check", "testdata/check_small_budget.yaml"}, ExitIncomplete, []string{"INCOMPLETE: the budget of 5 schedules"}},
		{"check needs its search written down", []string{"check", "testdata/safe.yaml"}, ExitError, []string{"no check"}},
		{"check takes no other budget", []string{"check", "-budget", "1", "../../examples/add_column_safe.yaml"}, ExitError, []string{"-budget"}},
		{"replay shows the finding again", []string{"replay", "../../examples/add_column_reproduction.yaml"}, ExitPass, []string{"REPRODUCED"}},
		{"replay of a deadlock", []string{"replay", "testdata/repro_deadlock.yaml"}, ExitPass, []string{"deadlock: CONFIRMED"}},
		{"explore -all confirms a finding the first failure lacks", []string{"explore", "-all", "testdata/finding_not_first.yaml"}, ExitFindings, []string{"queue-stall: CONFIRMED"}},
		{"explore never overwrites", []string{"explore", "-o", "testdata/unsafe.yaml", "testdata/unsafe.yaml"}, ExitError, []string{"exists already"}},
		{"explore checks the output first", []string{"explore", "-o", "testdata/none/r.yaml", "testdata/unsafe.yaml"}, ExitError, []string{"folder does not exist"}},
		{"replay of something else", []string{"replay", "testdata/repro_other.yaml"}, ExitFindings, []string{"NOT REPRODUCED"}},
		{"replay stops on an app error", []string{"replay", "testdata/repro_app_error.yaml"}, ExitError, []string{"app statement failed: report.2", "42P01"}},
		{"replay stops on a timer even when the finding shows", []string{"replay", "testdata/repro_hidden_timer.yaml"}, ExitError, []string{"app statement failed: timer.2", "57014"}},
		{"replay of a workload", []string{"replay", "testdata/safe.yaml"}, ExitError, []string{"not found"}},
		{"reduce needs -o", []string{"reduce", "../../examples/add_column_reproduction.yaml"}, ExitError, []string{"-o is required"}},
		{"reduce never overwrites", []string{"reduce", "-o", "testdata/safe.yaml", "../../examples/add_column_reproduction.yaml"}, ExitError, []string{"exists already"}},
		{"reduce of a workload", []string{"reduce", "-o", "testdata/none/s.yaml", "testdata/safe.yaml"}, ExitError, []string{"folder does not exist"}},
		{"corpus as expected", []string{"corpus", "testdata/corpus_ok"}, ExitPass, []string{
			"stall/stall            1 of 1 as expected",
			"findings confirmed by taking the migration out: 1 of 1",
			"stall/index.yaml: migration.1 states hold: brief, measured long (scanned orders)",
			"an app statement did wait for the migration: 0 of 1"}},
		{"corpus false alarm", []string{"corpus", "testdata/corpus_wrong/alarm.yaml"}, ExitFindings, []string{"FALSE ALARM"}},
		{"corpus miss", []string{"corpus", "testdata/corpus_wrong/miss.yaml"}, ExitFindings, []string{"MISSED"}},
		{"corpus budget too small", []string{"corpus", "-budget", "1", "testdata/corpus_ok"}, ExitIncomplete, []string{"NOT complete"}},
		{"corpus broken case", []string{"corpus", "testdata/corpus_broken"}, ExitError, nil},
		{"corpus of nothing", []string{"corpus", "testdata/none"}, ExitError, []string{"none"}},
		{"check of a folder runs its subfolders", []string{"check", "testdata/checks_nested"}, ExitFindings, []string{
			"2 checks:", "exit 1  testdata/checks_nested/2026/q1/b_unsafe.yaml", "exit 0  testdata/checks_nested/a_safe.yaml"}},
		{"a hold that cannot be measured is not guessed", []string{"explore", "testdata/hold_unmeasured.yaml"}, ExitError, []string{
			"migration statement 1", "could not be measured", "invalid transaction termination", "hold: brief or hold: long"}},
		{"corpus does not guess a hold either", []string{"corpus", "testdata/corpus_unmeasured"}, ExitError, nil},
		{"a stated hold is enough, and later ones are measured", []string{"explore", "testdata/hold_unmeasured_stated.yaml"}, ExitFindings, []string{
			"migration.2 long (rewrote orders", "held-lock: CONFIRMED"}},
		{"a group that only runs as one does not stop the measuring", []string{"explore", "testdata/hold_after_temp_table_group.yaml"}, ExitFindings, []string{
			"migration.3 long (rewrote orders", "held-lock: CONFIRMED"}},
		{"a group of one instant statement passes", []string{"explore", "testdata/group_of_one.yaml"}, ExitPass, []string{"PASS"}},
		{"a group's instant last statement passes", []string{"explore", "testdata/group_instant_last.yaml"}, ExitPass, []string{"PASS"}},
		{"a group whose COMMIT may work is still a finding", []string{"explore", "testdata/group_deferred_commit.yaml"}, ExitFindings, []string{"held-lock: CONFIRMED"}},
		{"no command", nil, ExitError, []string{"usage"}},
		{"unknown command", []string{"reduce"}, ExitError, []string{"usage"}},
		{"unknown flag", []string{"explore", "-x", "testdata/safe.yaml"}, ExitError, []string{"-x"}},
		{"no file", []string{"explore"}, ExitError, []string{"usage"}},
		{"missing file", []string{"explore", "testdata/none.yaml"}, ExitError, []string{"none.yaml"}},
		{"bad dsn", []string{"explore", "-dsn", "postgres://interlock:interlock@127.0.0.1:1/interlock?sslmode=disable", "testdata/safe.yaml"}, ExitError, []string{"connect"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			code, out, errOut := run(ctx, c.args...)
			where := out
			if c.code == ExitError {
				where = errOut
			}
			if code != c.code {
				t.Fatalf("exit %d, want %d\nstdout:\n%s\nstderr:\n%s", code, c.code, out, errOut)
			}
			for _, want := range c.want {
				if !strings.Contains(where, want) {
					t.Errorf("no %q in\nstdout:\n%s\nstderr:\n%s", want, out, errOut)
				}
			}
		})
	}
}

// waitRuns waits until the CLI behind p has opened at least n connections,
// so the exploration is well under way.
func waitRuns(t *testing.T, p *proxy, n int) {
	t.Helper()
	for deadline := time.Now().Add(time.Minute); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		p.mu.Lock()
		got := p.accepted
		p.mu.Unlock()
		if got >= n {
			return
		}
	}
	t.Fatal("the exploration never got going")
}

// existing returns which of dbs still exist.
func existing(t *testing.T, ctx context.Context, dbs []string) []string {
	t.Helper()
	conn, err := pgx.Connect(ctx, pg.DSN())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	rows, err := conn.Query(ctx, "SELECT datname FROM pg_database WHERE datname = ANY($1) ORDER BY length(datname) DESC", dbs)
	if err != nil {
		t.Fatal(err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return names
}

// Ctrl-C mid-run exits 2 and leaves no connection or database behind.
func TestInterruptCleansUp(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	p, dsn := newProxy(t, pg.DSN())
	runCtx, interrupt := context.WithCancel(ctx)
	done := make(chan [3]any, 1)
	go func() {
		code, out, errOut := run(runCtx, "explore", "-all", "-dsn", dsn, "testdata/safe.yaml")
		done <- [3]any{code, out, errOut}
	}()
	waitRuns(t, p, 12)
	interrupt()
	r := <-done
	if r[0] != ExitError || !strings.Contains(r[2].(string), "interrupted") {
		t.Fatalf("exit %v, stderr %q", r[0], r[2])
	}
	for i := 0; p.open() > 0 && i < 200; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if n := p.open(); n > 0 {
		t.Fatalf("%d connections still open after the interrupt", n)
	}
	if dbs := p.databases(); len(dbs) == 0 {
		t.Fatal("the proxy saw no interlock database: the test checks nothing")
	} else if left := existing(t, ctx, dbs); len(left) > 0 {
		t.Fatalf("databases left after the interrupt: %v", left)
	}
}

// The server dies mid-run (the proxy cuts every connection): exit 2, never
// a pass or a finding.
func TestServerDiesMidRun(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	p, dsn := newProxy(t, pg.DSN())
	done := make(chan [3]any, 1)
	go func() {
		code, out, errOut := run(ctx, "explore", "-all", "-dsn", dsn, "testdata/safe.yaml")
		done <- [3]any{code, out, errOut}
	}()
	waitRuns(t, p, 12)
	p.cutAll()
	r := <-done
	// The CLI could not drop what it created; drop it here.
	t.Cleanup(func() {
		conn, err := pgx.Connect(context.Background(), pg.DSN())
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close(context.Background())
		for _, db := range existing(t, context.Background(), p.databases()) {
			if _, err := conn.Exec(context.Background(), "DROP DATABASE IF EXISTS "+pgx.Identifier{db}.Sanitize()+" WITH (FORCE)"); err != nil {
				t.Error(err)
			}
		}
	})
	if r[0] != ExitError {
		t.Fatalf("exit %v, want %d\nstdout:\n%s\nstderr:\n%s", r[0], ExitError, r[1], r[2])
	}
	t.Logf("stderr: %s", r[2])
}

// One broken workload makes the corpus exit 2, but the ones after it still
// run, and their results are printed.
func TestCorpusGoesOnAfterABrokenCase(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	code, out, errOut := run(ctx, "corpus", "testdata/corpus_broken")
	if code != ExitError || !strings.Contains(out, "nosuchtype") || !strings.Contains(out, "passed") {
		t.Fatalf("exit %d\nstdout:\n%s\nstderr:\n%s", code, out, errOut)
	}
}

// The committed reproduction file is what explore writes for the unsafe
// example, so the two cannot drift apart.
func TestReproductionFileIsCurrent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "r.yaml")
	if code, out, errOut := run(context.Background(), "explore", "-o", path, "../../examples/add_column_unsafe.yaml"); code != ExitFindings {
		t.Fatalf("exit %d\n%s%s", code, out, errOut)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile("../../examples/add_column_reproduction.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("explore -o wrote:\n%s", got)
	}
}

// A finding that was not confirmed stays in the output with its reason, and
// the corpus does not exit 0.
func TestCorpusUnconfirmedFinding(t *testing.T) {
	r := corpus.Result{
		Case:    corpus.Case{Group: "catalog", Workload: &workload.Workload{Expect: "stall"}},
		Verdict: corpus.Found,
		Confirmed: []confirm.Result{
			{Event: oracle.Event{Kind: oracle.QueueStall}, Confirmed: true, Why: "released"},
			{Event: oracle.Event{Kind: oracle.HeldLock}, Why: "writer.1 still waits"},
		},
	}
	if code := corpusExit([]corpus.Result{r}); code != ExitFindings {
		t.Errorf("exit %d, want %d", code, ExitFindings)
	}
	if got := confirmed(r); got != "1 of 2" {
		t.Errorf("confirmed = %q", got)
	}
	// Refuted, it no longer counts: the app would have waited anyway.
	r.Confirmed[1].Why = "writer.1 still waits without the migration, now for picker"
	if code := corpusExit([]corpus.Result{r}); code != ExitPass {
		t.Errorf("refuted: exit %d, want %d", code, ExitPass)
	}
	var out bytes.Buffer
	summary(&out, []corpus.Result{r}, 0)
	if !strings.Contains(out.String(), "taking the migration out: 1 of 2") {
		t.Errorf("summary:\n%s", out.String())
	}
}

// The search goes on past a finding the app would have waited for anyway, and
// shows it. The explained schedule and the saved one are the confirmed
// finding's, not the first failing one's.
func TestExploreGoesOnPastAnUnconfirmedFinding(t *testing.T) {
	path := filepath.Join(t.TempDir(), "r.yaml")
	code, out, errOut := run(context.Background(), "explore", "-o", path, "testdata/stall_after_row_wait.yaml")
	if code != ExitFindings {
		t.Fatalf("exit %d\n%s%s", code, out, errOut)
	}
	for _, want := range []string{
		"\nschedule: batch.1 batch.2 migration.1 fixer.1 viewer.1",
		"queue-stall: CONFIRMED",
		"queue-stall: NOT CONFIRMED: fixer.1 still waits",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in\n%s%s", want, out, errOut)
		}
	}
	if code, out, errOut = run(context.Background(), "replay", path); code != ExitPass {
		t.Errorf("replay: exit %d\n%s%s", code, out, errOut)
	}
}

// When the explained schedule shows a finding that is not confirmed before
// one that is, the confirmed one is saved.
func TestSavesTheConfirmedOfTwo(t *testing.T) {
	w, err := workload.Load("testdata/only_row_wait.yaml")
	if err != nil {
		t.Fatal(err)
	}
	plan, err := workload.Compile(w)
	if err != nil {
		t.Fatal(err)
	}
	first := oracle.Event{Kind: oracle.Deadlock, Step: 1, Cycle: []string{"batch", "migration"}}
	second := oracle.Event{Kind: oracle.Deadlock, Step: 2, Cycle: []string{"fixer", "migration"}}
	run := &explore.Run{Number: 1, Schedule: []string{"batch.1", "batch.2", "migration.1"}, Report: oracle.Report{Events: []oracle.Event{first, second}}}
	found := []confirm.Found{
		{Run: run, Result: confirm.Result{Event: first, Why: "fixer.1 still waits"}},
		{Run: run, Result: confirm.Result{Event: second, Confirmed: true}},
	}
	path := filepath.Join(t.TempDir(), "r.yaml")
	var out bytes.Buffer
	if code, err := conclude(&out, plan, &explore.Result{Runs: 1, Failed: 1, First: run, Stopped: run}, found, run, 1, 2, explore.Options{}, path, nil); code != ExitFindings || err != nil {
		t.Fatalf("exit %d, %v\n%s", code, err, out.String())
	}
	f, err := repro.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if f.Finding.Signature != second.Key() || len(f.Schedule) != 3 {
		t.Errorf("saved %q after %v, want %q", f.Finding.Signature, f.Schedule, second.Key())
	}
}

// A failed assert ends the search, although no finding was confirmed.
func TestOtherFailureEndsTheSearch(t *testing.T) {
	data, err := os.ReadFile("testdata/only_row_wait.yaml")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "w.yaml")
	if err := os.WriteFile(path, append(data, "assert:\n  - SELECT false\n"...), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, out, errOut := run(context.Background(), "explore", path); code != ExitFindings || !strings.Contains(out, "\n1 schedules run") {
		t.Errorf("exit %d\n%s%s", code, out, errOut)
	}
}

// An error during a test must not lose the finding, call it unconfirmed as a
// result, or save it.
func TestConcludeAfterAnError(t *testing.T) {
	w, err := workload.Load("testdata/only_row_wait.yaml")
	if err != nil {
		t.Fatal(err)
	}
	plan, err := workload.Compile(w)
	if err != nil {
		t.Fatal(err)
	}
	e := oracle.Event{Kind: oracle.Deadlock, Cycle: []string{"batch", "migration"}}
	first := &explore.Run{Number: 1, Schedule: []string{"batch.1"}, Report: oracle.Report{Events: []oracle.Event{e}}}
	found := []confirm.Found{{Run: first, Result: confirm.Result{Event: e, Untested: true, Why: "the experiment did not finish"}}}
	path := filepath.Join(t.TempDir(), "r.yaml")
	var out bytes.Buffer
	code, err := conclude(&out, plan, &explore.Result{Runs: 1, Failed: 1, First: first}, found, nil, 1, 2, explore.Options{}, path, context.Canceled)
	if code != ExitError || !errors.Is(err, context.Canceled) {
		t.Errorf("exit %d, %v", code, err)
	}
	if !strings.Contains(out.String(), "deadlock: NOT TESTED: the experiment did not finish") ||
		strings.Contains(out.String(), "No finding was confirmed") || strings.Contains(out.String(), "NOT CONFIRMED") {
		t.Errorf("output:\n%s", out.String())
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a finding that was not tested was saved (%v)", err)
	}
}

// A noisy workload's reproduction shrinks to a smaller one that replays.
func TestReduceShrinksAReproduction(t *testing.T) {
	dir := t.TempDir()
	big, small := filepath.Join(dir, "big.yaml"), filepath.Join(dir, "small.yaml")
	if code, out, errOut := run(context.Background(), "explore", "-o", big, "../../corpus/stall/noisy/03_create_index.yaml"); code != ExitFindings {
		t.Fatalf("explore: exit %d\n%s%s", code, out, errOut)
	}
	code, out, errOut := run(context.Background(), "reduce", "-o", small, big)
	if code != ExitPass || !strings.Contains(out, "wrote "+small) {
		t.Fatalf("reduce: exit %d\n%s%s", code, out, errOut)
	}
	b, err := repro.Load(big)
	if err != nil {
		t.Fatal(err)
	}
	s, err := repro.Load(small)
	if err != nil {
		t.Fatal(err)
	}
	if n, m := reduce.Statements(&b.Workload), reduce.Statements(&s.Workload); m >= n || s.Finding.Kind != b.Finding.Kind || len(s.Schedule) >= len(b.Schedule) {
		t.Errorf("%d to %d statements, %v to %v", n, m, b.Schedule, s.Schedule)
	}
	if code, out, errOut := run(context.Background(), "replay", small); code != ExitPass {
		t.Errorf("replay: exit %d\n%s%s", code, out, errOut)
	}
}

// A reproduction whose schedule has a retry's cleanup step still reduces,
// and the smaller file replays.
func TestReduceKeepsARetry(t *testing.T) {
	small := filepath.Join(t.TempDir(), "small.yaml")
	code, out, errOut := run(context.Background(), "reduce", "-o", small, "testdata/retry_cleanup_repro.yaml")
	if code != ExitPass {
		t.Fatalf("reduce: exit %d\n%s%s", code, out, errOut)
	}
	if code, out, errOut := run(context.Background(), "replay", small); code != ExitPass {
		t.Errorf("replay: exit %d\n%s%s", code, out, errOut)
	}
}

// The regression check reads the migration from its file: with the old
// migration put back in it, the check fails with the stall, as CI would see
// a reintroduced unsafe migration. (The fixed files passing is make regress,
// which CI runs.)
func TestRegressionCheckFollowsTheMigrationFile(t *testing.T) {
	data, err := os.ReadFile("../../regressions/01_add_column.yaml")
	if err != nil {
		t.Fatal(err)
	}
	old, err := os.ReadFile("testdata/unsafe_add_column.sql")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "old.sql"), old, 0o644); err != nil {
		t.Fatal(err)
	}
	text := strings.Replace(string(data), "file: ../migrations/01_add_column.sql", "file: old.sql", 1)
	text = strings.Replace(text, "  retry: 3\n", "", 1) // retry needs the lock_timeout the old file lacks
	path := filepath.Join(dir, "check.yaml")
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := run(context.Background(), "check", path)
	if code != ExitFindings || !strings.Contains(out, "queue-stall: CONFIRMED") {
		t.Errorf("unsafe: exit %d\n%s%s", code, out, errOut)
	}
	// Its reproduction file holds the statements that ran, not the file
	// name, so it replays on its own.
	repro := filepath.Join(dir, "repro.yaml")
	if code, out, errOut := run(context.Background(), "explore", "-o", repro, path); code != ExitFindings {
		t.Fatalf("explore: exit %d\n%s%s", code, out, errOut)
	}
	if code, out, errOut := run(context.Background(), "replay", repro); code != ExitPass {
		t.Errorf("replay: exit %d\n%s%s", code, out, errOut)
	}
}

// A folder check exits with the most serious code: a finding over an
// incomplete search, and a broken or .yml file over both, with every file
// still run and named in the summary.
func TestCheckOfAFolder(t *testing.T) {
	for _, c := range []struct {
		dir  string
		code int
		want []string
	}{
		{"testdata/checks", ExitFindings, []string{
			"2 checks:", "exit 3  testdata/checks/a_incomplete.yaml", "exit 1  testdata/checks/b_unsafe.yaml"}},
		{"testdata/checks_broken", ExitError, []string{
			"3 checks:", "exit 1  testdata/checks_broken/b_unsafe.yaml",
			"exit 2  testdata/checks_broken/c_broken.yaml", "exit 2  testdata/checks_broken/d_named.yml"}},
	} {
		code, out, errOut := run(context.Background(), "check", c.dir)
		if code != c.code {
			t.Errorf("%s: exit %d, want %d", c.dir, code, c.code)
		}
		for _, want := range c.want {
			if !strings.Contains(out, want) {
				t.Errorf("%s: no %q in\n%s%s", c.dir, want, out, errOut)
			}
		}
	}
}

// A search that found nothing but then failed to clean up is an error in a
// folder too, as it is for a single file.
func TestCheckOfAFolderCountsALateError(t *testing.T) {
	defer func(f func(context.Context, string, string, io.Writer) (int, error)) { checkOne = f }(checkOne)
	checkOne = func(context.Context, string, string, io.Writer) (int, error) {
		return ExitPass, errors.New("cleanup failed")
	}
	var out bytes.Buffer
	if code, err := checkAll(context.Background(), "testdata/checks", "", &out); code != ExitError || err != nil {
		t.Errorf("exit %d (%v)\n%s", code, err, out.String())
	}
}

// The extension is matched in any case, and the order is by name.
func TestWorkloadFiles(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"b.YAML", "a.yaml", "c.Yml", "d.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// A folder is walked, whatever its name.
	if err := os.MkdirAll(filepath.Join(dir, "e.yaml", "deep"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"e.yaml/f.yaml", "e.yaml/deep/g.yaml", "e.yaml/deep/h.yml"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	yaml, yml, err := workloadFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	base := func(xs []string) []string {
		var out []string
		for _, x := range xs {
			out = append(out, filepath.Base(x))
		}
		return out
	}
	if got := base(yaml); strings.Join(got, " ") != "a.yaml b.YAML g.yaml f.yaml" {
		t.Errorf(".yaml files %v", got)
	}
	if got := base(yml); strings.Join(got, " ") != "c.Yml h.yml" {
		t.Errorf(".yml files %v", got)
	}
}

// A link to a folder is not followed by the walk, so it is refused rather
// than skipped without a word.
func TestWorkloadFilesRefusesALinkedFolder(t *testing.T) {
	dir, other := t.TempDir(), t.TempDir()
	if err := os.Symlink(other, filepath.Join(dir, "linked")); err != nil {
		t.Skip(err) // Windows may not allow it
	}
	if _, _, err := workloadFiles(dir); err == nil || !strings.Contains(err.Error(), "linked") {
		t.Fatalf("err = %v, want one that names the link", err)
	}
}

// An interrupted run is reported as cleanly undone only when no drop and no
// close failed, including a template's drop inside a corpus run.
func TestCleanlyInterrupted(t *testing.T) {
	done, cancel := context.WithCancel(context.Background())
	cancel()
	drop := fmt.Errorf("corpus: %w", fmt.Errorf("%w: connection lost", pg.ErrDropFailed))
	for _, c := range []struct {
		ctx  context.Context
		err  error
		want bool
	}{
		{done, context.Canceled, true},
		{done, errors.Join(context.Canceled, drop), false},
		{done, cleanupErr(errors.New("close")), false},
		{context.Background(), errors.New("broken"), false},
	} {
		if got := cleanlyInterrupted(c.ctx, c.err); got != c.want {
			t.Errorf("%v: %v, want %v", c.err, got, c.want)
		}
	}
}

func TestRowName(t *testing.T) {
	for in, want := range map[string]string{"safe/forms/01.yaml": "safe/forms/01", "a/B.YAML": "a/B", "c.Yaml": "c", "d.yamlx": "d.yamlx"} {
		if got := rowName(filepath.FromSlash(in)); got != want {
			t.Errorf("rowName(%q) = %q, want %q", in, got, want)
		}
	}
}
