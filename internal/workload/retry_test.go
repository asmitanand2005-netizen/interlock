package workload

import (
	"strings"
	"testing"
)

func TestCleanupStep(t *testing.T) {
	cases := []struct {
		sql, want string
	}{
		{"CREATE INDEX CONCURRENTLY orders_user_idx ON orders (user_id)", "DROP INDEX CONCURRENTLY IF EXISTS orders_user_idx"},
		{"create unique index concurrently if not exists u ON orders (id)", "DROP INDEX CONCURRENTLY IF EXISTS u"},
		{`CREATE INDEX CONCURRENTLY "Odd Name" ON orders (id)`, `DROP INDEX CONCURRENTLY IF EXISTS "Odd Name"`},
		{"CREATE INDEX CONCURRENTLY i ON app.orders (id)", "DROP INDEX CONCURRENTLY IF EXISTS app.i"},
		{`CREATE INDEX CONCURRENTLY i ON ONLY "My App" . orders (id)`, `DROP INDEX CONCURRENTLY IF EXISTS "My App".i`},
		{"CREATE INDEX CONCURRENTLY índice ON orders (id)", "DROP INDEX CONCURRENTLY IF EXISTS índice"},
		{"CREATE INDEX CONCURRENTLY public.i ON orders (id)", ""}, // an index name cannot be qualified
		{"/* x */ CREATE INDEX CONCURRENTLY i ON orders (id)", "DROP INDEX CONCURRENTLY IF EXISTS i"},
		{"CREATE INDEX i ON orders (id)", ""},
		{"DROP INDEX CONCURRENTLY i", ""},
	}
	for _, c := range cases {
		got, ok := CleanupStep(Step{ID: "migration.1", SQL: c.sql, Unit: 3}, "")
		if c.want == "" {
			if ok {
				t.Errorf("%q: unexpected cleanup %q", c.sql, got.SQL)
			}
			continue
		}
		if !ok || got.SQL != c.want || got.ID != "migration.1.cleanup" || got.Unit != 3 || got.Kind != KindSingle {
			t.Errorf("%q: got %+v, want %q", c.sql, got, c.want)
		}
	}
}

// With the schema the executor resolved, the cleanup names the index there,
// quoted, whatever the statement wrote.
func TestCleanupStepInResolvedSchema(t *testing.T) {
	got, ok := CleanupStep(Step{ID: "migration.1", SQL: `CREATE INDEX CONCURRENTLY Orders_Idx ON orders (id)`}, "app")
	if want := `DROP INDEX CONCURRENTLY IF EXISTS "app"."orders_idx"`; !ok || got.SQL != want {
		t.Fatalf("got %q, want %q", got.SQL, want)
	}
}

func TestConcurrentIndexTarget(t *testing.T) {
	long := strings.Repeat("x", 70)
	cases := []struct {
		sql   string
		table string
		index string
	}{
		{"CREATE INDEX CONCURRENTLY Orders_Idx ON Orders (id)", "Orders", "orders_idx"},
		{`CREATE INDEX CONCURRENTLY "Odd ""Q""" ON app."T" (id)`, `app."T"`, `Odd "Q"`},
		{"CREATE INDEX CONCURRENTLY ÍNDICE ON orders (id)", "orders", "Índice"},
		{"CREATE INDEX CONCURRENTLY " + long + " ON orders (id)", "orders", long[:63]},
		{"CREATE INDEX CONCURRENTLY a" + strings.Repeat("é", 40) + " ON orders (id)", "orders", "a" + strings.Repeat("é", 31)},
		{"CREATE INDEX CONCURRENTLY " + strings.Repeat("a", 62) + "€x ON orders (id)", "orders", strings.Repeat("a", 62)},
		{"CREATE INDEX CONCURRENTLY " + strings.Repeat("a", 60) + "€x ON orders (id)", "orders", strings.Repeat("a", 60) + "€"},
	}
	for _, c := range cases {
		got, ok := ConcurrentIndex(c.sql)
		if !ok || got.Table != c.table || got.Index != c.index {
			t.Errorf("%q: got %+v, want table %q index %q", c.sql, got, c.table, c.index)
		}
	}
}

func TestUnnamedConcurrentIndexRejected(t *testing.T) {
	w := &Workload{Version: Version,
		Name:      "x",
		Migration: Migration{Statements: []MigrationStmt{{SQL: "CREATE INDEX CONCURRENTLY ON t (a)"}}},
		Sessions:  map[string]Session{"a": {Statements: []string{"SELECT 1"}}},
	}
	if err := w.Validate(); err != nil {
		t.Fatalf("without retry the name is not needed: %v", err)
	}
	w.Migration.Retry, w.Migration.Settings = 1, map[string]string{"lock_timeout": "1s"}
	if err := w.Validate(); err == nil {
		t.Fatal("an unnamed CREATE INDEX CONCURRENTLY with retry must be rejected")
	}
}

func TestRetryRules(t *testing.T) {
	base := func(sql string, retry int, timeout string) *Workload {
		m := Migration{Retry: retry, Statements: []MigrationStmt{{SQL: sql}}}
		if timeout != "" {
			m.Settings = map[string]string{"lock_timeout": timeout}
		}
		return &Workload{Version: Version, Name: "x", Migration: m, Sessions: map[string]Session{"a": {Statements: []string{"SELECT 1"}}}}
	}
	cases := []struct {
		name  string
		w     *Workload
		error bool
	}{
		{"retry with lock_timeout", base("ALTER TABLE t ADD COLUMN c int", 2, "2s"), false},
		{"retry without lock_timeout", base("ALTER TABLE t ADD COLUMN c int", 2, ""), true},
		{"reindex concurrently, no retry", base("REINDEX INDEX CONCURRENTLY i", 0, "2s"), false},
		{"reindex concurrently with retry", base("REINDEX INDEX CONCURRENTLY i", 1, "2s"), true},
		{"detach concurrently with retry", base("ALTER TABLE t DETACH PARTITION p CONCURRENTLY", 1, "2s"), true},
		{"drop index concurrently with retry", base("DROP INDEX CONCURRENTLY i", 1, "2s"), false},
	}
	for _, c := range cases {
		if err := c.w.Validate(); (err != nil) != c.error {
			t.Errorf("%s: err = %v, want error %t", c.name, err, c.error)
		}
	}
}

func TestAsserts(t *testing.T) {
	for a, ok := range map[string]bool{
		"SELECT true":                         true,
		"SELECT true; -- the column is there": true,
		"SELECT ')' = ')'":                    true,
		"SELECT false) OR (true":              false,
		"SELECT (true":                        false,
		"SELECT 1; SELECT 2":                  false,
		"   ":                                 false,
	} {
		w := &Workload{Version: Version, Name: "x", Assert: []string{a}, Sessions: map[string]Session{"a": {Statements: []string{"SELECT 1"}}}}
		if err := w.Validate(); (err == nil) != ok {
			t.Errorf("assert %q: err = %v, want ok %t", a, err, ok)
		}
	}
	for in, want := range map[string]string{
		"SELECT true; -- the column is there": "SELECT true",
		"SELECT 1 /* c */ ;\n":                "SELECT 1",
		"SELECT ';'":                          "SELECT ';'",
		"SELECT true; ;":                      "SELECT true",
	} {
		if got := AssertQuery(in); got != want {
			t.Errorf("AssertQuery(%q) = %q, want %q", in, got, want)
		}
	}
}
