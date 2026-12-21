package pg

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

const testSetup = `
CREATE TABLE orders (id bigserial PRIMARY KEY, user_id int NOT NULL, total numeric);
INSERT INTO orders (user_id, total) SELECT g % 100, g FROM generate_series(1, 1000) g;
CREATE SCHEMA app;
CREATE TABLE app.items (id int PRIMARY KEY, name text);
CREATE SEQUENCE app.tickets;
CREATE MATERIALIZED VIEW app.totals AS SELECT count(*) AS n FROM app.items WITH NO DATA;
CREATE VIEW app.names AS SELECT name FROM app.items;
CREATE FUNCTION app.touch() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NEW; END $$;
`

func openTemplate(t testing.TB, setup string) (context.Context, *Server, *Template) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	s, err := Open(ctx, DSN())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { mustClose(t, s.Close(context.Background())) })
	tpl, err := s.NewTemplate(ctx, setup)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { mustClose(t, tpl.Drop(context.Background())) })
	return ctx, s, tpl
}

// A change in one run database never shows up in the next one.
func TestRunsStartFromTheTemplate(t *testing.T) {
	ctx, s, tpl := openTemplate(t, testSetup)
	var first string
	for i, strategy := range []Strategy{WALLog, FileCopy} {
		name, err := tpl.NewRun(ctx, strategy)
		if err != nil {
			t.Fatal(err)
		}
		conn, err := s.Connect(ctx, name, "test")
		if err != nil {
			t.Fatal(err)
		}
		fp, err := Fingerprint(ctx, conn)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			first = fp
		} else if fp != first {
			t.Fatalf("run %d differs from run 0:\n%s\nvs\n%s", i, fp, first)
		}
		// Dirty this run; the next one must not see it.
		if _, err := conn.Exec(ctx, "DELETE FROM orders WHERE id < 10; ALTER TABLE orders ADD COLUMN x int"); err != nil {
			t.Fatal(err)
		}
		conn.Close(ctx)
		if err := tpl.DropRun(ctx, name); err != nil {
			t.Fatal(err)
		}
	}
	if !strings.Contains(first, "rows 1000 ") {
		t.Fatalf("fingerprint does not show the 1000 seeded rows:\n%s", first)
	}
}

// Each kind of change alters the fingerprint, so equal fingerprints mean
// equal databases.
func TestFingerprintSeesChanges(t *testing.T) {
	ctx, s, tpl := openTemplate(t, testSetup)
	changes := []string{
		"UPDATE orders SET total = total + 1 WHERE id = 5",
		"ALTER TABLE orders ADD COLUMN status text",
		"CREATE INDEX orders_user_idx ON orders (user_id)",
		"ALTER TABLE orders ADD CONSTRAINT positive CHECK (total > 0) NOT VALID",
		"ALTER TABLE orders ALTER COLUMN total TYPE bigint",
		// Outside public: tables, indexes and their validity, sequences,
		// materialized views.
		"INSERT INTO app.items VALUES (1, 'a')",
		"ALTER TABLE app.items ADD COLUMN price numeric",
		"CREATE INDEX items_name_idx ON app.items (name)",
		"UPDATE pg_index SET indisvalid = false WHERE indexrelid = 'app.items_pkey'::regclass",
		"SELECT nextval('app.tickets')",
		"SELECT nextval('orders_id_seq')",
		"CREATE SCHEMA empty",
		"REFRESH MATERIALIZED VIEW app.totals",
		"CREATE TABLE app.t2 (x int)",
		"CREATE OR REPLACE VIEW app.names AS SELECT name, id FROM app.items",
		"CREATE VIEW app.ids AS SELECT id FROM app.items",
		"CREATE TRIGGER items_touch BEFORE UPDATE ON app.items FOR EACH ROW EXECUTE FUNCTION app.touch()",
		"CREATE OR REPLACE FUNCTION app.touch() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN NEW.name := 'x'; RETURN NEW; END $$",
		"CREATE FUNCTION public.f() RETURNS int LANGUAGE sql AS 'SELECT 1'",
		"ALTER SEQUENCE app.tickets RESTART WITH 50",
	}
	for _, change := range changes {
		name, err := tpl.NewRun(ctx, WALLog)
		if err != nil {
			t.Fatal(err)
		}
		conn, err := s.Connect(ctx, name, "test")
		if err != nil {
			t.Fatal(err)
		}
		before, err := Fingerprint(ctx, conn)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Exec(ctx, change); err != nil {
			t.Fatal(err)
		}
		after, err := Fingerprint(ctx, conn)
		if err != nil {
			t.Fatal(err)
		}
		if before == after {
			t.Errorf("fingerprint unchanged by %q", change)
		}
		conn.Close(ctx)
		mustClose(t, tpl.DropRun(ctx, name))
	}
}

// The fingerprint names an INVALID index in any schema; the exec tests
// rely on that to prove a cleanup left nothing behind.
func TestFingerprintShowsInvalidIndexOutsidePublic(t *testing.T) {
	ctx, s, tpl := openTemplate(t, testSetup)
	name, err := tpl.NewRun(ctx, WALLog)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { mustClose(t, tpl.DropRun(ctx, name)) }()
	conn, err := s.Connect(ctx, name, "test")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, "UPDATE pg_index SET indisvalid = false WHERE indexrelid = 'app.items_pkey'::regclass"); err != nil {
		t.Fatal(err)
	}
	fp, err := Fingerprint(ctx, conn)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(fp, "items_pkey ON app.items USING btree (id) INVALID") {
		t.Fatalf("no INVALID index in:\n%s", fp)
	}
}

// When a call's deadline expires mid-query, pgx closes the connection. The
// admin connection is shared, so the next call reconnects instead of
// failing every later run.
func TestAdminReconnects(t *testing.T) {
	ctx, s, _ := openTemplate(t, testSetup)
	short, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	if err := s.adminExec(short, "SELECT pg_sleep(2)"); err == nil {
		t.Fatal("the sleep should hit its deadline")
	}
	if !s.admin.IsClosed() {
		t.Fatal("the test needs pgx to have closed the admin connection")
	}
	// The in-use lock lives on its own connection, so it held throughout:
	// a cleanup could not have dropped this server's databases. Checked on
	// that connection's own pid, so another open Server proves nothing.
	var held bool
	if err := s.inUse.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_locks WHERE locktype = 'advisory'
		AND pid = pg_backend_pid() AND mode = 'ShareLock' AND granted
		AND ((classid::bigint << 32) | objid::bigint) = $1)`, inUseLock).Scan(&held); err != nil || !held {
		t.Fatalf("in-use lock held after the admin reconnect: %v, err %v", held, err)
	}
	tpl, err := s.NewTemplate(ctx, "CREATE TABLE t (id int)")
	if err != nil {
		t.Fatalf("after the deadline: %v", err)
	}
	mustClose(t, tpl.Drop(ctx))
}

// A relation created in an open transaction is not in the monitor's
// pg_class yet. Its locks are kept, named by oid, not dropped.
func TestLocksOnUncommittedTable(t *testing.T) {
	ctx, s, tpl := openTemplate(t, testSetup)
	name, err := tpl.NewRun(ctx, WALLog)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { mustClose(t, tpl.DropRun(ctx, name)) }()
	ddl, err := s.Connect(ctx, name, "ddl")
	if err != nil {
		t.Fatal(err)
	}
	defer ddl.Close(ctx)
	mon, err := s.Connect(ctx, name, "monitor")
	if err != nil {
		t.Fatal(err)
	}
	defer mon.Close(ctx)
	var pid uint32
	if err := ddl.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&pid); err != nil {
		t.Fatal(err)
	}
	var oid uint32
	for _, q := range []string{"BEGIN", "CREATE TABLE fresh (x int)"} {
		if _, err := ddl.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if err := ddl.QueryRow(ctx, "SELECT 'fresh'::regclass::oid").Scan(&oid); err != nil {
		t.Fatal(err)
	}
	locks, err := Locks(ctx, mon, []uint32{pid})
	if err != nil {
		t.Fatal(err)
	}
	want := Lock{PID: pid, LockType: "relation", Relation: fmt.Sprintf("oid:%d", oid), Mode: "AccessExclusiveLock", Granted: true}
	if !slices.Contains(locks, want) {
		t.Fatalf("locks = %+v, want %+v", locks, want)
	}
	for _, l := range locks {
		if l.LockType == "relation" && l.Relation == "" {
			t.Fatalf("a relation lock with no name: %+v", l)
		}
	}
}

// A run database still there when its template is dropped is a leak: Drop
// removes it and says so.
func TestTemplateDropReportsLeakedRuns(t *testing.T) {
	ctx, s, _ := openTemplate(t, testSetup)
	tpl, err := s.NewTemplate(ctx, "CREATE TABLE t (id int)")
	if err != nil {
		t.Fatal(err)
	}
	run, err := tpl.NewRun(ctx, FileCopy)
	if err != nil {
		t.Fatal(err)
	}
	if err := tpl.Drop(ctx); err == nil || !strings.Contains(err.Error(), run) {
		t.Fatalf("Drop() = %v, want an error naming %s", err, run)
	}
	left, err := s.databases(ctx, tpl.Name)
	if err != nil || len(left) != 0 {
		t.Fatalf("left behind: %v (%v)", left, err)
	}
}

// DropLeftovers never runs while a Server is open anywhere, since that
// server's databases may be in use.
func TestDropLeftoversWaitsForOpenServers(t *testing.T) {
	ctx, s, tpl := openTemplate(t, testSetup)
	_, ran, err := DropLeftovers(ctx, DSN())
	if err != nil || ran {
		t.Fatalf("DropLeftovers ran beside an open server: ran %v, err %v", ran, err)
	}
	if left, err := s.databases(ctx, tpl.Name); err != nil || len(left) != 1 {
		t.Fatalf("template gone: %v (%v)", left, err)
	}
}

// With no Server open, DropLeftovers drops every Interlock database. Other
// test packages run in parallel and hold servers, so this only runs when it
// can take the lock; run it alone with -run DropLeftovers to be sure.
func TestDropLeftoversDropsDeadRuns(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	s, err := Open(ctx, DSN())
	if err != nil {
		t.Fatal(err)
	}
	tpl, err := s.NewTemplate(ctx, "CREATE TABLE t (id int)")
	if err != nil {
		t.Fatal(err)
	}
	run, err := tpl.NewRun(ctx, FileCopy)
	if err != nil {
		t.Fatal(err)
	}
	mustClose(t, s.Close(ctx)) // the process "dies": nothing is dropped
	dropped, ran, err := DropLeftovers(ctx, DSN())
	if err != nil {
		t.Fatal(err)
	}
	if !ran {
		// Clean up through a new server so the next run starts clean.
		s2, err := Open(ctx, DSN())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { mustClose(t, s2.Close(ctx)) }()
		_ = (&Template{s: s2, Name: tpl.Name}).Drop(ctx)
		t.Skip("another test process holds a server open")
	}
	if !slices.Contains(dropped, tpl.Name) || !slices.Contains(dropped, run) {
		t.Fatalf("dropped %v, want %s and %s", dropped, tpl.Name, run)
	}
}

// TestLockViews checks WaitingPIDs, BlockingPIDs and Locks on a real wait:
// one connection holds ACCESS SHARE in an open transaction, another asks for
// ACCESS EXCLUSIVE and waits.
func TestLockViews(t *testing.T) {
	ctx, s, tpl := openTemplate(t, testSetup)
	name, err := tpl.NewRun(ctx, WALLog)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { mustClose(t, tpl.DropRun(context.Background(), name)) })
	holder, _ := s.Connect(ctx, name, "holder")
	waiter, _ := s.Connect(ctx, name, "waiter")
	monitor, err := s.Connect(ctx, name, "monitor")
	if err != nil {
		t.Fatal(err)
	}
	hp, wp := holder.PgConn().PID(), waiter.PgConn().PID()

	if _, err := holder.Exec(ctx, "BEGIN; SELECT count(*) FROM orders"); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := waiter.Exec(ctx, "ALTER TABLE orders ADD COLUMN status text")
		done <- err
	}()

	deadline := time.Now().Add(5 * time.Second)
	for {
		w, err := WaitingPIDs(ctx, monitor, []uint32{hp, wp})
		if err != nil {
			t.Fatal(err)
		}
		if w[wp] {
			if w[hp] {
				t.Fatal("holder reported as waiting")
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("waiter never showed as waiting")
		}
		time.Sleep(2 * time.Millisecond)
	}

	blockers, err := BlockingPIDs(ctx, monitor, []uint32{wp, hp})
	if err != nil {
		t.Fatal(err)
	}
	if len(blockers[wp]) != 1 || blockers[wp][0] != hp || len(blockers[hp]) != 0 {
		t.Fatalf("blockers = %v, want waiter blocked by holder only", blockers)
	}

	locks, err := Locks(ctx, monitor, []uint32{hp, wp})
	if err != nil {
		t.Fatal(err)
	}
	var sawHeld, sawWaiting bool
	for _, l := range locks {
		if l.PID == hp && l.Relation == "orders" && l.Mode == "AccessShareLock" && l.Granted {
			sawHeld = true
		}
		if l.PID == wp && l.Relation == "orders" && l.Mode == "AccessExclusiveLock" && !l.Granted {
			sawWaiting = true
		}
	}
	if !sawHeld || !sawWaiting {
		t.Fatalf("locks = %+v, want holder's granted AccessShareLock and waiter's ungranted AccessExclusiveLock on orders", locks)
	}

	// Cancelling the waiter ends its statement with query_canceled.
	if err := CancelBackend(ctx, monitor, wp); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err == nil || !strings.Contains(err.Error(), "57014") {
		t.Fatalf("waiter error = %v, want SQLSTATE 57014", err)
	}
	holder.Close(ctx)
	waiter.Close(ctx)
	monitor.Close(ctx)
}

// mustClose reports a failed cleanup: a database left behind would quietly
// change later tests.
func mustClose(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Errorf("cleanup: %v", err)
	}
}

// An interrupt during setup still drops the half-built template: the drop
// must not run on the cancelled context.
func TestInterruptedSetupDropsTheTemplate(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, DSN())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { mustClose(t, s.Close(context.Background())) })
	name := LeftoverPrefix + "interrupted_" + randomSuffix()
	old := templateName
	templateName = func() string { return name }
	t.Cleanup(func() { templateName = old })

	cctx, cancel := context.WithCancel(ctx)
	time.AfterFunc(time.Second, cancel)
	if _, err := s.NewTemplate(cctx, "SELECT pg_sleep(10)"); !errors.Is(err, context.Canceled) || errors.Is(err, ErrDropFailed) {
		t.Fatalf("NewTemplate() = %v, want the cancel and no drop error", err)
	}
	if left, err := s.databases(ctx, name); err != nil || len(left) != 0 {
		t.Fatalf("left behind: %v (%v)", left, err)
	}
}

// A drop that fails is tagged, wherever it fails, so an interrupted run
// never reports its databases dropped.
func TestFailedDropIsTagged(t *testing.T) {
	ctx, _, tpl := openTemplate(t, "CREATE TABLE t (id int)")
	done, cancel := context.WithCancel(ctx)
	cancel()
	if err := tpl.Drop(done); !errors.Is(err, ErrDropFailed) {
		t.Fatalf("Drop on a cancelled context = %v, want ErrDropFailed", err)
	}
}
