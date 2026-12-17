package pg

import (
	"context"
	"strings"
	"testing"
	"time"
)

const testSetup = `
CREATE TABLE orders (id bigserial PRIMARY KEY, user_id int NOT NULL, total numeric);
INSERT INTO orders (user_id, total) SELECT g % 100, g FROM generate_series(1, 1000) g;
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

// TestRunsStartFromTheTemplate checks the reset idea: a change in one run
// database never shows up in the next one.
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

// TestFingerprintSeesChanges checks that each kind of change alters the
// fingerprint, so equal fingerprints really mean equal databases.
func TestFingerprintSeesChanges(t *testing.T) {
	ctx, s, tpl := openTemplate(t, testSetup)
	changes := []string{
		"UPDATE orders SET total = total + 1 WHERE id = 5",
		"ALTER TABLE orders ADD COLUMN status text",
		"CREATE INDEX orders_user_idx ON orders (user_id)",
		"ALTER TABLE orders ADD CONSTRAINT positive CHECK (total > 0) NOT VALID",
		"ALTER TABLE orders ALTER COLUMN total TYPE bigint",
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
