package corpus

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asmitanand2005-netizen/interlock/internal/confirm"
	"github.com/asmitanand2005-netizen/interlock/internal/explore"
	"github.com/asmitanand2005-netizen/interlock/internal/oracle"
	"github.com/asmitanand2005-netizen/interlock/internal/pg"
	"github.com/asmitanand2005-netizen/interlock/internal/workload"
)

// The corpus is exactly what the README and the evaluation say it is.
func TestCorpusCounts(t *testing.T) {
	cases, err := Load("../../corpus")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]int{}
	names := map[string]string{}
	for _, c := range cases {
		got[c.Workload.Expect+"/"+c.Group]++
		if other := names[c.Workload.Name]; other != "" {
			t.Errorf("%s and %s share the name %s", other, c.Path, c.Workload.Name)
		}
		names[c.Workload.Name] = c.Path
		if (c.Group == "incident") != (c.Workload.Source != "") {
			t.Errorf("%s: an incident case, and only that, links its source", c.Path)
		}
	}
	want := map[string]int{"stall/catalog": 10, "stall/noisy": 10, "stall/incident": 3, "safe/forms": 10, "safe/negatives": 7}
	for g, n := range want {
		if got[g] != n {
			t.Errorf("%s: %d workloads, want %d", g, got[g], n)
		}
	}
	if len(cases) != 40 {
		t.Errorf("%d workloads, want 40", len(cases))
	}
}

func TestJudge(t *testing.T) {
	stallCase := Case{Workload: &workload.Workload{Expect: "stall", ExpectFinding: "queue-stall", Mechanism: "queue-behind-read"}}
	safeCase := Case{Workload: &workload.Workload{Expect: "safe"}}
	queue := oracle.Event{Kind: oracle.QueueStall, Holders: []oracle.Party{{Mode: oracle.AccessShare, Granted: true}}}
	failing := func(events ...oracle.Event) *explore.Run { return &explore.Run{Report: oracle.Report{Events: events}} }
	for _, c := range []struct {
		name string
		r    Result
		want Verdict
	}{
		{"stall found", Result{Case: stallCase, Match: &queue, Search: &explore.Result{Failed: 1}}, Found},
		{"stall missed", Result{Case: stallCase, Search: &explore.Result{Complete: true}}, Missed},
		{"only another finding", Result{Case: stallCase, Search: &explore.Result{Complete: true, Failed: 1, First: failing(oracle.Event{Kind: oracle.HeldLock})}}, Missed},
		{"stall, budget ran out", Result{Case: stallCase, Search: &explore.Result{}}, Incomplete},
		{"safe passes", Result{Case: safeCase, Search: &explore.Result{Complete: true}}, Passed},
		{"safe, budget ran out", Result{Case: safeCase, Search: &explore.Result{}}, Incomplete},
		{"false alarm", Result{Case: safeCase, Failing: failing(queue), Search: &explore.Result{Failed: 1, First: failing(queue)}}, FalseAlarm},
		{"safe but an assert failed", Result{Case: safeCase, Failing: failing(), Search: &explore.Result{Failed: 1, First: failing()}}, Failed},
		{"safe, only excused findings", Result{Case: safeCase, Excused: 1, Search: &explore.Result{Complete: true, Failed: 1, First: failing(queue)}}, Passed},
		{"broken after a finding", Result{Case: stallCase, Match: &queue, Err: errors.New("lost"), Search: &explore.Result{}}, Error},
		{"broken before the search", Result{Case: safeCase, Err: errors.New("setup")}, Error},
	} {
		if got := c.r.judge(); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}

// A finding of the right kind by another mechanism is not the expected one,
// and one that is not confirmed does not end the search.
func TestExpectedNeedsTheMechanism(t *testing.T) {
	w := &workload.Workload{Expect: "stall", ExpectFinding: "held-lock", Mechanism: "held-across-group"}
	found := []confirm.Found{{Result: confirm.Result{Event: oracle.Event{Kind: oracle.HeldLock, Hold: workload.HoldLong}, Confirmed: true}}}
	if expected(w, found, false) != nil {
		t.Error("a held-lock finding from a long statement matched held-across-group")
	}
	found = append(found, confirm.Found{Result: confirm.Result{Event: oracle.Event{Kind: oracle.HeldLock, Hold: workload.HoldGroup}}})
	if expected(w, found, false) == nil {
		t.Error("the group's held lock was not matched")
	}
	if expected(w, found, true) != nil {
		t.Error("an unconfirmed finding was taken as confirmed")
	}
}

func TestLoadRefusesUnlabelled(t *testing.T) {
	const body = "version: 1\nname: x\nsessions:\n  a:\n    statements: [SELECT 1]\n"
	for _, c := range []struct{ extra, want string }{
		{"", "needs expect"},
		{"expect: stall\n", "needs expect_finding"},
		{"expect: stall\nexpect_finding: held-lock\n", "needs expect_finding and mechanism"},
		{"expect: safe\n", ""},
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "w.yaml"), []byte(body+c.extra), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := Load(dir)
		if (err == nil) != (c.want == "") || (err != nil && !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%q: err %v, want %q", c.extra, err, c.want)
		}
	}
	if _, err := Load(t.TempDir()); err == nil {
		t.Error("an empty folder must be an error, not zero failures")
	}
}

// The extension is matched in any case, as check does, and a .yml file is
// refused, not skipped.
func TestLoadExtensions(t *testing.T) {
	const body = "version: 1\nname: x\nsessions:\n  a:\n    statements: [SELECT 1]\nexpect: safe\n"
	for name, want := range map[string]string{"w.YAML": "", "w.Yaml": "", "w.yml": "name corpus workloads .yaml", "w.YML": "name corpus workloads .yaml"} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		cases, err := Load(dir)
		if (err == nil) != (want == "") || err != nil && !strings.Contains(err.Error(), want) || err == nil && len(cases) != 1 {
			t.Errorf("%s: %d cases, err %v, want %q", name, len(cases), err, want)
		}
	}
}

// The engine runs with the measured hold: a file that states a long hold as
// brief still yields the held-lock finding, and the disagreement is kept.
func TestEvaluateMeasuresTheHold(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	srv, err := pg.Open(ctx, pg.DSN())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = srv.Close(context.Background()) }()
	w, err := workload.Load("../../corpus/stall/catalog/03_create_index.yaml")
	if err != nil {
		t.Fatal(err)
	}
	w.Migration.Statements[0].Hold = workload.HoldBrief
	r := Evaluate(ctx, srv, Case{Path: "x", Group: "catalog", Workload: w}, 2, 1000)
	if r.Verdict != Found || len(r.Holds) != 1 || !r.Holds[0].Disagrees() {
		t.Errorf("verdict %s, holds %+v, err %v", r.Verdict, r.Holds, r.Err)
	}
}

// The expected finding comes up first where the app would have waited anyway.
// The evaluation goes on to the schedule that confirms the stall.
func TestEvaluateSearchesPastAnUnconfirmedFinding(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	srv, err := pg.Open(ctx, pg.DSN())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = srv.Close(context.Background()) }()
	w, err := workload.Load("../cli/testdata/stall_after_row_wait.yaml")
	if err != nil {
		t.Fatal(err)
	}
	w.Expect, w.ExpectFinding, w.Mechanism = "stall", "queue-stall", "queue-behind-write"
	r := Evaluate(ctx, srv, Case{Path: "x", Group: "catalog", Workload: w}, 2, 1000)
	if r.Verdict != Found || r.Search.Stopped == nil || r.Search.Stopped == r.Search.First || r.Match.Victim.Session != "viewer" {
		t.Errorf("verdict %s, stopped %+v, match %+v, err %v", r.Verdict, r.Search.Stopped, r.Match, r.Err)
	}
	if len(r.Confirmed) != 2 || r.AllConfirmed() {
		t.Errorf("the unconfirmed finding is not reported: %+v", r.Confirmed)
	}
}

// Why pattern 2's safe form sets the default before its backfill: the other
// way round, a row inserted between the last batch and SET DEFAULT stays
// NULL. Nothing stalls; only the assert in a completed schedule shows it.
func TestBackfillBeforeDefaultLosesARow(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	srv, err := pg.Open(ctx, pg.DSN())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = srv.Close(context.Background()) }()
	w, err := workload.Load("../../corpus/safe/forms/02_add_column_volatile_default.yaml")
	if err != nil {
		t.Fatal(err)
	}
	s := w.Migration.Statements
	if !strings.Contains(s[1].SQL, "SET DEFAULT") {
		t.Fatalf("statement 2 is %q, want SET DEFAULT", s[1].SQL)
	}
	w.Migration.Statements = []workload.MigrationStmt{s[0], s[2], s[3], s[1]}
	r := Evaluate(ctx, srv, Case{Path: "x", Group: "forms", Workload: w}, 2, 1000)
	if r.Verdict != Failed || !strings.Contains(r.Saw(), "created_at IS NULL") {
		t.Errorf("verdict %s (%s), want the NULL assert to fail; err %v", r.Verdict, r.Saw(), r.Err)
	}
}

// A queue stall the experiment refutes (the writer would wait for the
// picker's row lock anyway) is excused: the safe workload passes, and the
// excused schedules are counted.
func TestRefutedFindingIsExcused(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	srv, err := pg.Open(ctx, pg.DSN())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = srv.Close(context.WithoutCancel(ctx)) }()
	cases, err := Load("testdata/row_lock_queue.yaml")
	if err != nil {
		t.Fatal(err)
	}
	r := Evaluate(ctx, srv, cases[0], 2, 1000)
	if r.Verdict != Passed || r.Excused == 0 || r.Failing != nil || len(r.Confirmed) == 0 || !r.Confirmed[0].WaitsAnyway() {
		t.Fatalf("verdict %s, excused %d, failing %v, confirmed %+v, err %v", r.Verdict, r.Excused, r.Failing, r.Confirmed, r.Err)
	}
}

// With confirmed set, only a confirmed finding is the expected one; an
// unconfirmed one of the same kind is not, so the search goes on to the
// schedule that confirms it.
func TestExpectedTakesOnlyConfirmed(t *testing.T) {
	w := &workload.Workload{Expect: "stall", ExpectFinding: "queue-stall", Mechanism: "queue-behind-read"}
	e := oracle.Event{Kind: oracle.QueueStall, Holders: []oracle.Party{{Mode: oracle.AccessShare, Granted: true}}}
	found := []confirm.Found{{Result: confirm.Result{Event: e, Why: "not confirmed"}}}
	if expected(w, found, true) != nil {
		t.Error("an unconfirmed finding taken as the expected one")
	}
	if expected(w, found, false) == nil {
		t.Error("the finding not seen at all")
	}
}
