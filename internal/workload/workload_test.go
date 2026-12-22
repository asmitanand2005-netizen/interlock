package workload

import (
	"reflect"
	"strings"
	"testing"
)

const example = `
version: 1
name: add-column-behind-open-read
pattern: add-column-access-exclusive
setup: |
  CREATE TABLE orders (id bigserial PRIMARY KEY, user_id int NOT NULL, total numeric);
migration:
  settings: {lock_timeout: 2s, search_path: public}
  retry: 3
  statements:
    - sql: ALTER TABLE orders ADD COLUMN status text
      hold: brief
sessions:
  report:
    statements:
      - BEGIN
      - SELECT count(*) FROM orders
      - COMMIT
  writer:
    statements:
      - INSERT INTO orders (user_id, total) VALUES (1, 10)
expect: stall
expect_finding: queue-stall
`

func TestParseExample(t *testing.T) {
	w, err := Parse([]byte(example))
	if err != nil {
		t.Fatal(err)
	}
	if w.Name != "add-column-behind-open-read" || w.Migration.Retry != 3 {
		t.Fatalf("unexpected workload: %+v", w)
	}
	if got := w.SessionNames(); !reflect.DeepEqual(got, []string{"report", "writer"}) {
		t.Fatalf("SessionNames = %v", got)
	}
}

func TestCompileExample(t *testing.T) {
	w, err := Parse([]byte(example))
	if err != nil {
		t.Fatal(err)
	}
	p, err := Compile(w)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, s := range p.Sessions {
		for _, st := range s.Steps {
			ids = append(ids, st.ID)
		}
	}
	want := []string{"migration.1", "report.1", "report.2", "report.3", "writer.1"}
	if !reflect.DeepEqual(ids, want) {
		t.Fatalf("step IDs = %v, want %v", ids, want)
	}
	if p.LockTimeout != "2s" {
		t.Fatalf("LockTimeout = %q", p.LockTimeout)
	}
	if _, ok := p.Settings["lock_timeout"]; ok {
		t.Fatal("lock_timeout must not be applied as a real setting")
	}
	if p.Settings["search_path"] != "public" {
		t.Fatalf("Settings = %v", p.Settings)
	}
}

func TestCompileLongAndGroup(t *testing.T) {
	w := &Workload{Version: Version,
		Name: "x",
		Migration: Migration{
			Statements: []MigrationStmt{
				{SQL: "CREATE INDEX i ON t (a)", Hold: HoldLong},
				{SQL: "ALTER TABLE t ADD COLUMN b int", Hold: HoldBrief},
				{SQL: "ALTER TABLE t ADD COLUMN c int", Hold: HoldLong},
				{SQL: "CREATE INDEX CONCURRENTLY j ON t (a)"},
			},
			Group: []int{2, 3},
		},
		Sessions: map[string]Session{"app": {Statements: []string{"SELECT 1"}}},
	}
	p, err := Compile(w)
	if err != nil {
		t.Fatal(err)
	}
	type idUnit struct {
		ID   string
		Kind StepKind
		Unit int
	}
	var got []idUnit
	for _, st := range p.Sessions[0].Steps {
		got = append(got, idUnit{st.ID, st.Kind, st.Unit})
	}
	want := []idUnit{
		{"migration.1.begin", KindBegin, 1},
		{"migration.1", KindDDL, 1},
		{"migration.1.commit", KindCommit, 1},
		{"migration.group.begin", KindBegin, 2},
		{"migration.2", KindDDL, 2},
		{"migration.3", KindDDL, 2},
		{"migration.group.commit", KindCommit, 2},
		{"migration.4", KindSingle, 3},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("steps =\n%v\nwant\n%v", got, want)
	}
}

func TestValidateErrors(t *testing.T) {
	base := func() *Workload {
		return &Workload{Version: Version,
			Name:      "x",
			Migration: Migration{Statements: []MigrationStmt{{SQL: "ALTER TABLE t ADD COLUMN b int"}}},
			Sessions:  map[string]Session{"app": {Statements: []string{"BEGIN", "SELECT 1", "COMMIT"}}},
		}
	}
	cases := []struct {
		name  string
		edit  func(w *Workload)
		error string
	}{
		{"no name", func(w *Workload) { w.Name = " " }, "name is required"},
		{"no sessions", func(w *Workload) { w.Sessions = nil }, "at least one app session"},
		{"too many sessions", func(w *Workload) {
			for _, n := range []string{"b", "c", "d"} {
				w.Sessions[n] = Session{Statements: []string{"SELECT 1"}}
			}
		}, "the limit is 3"},
		{"reserved name", func(w *Workload) { w.Sessions["migration"] = Session{Statements: []string{"SELECT 1"}} }, "reserved"},
		{"bad name", func(w *Workload) { w.Sessions["Bad-Name"] = Session{Statements: []string{"SELECT 1"}} }, "lower-case"},
		{"open transaction", func(w *Workload) { w.Sessions["app"] = Session{Statements: []string{"BEGIN", "SELECT 1"}} }, "open transaction"},
		{"nested begin", func(w *Workload) {
			w.Sessions["app"] = Session{Statements: []string{"BEGIN", "BEGIN", "COMMIT"}}
		}, "inside an open transaction"},
		{"commit without begin", func(w *Workload) { w.Sessions["app"] = Session{Statements: []string{"COMMIT"}} }, "without BEGIN"},
		{"empty statement", func(w *Workload) { w.Sessions["app"] = Session{Statements: []string{" "}} }, "is empty"},
		{"bad hold", func(w *Workload) { w.Migration.Statements[0].Hold = "forever" }, "hold \"forever\""},
		{"concurrently long", func(w *Workload) {
			w.Migration.Statements[0] = MigrationStmt{SQL: "CREATE INDEX CONCURRENTLY i ON t (a)", Hold: HoldLong}
		}, "only outside a transaction block"},
		{"begin in migration", func(w *Workload) { w.Migration.Statements[0].SQL = "BEGIN" }, "writes BEGIN and COMMIT itself"},
		{"group out of range", func(w *Workload) { w.Migration.Group = []int{1, 2} }, "does not exist"},
		{"group not consecutive", func(w *Workload) {
			w.Migration.Statements = append(w.Migration.Statements, MigrationStmt{SQL: "SELECT 1"}, MigrationStmt{SQL: "SELECT 2"})
			w.Migration.Group = []int{1, 3}
		}, "consecutive"},
		{"group concurrently", func(w *Workload) {
			w.Migration.Statements = append(w.Migration.Statements, MigrationStmt{SQL: "DROP INDEX CONCURRENTLY i"})
			w.Migration.Group = []int{1, 2}
		}, "cannot be in a group"},
		{"two statements in one", func(w *Workload) {
			w.Sessions["app"] = Session{Statements: []string{"BEGIN", "SELECT 1; COMMIT"}}
		}, "holds 2 statements"},
		{"commit after a comment line", func(w *Workload) {
			w.Sessions["app"] = Session{Statements: []string{"BEGIN", "SELECT 1", "-- end\nSELECT 2"}}
		}, "open transaction"},
		{"commit smuggled into migration", func(w *Workload) { w.Migration.Statements[0].SQL = "ALTER TABLE t ADD COLUMN b int; COMMIT" }, "holds 2 statements"},
		{"only a comment", func(w *Workload) { w.Sessions["app"] = Session{Statements: []string{"-- nothing"}} }, "is empty"},
		{"engine deadlock_timeout", func(w *Workload) { w.Migration.Settings = map[string]string{"deadlock_timeout": "1s"} }, "set by the engine"},
		{"zero lock_timeout", func(w *Workload) { w.Migration.Settings = map[string]string{"lock_timeout": "0"} }, "positive duration"},
		{"garbage lock_timeout", func(w *Workload) { w.Migration.Settings = map[string]string{"lock_timeout": "2 sec"} }, "positive duration"},
		{"sub-millisecond lock_timeout", func(w *Workload) { w.Migration.Settings = map[string]string{"lock_timeout": "500us"} }, "positive duration"},
		{"negative retry", func(w *Workload) { w.Migration.Retry = -1 }, "retry"},
		{"bad setting", func(w *Workload) { w.Migration.Settings = map[string]string{"x; DROP": "1"} }, "not a valid name"},
		{"statement_timeout", func(w *Workload) { w.Migration.Settings = map[string]string{"statement_timeout": "5s"} }, "statement_timeout is a real timer"},
		{"zero statement_timeout", func(w *Workload) { w.Migration.Settings = map[string]string{"statement_timeout": "0"} }, "only lock_timeout is supported"},
		{"idle in transaction timeout", func(w *Workload) {
			w.Migration.Settings = map[string]string{"idle_in_transaction_session_timeout": "1s"}
		}, "idle_in_transaction_session_timeout is a real timer"},
		{"idle session timeout", func(w *Workload) { w.Migration.Settings = map[string]string{"idle_session_timeout": "1s"} }, "real timer"},
		{"transaction timeout", func(w *Workload) { w.Migration.Settings = map[string]string{"transaction_timeout": "1s"} }, "real timer"},
		{"custom timeout", func(w *Workload) { w.Migration.Settings = map[string]string{"app.retry_timeout": "1s"} }, "real timer"},
		{"rollback to savepoint left open", func(w *Workload) {
			w.Sessions["app"] = Session{Statements: []string{"BEGIN", "SAVEPOINT s", "ROLLBACK TO s"}}
		}, "open transaction"},
		{"savepoint outside a transaction", func(w *Workload) { w.Sessions["app"] = Session{Statements: []string{"SAVEPOINT s"}} }, "need an open transaction"},
		{"release outside a transaction", func(w *Workload) { w.Sessions["app"] = Session{Statements: []string{"RELEASE s"}} }, "need an open transaction"},
		{"commit and chain left open", func(w *Workload) {
			w.Sessions["app"] = Session{Statements: []string{"BEGIN", "SELECT 1", "COMMIT AND CHAIN"}}
		}, "open transaction"},
		{"rollback to in migration", func(w *Workload) { w.Migration.Statements[0].SQL = "ROLLBACK TO SAVEPOINT s" }, "writes BEGIN and COMMIT itself"},
		{"savepoint in migration", func(w *Workload) { w.Migration.Statements[0].SQL = "SAVEPOINT s" }, "writes BEGIN and COMMIT itself"},
		{"drop index concurrently long", func(w *Workload) {
			w.Migration.Statements[0] = MigrationStmt{SQL: "DROP INDEX CONCURRENTLY i", Hold: HoldLong}
		}, "only outside a transaction block"},
		{"reindex concurrently long", func(w *Workload) {
			w.Migration.Statements[0] = MigrationStmt{SQL: "REINDEX (VERBOSE) TABLE CONCURRENTLY t", Hold: HoldLong}
		}, "only outside a transaction block"},
		{"detach concurrently long", func(w *Workload) {
			w.Migration.Statements[0] = MigrationStmt{SQL: "ALTER TABLE t DETACH PARTITION t1 CONCURRENTLY", Hold: HoldLong}
		}, "only outside a transaction block"},
		{"bad expect", func(w *Workload) { w.Expect = "maybe" }, "expect"},
		{"set lock_timeout in migration", func(w *Workload) { w.Migration.Statements[0].SQL = "SET lock_timeout = '2s'" }, "migration.settings"},
		{"set local in migration", func(w *Workload) { w.Migration.Statements[0].SQL = "SET LOCAL statement_timeout TO 0" }, "statement_timeout is a real timer"},
		{"reset all in migration", func(w *Workload) { w.Migration.Statements[0].SQL = "RESET ALL" }, "all is a real timer"},
		{"set_config in migration", func(w *Workload) {
			w.Migration.Statements[0].SQL = "SELECT set_config('lock_timeout', '1s', false)"
		}, "lock_timeout is a real timer"},
		{"set timer in app", func(w *Workload) {
			w.Sessions["app"] = Session{Statements: []string{"BEGIN", "SET LOCAL idle_in_transaction_session_timeout = 100", "COMMIT"}}
		}, "app sessions run without timers"},
		{"discard all in app", func(w *Workload) { w.Sessions["app"] = Session{Statements: []string{"DISCARD ALL"}} }, "all is a real timer"},
		{"escape string in app", func(w *Workload) {
			w.Sessions["app"] = Session{Statements: []string{"BEGIN", `SELECT E'\''; COMMIT; SELECT '\'`, "COMMIT"}}
		}, "escape strings"},
		{"commit prepared in app", func(w *Workload) {
			w.Sessions["app"] = Session{Statements: []string{"BEGIN", "SELECT 1", "COMMIT PREPARED 'x'"}}
		}, "two-phase commit"},
		{"prepare transaction in app", func(w *Workload) {
			w.Sessions["app"] = Session{Statements: []string{"BEGIN", "SELECT 1", "PREPARE TRANSACTION 'x'", "COMMIT"}}
		}, "two-phase commit"},
		{"escape string in assert", func(w *Workload) { w.Assert = []string{`SELECT E'a' = 'a'`} }, "escape strings"},
		{"quoted timer name in app", func(w *Workload) {
			w.Sessions["app"] = Session{Statements: []string{`SET "statement_timeout" = '1ms'`}}
		}, "statement_timeout is a real timer"},
		{"quoted mixed-case timer name in app", func(w *Workload) {
			w.Sessions["app"] = Session{Statements: []string{"BEGIN", `SET LOCAL "Lock_Timeout" TO 5`, "COMMIT"}}
		}, "lock_timeout is a real timer"},
		{"quoted reset in migration", func(w *Workload) { w.Migration.Statements[0].SQL = `RESET "statement_timeout"` }, "statement_timeout is a real timer"},
		{"quoted timer name with no space", func(w *Workload) {
			w.Sessions["app"] = Session{Statements: []string{"BEGIN", `SET LOCAL"statement_timeout" = '20ms'`, "COMMIT"}}
		}, "statement_timeout is a real timer"},
		{"U& timer name", func(w *Workload) {
			w.Sessions["app"] = Session{Statements: []string{`SET U&"statement\005ftimeout" = 12`}}
		}, "not named in plain text"},
		{"set_config with a digit in the dollar tag", func(w *Workload) {
			w.Sessions["app"] = Session{Statements: []string{"SELECT set_config($t1$statement_timeout$t1$, '1', false)"}}
		}, "statement_timeout is a real timer"},
		{"set_config with a computed name", func(w *Workload) {
			w.Sessions["app"] = Session{Statements: []string{"SELECT set_config('statement' || '_timeout', '1', false)"}}
		}, "not named in plain text"},
		{"set_config with a U& name", func(w *Workload) {
			w.Sessions["app"] = Session{Statements: []string{`SELECT set_config(U&'statement\005ftimeout', '1', false)`}}
		}, "not named in plain text"},
		{"update pg_settings", func(w *Workload) {
			w.Sessions["app"] = Session{Statements: []string{"UPDATE pg_settings SET setting = '11' WHERE name = 'statement_timeout'"}}
		}, "pg_settings is a real timer"},
		{"quoted set_config", func(w *Workload) {
			w.Sessions["app"] = Session{Statements: []string{`SELECT "set_config"('lock_timeout', '1ms', false)`}}
		}, "lock_timeout is a real timer"},
		{"schema-qualified quoted set_config", func(w *Workload) {
			w.Sessions["app"] = Session{Statements: []string{`SELECT pg_catalog."set_config"('statement_timeout', '1', false)`}}
		}, "statement_timeout is a real timer"},
		{"alter role in app", func(w *Workload) {
			w.Sessions["app"] = Session{Statements: []string{"ALTER ROLE CURRENT_USER SET statement_timeout = 1"}}
		}, "outlives the run"},
		{"alter system in migration", func(w *Workload) { w.Migration.Statements[0].SQL = "ALTER SYSTEM SET lock_timeout = 1" }, "outlives the run"},
		{"create role in setup", func(w *Workload) { w.Setup = "CREATE TABLE t (a int); CREATE ROLE zz LOGIN" }, "outlives the run"},
		{"drop database in app", func(w *Workload) { w.Sessions["app"] = Session{Statements: []string{"DROP DATABASE IF EXISTS other"}} }, "outlives the run"},
		{"alter database in setup", func(w *Workload) {
			w.Setup = "CREATE TABLE t (a int); ALTER DATABASE interlock SET statement_timeout = 1"
		}, "outlives the run"},
		{"dollar-quoted set_config in app", func(w *Workload) {
			w.Sessions["app"] = Session{Statements: []string{"SELECT set_config($$statement_timeout$$, '1', false)"}}
		}, "statement_timeout is a real timer"},
		{"reset deadlock_timeout in app", func(w *Workload) { w.Sessions["app"] = Session{Statements: []string{"RESET deadlock_timeout"}} }, "real timer"},
		{"vacuum long", func(w *Workload) { w.Migration.Statements[0] = MigrationStmt{SQL: "VACUUM FULL t", Hold: HoldLong} }, "only outside"},
		{"vacuum in group", func(w *Workload) {
			w.Migration.Statements = append(w.Migration.Statements, MigrationStmt{SQL: "VACUUM t"})
			w.Migration.Group = []int{1, 2}
		}, "cannot be in a group"},
		{"bad finding", func(w *Workload) { w.ExpectFinding = "slow" }, "expect_finding"},
	}
	if err := base().Validate(); err != nil {
		t.Fatalf("base workload should be valid: %v", err)
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w := base()
			c.edit(w)
			err := w.Validate()
			if err == nil || !strings.Contains(err.Error(), c.error) {
				t.Fatalf("Validate() = %v, want an error containing %q", err, c.error)
			}
		})
	}
}

// Savepoints and AND CHAIN are read as PostgreSQL reads them: only a plain
// COMMIT or ROLLBACK ends the transaction.
func TestSavepointsStayInTheTransaction(t *testing.T) {
	valid := [][]string{
		{"BEGIN", "SAVEPOINT s", "INSERT INTO t VALUES (1)", "ROLLBACK TO SAVEPOINT s", "COMMIT"},
		{"BEGIN", "SAVEPOINT s", "ROLLBACK TO s", "RELEASE s", "COMMIT"},
		{"BEGIN", "SAVEPOINT s", "RELEASE SAVEPOINT s", "ROLLBACK"},
		{"BEGIN", "SAVEPOINT s", "rollback work to s", "end"},
		{"START TRANSACTION", "SELECT 1", "COMMIT AND CHAIN", "SELECT 2", "COMMIT AND NO CHAIN"},
		{"BEGIN", "SELECT 1", "ROLLBACK AND CHAIN", "ABORT"},
	}
	for _, stmts := range valid {
		if err := checkTransactions("app", stmts); err != nil {
			t.Errorf("%q: %v", stmts, err)
		}
	}
	w, err := Parse([]byte(`
version: 1
name: savepoint
sessions:
  app:
    statements: [BEGIN, SAVEPOINT s, "INSERT INTO t VALUES (1)", ROLLBACK TO SAVEPOINT s, COMMIT]
`))
	if err != nil || len(w.Sessions["app"].Statements) != 5 {
		t.Fatalf("Parse() = %v", err)
	}
}

// REFRESH MATERIALIZED VIEW CONCURRENTLY runs inside a transaction, so it
// may be held long and may sit in a group.
func TestRefreshConcurrentlyInATransaction(t *testing.T) {
	w := &Workload{Version: Version,
		Name: "x",
		Migration: Migration{
			Statements: []MigrationStmt{
				{SQL: "REFRESH MATERIALIZED VIEW CONCURRENTLY v", Hold: HoldLong},
				{SQL: "REFRESH MATERIALIZED VIEW CONCURRENTLY v"},
				{SQL: "ALTER TABLE t ADD COLUMN b int"},
			},
			Group: []int{2, 3},
		},
		Sessions: map[string]Session{"app": {Statements: []string{"SELECT 1"}}},
	}
	if err := w.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestNoTransaction(t *testing.T) {
	cases := map[string]bool{
		"CREATE INDEX CONCURRENTLY i ON t (a)":           true,
		"create unique index concurrently i on t (a)":    true,
		"DROP INDEX CONCURRENTLY IF EXISTS i":            true,
		"REINDEX INDEX CONCURRENTLY i":                   true,
		"REINDEX (CONCURRENTLY) TABLE t":                 true,
		"ALTER TABLE p DETACH PARTITION p1 CONCURRENTLY": true,
		"ALTER TABLE p DETACH PARTITION p1 FINALIZE":     false,
		"REFRESH MATERIALIZED VIEW CONCURRENTLY v":       false,
		"VACUUM t":                                               true,
		"vacuum (analyze) t;":                                    true,
		"REINDEX SCHEMA app":                                     true,
		"REINDEX (VERBOSE) DATABASE d":                           true,
		"REINDEX SYSTEM":                                         true,
		"REINDEX TABLE t":                                        false,
		"CLUSTER":                                                true,
		"CLUSTER VERBOSE;":                                       true,
		"CLUSTER t":                                              false,
		"CREATE DATABASE d":                                      true,
		"DROP DATABASE IF EXISTS d":                              true,
		"CREATE TABLESPACE s LOCATION '/x'":                      true,
		"DROP TABLESPACE s":                                      true,
		"ALTER SYSTEM SET work_mem = '4MB'":                      true,
		"DISCARD ALL":                                            true,
		"DISCARD PLANS":                                          false,
		"ALTER DATABASE d SET TABLESPACE s":                      true,
		"ALTER DATABASE d SET work_mem = '4MB'":                  false,
		"REINDEX (CONCURRENTLY false) TABLE t":                   false,
		"REINDEX (CONCURRENTLY false) SCHEMA app":                true,
		"REINDEX (CONCURRENTLY 'false') TABLE t":                 false,
		"REINDEX (CONCURRENTLY 'OFF') INDEX i":                   false,
		"REINDEX (CONCURRENTLY 'true') TABLE t":                  true,
		"ALTER TABLE t ADD COLUMN c text":                        false,
		"CREATE INDEX i ON t (a) -- CONCURRENTLY":                false,
		"CREATE INDEX \"CONCURRENTLY\" ON t (a)":                 false,
		"ALTER TABLE t ADD COLUMN c text DEFAULT 'CONCURRENTLY'": false,
	}
	for sql, want := range cases {
		if got := NoTransaction(sql); got != want {
			t.Errorf("NoTransaction(%q) = %v, want %v", sql, got, want)
		}
	}
}

func TestParseRejectsUnknownKeys(t *testing.T) {
	_, err := Parse([]byte("name: x\nsessions:\n  a:\n    statments: [SELECT 1]\n"))
	if err == nil || !strings.Contains(err.Error(), "statments") {
		t.Fatalf("Parse() = %v, want an unknown-field error", err)
	}
}

func TestGuessHold(t *testing.T) {
	cases := map[string]string{
		"ALTER TABLE orders ADD COLUMN status text":                              HoldBrief,
		"ALTER TABLE orders ADD COLUMN ts timestamptz DEFAULT clock_timestamp()": HoldLong,
		"ALTER TABLE orders ADD COLUMN n int DEFAULT 0":                          HoldBrief,
		"alter table orders alter column total type bigint":                      HoldLong,
		"ALTER TABLE orders ALTER total SET DATA TYPE bigint":                    HoldLong,
		"ALTER TABLE orders ALTER COLUMN user_id SET NOT NULL":                   HoldLong,
		"ALTER TABLE orders ADD CONSTRAINT c CHECK (total > 0)":                  HoldLong,
		"ALTER TABLE orders ADD CONSTRAINT c CHECK (total > 0) NOT VALID":        HoldBrief,
		"ALTER TABLE orders ADD FOREIGN KEY (user_id) REFERENCES users (id)":     HoldLong,
		"ALTER TABLE orders RENAME COLUMN total TO amount":                       HoldBrief,
		"CREATE INDEX i ON orders (user_id)":                                     HoldLong,
		"CREATE UNIQUE INDEX i ON orders (id)":                                   HoldLong,
		"CREATE INDEX CONCURRENTLY i ON orders (user_id)":                        HoldBrief,
		"DROP INDEX i":       HoldBrief,
		"VACUUM FULL orders": HoldBrief, // runs only outside a transaction
		"ALTER TABLE orders ALTER COLUMN type SET DEFAULT 'x'":                                     HoldBrief,
		"ALTER TABLE orders ALTER COLUMN type TYPE bigint":                                         HoldLong,
		"ALTER TABLE orders ADD ts timestamptz DEFAULT clock_timestamp()":                          HoldLong,
		"ALTER TABLE orders ADD r float8 DEFAULT random ()":                                        HoldLong,
		"ALTER TABLE orders ADD u uuid DEFAULT uuid_generate_v4()":                                 HoldLong,
		"ALTER TABLE orders ADD COLUMN u uuid DEFAULT gen_random_uuid()":                           HoldLong,
		"ALTER TABLE orders ADD n bigserial":                                                       HoldLong,
		"ALTER TABLE orders ADD n int":                                                             HoldBrief,
		"ALTER TABLE p ATTACH PARTITION p1 FOR VALUES IN (1)":                                      HoldLong,
		"ALTER TABLE orders ADD CONSTRAINT c CHECK (total > 0) NOT VALID, ALTER total TYPE bigint": HoldLong,
		"CLUSTER orders USING orders_pkey":                                                         HoldLong,
		"ALTER TABLE type ALTER COLUMN x SET DEFAULT 0":                                            HoldBrief,
		"ALTER TABLE orders ALTER COLUMN id ADD GENERATED ALWAYS AS IDENTITY":                      HoldBrief,
		"ALTER TABLE orders ADD COLUMN a int, ALTER COLUMN b SET DEFAULT random()":                 HoldBrief,
		"ALTER TABLE orders ADD COLUMN n int GENERATED ALWAYS AS IDENTITY":                         HoldLong,
		"REFRESH MATERIALIZED VIEW CONCURRENTLY totals":                                            HoldLong,
		"REFRESH MATERIALIZED VIEW totals":                                                         HoldLong,
		"DROP INDEX CONCURRENTLY i":                                                                HoldBrief,
		"REINDEX TABLE CONCURRENTLY orders":                                                        HoldBrief,
		"REINDEX TABLE orders":                                                                     HoldLong,
	}
	for sql, want := range cases {
		if got := GuessHold(sql); got != want {
			t.Errorf("GuessHold(%q) = %s, want %s", sql, got, want)
		}
	}
}

// Comments and literals must not change what the loader sees.
func TestScanSQL(t *testing.T) {
	cases := []struct {
		sql     string
		keyword string
		stmts   int
		concur  bool
	}{
		{"COMMIT", "COMMIT", 1, false},
		{"commit;", "COMMIT", 1, false},
		{"/* done */ COMMIT", "COMMIT", 1, false},
		{"/* a /* nested */ comment */ BEGIN", "BEGIN", 1, false},
		{"-- note\nCOMMIT", "COMMIT", 1, false},
		{"SELECT 'a;b' -- ; here\n", "SELECT", 1, false},
		{"SELECT 'it''s; fine'", "SELECT", 1, false},
		{`SELECT "odd;name" FROM t`, "SELECT", 1, false},
		{"SELECT $$ ; $$, $tag$ ; $tag$", "SELECT", 1, false},
		{"SELECT 1; SELECT 2", "SELECT", 2, false},
		{"; ;", "", 0, false},
		{"CREATE INDEX CONCURRENTLY i ON t (a)", "CREATE", 1, true},
		{"CREATE INDEX i ON t (a) -- not concurrently", "CREATE", 1, false},
		{"CREATE INDEX concurrently_idx ON t (a)", "CREATE", 1, false},
		{"SELECT 'CONCURRENTLY'", "SELECT", 1, false},
		{"SELECT col$a$ FROM t; COMMIT", "SELECT", 2, false},
		{"SELECT $a$ ; $a$ FROM t", "SELECT", 1, false},
		{"SELECT 1 -- note\rCOMMIT; SELECT 2", "SELECT", 2, false},
	}
	for _, c := range cases {
		_, n := scanSQL(c.sql)
		if k := keyword(c.sql); k != c.keyword || n != c.stmts || NoTransaction(c.sql) != c.concur {
			t.Errorf("%q: keyword %q, %d statements, concurrently %v; want %q, %d, %v",
				c.sql, k, n, NoTransaction(c.sql), c.keyword, c.stmts, c.concur)
		}
	}
}

// Values as PostgreSQL 16 reads them (SET lock_timeout, then SHOW): under
// half a millisecond rounds to 0, which is no timeout at all, and more than
// an int of milliseconds is refused.
func TestLockTimeouts(t *testing.T) {
	for v, want := range map[string]int64{
		"2s": 2000, "200ms": 200, "1500": 1500, "0.5s": 500, "1 min": 60000, "10min": 600000,
		"0.6ms": 1, "1000us": 1, "2.5ms": 2, "24d": 2073600000, "1e3": 1000, "2147483647": 2147483647,
		"1.0004min": 60000, "1.5ms": 2, "0.0006s": 1, "0.0015s": 2, "1.5": 2, "0.6": 1, "1e-3s": 1,
		"2.5min": 150000, "0.75d": 64800000, "05.5s": 5500,
	} {
		if got, ok := lockTimeoutMS(v); !ok || got != want {
			t.Errorf("lock_timeout %q: %d, %v; want %d", v, got, ok, want)
		}
	}
	for _, v := range []string{"0", "0ms", "0.5ms", "100us", "500us", "0.0005s", "25d", "30d", "2147483648", "2 s s", "2 sec", "-1s", "",
		"0.008min", "0.00001min", "0.008h", "0.02d", "010", "08", "0x10", "1_000", ".", ".s"} {
		if got, ok := lockTimeoutMS(v); ok {
			t.Errorf("lock_timeout %q accepted as %dms", v, got)
		}
	}
}

func TestLocksThroughout(t *testing.T) {
	for sql, want := range map[string]bool{
		"VACUUM FULL orders":                         true,
		"vacuum (analyze, full) orders":              true,
		"VACUUM (FULL off) orders":                   true, // a plain VACUUM holds SHARE UPDATE EXCLUSIVE throughout
		"VACUUM orders":                              true,
		"CLUSTER":                                    true,
		"CLUSTER orders USING orders_pkey":           false, // runs in a transaction: hold long
		"REINDEX SCHEMA public":                      true,
		"REINDEX SCHEMA CONCURRENTLY public":         false,
		"REINDEX (CONCURRENTLY false) SCHEMA public": true,
		"REINDEX TABLE orders":                       false,
		"CREATE INDEX CONCURRENTLY i ON orders (id)": false,
		"DROP INDEX CONCURRENTLY i":                  false,
	} {
		if got := LocksThroughout(sql); got != want {
			t.Errorf("%s: %v, want %v", sql, got, want)
		}
	}
}

func TestTransactions(t *testing.T) {
	stmts := []string{"SELECT 1", "BEGIN", "SELECT 2", "SAVEPOINT a", "COMMIT", "start transaction", "ROLLBACK", "BEGIN", "COMMIT AND CHAIN", "COMMIT", "END"}
	got := Transactions(stmts)
	want := map[int]int{1: 4, 5: 6}
	if len(got) != len(want) || got[1] != 4 || got[5] != 6 {
		t.Errorf("%v, want %v", got, want)
	}
}

// Ordinary statements that mention SET, RESET, a *_timeout name or
// pg_settings in a value or an expression are not timers. A timer set
// inside a DO block or a function is not read from the text either: the
// run catches what it cancels.
func TestNotTimers(t *testing.T) {
	for _, sql := range []string{
		"INSERT INTO notes (msg) VALUES ('Reset all filters')",
		"SELECT CASE WHEN retry THEN reset_timeout ELSE 0 END FROM jobs",
		"INSERT INTO notes (msg) VALUES ('setup_timeout')",
		"INSERT INTO notes (msg) VALUES ('update pg_settings')",
		"UPDATE jobs SET lock_timeout = 5 WHERE id = 1",
		"SELECT setting FROM pg_settings WHERE name = 'lock_timeout'",
		"DO $$ BEGIN SET statement_timeout = 1; END $$",
	} {
		if name, ok := setsTimer(sql); ok {
			t.Errorf("%s: read as a timer (%s)", sql, name)
		}
	}
}

// A user mapping belongs to the database, so it does not outlive the run.
func TestUserMappingStaysInTheDatabase(t *testing.T) {
	if OutlivesRun("CREATE USER MAPPING FOR CURRENT_USER SERVER s") || OutlivesRun("alter user mapping for current_user server s options (set user 'x')") {
		t.Error("a user mapping read as outliving the run")
	}
	if !OutlivesRun("ALTER USER bob SET statement_timeout = 1") {
		t.Error("ALTER USER not refused")
	}
}

// A file holds one workload: a second YAML document is refused, not
// silently dropped. A leading "---" is still fine.
func TestOneDocumentPerFile(t *testing.T) {
	const doc = `version: 1
name: a
migration:
  statements:
    - sql: SELECT 1
sessions:
  r:
    statements: [SELECT 1]
`
	if _, err := Parse([]byte(doc + "---\n" + doc)); err == nil || !strings.Contains(err.Error(), "more than one YAML document") {
		t.Errorf("two documents: %v", err)
	}
	if _, err := Parse([]byte("---\n" + doc)); err != nil {
		t.Errorf("a leading ---: %v", err)
	}
}

// REINDEX with CONCURRENTLY switched off by a quoted value runs in a
// transaction and holds its locks throughout, like a plain REINDEX.
func TestQuotedConcurrentlyOff(t *testing.T) {
	if !LocksThroughout("REINDEX (CONCURRENTLY 'false') SCHEMA app") {
		t.Error("REINDEX SCHEMA with CONCURRENTLY 'false' not refused")
	}
	if NoTransaction("REINDEX (CONCURRENTLY 'false') TABLE live") {
		t.Error("REINDEX TABLE with CONCURRENTLY 'false' read as outside a transaction")
	}
}

func TestInstantLast(t *testing.T) {
	const alter, create = "ALTER TABLE t ADD COLUMN b int", "/* new */ create table n (id int)"
	for _, c := range []struct {
		name  string
		group []int
		stmts []MigrationStmt
		want  string
	}{
		{"no group", nil, []MigrationStmt{{SQL: alter, Hold: HoldBrief}}, ""},
		{"one brief statement", []int{2}, []MigrationStmt{{SQL: alter, Hold: HoldLong}, {SQL: alter, Hold: HoldBrief}}, "migration.2"},
		{"one long statement", []int{1}, []MigrationStmt{{SQL: alter, Hold: HoldLong}}, ""},
		{"a hold nobody knows", []int{1}, []MigrationStmt{{SQL: alter}}, ""},
		{"plain DDL before it, whatever its hold", []int{1, 2}, []MigrationStmt{{SQL: create, Hold: HoldLong}, {SQL: alter, Hold: HoldBrief}}, "migration.2"},
		{"rows written before it", []int{1, 2}, []MigrationStmt{{SQL: "UPDATE t SET a = 1", Hold: HoldBrief}, {SQL: alter, Hold: HoldBrief}}, ""},
		{"a function called before it", []int{1, 2, 3}, []MigrationStmt{{SQL: "SELECT f()", Hold: HoldBrief}, {SQL: create, Hold: HoldBrief}, {SQL: alter, Hold: HoldBrief}}, ""},
	} {
		p := &Plan{Workload: &Workload{Migration: Migration{Group: c.group, Statements: c.stmts}}}
		if got := p.InstantLast(); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
	if got := (&Plan{}).InstantLast(); got != "" {
		t.Errorf("a plan with no workload: %q", got)
	}
}
