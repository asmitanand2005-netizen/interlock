package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/asmitanand2005-netizen/interlock/internal/pg"
	"github.com/asmitanand2005-netizen/interlock/internal/workload"
)

func TestScale(t *testing.T) {
	for _, tc := range []struct {
		name, setup, want string
		l                 layout
		grown             int
	}{
		{"above", "INSERT INTO t SELECT g FROM generate_series(1, 100) g", "INSERT INTO t SELECT g FROM generate_series(1, 5000) g;\n", above, 1},
		{"below keeps the last key", "INSERT INTO t SELECT g FROM generate_series(1, 100) g", "INSERT INTO t SELECT g FROM generate_series(-4899, 100) g;\n", below, 1},
		{"each statement", "INSERT INTO t SELECT g FROM generate_series(1,10) g; INSERT INTO u SELECT g FROM GENERATE_SERIES( 1 , 20 ) g",
			"INSERT INTO t SELECT g FROM generate_series(1, 5000) g;\nINSERT INTO u SELECT g FROM generate_series(1, 5000) g;\n", above, 2},
		{"a product is left alone", "INSERT INTO t SELECT a FROM generate_series(1, 9) a, generate_series(1, 9) b",
			"INSERT INTO t SELECT a FROM generate_series(1, 9) a, generate_series(1, 9) b;\n", above, 0},
		{"a big table stays", "INSERT INTO t SELECT g FROM generate_series(1, 9000) g", "INSERT INTO t SELECT g FROM generate_series(1, 9000) g;\n", above, 0},
		{"no series", "INSERT INTO t VALUES (1)", "INSERT INTO t VALUES (1);\n", above, 0},
	} {
		if got, grown := scale(tc.setup, 5000, tc.l); got != tc.want || grown != tc.grown {
			t.Errorf("%s: got %q (%d grown), want %q (%d)", tc.name, got, grown, tc.want, tc.grown)
		}
	}
}

func TestInTransaction(t *testing.T) {
	got := inTransaction([]string{"SELECT 1", "BEGIN;", "SELECT 2", "SAVEPOINT s", "rollback to s", "commit;", "SELECT 3", "start transaction", "ROLLBACK", "SELECT 4"})
	want := []bool{false, false, true, true, true, true, false, false, true, false}
	if !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestMigrationUnits(t *testing.T) {
	m := workload.Migration{Statements: []workload.MigrationStmt{{SQL: "A"}, {SQL: "B"}, {SQL: "C -- note"}, {SQL: "D;"}}, Group: []int{2, 3}}
	if got, want := migrationUnits(m, deployStatements), [][]string{{"A"}, {"BEGIN", "B", "C -- note", "COMMIT"}, {"D;"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("statements: got %q, want %q", got, want)
	}
	if got, want := migrationUnits(m, deployString), [][]string{{"A\n;\nBEGIN\n;\nB\n;\nC -- note\n;\nCOMMIT\n;\nD\n;"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("string: got %q, want %q", got, want)
	}
	if got := migrationUnits(workload.Migration{}, deployString); len(got) != 0 {
		t.Errorf("no migration: got %q", got)
	}
}

// Every choice of place and pause is there once: with one session, each place
// with no pause and with a pause before each statement inside the
// transaction; with two, the orders too.
func TestDirected(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 1))
	tx, single := []string{"BEGIN", "SELECT 1", "COMMIT"}, []string{"SELECT 2"}
	brief, long := []time.Duration{0}, []time.Duration{0, time.Millisecond, time.Second}
	for _, tc := range []struct {
		name     string
		sessions [][]string
		starts   []time.Duration
		want     int
	}{
		{"one transaction", [][]string{tx}, brief, 2 * 3},
		{"one statement", [][]string{single}, brief, 2},
		{"a second long statement is a third place", [][]string{single}, long, 3},
		// 4 choices of place, of which the 2 that put both sessions in the
		// same one have two orders.
		{"two sessions", [][]string{tx, single}, brief, 6 * 3},
	} {
		got := directed(tc.sessions, tc.starts, time.Second, r)
		if len(got) != tc.want {
			t.Errorf("%s: %d timings, want %d", tc.name, len(got), tc.want)
		}
		for _, x := range got {
			for i, a := range x.apps {
				if a.start == x.migration {
					t.Errorf("%s: a session starts with the migration: %+v", tc.name, x)
				}
				for k, p := range a.pause {
					if p > 0 && !inTransaction(tc.sessions[i])[k] {
						t.Errorf("%s: a pause outside a transaction: %+v", tc.name, x)
					}
				}
			}
		}
	}
	// Only a session that came first can hold the migration up by thinking, so
	// a timing where a later one thinks is played last.
	late := false
	for _, x := range directed([][]string{tx, single}, brief, time.Second, r) {
		thinksLate := x.apps[0].start > x.migration && slices.Max(x.apps[0].pause) > 0
		if late && x.apps[0].start < x.migration && slices.Max(x.apps[0].pause) > 0 {
			t.Errorf("played after one that cannot show a queue: %+v", x)
		}
		late = late || thinksLate
	}
}

func TestLimits(t *testing.T) {
	for _, tc := range []struct{ timeout, want time.Duration }{
		{0, instant},
		{2 * time.Second, 2*time.Second + instant},
		{time.Hour, 5*time.Second + instant}, // no app waits an hour
	} {
		if got := limitsFor(tc.timeout, 5*time.Second); got.queue != tc.want || got.work != instant {
			t.Errorf("lock_timeout %s: got %+v, want queue %s", tc.timeout, got, tc.want)
		}
	}
}

func TestCaused(t *testing.T) {
	ms := func(n int) time.Duration { return time.Duration(n) * time.Millisecond }
	one := func(w wait) outcome { return outcome{waits: map[string]wait{"app.1": w}} }
	timeout2s := limitsFor(2*time.Second, 5*time.Second)
	none := limitsFor(0, 5*time.Second)
	for _, tc := range []struct {
		name          string
		with, without outcome
		l             limits
		want          []string
	}{
		{"an instant is nothing", one(wait{Work: ms(60), Queue: ms(30)}), outcome{}, none, nil},
		{"behind a running migration", one(wait{Work: ms(300)}), outcome{}, none, []string{stall}},
		{"a lock_timeout does not end that", one(wait{Work: ms(300)}), outcome{}, timeout2s, []string{stall}},
		{"behind a queued migration", one(wait{Queue: ms(300)}), outcome{}, none, []string{stall}},
		{"a lock_timeout ends that", one(wait{Queue: ms(1900)}), outcome{}, timeout2s, []string{bounded}},
		{"longer than the lock_timeout", one(wait{Queue: ms(2300)}), outcome{}, timeout2s, []string{stall}},
		{"the app's own wait", one(wait{Work: ms(600)}), one(wait{Other: ms(600)}), none, nil},
		{"partly the app's own", one(wait{Work: ms(900)}), one(wait{Other: ms(600)}), none, []string{stall}},
		// Behind the queued migration it waits for the table; without it, as
		// long for the row the holder has.
		{"it would wait anyway, for a row", one(wait{Queue: ms(600)}), one(wait{Row: ms(590)}), none, nil},
		{"it would wait anyway, but not as long", one(wait{Queue: ms(900)}), one(wait{Row: ms(300)}), none, []string{stall}},
		{"a table wait anyway, for a row now", one(wait{Row: ms(600)}), one(wait{Other: ms(600)}), none, nil},
		{"with the migration idle", one(wait{Other: ms(600)}), outcome{}, none, nil},
		{"a row lock", one(wait{Row: ms(300)}), outcome{}, none, []string{rowStall}},
		{"the app's own row lock", one(wait{Row: ms(300)}), one(wait{Row: ms(290)}), none, nil},
		{"a deadlock", outcome{deadlocks: []string{"migration"}}, outcome{}, none, []string{stall}},
		{"the app's own deadlock", outcome{deadlocks: []string{"app"}}, outcome{deadlocks: []string{"app"}}, none, nil},
		{"the worst first", outcome{waits: map[string]wait{"a.1": {Row: ms(900)}, "b.1": {Queue: ms(900)}, "c.1": {Work: ms(200)}}}, outcome{}, timeout2s,
			[]string{stall, rowStall, bounded}},
	} {
		var got []string
		for _, f := range caused(tc.with, tc.without, tc.l) {
			got = append(got, f.kind)
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestCompare(t *testing.T) {
	for _, tc := range []struct{ judged, interlock, want string }{
		{stall, "finding", agree}, {stall, "pass", missed}, {safe, "pass", agree}, {safe, "finding", falseAlarm},
		{rowStall, "pass", rowOnly}, {rowStall, "finding", falseAlarm}, {bounded, "pass", agree}, {bounded, "finding", policy},
		{stall, "", judgedOnly}, {unjudged, "pass", notCompared}, {safe, "exit 3 cut short", notCompared}, {stall, "exit 2", notCompared},
	} {
		if got := compare(tc.judged, tc.interlock); got != tc.want {
			t.Errorf("%s against %q: got %q, want %q", tc.judged, tc.interlock, got, tc.want)
		}
	}
}

// Every generated workload loads, is the same for the same seed, and the
// generator reaches each shape the judge is for.
func TestGenerate(t *testing.T) {
	a, err := writeRandom(t.TempDir(), 200, 7)
	if err != nil {
		t.Fatal(err)
	}
	b, err := writeRandom(t.TempDir(), 3, 7)
	if err != nil {
		t.Fatal(err)
	}
	for i := range b {
		x, _ := os.ReadFile(a[i])
		y, _ := os.ReadFile(b[i])
		if string(x) != string(y) || len(x) == 0 {
			t.Errorf("workload %d depends on how many are made", i+1)
		}
	}
	shapes := map[string]int{}
	for _, f := range a {
		w, err := workload.Load(f)
		if err != nil {
			t.Errorf("%s: %v", filepath.Base(f), err)
			continue
		}
		if len(w.Migration.Group) > 1 {
			shapes["group"]++
		}
		if len(w.Migration.Settings) > 0 {
			shapes["timeout"]++
		}
		for _, s := range w.Sessions {
			if slices.Contains(slowApp, s.Statements[0]) {
				shapes["slow statement without BEGIN"]++
			}
			for _, q := range s.Statements {
				if strings.Contains(q, "%") {
					t.Errorf("%s: a template was not filled in: %s", filepath.Base(f), q)
				}
			}
		}
	}
	for _, k := range []string{"group", "timeout", "slow statement without BEGIN"} {
		if shapes[k] < 10 {
			t.Errorf("only %d of 200 workloads have a %s", shapes[k], k)
		}
	}
}

func TestSQLState(t *testing.T) {
	if got := sqlState(errors.Join(errors.New("x"), &pgconn.PgError{Code: "55P03"})); got != lockNotAvailable {
		t.Errorf("got %q", got)
	}
	if got := sqlState(errors.New("x")); got != "" {
		t.Errorf("got %q", got)
	}
}

const small = `version: 1
name: small
setup: |
  CREATE TABLE t (id int PRIMARY KEY, v int);
  INSERT INTO t SELECT g, g FROM generate_series(1, 100) g;
migration:
  statements:
`

// The player on real connections, on small tables: a wait shows where it is
// and only with the migration, and nothing is left on the server. A pause
// makes the wait, so the result does not depend on the machine's speed.
func TestPlay(t *testing.T) {
	ctx := context.Background()
	srv, err := pg.Open(ctx, pg.DSN())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = srv.Close(ctx) }()
	w, err := workload.Parse([]byte(small + `    - sql: ALTER TABLE t ADD COLUMN x int
sessions:
  report:
    statements: [BEGIN, SELECT count(*) FROM t, COMMIT]
  writer:
    statements: ["INSERT INTO t VALUES (101, 1)"]
`))
	if err != nil {
		t.Fatal(err)
	}
	j := &judge{srv: srv, opts: options{rows: 100, plays: 1, copies: 1, deploy: deployStatements}}
	s, err := j.script(w)
	if err != nil {
		t.Fatal(err)
	}
	tpl, err := j.template(ctx, w.Setup)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := tpl.Drop(ctx); err != nil {
			t.Error(err)
		}
	}()
	p := &player{srv: srv, tpl: tpl, s: s}
	// The report thinks for a second with its lock held; the migration
	// queues behind it, and the writer behind the migration.
	tm := timing{migration: 200 * time.Millisecond, apps: []appTiming{
		{pause: []time.Duration{0, 0, time.Second}},
		{start: 400 * time.Millisecond, pause: []time.Duration{0}},
	}}
	with, err := p.play(ctx, tm, true, 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	without, err := p.play(ctx, tm, false, 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	if with.migErr != nil || len(with.appErrs) > 0 || len(with.starts) != 1 {
		t.Errorf("the play went wrong: %+v", with)
	}
	if got := with.waits["writer.1"]; got.Queue < 300*time.Millisecond || got.Row > 0 {
		t.Errorf("the writer's wait behind the queued migration: %+v", got)
	}
	if got := without.waits["writer.1"].table(); got > instant {
		t.Errorf("the writer waited %s without the migration", got)
	}
	if f := caused(with, without, limitsFor(0, time.Second)); len(f) != 1 || f[0].kind != stall || f[0].step != "writer.1" {
		t.Errorf("findings: %+v", f)
	}
}

// The whole judge on big tables, on the cases it is for. Takes minutes.
func TestJudgeKnownCases(t *testing.T) {
	if os.Getenv("INTERLOCK_LONG") == "" {
		t.Skip("set INTERLOCK_LONG=1: it fills tables with millions of rows")
	}
	const report, writer = "  report:\n    statements: [SELECT count(*) FROM t]\n", "  writer:\n    statements:\n      - INSERT INTO t VALUES (20000001, 1)\n"
	dir := t.TempDir()
	for _, tc := range []struct{ name, migration, sessions, want string }{
		{"slow_report_without_begin", "    - sql: ALTER TABLE t ADD COLUMN x int\n", report + writer, stall},
		{"instant", "    - sql: ALTER TABLE t ADD COLUMN x int\n", writer, safe},
		{"instant_in_a_transaction", "    - sql: ALTER TABLE t ADD COLUMN x int\n  group: [1]\n", writer, safe},
		{"index_build", "    - sql: CREATE INDEX i ON t (v)\n", writer, stall},
		{"index_build_beside_a_reader", "    - sql: CREATE INDEX i ON t (v)\n", "  reader:\n    statements: [SELECT v FROM t WHERE id = 5]\n", safe},
		{"row_locks", "    - sql: UPDATE t SET v = 0 WHERE id <= 2000000\n", "  writer:\n    statements: [UPDATE t SET v = 1 WHERE id = 5]\n", rowStall},
	} {
		f, log := filepath.Join(dir, tc.name+".yaml"), filepath.Join(dir, tc.name+".json")
		if err := os.WriteFile(f, []byte(small+tc.migration+"sessions:\n"+tc.sessions), 0o644); err != nil {
			t.Fatal(err)
		}
		if code := run(context.Background(), []string{"-plays", "12", "-o", log, f}, io.Discard, os.Stderr); code != 0 {
			t.Errorf("%s: exit %d", tc.name, code)
		}
		b, err := os.ReadFile(log)
		if err != nil {
			t.Fatal(err)
		}
		var r row
		if err := json.Unmarshal(b, &r); err != nil {
			t.Fatal(err)
		}
		if r.Judge != tc.want {
			t.Errorf("%s: got %s (%s), want %s", tc.name, r.Judge, r.Why, tc.want)
		}
	}
}

func TestRunRefusesBadArguments(t *testing.T) {
	for _, args := range [][]string{{}, {"-rows", "0", "x"}, {"-deploy", "email", "x"}, {"no/such/file.yaml"}, {"-nope"}} {
		if code := run(context.Background(), args, io.Discard, io.Discard); code != 2 {
			t.Errorf("%q: exit %d, want 2", args, code)
		}
	}
}
