package workload

import "testing"

func TestCleanupStep(t *testing.T) {
	cases := []struct {
		sql, want string
	}{
		{"CREATE INDEX CONCURRENTLY orders_user_idx ON orders (user_id)", "DROP INDEX CONCURRENTLY IF EXISTS orders_user_idx"},
		{"create unique index concurrently if not exists u ON orders (id)", "DROP INDEX CONCURRENTLY IF EXISTS u"},
		{`CREATE INDEX CONCURRENTLY "Odd Name" ON orders (id)`, `DROP INDEX CONCURRENTLY IF EXISTS "Odd Name"`},
		{"CREATE INDEX CONCURRENTLY public.i ON orders (id)", "DROP INDEX CONCURRENTLY IF EXISTS public.i"},
		{"/* x */ CREATE INDEX CONCURRENTLY i ON orders (id)", "DROP INDEX CONCURRENTLY IF EXISTS i"},
		{"CREATE INDEX i ON orders (id)", ""},
		{"DROP INDEX CONCURRENTLY i", ""},
	}
	for _, c := range cases {
		got, ok := CleanupStep(Step{ID: "migration.1", SQL: c.sql, Unit: 3})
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

func TestUnnamedConcurrentIndexRejected(t *testing.T) {
	w := &Workload{
		Name:      "x",
		Migration: Migration{Statements: []MigrationStmt{{SQL: "CREATE INDEX CONCURRENTLY ON t (a)"}}},
		Sessions:  map[string]Session{"a": {Statements: []string{"SELECT 1"}}},
	}
	if err := w.Validate(); err == nil {
		t.Fatal("an unnamed CREATE INDEX CONCURRENTLY must be rejected")
	}
}
