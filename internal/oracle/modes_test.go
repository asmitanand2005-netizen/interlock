package oracle

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/asmitanand2005-netizen/interlock/internal/pg"
)

func TestConflictsIsSymmetric(t *testing.T) {
	for _, a := range Modes {
		if !Conflicts(AccessExclusive, a) {
			t.Errorf("ACCESS EXCLUSIVE must conflict with %s", a)
		}
		for _, b := range Modes {
			if Conflicts(a, b) != Conflicts(b, a) {
				t.Errorf("Conflicts(%s, %s) != Conflicts(%s, %s)", a, b, b, a)
			}
		}
	}
	if Conflicts(AccessShare, RowExclusive) || Conflicts(Share, Share) || !Conflicts(RowExclusive, Share) {
		t.Error("spot checks against the docs table failed")
	}
	if Conflicts("ExclusiveLock", "unknown") || Conflicts("unknown", AccessExclusive) {
		t.Error("an unknown mode must conflict with nothing")
	}
}

func TestModeName(t *testing.T) {
	for in, want := range map[string]string{
		AccessExclusive:      "ACCESS EXCLUSIVE",
		ShareUpdateExclusive: "SHARE UPDATE EXCLUSIVE",
		Share:                "SHARE",
	} {
		if got := ModeName(in); got != want {
			t.Errorf("ModeName(%s) = %q, want %q", in, got, want)
		}
	}
}

// The matrix is checked against a real PostgreSQL 16: one session takes
// mode a with LOCK TABLE, another asks for mode b with NOWAIT, and 55P03
// means they conflict. All 64 pairs.
func TestConflictsMatchPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	srv, err := pg.Open(ctx, pg.DSN())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = srv.Close(context.Background()) }()
	tpl, err := srv.NewTemplate(ctx, "CREATE TABLE t (id int)")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tpl.Drop(context.Background()) }()
	db, err := tpl.NewRun(ctx, pg.FileCopy)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tpl.DropRun(context.Background(), db) }()
	a, err := srv.Connect(ctx, db, "a")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = a.Close(context.Background()) }()
	b, err := srv.Connect(ctx, db, "b")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close(context.Background()) }()

	exec := func(c interface {
		PgConn() *pgconn.PgConn
	}, sql string) error {
		_, err := c.PgConn().Exec(ctx, sql).ReadAll()
		return err
	}
	for _, ma := range Modes {
		for _, mb := range Modes {
			if err := exec(a, "BEGIN; LOCK TABLE t IN "+ModeName(ma)+" MODE"); err != nil {
				t.Fatal(err)
			}
			err := exec(b, "BEGIN; LOCK TABLE t IN "+ModeName(mb)+" MODE NOWAIT")
			var pgErr *pgconn.PgError
			conflict := errors.As(err, &pgErr) && pgErr.Code == "55P03"
			if err != nil && !conflict {
				t.Fatal(err)
			}
			if conflict != Conflicts(ma, mb) {
				t.Errorf("%s then %s: PostgreSQL conflict = %t, matrix = %t", ma, mb, conflict, Conflicts(ma, mb))
			}
			for _, c := range []interface{ PgConn() *pgconn.PgConn }{a, b} {
				if err := exec(c, "ROLLBACK"); err != nil {
					t.Fatal(fmt.Errorf("rollback: %w", err))
				}
			}
		}
	}
}
