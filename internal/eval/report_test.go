package eval

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asmitanand2005-netizen/interlock/internal/corpus"
	"github.com/asmitanand2005-netizen/interlock/internal/exec"
	"github.com/asmitanand2005-netizen/interlock/internal/explore"
	"github.com/asmitanand2005-netizen/interlock/internal/oracle"
	"github.com/asmitanand2005-netizen/interlock/internal/workload"
)

func TestMigrationSQL(t *testing.T) {
	w := &workload.Workload{Migration: workload.Migration{
		Settings: map[string]string{"lock_timeout": "2s"},
		Statements: []workload.MigrationStmt{
			{SQL: "ALTER TABLE a ADD COLUMN x int"},
			{SQL: "ALTER TABLE a ADD COLUMN y int;"},
			{SQL: "  ALTER TABLE b ADD COLUMN z int  "},
			{SQL: "CREATE INDEX CONCURRENTLY a_x ON a (x)"},
		},
		Group: []int{2, 3},
	}}
	want := "SET lock_timeout = '2s';\n" +
		"ALTER TABLE a ADD COLUMN x int;\n" +
		"BEGIN;\nALTER TABLE a ADD COLUMN y int;\nALTER TABLE b ADD COLUMN z int;\nCOMMIT;\n" +
		"CREATE INDEX CONCURRENTLY a_x ON a (x);\n"
	if got := MigrationSQL(w); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestCrude(t *testing.T) {
	snap := func(sessions ...exec.SessionState) *exec.Trace {
		return &exec.Trace{Steps: []exec.StepResult{{Snapshot: exec.Snapshot{Sessions: sessions}}}}
	}
	for _, c := range []struct {
		name      string
		tr        *exec.Trace
		any, migr bool
	}{
		{"nobody waits", snap(exec.SessionState{Name: "writer"}), false, false},
		{"only the migration waits", snap(exec.SessionState{Name: "migration", Pending: "migration.1", BlockedBy: []string{"report"}}), false, false},
		{"an app waits for an app", snap(exec.SessionState{Name: "writer", Pending: "writer.1", BlockedBy: []string{"batch"}}), true, false},
		{"an app waits for the migration", snap(exec.SessionState{Name: "writer", Pending: "writer.1", BlockedBy: []string{"batch", "migration"}}), true, true},
	} {
		if a, m := crude(c.tr); a != c.any || m != c.migr {
			t.Errorf("%s: %v %v, want %v %v", c.name, a, m, c.any, c.migr)
		}
	}
}

// The cruder oracles' alarms count as false alarms only on safe controls.
func TestTotal(t *testing.T) {
	cases := []Case{
		{Path: "corpus/stall/catalog/a.yaml", Group: "stall/catalog", Expect: "stall", Expected: "queue-stall (queue-behind-read)", OK: true, AnyWait: true, BlockedByMig: true, Findings: 2, Confirmed: 2},
		{Path: "corpus/stall/catalog/b.yaml", Group: "stall/catalog", Expect: "stall", Expected: "held-lock", Verdict: "MISSED"},
		{Path: "corpus/safe/forms/c.yaml", Group: "safe/forms", Expect: "safe", Verdict: "passed", OK: true, AppWaited: 3, AnyWait: true, BlockedByMig: true, GaveUp: 4},
		{Path: "corpus/safe/negatives/d.yaml", Group: "safe/negatives", Expect: "safe", Verdict: "FALSE ALARM", AppWaited: 1, AnyWait: true, Error: ""},
		{Path: "corpus/safe/negatives/e.yaml", Group: "safe/negatives", Expect: "safe", Verdict: "passed", OK: true},
	}
	got := total(cases)
	if got.Stalls != 2 || got.StallsFound != 1 || got.Safe != 3 || got.FalseAlarms != 1 || got.SafeCouldAlarm != 2 {
		t.Errorf("%+v", got)
	}
	if got.CrudeAnyWaitAlarms != 2 || got.CrudeBlockedByMigAlarms != 1 || got.CrudeAnyWaitFound != 1 || got.CrudeBlockedByMigFound != 1 {
		t.Errorf("crude %+v", got)
	}
	if got.Confirmed != 2 || got.Findings != 2 || got.GaveUp != 4 {
		t.Errorf("%+v", got)
	}
	want := []Count{{"stall/catalog", 1, 2}, {"safe/forms", 1, 1}, {"safe/negatives", 1, 2}}
	if len(got.Groups) != len(want) {
		t.Fatalf("groups %+v", got.Groups)
	}
	for i := range want {
		if got.Groups[i] != want[i] {
			t.Errorf("group %d: %+v, want %+v", i, got.Groups[i], want[i])
		}
	}
	if len(got.Mechanisms) != 2 || got.Mechanisms[0] != (Count{"queue-behind-read", 1, 1}) || got.Mechanisms[1] != (Count{"held-lock", 0, 1}) {
		t.Errorf("mechanisms %+v", got.Mechanisms)
	}
}

func TestMarkdownShowsTheNumbers(t *testing.T) {
	r := &Report{Commit: "abc", Postgres: "16.16", Cases: []Case{{Path: "corpus/safe/forms/c.yaml", Expect: "safe", Verdict: "passed", Schedules: 7, AppWaited: 3}}}
	r.Totals = Totals{StallsFound: 9, Stalls: 10, FalseAlarms: 1, Safe: 17, SafeCouldAlarm: 5}
	cmp := Compare{Path: "corpus/stall/noisy/x.yaml"}
	cmp.Random.Hits, cmp.Random.Schedules, cmp.Random.P, cmp.Random.Lo, cmp.Random.Hi, cmp.Random.Expected = 3, 300, 0.01, 0.0034, 0.029, 100
	cmp.Bounded.Default, cmp.Bounded.Median, cmp.Bounded.Min, cmp.Bounded.Max = 12, 14.5, 3, 40
	cmp.Bounded.Orders = []int{3, 12, 17, 40}
	r.Baseline = []Compare{cmp}
	md := Markdown(r)
	for _, want := range []string{
		"| Stall workloads found, with the labelled finding and mechanism | 9 of 10 |",
		"| False alarms on safe controls | 1 of 17 |",
		"| Safe controls where an app statement waited for the migration (a false alarm was possible) | 5 of 17 |",
		"| corpus/stall/noisy/x.yaml | 3 of 300 | 0.010 (0.003 to 0.029) | 100.0 |",
		"| 12 | 14.5 (3 to 40) |",
		"| corpus/safe/forms/c.yaml | passed | 7 | 3 |",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("no %q in\n%s", want, md)
		}
	}
}

func TestLoadConfig(t *testing.T) {
	if c, err := LoadConfig("../../eval.yaml"); err != nil || c.K != 2 || c.Random.Schedules < 1 || len(c.Squawk.LockRules) == 0 {
		t.Errorf("eval.yaml: %+v, %v", c, err)
	}
	dir := t.TempDir()
	for name, text := range map[string]string{
		"version":    "version: 2\ncorpus: c\nk: 2\nbudget: 1\nrandom: {schedules: 1}\norders: {count: 1}\nresets: 1\n",
		"unknown":    "version: 1\ncorpus: c\nk: 2\nbudget: 1\nrandom: {schedules: 1}\norders: {count: 1}\nresets: 1\nseeds: 3\n",
		"budget":     "version: 1\ncorpus: c\nk: 2\nbudget: 0\nrandom: {schedules: 1}\norders: {count: 1}\nresets: 1\n",
		"schedule":   "version: 1\ncorpus: c\nk: 2\nbudget: 1\nrandom: {schedules: 0}\norders: {count: 1}\nresets: 1\n",
		"overbudget": "version: 1\ncorpus: c\nk: 2\nbudget: 10\nrandom: {schedules: 11}\norders: {count: 1}\nresets: 1\n",
	} {
		path := filepath.Join(dir, name+".yaml")
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadConfig(path); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// A hit needs the labelled kind and mechanism; another finding, or the
// same kind by another mechanism, or an event that is not a finding, is not
// one.
func TestHit(t *testing.T) {
	w := &workload.Workload{ExpectFinding: "held-lock", Mechanism: "held-across-group"}
	group := oracle.Event{Kind: oracle.HeldLock, Hold: workload.HoldGroup}
	own := oracle.Event{Kind: oracle.HeldLock, Hold: "long"}
	for _, c := range []struct {
		name   string
		events []oracle.Event
		want   bool
	}{
		{"the labelled finding", []oracle.Event{own, group}, true},
		{"the same kind by another mechanism", []oracle.Event{own}, false},
		{"another kind", []oracle.Event{{Kind: oracle.Deadlock, Cycle: []string{"a", "migration"}}}, false},
		{"not a finding", []oracle.Event{{Kind: oracle.BriefHeldLock, Hold: workload.HoldGroup}}, false},
		{"nothing", nil, false},
	} {
		if got := Hit(w, oracle.Report{Events: c.events}); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// A -- comment at the end of a statement must not hide the semicolon.
func TestMigrationSQLKeepsStatementsApartAfterAComment(t *testing.T) {
	w := &workload.Workload{Migration: workload.Migration{Statements: []workload.MigrationStmt{
		{SQL: "ALTER TABLE a ADD COLUMN x int -- nullable, so instant"},
		{SQL: "CREATE INDEX a_x ON a (x)"},
	}}}
	want := "ALTER TABLE a ADD COLUMN x int -- nullable, so instant\n;\nCREATE INDEX a_x ON a (x);\n"
	if got := MigrationSQL(w); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestGroupOf(t *testing.T) {
	abs, err := filepath.Abs("testdata/corpus")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ root, path, want string }{
		{"corpus", "corpus/stall/catalog/a.yaml", "stall/catalog"},
		{"corpus/", "corpus/safe/forms/c.yaml", "safe/forms"},
		{"testdata/corpus", "testdata/corpus/stall/add_column.yaml", "stall"},
		{abs, filepath.Join(abs, "stall", "add_column.yaml"), "stall"},
		{"testdata/corpus/stall", "testdata/corpus/stall/add_column.yaml", "stall"},
		{"testdata/corpus/stall/add_column.yaml", "testdata/corpus/stall/add_column.yaml", "stall"},
	} {
		if got := groupOf(c.root, c.path); got != c.want {
			t.Errorf("groupOf(%q, %q) = %q, want %q", c.root, c.path, got, c.want)
		}
	}
	if got := groupOf("single.yaml", "single.yaml"); got == "" || got == "." {
		t.Errorf("a single file in the current folder: %q", got)
	}
}

// k is read from the schedule that showed the expected finding, not from the
// first failing one, which may hold another finding.
func TestMatchK(t *testing.T) {
	first := &explore.Run{Preemptions: 0}
	match := &explore.Run{Preemptions: 2}
	if got := matchK(corpus.Result{Search: &explore.Result{First: first}, MatchRun: match}); got != 2 {
		t.Errorf("k %d, want 2", got)
	}
	if got := matchK(corpus.Result{Search: &explore.Result{First: first}}); got != -1 {
		t.Errorf("k %d with no match, want -1", got)
	}
}

// When no order hit, the median cell says so instead of showing 0.
func TestMarkdownWithNoBoundedHit(t *testing.T) {
	cmp := Compare{Path: "w.yaml"}
	cmp.Bounded.Orders, cmp.Bounded.Missed = []int{0, 0}, 2
	md := Markdown(&Report{Baseline: []Compare{cmp}})
	if !strings.Contains(md, "| none | none | 2 |") || strings.Contains(md, "0.0 (0 to 0)") {
		t.Errorf("baseline row:\n%s", md)
	}
}

// A configured lock rule that never fires anywhere is listed, so a
// misspelled one cannot quietly lower squawk's counts.
func TestNeverRaised(t *testing.T) {
	corpus := []SquawkRow{{Rules: []string{"require-lock-timeout", "prefer-robust-stmts"}}}
	traffic := []SquawkRow{{Rules: []string{"changing-column-type"}}}
	got := neverRaised([]string{"require-lock-timeout", "changing-column-type", "requir-lock-timeout"}, corpus, traffic)
	if len(got) != 1 || got[0] != "requir-lock-timeout" {
		t.Errorf("%v", got)
	}
	md := Markdown(&Report{Squawk: &Squawk{NeverRaised: got}})
	if !strings.Contains(md, "never raised on any of these migrations (a misspelled name would show here): requir-lock-timeout.") {
		t.Errorf("not shown:\n%s", md)
	}
}
