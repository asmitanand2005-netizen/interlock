package explain

import (
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asmitanand2005-netizen/interlock/internal/exec"
	"github.com/asmitanand2005-netizen/interlock/internal/oracle"
	"github.com/asmitanand2005-netizen/interlock/internal/workload"
)

var update = flag.Bool("update", false, "rewrite the golden files in testdata/golden")

// golden compares got with testdata/golden/<name>.txt, or rewrites the file
// when the test runs with -update.
func golden(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("testdata", "golden", name+".txt")
	if *update {
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run go test ./internal/explain -update to create it)", err)
	}
	if got != string(want) {
		t.Errorf("%s changed (run with -update to accept):\ngot:\n%s\nwant:\n%s", path, got, want)
	}
	if strings.Contains(got, "--") {
		t.Errorf("%s: output contains a double hyphen", name)
	}
}

// chainsPlan is a plan with one statement of each kind the tests need.
func chainsPlan(t *testing.T, lockTimeout string) *workload.Plan {
	t.Helper()
	settings := ""
	if lockTimeout != "" {
		settings = "  settings: {lock_timeout: " + lockTimeout + "}\n  retry: 2\n"
	}
	w, err := workload.Parse([]byte(`
version: 1
name: chains
setup: CREATE TABLE orders (id int); CREATE TABLE customers (id int)
migration:
` + settings + `  statements:
    - sql: |
        -- add the status column
        ALTER TABLE orders
          ADD COLUMN status text
      hold: brief
    - sql: CREATE INDEX orders_user_idx ON orders (id)
      hold: long
    - sql: CREATE INDEX CONCURRENTLY orders_c_idx ON orders (id)
    - sql: ALTER TABLE orders ALTER COLUMN id SET NOT NULL
      hold: long
    - sql: ALTER TABLE customers ADD COLUMN note text
      hold: brief
    - sql: ALTER TABLE orders ALTER COLUMN id SET DEFAULT 0, ALTER COLUMN a_rather_long_column_name SET NOT NULL
      hold: long
sessions:
  report:
    statements: [BEGIN, SELECT count(*) FROM orders, COMMIT]
  writer:
    statements: [INSERT INTO orders (id) VALUES (1)]
  a:
    statements: [BEGIN, "LOCK TABLE customers IN ACCESS EXCLUSIVE MODE", SELECT count(*) FROM orders, "LOCK TABLE orders IN SHARE MODE", COMMIT]
`))
	if err != nil {
		t.Fatal(err)
	}
	plan, err := workload.Compile(w)
	if err != nil {
		t.Fatal(err)
	}
	return plan
}

func party(session, step, rel, mode string, granted bool) *oracle.Party {
	return &oracle.Party{Session: session, Step: step, Relation: rel, Mode: mode, Granted: granted}
}

func TestEventGoldens(t *testing.T) {
	unbounded, bounded := chainsPlan(t, ""), chainsPlan(t, "2s")
	report := *party("report", "report.2", "orders", oracle.AccessShare, true)
	writer := party("writer", "writer.1", "orders", oracle.RowExclusive, false)
	cases := []struct {
		name string
		plan *workload.Plan
		e    oracle.Event
	}{
		{"queue_stall", unbounded, oracle.Event{
			Kind: oracle.QueueStall, Victim: writer, Hold: workload.HoldBrief, StepID: "writer.1",
			Blocker: party("migration", "migration.1", "orders", oracle.AccessExclusive, false),
			Holders: []oracle.Party{report},
		}},
		{"bounded_stall", bounded, oracle.Event{
			Kind: oracle.BoundedStall, Victim: writer, Hold: workload.HoldBrief, StepID: "writer.1",
			Blocker: party("migration", "migration.1", "orders", oracle.AccessExclusive, false),
			Holders: []oracle.Party{report},
		}},
		{"held_long_index", unbounded, oracle.Event{
			Kind: oracle.HeldLock, Victim: writer, Hold: workload.HoldLong, StepID: "writer.1",
			Blocker: party("migration", "migration.2", "orders", oracle.Share, true),
		}},
		{"held_long_not_null", unbounded, oracle.Event{
			Kind: oracle.HeldLock, Victim: writer, Hold: workload.HoldLong, StepID: "writer.1",
			Blocker: party("migration", "migration.4", "orders", oracle.AccessExclusive, true),
		}},
		{"held_group", unbounded, oracle.Event{
			Kind: oracle.HeldLock, Victim: writer, Hold: workload.HoldGroup, StepID: "writer.1",
			Blocker: party("migration", "migration.1", "orders", oracle.AccessExclusive, true),
		}},
		{"held_while_waiting", unbounded, oracle.Event{
			Kind: oracle.HeldLock, Victim: writer, Hold: workload.HoldBrief, StepID: "writer.1",
			Blocker: party("migration", "migration.1", "orders", oracle.AccessExclusive, true),
			Holders: []oracle.Party{*party("a", "a.2", "customers", oracle.AccessExclusive, true)},
		}},
		{"brief_held", bounded, oracle.Event{
			Kind: oracle.BriefHeldLock, Victim: writer, Hold: workload.HoldBrief, StepID: "writer.1", MigrationWaiting: true,
			Blocker: party("migration", "migration.1", "orders", oracle.AccessExclusive, true),
			Holders: []oracle.Party{*party("a", "a.2", "customers", oracle.AccessExclusive, true)},
		}},
		{"brief_held_bounded_running", bounded, oracle.Event{
			Kind: oracle.BriefHeldLock, Victim: writer, Hold: workload.HoldBrief, StepID: "writer.1",
			Blocker: party("migration", "migration.1", "orders", oracle.AccessExclusive, true),
		}},
		{"held_long_not_null_long_sql", unbounded, oracle.Event{
			Kind: oracle.HeldLock, Victim: writer, Hold: workload.HoldLong, StepID: "writer.1",
			Blocker: party("migration", "migration.6", "orders", oracle.AccessExclusive, true),
		}},
		{"app_blocked", unbounded, oracle.Event{
			Kind: oracle.AppBlocked, Victim: writer, Hold: workload.HoldBrief, StepID: "writer.1",
			Blocker: party("migration", "migration.1", "orders", oracle.AccessExclusive, false),
			Holders: []oracle.Party{*party("a", "a.4", "orders", oracle.Share, true)},
		}},
		{"brief_held_running", unbounded, oracle.Event{
			Kind: oracle.BriefHeldLock, Victim: writer, Hold: workload.HoldBrief, StepID: "writer.1",
			Blocker: party("migration", "migration.1", "orders", oracle.AccessExclusive, true),
		}},
		{"deadlock", unbounded, oracle.Event{
			Kind: oracle.Deadlock, Cycle: []string{"a", "migration"}, StepID: "a.3", Victims: []string{"a.3"},
			Waits: []oracle.Party{
				*party("a", "a.3", "orders", oracle.AccessShare, false),
				*party("migration", "migration.5", "customers", oracle.AccessExclusive, false),
			},
		}},
		{"deadlock_rows", unbounded, oracle.Event{
			Kind: oracle.Deadlock, Cycle: []string{"migration", "writer"}, StepID: "writer.1",
			Victims: []string{"migration.1", "writer.1"},
		}},
		{"deadlock_unseen", unbounded, oracle.Event{
			Kind: oracle.Deadlock, StepID: "migration.1", Victims: []string{"migration.1"},
		}},
		{"app_deadlock", unbounded, oracle.Event{
			Kind: oracle.AppDeadlock, Cycle: []string{"a", "report"}, StepID: "a.2", Victims: []string{"report.2"},
			Waits: []oracle.Party{
				*party("a", "a.2", "customers", oracle.AccessExclusive, false),
				*party("report", "report.2", "orders", oracle.AccessShare, false),
			},
		}},
		{"unclassified", unbounded, oracle.Event{
			Kind: oracle.Unclassified, StepID: "writer.1", Reason: "waits on a transactionid lock, not a relation lock",
			Victim: &oracle.Party{Session: "writer", Step: "writer.1"},
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) { golden(t, c.name, Event(c.plan, c.e)) })
	}
}

func TestReportGolden(t *testing.T) {
	plan := chainsPlan(t, "2s")
	rep := oracle.Report{
		Events: []oracle.Event{{
			Kind: oracle.BoundedStall, StepID: "writer.1", Hold: workload.HoldBrief,
			Victim:  party("writer", "writer.1", "orders", oracle.RowExclusive, false),
			Blocker: party("migration", "migration.1", "orders", oracle.AccessExclusive, false),
		}},
		Timeouts: []exec.Statement{
			{Step: "migration.1", Timeout: true, Retry: true},
			{Step: "migration.1", Timeout: true},
		},
		Incomplete: []string{"migration.1"},
		NotRun:     []string{"migration.2", "migration.3"},
	}
	golden(t, "report_incomplete", Text(plan, rep))
}

// A retry's cleanup step is not in the plan; its SQL is rebuilt.
func TestStepSQL(t *testing.T) {
	steps := chainsPlan(t, "").StepsByID()
	for id, want := range map[string]string{
		"migration.1":         "ALTER TABLE orders ADD COLUMN status text",
		"migration.3.cleanup": "DROP INDEX CONCURRENTLY IF EXISTS orders_c_idx",
		"migration.1.cleanup": "",
		"nope":                "",
	} {
		if got := stepSQL(steps, id); got != want {
			t.Errorf("stepSQL(%s) = %q, want %q", id, got, want)
		}
	}
	long := map[string]workload.Step{"x.1": {SQL: "SELECT " + strings.Repeat("a, ", 40) + "b"}}
	if got := stepSQL(long, "x.1"); len([]rune(got)) != 72 || !strings.HasSuffix(got, "...") {
		t.Errorf("long SQL = %q", got)
	}
}

func TestHeldFix(t *testing.T) {
	for sql, want := range map[string]string{
		"ALTER TABLE t ADD COLUMN ts timestamptz DEFAULT clock_timestamp()": "SET DEFAULT so new rows get it, then backfill",
		"ALTER TABLE t ADD COLUMN n int DEFAULT 0":                          "keep the migration's transaction short",
		"ALTER TABLE t ALTER COLUMN c TYPE bigint":                          "binary-coercible",
		"CREATE UNIQUE INDEX i ON t (c)":                                    "CREATE INDEX CONCURRENTLY",
		"ALTER TABLE t ADD CONSTRAINT c CHECK (x > 0)":                      "NOT VALID",
	} {
		if got := heldFix(sql); !strings.Contains(got, want) {
			t.Errorf("heldFix(%q) = %q, want it to mention %q", sql, got, want)
		}
	}
}
