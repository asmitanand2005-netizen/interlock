package corpus

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/asmitanand2005-netizen/interlock/internal/oracle"
	"github.com/asmitanand2005-netizen/interlock/internal/pg"
	"github.com/asmitanand2005-netizen/interlock/internal/probe"
	"github.com/asmitanand2005-netizen/interlock/internal/workload"
)

// locks is the strongest lock each statement takes on each table, from the
// PostgreSQL 16 docs (13.3.1 and the statements' own pages). Keys match the
// start of a statement; the longest match wins.
var locks = map[string]map[string]string{
	"ALTER TABLE orders ADD COLUMN":     {"orders": oracle.AccessExclusive},
	"ALTER TABLE orders ALTER COLUMN":   {"orders": oracle.AccessExclusive},
	"ALTER TABLE orders DROP":           {"orders": oracle.AccessExclusive},
	"ALTER TABLE orders ADD CONSTRAINT": {"orders": oracle.AccessExclusive}, // a CHECK, NOT VALID or not
	"ALTER TABLE orders ADD CONSTRAINT orders_customer_fk": {
		"orders": oracle.ShareRowExclusive, "customers": oracle.ShareRowExclusive},
	"ALTER TABLE orders VALIDATE CONSTRAINT": {"orders": oracle.ShareUpdateExclusive},
	"ALTER TABLE orders VALIDATE CONSTRAINT orders_customer_fk": {
		"orders": oracle.ShareUpdateExclusive, "customers": oracle.RowShare},
	"ALTER TABLE customers ADD COLUMN": {"customers": oracle.AccessExclusive},
	"CREATE INDEX orders_user_id":      {"orders": oracle.Share},
	"CREATE INDEX CONCURRENTLY":        {"orders": oracle.ShareUpdateExclusive},
	"DROP INDEX orders_customer_id":    {"orders": oracle.AccessExclusive},
	"DROP INDEX CONCURRENTLY":          {"orders": oracle.ShareUpdateExclusive},
	"CREATE FUNCTION":                  {},
	"CREATE TRIGGER":                   {"orders": oracle.ShareRowExclusive},
	"UPDATE orders":                    {"orders": oracle.RowExclusive},
	"DO $$":                            {"orders": oracle.AccessExclusive}, // the column swap
	// Incident cases.
	"ALTER TABLE invoices DROP CONSTRAINT": {
		"invoices": oracle.AccessExclusive, "customers": oracle.AccessExclusive},
	"ALTER TABLE invoices ADD CONSTRAINT": {
		"invoices": oracle.ShareRowExclusive, "customers": oracle.ShareRowExclusive},
	"ALTER TABLE malware_analyses ADD COLUMN": {"malware_analyses": oracle.AccessExclusive},
	"CREATE INDEX idx_malware_analyses":       {"malware_analyses": oracle.Share},
	"ALTER TABLE customer_entitlements ALTER COLUMN": {
		"customer_entitlements": oracle.AccessExclusive, "customers": oracle.AccessExclusive},
}

// Every lock the corpus reasons about, read from pg_locks on a live server.
// A statement with no entry fails, so none goes unchecked.
func TestLockModesAndHolds(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	srv, err := pg.Open(ctx, pg.DSN())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = srv.Close(context.Background()) }()
	cases, err := Load("../../corpus")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		if c.Group == "noisy" {
			continue // the catalog's own migrations again
		}
		t.Run(c.Workload.Name, func(t *testing.T) {
			tpl, err := srv.NewTemplate(ctx, c.Workload.Setup)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := tpl.Drop(context.WithoutCancel(ctx)); err != nil {
					t.Error(err)
				}
			}()
			db, err := tpl.NewRun(ctx, pg.FileCopy)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tpl.DropRun(context.WithoutCancel(ctx), db) }()
			// The stated holds are expectations; every one must be measured
			// and agree.
			holds, err := probe.Measure(ctx, srv, tpl, c.Workload)
			if err != nil {
				t.Fatal(err)
			}
			for _, h := range holds {
				if h.Measured == "" || h.Disagrees() {
					t.Errorf("migration.%d states hold: %s, measured %q (%s)", h.Statement, h.Stated, h.Measured, h.Why)
				}
			}
			var conns [3]*pgx.Conn // migration, reader, monitor
			for i := range conns {
				if conns[i], err = srv.Connect(ctx, db, "interlock:locktest"); err != nil {
					t.Fatal(err)
				}
				defer func() { _ = conns[i].Close(context.WithoutCancel(ctx)) }()
			}
			for i, s := range c.Workload.Migration.Statements {
				got := locksTaken(t, ctx, conns[0], conns[1], conns[2], s.SQL)
				want, ok := expectedLocks(s.SQL)
				if !ok {
					t.Errorf("migration.%d: no expected locks for %q", i+1, s.SQL)
				} else if !maps.Equal(got, want) {
					t.Errorf("migration.%d %q\n took %v\n want %v", i+1, s.SQL, got, want)
				}
			}
		})
	}
}

func expectedLocks(sql string) (map[string]string, bool) {
	best := ""
	for k := range locks {
		if strings.HasPrefix(sql, k) && len(k) > len(best) {
			best = k
		}
	}
	want, ok := locks[best]
	return want, ok
}

// locksTaken runs sql on mig and returns its strongest lock per table. A
// statement that runs outside a transaction keeps no lock once it returns,
// so it is caught waiting for a transaction that reads the table.
func locksTaken(t *testing.T, ctx context.Context, mig, reader, monitor *pgx.Conn, sql string) map[string]string {
	t.Helper()
	exec := func(c *pgx.Conn, q string) {
		t.Helper()
		if _, err := c.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if !workload.NoTransaction(sql) {
		exec(mig, "BEGIN")
		exec(mig, sql)
		got := tableLocks(t, ctx, monitor, mig.PgConn().PID())
		exec(mig, "COMMIT")
		return got
	}
	// REPEATABLE READ keeps its snapshot between statements, and an old
	// snapshot is what CREATE INDEX CONCURRENTLY waits for.
	exec(reader, "BEGIN ISOLATION LEVEL REPEATABLE READ")
	exec(reader, "SELECT count(*) FROM orders")
	done := make(chan error, 1)
	go func() { _, err := mig.Exec(ctx, sql); done <- err }()
	waiting := false
	for i := 0; i < 500 && !waiting; i++ {
		if err := monitor.QueryRow(ctx, "SELECT EXISTS (SELECT FROM pg_locks WHERE pid = $1 AND NOT granted)",
			mig.PgConn().PID()).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	got := tableLocks(t, ctx, monitor, mig.PgConn().PID())
	exec(reader, "COMMIT")
	if err := <-done; err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	if !waiting {
		t.Fatalf("%s never waited for the open read", sql)
	}
	return got
}

func tableLocks(t *testing.T, ctx context.Context, monitor *pgx.Conn, pid uint32) map[string]string {
	t.Helper()
	rows, err := monitor.Query(ctx, `
		SELECT c.relname, l.mode FROM pg_locks l JOIN pg_class c ON c.oid = l.relation
		WHERE l.pid = $1 AND l.granted AND c.relkind = 'r' AND c.relnamespace = 'public'::regnamespace`, pid)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	var rel, mode string
	if _, err := pgx.ForEachRow(rows, []any{&rel, &mode}, func() error {
		if slices.Index(oracle.Modes, mode) > slices.Index(oracle.Modes, out[rel]) {
			out[rel] = mode
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return out
}
