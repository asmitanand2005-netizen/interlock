// Package probe measures how long each migration statement holds its lock,
// instead of trusting the workload file or guessing from the SQL.
//
// A statement that only changes the catalog holds its lock for an instant
// (hold: brief). One that reads or rewrites a table holds it for as long as
// the table is big (hold: long). The size of the test data does not matter:
// the probe looks at what kind of work the statement did, not how long it
// took. It runs every statement in order, alone, on a copy of the
// workload's template, and compares two things before and after:
//
//   - pg_relation_filenode: a new file means the relation was rewritten;
//   - the scan counters in pg_stat_user_tables: a higher count means a
//     table was scanned. An empty table counts too, since the scan starts
//     before it finds nothing.
//
// Every user table counts, not only the one named in the statement: a
// foreign key scans the referencing table under a lock on both.
//
// Known limits:
//
//   - time spent on neither (pg_sleep, a slow function over no table) is
//     not seen;
//   - a DML statement that reaches many rows through an index is measured
//     brief, a join over two whole tables included: the counters say how it
//     read, and a backfill batch is meant to be small. Its lock lets reads
//     and writes through either way;
//   - a batch inside a DO block is measured long, since the block is judged
//     as DDL.
package probe

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/asmitanand2005-netizen/interlock/internal/pg"
	"github.com/asmitanand2005-netizen/interlock/internal/workload"
)

// Hold is the measured hold of one migration statement, next to what the
// workload states and what the engine would guess from the SQL.
type Hold struct {
	Statement int    `json:"statement"` // 1-based
	SQL       string `json:"sql"`
	Stated    string `json:"stated,omitempty"`   // the workload's hold, "" when it states none
	Guess     string `json:"guess"`              // workload.GuessHold
	Measured  string `json:"measured,omitempty"` // "" when the statement could not be probed
	Why       string `json:"why"`                // what was seen, or why it could not be probed
}

// Used is the hold the engine runs with: the measured one, or, for a
// statement that could not be probed, the stated one, then the guess.
func (h Hold) Used() string {
	switch {
	case h.Measured != "":
		return h.Measured
	case h.Stated != "":
		return h.Stated
	}
	return h.Guess
}

// Disagrees reports whether the workload states a hold that the measurement
// contradicts.
func (h Hold) Disagrees() bool {
	return h.Stated != "" && h.Measured != "" && h.Stated != h.Measured
}

// relation is one user table, index or materialized view before or after a
// statement.
type relation struct {
	name     string
	filenode uint32
	seqScans int64
	idxScans int64
}

// Measure probes every migration statement of w on a copy of tpl, each with
// the earlier ones already applied and committed. (A safe SET NOT NULL is
// brief only because an earlier statement validated a CHECK.) A statement
// that fails is reported as not probed, and so is every later one, since
// the database no longer is what the migration would see.
func Measure(ctx context.Context, srv *pg.Server, tpl *pg.Template, w *workload.Workload) (holds []Hold, err error) {
	if len(w.Migration.Statements) == 0 {
		return nil, nil
	}
	db, err := tpl.NewRun(ctx, pg.FileCopy)
	if err != nil {
		return nil, fmt.Errorf("probe: %w", err)
	}
	defer func() {
		if derr := tpl.DropRun(context.WithoutCancel(ctx), db); derr != nil {
			err = errors.Join(err, fmt.Errorf("probe: %w", derr))
		}
	}()
	conn, err := srv.Connect(ctx, db, "interlock:probe")
	if err != nil {
		return nil, fmt.Errorf("probe: %w", err)
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	if err := prepare(ctx, conn, w); err != nil {
		return nil, fmt.Errorf("probe: %w", err)
	}

	for i, s := range w.Migration.Statements {
		if workload.LocksThroughout(s.SQL) {
			return nil, fmt.Errorf("migration statement %d (%s) blocks the app for as long as it works, and PostgreSQL runs it only outside a transaction, so the engine cannot pause it to show that; this workload cannot be explored", i+1, strings.TrimSpace(s.SQL))
		}
	}
	failed := 0
	for i, s := range w.Migration.Statements {
		h := Hold{Statement: i + 1, SQL: strings.TrimSpace(s.SQL), Stated: s.Hold, Guess: workload.GuessHold(s.SQL)}
		if failed > 0 {
			h.Why = fmt.Sprintf("not probed: statement %d failed", failed)
			holds = append(holds, h)
			continue
		}
		before, err := relations(ctx, conn)
		if err != nil {
			return nil, fmt.Errorf("probe: %w", err)
		}
		strong, err := apply(ctx, conn, h.SQL)
		if err != nil {
			if ctx.Err() != nil || conn.IsClosed() {
				return nil, fmt.Errorf("probe statement %d: %w", i+1, err)
			}
			failed = i + 1
			h.Why = "not probed: " + err.Error()
			holds = append(holds, h)
			continue
		}
		after, err := relations(ctx, conn)
		if err != nil {
			return nil, fmt.Errorf("probe: %w", err)
		}
		h.Measured, h.Why = judge(h.SQL, before, after, strong)
		holds = append(holds, h)
	}
	return holds, nil
}

// Apply returns a copy of w whose migration statements carry the holds the
// engine should run with. w itself is not changed.
func Apply(w *workload.Workload, holds []Hold) *workload.Workload {
	out := *w
	out.Migration.Statements = slices.Clone(w.Migration.Statements)
	for _, h := range holds {
		out.Migration.Statements[h.Statement-1].Hold = h.Used()
	}
	return &out
}

// prepare applies the migration's settings and checks that the server
// counts scans at all: without track_counts every statement would look brief.
func prepare(ctx context.Context, conn *pgx.Conn, w *workload.Workload) error {
	ctx, cancel := pg.Bounded(ctx)
	defer cancel()
	for k, v := range w.Migration.Settings {
		if k == "lock_timeout" {
			continue // nothing to wait for: the probe is alone
		}
		if _, err := conn.Exec(ctx, "SELECT set_config($1, $2, false)", k, v); err != nil {
			return fmt.Errorf("setting %s: %w", k, err)
		}
	}
	var on string
	if err := conn.QueryRow(ctx, "SHOW track_counts").Scan(&on); err != nil {
		return err
	}
	if on != "on" {
		return errors.New("track_counts is off, so scans are not counted and hold cannot be measured")
	}
	return nil
}

// apply runs one statement as the engine would: in its own transaction, or
// outside one when PostgreSQL requires that. It reports whether, before
// committing, the statement held a table lock stronger than ROW EXCLUSIVE:
// one that blocks writers, taken by the statement itself or by a function
// it calls.
func apply(ctx context.Context, conn *pgx.Conn, sql string) (strong bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, pg.SetupTimeout)
	defer cancel()
	if workload.NoTransaction(sql) {
		_, err := conn.Exec(ctx, sql)
		return false, err
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }() // after Commit it does nothing
	if isDML(sql) {
		// On the tiny tables of a fixture the planner reads a whole table
		// even for a batch by primary key. With sequential scans priced out
		// it uses the index when one fits, as it would on a big table, and a
		// scan that still happens is one the statement cannot avoid.
		if _, err := tx.Exec(ctx, "SET LOCAL enable_seqscan = off"); err != nil {
			return false, err
		}
	}
	if _, err := tx.Exec(ctx, sql); err != nil {
		return false, err
	}
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM pg_locks l JOIN pg_class c ON c.oid = l.relation
		WHERE l.pid = pg_backend_pid() AND l.granted AND c.relkind IN ('r', 'p', 'm')
		  AND l.mode IN ('ShareUpdateExclusiveLock', 'ShareLock', 'ShareRowExclusiveLock', 'ExclusiveLock', 'AccessExclusiveLock'))`).Scan(&strong); err != nil {
		return false, err
	}
	return strong, tx.Commit(ctx)
}

// relations reads every user table, index and materialized view, keyed by
// oid, this session's temporary ones included. The first query sends this session's pending counters to the shared
// statistics; without it they arrive up to a minute late.
func relations(ctx context.Context, conn *pgx.Conn) (map[uint32]relation, error) {
	ctx, cancel := pg.Bounded(ctx)
	defer cancel()
	if _, err := conn.Exec(ctx, "SELECT pg_stat_force_next_flush()"); err != nil {
		return nil, err
	}
	rows, err := conn.Query(ctx, `
		SELECT c.oid, c.relname, coalesce(pg_relation_filenode(c.oid), 0),
		       coalesce(s.seq_scan, 0), coalesce(s.idx_scan, 0)
		FROM pg_class c
		JOIN pg_namespace n ON n.oid = c.relnamespace
		LEFT JOIN pg_stat_user_tables s ON s.relid = c.oid
		WHERE c.relkind IN ('r', 'm', 'i') AND n.nspname NOT IN ('pg_catalog', 'information_schema')
		  AND n.nspname NOT LIKE 'pg\_toast%' AND (n.nspname NOT LIKE 'pg\_temp%' OR n.oid = pg_my_temp_schema())`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[uint32]relation{}
	for rows.Next() {
		var oid uint32
		var r relation
		if err := rows.Scan(&oid, &r.name, &r.filenode, &r.seqScans, &r.idxScans); err != nil {
			return nil, err
		}
		out[oid] = r
	}
	return out, rows.Err()
}

// judge turns what changed into a hold and a reason. Relations the
// statement created or dropped are not compared. strong says the statement
// held a lock that blocks writers.
func judge(sql string, before, after map[uint32]relation, strong bool) (hold, why string) {
	if workload.NoTransaction(sql) {
		return workload.HoldBrief, "runs outside a transaction, so it is one step whatever it reads"
	}
	norm := workload.Normalize(sql)
	if strings.HasPrefix(norm, "ANALYZE") {
		// It samples the table while holding SHARE UPDATE EXCLUSIVE, and
		// sampling moves none of the counters read here.
		return workload.HoldLong, "samples the table"
	}
	// TRUNCATE gives the table a new, empty file, and rebuilds its indexes
	// over no rows: the counters cannot tell that from a rewrite of an empty
	// table, so only scans count (a trigger's, say).
	truncate := strings.HasPrefix(norm, "TRUNCATE")
	// Index reads by DML pass by the app's reads and writes; under a lock
	// that blocks writers (a function's LOCK TABLE, say) they do not.
	dmlShortcut := isDML(sql) && !strong
	var scanned, rewritten []string
	for oid, b := range before {
		a, ok := after[oid]
		if !ok {
			continue
		}
		if a.filenode != b.filenode {
			if truncate {
				continue // the emptied table and its rebuilt indexes
			}
			rewritten = append(rewritten, b.name)
		}
		if a.seqScans > b.seqScans || (!dmlShortcut && a.idxScans > b.idxScans) {
			// An index scan counts for DDL only: the one DDL that reads
			// through an index is a foreign key check, and it reads every row.
			scanned = append(scanned, b.name)
		}
	}
	switch {
	case len(rewritten) > 0:
		return workload.HoldLong, "rewrote " + list(rewritten)
	case len(scanned) > 0:
		return workload.HoldLong, "scanned " + list(scanned)
	case truncate:
		return workload.HoldBrief, "empties the table without reading it"
	}
	return workload.HoldBrief, "no scan and no rewrite"
}

func list(names []string) string {
	slices.Sort(names)
	return strings.Join(names, ", ")
}

// isDML reports whether sql reads or writes rows through the planner, as a
// backfill does.
func isDML(sql string) bool {
	word, _, _ := strings.Cut(workload.Normalize(sql), " ")
	return slices.Contains([]string{"INSERT", "UPDATE", "DELETE", "MERGE", "WITH", "SELECT"}, word)
}
