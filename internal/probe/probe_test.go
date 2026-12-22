package probe

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/asmitanand2005-netizen/interlock/internal/pg"
	"github.com/asmitanand2005-netizen/interlock/internal/workload"
)

const (
	tables = `
CREATE TABLE customers (id bigserial PRIMARY KEY, name text);
CREATE TABLE orders (id bigserial PRIMARY KEY, user_id int, customer_id bigint, total numeric);
CREATE INDEX orders_customer ON orders (customer_id);
`
	rows = `
INSERT INTO customers (name) SELECT 'c' FROM generate_series(1, 50);
INSERT INTO orders (user_id, customer_id, total) SELECT g, 1 + g % 50, g FROM generate_series(1, 200) g;
ANALYZE;
`
)

// template builds a template database from setup, dropped after the test.
func template(t *testing.T, setup string) (context.Context, *pg.Server, *pg.Template) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	t.Cleanup(cancel)
	srv, err := pg.Open(ctx, pg.DSN())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close(context.Background()) })
	tpl, err := srv.NewTemplate(ctx, setup)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := tpl.Drop(context.Background()); err != nil {
			t.Error(err)
		}
	})
	return ctx, srv, tpl
}

func measure(t *testing.T, setup string, settings map[string]string, stmts ...workload.MigrationStmt) []Hold {
	t.Helper()
	ctx, srv, tpl := template(t, setup)
	holds, err := Measure(ctx, srv, tpl, &workload.Workload{Migration: workload.Migration{Settings: settings, Statements: stmts}})
	if err != nil {
		t.Fatal(err)
	}
	if len(holds) != len(stmts) {
		t.Fatalf("%d holds for %d statements", len(holds), len(stmts))
	}
	return holds
}

func sql(stmts ...string) []workload.MigrationStmt {
	var out []workload.MigrationStmt
	for _, s := range stmts {
		out = append(out, workload.MigrationStmt{SQL: s})
	}
	return out
}

// The hold must not depend on how much data the fixture has, so every case
// runs on empty tables and on small ones.
func TestMeasure(t *testing.T) {
	const brief, long = workload.HoldBrief, workload.HoldLong
	cases := []struct {
		name, sql, want, why string
	}{
		{name: "nullable column", sql: "ALTER TABLE orders ADD COLUMN x text", want: brief, why: "no scan and no rewrite"},
		{name: "constant default", sql: "ALTER TABLE orders ADD COLUMN x int DEFAULT 5", want: brief},
		{name: "volatile default", sql: "ALTER TABLE orders ADD COLUMN x timestamptz DEFAULT clock_timestamp()", want: long, why: "rewrote orders"},
		{name: "type change", sql: "ALTER TABLE orders ALTER COLUMN total TYPE bigint", want: long, why: "rewrote orders"},
		{name: "type change that keeps the bytes", sql: "ALTER TABLE customers ALTER COLUMN name TYPE varchar", want: brief},
		{name: "rename", sql: "ALTER TABLE orders RENAME COLUMN total TO amount", want: brief},
		{name: "set not null", sql: "ALTER TABLE orders ALTER COLUMN user_id SET NOT NULL", want: long, why: "scanned orders"},
		{name: "check", sql: "ALTER TABLE orders ADD CONSTRAINT c CHECK (total >= 0)", want: long, why: "scanned orders"},
		{name: "check not valid", sql: "ALTER TABLE orders ADD CONSTRAINT c CHECK (total >= 0) NOT VALID", want: brief},
		{name: "foreign key", sql: "ALTER TABLE orders ADD FOREIGN KEY (customer_id) REFERENCES customers (id)", want: long, why: "scanned"},
		{name: "foreign key not valid", sql: "ALTER TABLE orders ADD FOREIGN KEY (customer_id) REFERENCES customers (id) NOT VALID", want: brief},
		{name: "create index", sql: "CREATE INDEX i ON orders (user_id)", want: long, why: "scanned orders"},
		{name: "create index concurrently", sql: "CREATE INDEX CONCURRENTLY i ON orders (user_id)", want: brief, why: "outside a transaction"},
		{name: "drop index", sql: "DROP INDEX orders_customer", want: brief},
		{name: "cluster", sql: "CLUSTER orders USING orders_customer", want: long, why: "rewrote orders"},
		{name: "truncate", sql: "TRUNCATE orders", want: brief, why: "without reading it"},
		{name: "lock table", sql: "LOCK TABLE orders", want: brief},
		{name: "whole-table update", sql: "UPDATE orders SET user_id = 1", want: long, why: "scanned orders"},
		{name: "update by primary key", sql: "UPDATE orders SET user_id = 1 WHERE id BETWEEN 1 AND 10", want: brief},
		{name: "update with no index to use", sql: "UPDATE orders SET user_id = 1 WHERE total = 1", want: long},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := measure(t, tables+rows, nil, sql(c.sql)...)[0]
			if h.Measured != c.want || !strings.Contains(h.Why, c.why) {
				t.Errorf("with rows: %s (%s), want %s (%s)", h.Measured, h.Why, c.want, c.why)
			}
			if h := measure(t, tables, nil, sql(c.sql)...)[0]; h.Measured != c.want {
				t.Errorf("on empty tables: %s (%s), want %s", h.Measured, h.Why, c.want)
			}
		})
	}
}

// A table whose rows are all dead is rewritten into an empty file without a
// row being read, which must not pass for a TRUNCATE.
func TestRewriteOfDeadRows(t *testing.T) {
	h := measure(t, tables+rows+"DELETE FROM orders;", nil, sql("ALTER TABLE orders ALTER COLUMN total TYPE bigint")...)[0]
	if h.Measured != workload.HoldLong {
		t.Errorf("%s (%s), want long", h.Measured, h.Why)
	}
}

// Moving an index to another tablespace copies its file and reads no table.
// (Judged from made-up counters: a tablespace belongs to the whole server.)
func TestIndexCopyIsARewrite(t *testing.T) {
	before := map[uint32]relation{1: {name: "orders", filenode: 10}, 2: {name: "orders_pkey", filenode: 11}}
	after := map[uint32]relation{1: {name: "orders", filenode: 10}, 2: {name: "orders_pkey", filenode: 12}}
	if hold, why, _ := judge("ALTER INDEX orders_pkey SET TABLESPACE fast", before, after, true); hold != workload.HoldLong {
		t.Errorf("%s (%s), want long", hold, why)
	}
}

// Each statement sees the ones before it: SET NOT NULL skips its scan only
// because the CHECK was validated first, and VALIDATE is the one that scans.
func TestMeasureInOrder(t *testing.T) {
	holds := measure(t, tables+rows, map[string]string{"lock_timeout": "2s"}, sql(
		"ALTER TABLE orders ADD CONSTRAINT nn CHECK (user_id IS NOT NULL) NOT VALID",
		"ALTER TABLE orders VALIDATE CONSTRAINT nn",
		"ALTER TABLE orders ALTER COLUMN user_id SET NOT NULL",
	)...)
	want := []string{workload.HoldBrief, workload.HoldLong, workload.HoldBrief}
	for i, h := range holds {
		if h.Measured != want[i] {
			t.Errorf("statement %d: %s (%s), want %s", i+1, h.Measured, h.Why, want[i])
		}
	}
	if holds[2].Guess != workload.HoldLong {
		t.Errorf("the guess for SET NOT NULL is %s; this test should show the measurement overruling it", holds[2].Guess)
	}
}

// A foreign key is checked with a join, and the planner may read both
// tables through their indexes. That still reads every row.
func TestForeignKeyCheckedThroughIndexes(t *testing.T) {
	h := measure(t, tables+rows, map[string]string{"enable_seqscan": "off"},
		sql("ALTER TABLE orders ADD FOREIGN KEY (customer_id) REFERENCES customers (id)")...)[0]
	if h.Measured != workload.HoldLong {
		t.Errorf("%s (%s), want long", h.Measured, h.Why)
	}
}

// A statement that fails cannot be probed, and neither can those after it.
// They run with the stated hold; with none stated the workload is refused,
// never run on the guess, whichever way the guess goes.
func TestNotProbed(t *testing.T) {
	stmts := []workload.MigrationStmt{
		{SQL: "ALTER TABLE orders ADD COLUMN x int"},
		{SQL: "ALTER TABLE missing ADD COLUMN x int", Hold: workload.HoldLong},
		{SQL: "CREATE INDEX i ON orders (x)"},
	}
	holds := measure(t, tables, nil, stmts...)
	if holds[0].Measured != workload.HoldBrief {
		t.Errorf("statement 1: %+v", holds[0])
	}
	for i, want := range []string{workload.HoldLong, ""} {
		h := holds[i+1]
		if h.Measured != "" || h.Used() != want || !strings.HasPrefix(h.Why, "not probed: ") || h.Disagrees() {
			t.Errorf("statement %d: %+v, want unprobed and used %q", h.Statement, h, want)
		}
	}
	w := &workload.Workload{Migration: workload.Migration{Statements: stmts}}
	if err := Unknown(w, holds); err == nil || !strings.Contains(err.Error(), "migration statement 3 ") {
		t.Errorf("Unknown = %v, want statement 3 named", err)
	}
	w.Migration.Group = []int{2, 3}
	if err := Unknown(w, holds); err != nil {
		t.Errorf("Unknown = %v; a statement in the group needs no hold", err)
	}
	if err := Unknown(w, holds[:2]); err != nil {
		t.Errorf("Unknown = %v with every hold known", err)
	}
}

// Two statements fail only because of how they are probed: a CALL that
// commits inside itself, and one that needs an ON COMMIT DROP table of its
// group. The statements after them are measured all the same, on what the
// earlier ones left.
func TestUnprobedStatementsDoNotStopTheRest(t *testing.T) {
	const setup = tables + rows + `
CREATE TABLE refs (id bigint);
CREATE FUNCTION new_ref() RETURNS text LANGUAGE plpgsql AS $$ BEGIN RETURN random()::text; END $$;
CREATE PROCEDURE fill() LANGUAGE plpgsql AS $$
BEGIN
  ALTER TABLE orders ADD COLUMN filled int;
  COMMIT;
  UPDATE orders SET filled = 1;
END $$;`
	const rewrite = "ALTER TABLE orders ADD COLUMN ref text DEFAULT new_ref()"
	// Reads customers, then alters a column only the statements before it
	// add: the paused read must replay those too.
	const pausedAfter = "DO $$ BEGIN PERFORM count(*) FROM customers; ALTER TABLE orders ALTER COLUMN %s SET DEFAULT 1; END $$"
	for _, c := range []struct {
		name  string
		group []int
		stmts []string
		want  []string // measured
	}{
		{"a CALL that commits inside itself", nil,
			[]string{"CALL fill()", strings.Replace(pausedAfter, "%s", "filled", 1), rewrite},
			[]string{"", workload.HoldBrief, workload.HoldLong}},
		{"a group that only runs as one", []int{2, 3},
			[]string{"ALTER TABLE orders ADD COLUMN a int", "CREATE TEMP TABLE s ON COMMIT DROP AS SELECT id FROM refs", "INSERT INTO refs SELECT id FROM s",
				strings.Replace(pausedAfter, "%s", "a", 1), rewrite},
			[]string{workload.HoldBrief, "", "", workload.HoldBrief, workload.HoldLong}},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx, srv, tpl := template(t, setup)
			w := &workload.Workload{Migration: workload.Migration{Statements: sql(c.stmts...), Group: c.group}}
			holds, err := Measure(ctx, srv, tpl, w)
			if err != nil {
				t.Fatal(err)
			}
			for i, h := range holds {
				if c.want[i] == "" && slices.Contains(c.group, h.Statement) && h.Measured != "" {
					continue // measured before the group turned out to need running as one
				}
				if h.Measured != c.want[i] {
					t.Errorf("statement %d: %q (%s), want %q", h.Statement, h.Measured, h.Why, c.want[i])
				}
			}
		})
	}
}

// A group that fails as one as well is a broken migration: nothing after it
// is measured.
func TestBrokenGroupStopsTheMeasuring(t *testing.T) {
	ctx, srv, tpl := template(t, tables)
	w := &workload.Workload{Migration: workload.Migration{Group: []int{1, 2},
		Statements: sql("ALTER TABLE orders ADD COLUMN x int", "ALTER TABLE missing ADD COLUMN x int", "CREATE INDEX i ON orders (x)")}}
	holds, err := Measure(ctx, srv, tpl, w)
	if err != nil {
		t.Fatal(err)
	}
	if holds[2].Measured != "" || Unknown(w, holds) == nil {
		t.Errorf("statement 3: %+v, want it unmeasured and refused", holds[2])
	}
}

func TestApplyUsesTheMeasurement(t *testing.T) {
	w := &workload.Workload{Migration: workload.Migration{Statements: []workload.MigrationStmt{
		{SQL: "CREATE INDEX i ON orders (user_id)", Hold: workload.HoldBrief},
	}}}
	h := Hold{Statement: 1, Stated: workload.HoldBrief, Guess: workload.HoldLong, Measured: workload.HoldLong}
	if !h.Disagrees() {
		t.Error("a stated hold the measurement contradicts must be reported")
	}
	if got := Apply(w, []Hold{h}).Migration.Statements[0].Hold; got != workload.HoldLong {
		t.Errorf("hold used: %s, want the measured long", got)
	}
	if w.Migration.Statements[0].Hold != workload.HoldBrief {
		t.Error("Apply changed the workload it was given")
	}
}

// Work the counters used to miss or misjudge: index reads under a table
// lock taken inside a function, a scan of the session's own temp table, a
// scan by a TRUNCATE trigger, and ANALYZE's sampling. Each holds a lock the
// app may need while it works, so each is a long hold.
func TestHiddenWork(t *testing.T) {
	const fn = `
CREATE FUNCTION migrate_locked() RETURNS void LANGUAGE plpgsql AS $$
BEGIN
  LOCK TABLE customers IN ACCESS EXCLUSIVE MODE;
  PERFORM sum(total) FROM orders WHERE id BETWEEN 1 AND 100;
END $$;
CREATE FUNCTION indexed_read() RETURNS numeric LANGUAGE sql AS $$ SELECT sum(total) FROM orders WHERE id BETWEEN 1 AND 100 $$;
CREATE FUNCTION audit() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN PERFORM count(*) FROM customers; RETURN NULL; END $$;
CREATE TRIGGER audit BEFORE TRUNCATE ON orders FOR EACH STATEMENT EXECUTE FUNCTION audit();
`
	const brief, long = workload.HoldBrief, workload.HoldLong
	for _, c := range []struct {
		name  string
		stmts []string
		want  string
		why   string
	}{
		{"indexed read under a function's table lock", []string{"SELECT migrate_locked()"}, long, "scanned orders"},
		{"indexed read with no strong lock", []string{"SELECT indexed_read()"}, brief, ""},
		{"scan of a temp table under a lock", []string{
			"CREATE TEMP TABLE staging AS SELECT g FROM generate_series(1, 100) g",
			"DO $$ BEGIN LOCK TABLE orders IN ACCESS EXCLUSIVE MODE; PERFORM sum(g) FROM staging; END $$"}, long, "scanned staging"},
		{"truncate whose trigger scans", []string{"TRUNCATE orders"}, long, "scanned customers"},
		{"analyze", []string{"ANALYZE orders"}, long, "samples the table"},
	} {
		t.Run(c.name, func(t *testing.T) {
			holds := measure(t, tables+rows+fn, nil, sql(c.stmts...)...)
			h := holds[len(holds)-1]
			if h.Measured != c.want || !strings.Contains(h.Why, c.why) {
				t.Errorf("%s (%s), want %s (%s)", h.Measured, h.Why, c.want, c.why)
			}
		})
	}
}

// A statement that reads one table and only then takes a strong lock on
// another holds that lock briefly; one that locks first and then reads
// holds it throughout. The probe pauses the read to tell them apart.
func TestLockBeforeOrAfterTheRead(t *testing.T) {
	const brief, long = workload.HoldBrief, workload.HoldLong
	for _, c := range []struct {
		name, sql, want, why string
	}{
		{"read, then lock", "DO $$ BEGIN PERFORM sum(total) FROM orders; ALTER TABLE customers ADD COLUMN note text; END $$", brief, "before it locks customers"},
		{"lock, then read", "DO $$ BEGIN LOCK TABLE customers IN ACCESS EXCLUSIVE MODE; PERFORM sum(total) FROM orders; END $$", long, "scanned orders"},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := measure(t, tables+rows, nil, sql(c.sql)...)[0]
			if h.Measured != c.want || !strings.Contains(h.Why, c.why) {
				t.Errorf("%s (%s), want %s (%s)", h.Measured, h.Why, c.want, c.why)
			}
		})
	}
}

// A hold that depends on the app's schema change is measured after it too:
// with the CHECK that proves the column not null dropped by an app session,
// SET NOT NULL has to scan.
func TestHoldAfterAnAppSchemaChange(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	srv, err := pg.Open(ctx, pg.DSN())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = srv.Close(context.Background()) }()
	tpl, err := srv.NewTemplate(ctx, tables+rows+"ALTER TABLE orders ADD CONSTRAINT present CHECK (user_id IS NOT NULL);")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tpl.Drop(context.Background()) }()
	w := &workload.Workload{
		Migration: workload.Migration{Statements: sql("ALTER TABLE orders ALTER COLUMN user_id SET NOT NULL")},
		Sessions:  map[string]workload.Session{"maintenance": {Statements: []string{"ALTER TABLE orders DROP CONSTRAINT present", "SELECT count(*) FROM orders"}}},
	}
	holds, err := Measure(ctx, srv, tpl, w)
	if err != nil {
		t.Fatal(err)
	}
	if h := holds[0]; h.Measured != workload.HoldLong || !strings.Contains(h.Why, "after an app session's schema change") {
		t.Errorf("%s (%s), want long after the app's change", h.Measured, h.Why)
	}
	w.Sessions = map[string]workload.Session{"reader": {Statements: []string{"SELECT count(*) FROM orders"}}}
	if holds, err = Measure(ctx, srv, tpl, w); err != nil || holds[0].Measured != workload.HoldBrief {
		t.Errorf("with no app schema change: %+v, %v", holds, err)
	}
}
