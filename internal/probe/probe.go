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
	"github.com/jackc/pgx/v5/pgconn"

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
// statement that could not be probed, the stated one. "" when there is
// neither: the guess is only ever shown, never run with.
func (h Hold) Used() string {
	if h.Measured != "" {
		return h.Measured
	}
	return h.Stated
}

// Unknown returns an error for the first statement whose hold the engine
// would need and has not got: it could not be measured, and the workload
// does not state it. Running such a statement on a guess could pass a
// migration that stalls the app. A statement in the group needs none, since
// the group's transaction is what holds its locks.
func Unknown(w *workload.Workload, holds []Hold) error {
	for _, h := range holds {
		if h.Used() == "" && !slices.Contains(w.Migration.Group, h.Statement) {
			return fmt.Errorf("migration statement %d (%s): how long it holds its lock could not be measured, and a guess could pass a migration that stalls the app: %s. State hold: brief or hold: long for it (a migration.file has no place for that, so list its statements in the workload instead)", h.Statement, h.SQL, strings.TrimPrefix(h.Why, "not probed: "))
		}
	}
	return nil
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
// the database no longer is what the migration would see. Two that fail only
// because of how they are probed do not stop the later ones: a CALL that
// commits inside itself, and a statement that needs the rest of its group
// (see measurePass).
func Measure(ctx context.Context, srv *pg.Server, tpl *pg.Template, w *workload.Workload) (holds []Hold, err error) {
	if len(w.Migration.Statements) == 0 {
		return nil, nil
	}
	for i, s := range w.Migration.Statements {
		if workload.LocksThroughout(s.SQL) {
			return nil, fmt.Errorf("migration statement %d (%s) blocks the app for as long as it works, and PostgreSQL runs it only outside a transaction, so the engine cannot pause it to show that; this workload cannot be explored", i+1, strings.TrimSpace(s.SQL))
		}
	}
	if holds, err = measurePass(ctx, srv, tpl, w, nil); err != nil {
		return nil, err
	}
	// An app session that changes the schema can change what a migration
	// statement must do (dropping the CHECK that lets SET NOT NULL skip its
	// scan, say). Each statement is measured again after the app's DDL, and
	// a hold long either way is long: the search may meet either state.
	ddl := appDDL(w)
	if len(ddl) == 0 {
		return holds, nil
	}
	again, err := measurePass(ctx, srv, tpl, w, ddl)
	if err != nil {
		return nil, err
	}
	for i := range holds {
		if i < len(again) && again[i].Measured == workload.HoldLong && holds[i].Measured == workload.HoldBrief {
			holds[i].Measured = workload.HoldLong
			holds[i].Why = "after an app session's schema change, " + again[i].Why
		}
	}
	return holds, nil
}

// appDDL lists the app sessions' schema changes, in session order.
func appDDL(w *workload.Workload) []string {
	var out []string
	for _, name := range w.SessionNames() {
		for _, s := range w.Sessions[name].Statements {
			switch word, _, _ := strings.Cut(workload.Normalize(s), " "); word {
			case "ALTER", "CREATE", "DROP":
				out = append(out, s)
			}
		}
	}
	return out
}

// fresh opens a new copy of the template with the migration's settings,
// pre applied (each in its own transaction; one that fails is skipped) and
// then the migration's first upto statements.
func fresh(ctx context.Context, srv *pg.Server, tpl *pg.Template, w *workload.Workload, pre []string, upto int) (*pgx.Conn, func(), error) {
	db, err := tpl.NewRun(ctx, pg.FileCopy)
	if err != nil {
		return nil, nil, err
	}
	conn, err := srv.Connect(ctx, db, "interlock:probe")
	if err != nil {
		_ = tpl.DropRun(context.WithoutCancel(ctx), db)
		return nil, nil, err
	}
	done := func() {
		_ = conn.Close(context.WithoutCancel(ctx))
		_ = tpl.DropRun(context.WithoutCancel(ctx), db)
	}
	if err := prepare(ctx, conn, w); err != nil {
		done()
		return nil, nil, err
	}
	for _, s := range pre {
		if _, err := apply(ctx, conn, s); err != nil && (ctx.Err() != nil || conn.IsClosed()) {
			done()
			return nil, nil, err
		}
	}
	if err := applyFirst(ctx, conn, w.Migration, upto); err != nil {
		done()
		return nil, nil, err
	}
	return conn, done, nil
}

// applyFirst applies the migration's first upto statements, each in its own
// transaction, but a group that is wholly among them in one, as it will
// run. (A group cut short by upto has its statements measured one by one,
// so there they are applied one by one as well.)
func applyFirst(ctx context.Context, conn *pgx.Conn, m workload.Migration, upto int) error {
	for i := 0; i < upto; i++ {
		if n := len(m.Group); n > 0 && i+1 == m.Group[0] && m.Group[n-1] <= upto {
			if err := applyGroup(ctx, conn, m); err != nil {
				return err
			}
			i = m.Group[n-1] - 1
			continue
		}
		_, err := apply(ctx, conn, m.Statements[i].SQL)
		if commitsInside(err) {
			err = applyAlone(ctx, conn, m.Statements[i].SQL)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// applyGroup runs the migration's group in one transaction and commits it.
func applyGroup(ctx context.Context, conn *pgx.Conn, m workload.Migration) error {
	ctx, cancel := context.WithTimeout(ctx, pg.SetupTimeout)
	defer cancel()
	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }() // after Commit it does nothing
	for _, n := range m.Group {
		if _, err := tx.Exec(ctx, m.Statements[n-1].SQL); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// applyAlone runs one statement outside a transaction block.
func applyAlone(ctx context.Context, conn *pgx.Conn, sql string) error {
	ctx, cancel := context.WithTimeout(ctx, pg.SetupTimeout)
	defer cancel()
	_, err := conn.Exec(ctx, sql)
	return err
}

// commitsInside reports whether a statement failed because it commits or
// rolls back inside itself (a CALL or a DO block), which PostgreSQL allows
// only outside a transaction block.
func commitsInside(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "2D000" // invalid_transaction_termination
}

// measurePass probes every migration statement on a fresh copy with pre
// applied first.
//
// Each statement is measured in a transaction of its own. Two kinds of
// statement cannot run that way although the migration is sound. One that
// commits inside itself runs outside a transaction instead, and is left
// unmeasured. One that needs what an earlier statement of its group left
// only until COMMIT (an ON COMMIT DROP table, say) leaves its whole group
// unmeasured; the later statements are measured on a copy where the group
// ran as one transaction.
func measurePass(ctx context.Context, srv *pg.Server, tpl *pg.Template, w *workload.Workload, pre []string) (holds []Hold, err error) {
	conn, done, err := fresh(ctx, srv, tpl, w, pre, 0)
	if err != nil {
		return nil, fmt.Errorf("probe: %w", err)
	}
	defer func() { done() }() // done changes when a group is run again as one
	failed := 0
	skip := 0      // statements up to this one ran with their group
	var why string // why they were not measured
	for i, s := range w.Migration.Statements {
		h := Hold{Statement: i + 1, SQL: strings.TrimSpace(s.SQL), Stated: s.Hold, Guess: workload.GuessHold(s.SQL)}
		if failed > 0 {
			h.Why = fmt.Sprintf("not probed: statement %d failed", failed)
			holds = append(holds, h)
			continue
		}
		if i < skip {
			h.Why = why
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
			h.Why = "not probed: " + err.Error()
			switch g := w.Migration.Group; {
			case slices.Contains(g, i+1):
				// Does the group run as one, though this does not run alone?
				last := g[len(g)-1]
				next, nextDone, gerr := fresh(ctx, srv, tpl, w, pre, last)
				if gerr == nil {
					done()
					conn, done = next, nextDone
					skip, why = last, fmt.Sprintf("not probed: statement %d runs only together with its group", i+1)
					break
				}
				if ctx.Err() != nil {
					return nil, fmt.Errorf("probe statement %d: %w", i+1, gerr)
				}
				failed = i + 1
			case commitsInside(err) && applyAlone(ctx, conn, h.SQL) == nil:
				// It has run; only its own hold stays unknown.
			default:
				failed = i + 1
			}
			holds = append(holds, h)
			continue
		}
		after, err := relations(ctx, conn)
		if err != nil {
			return nil, fmt.Errorf("probe: %w", err)
		}
		var scanned []string
		h.Measured, h.Why, scanned = judge(h.SQL, before, after, len(strong) > 0)
		// A statement that read one table and holds a strong lock on
		// another may take that lock only after reading (a DO block that
		// checks data, then alters a table). Which came first is seen by
		// pausing the read and looking at what is already held.
		if len(scanned) > 0 && len(strong) > 0 && !overlaps(scanned, strong) {
			held, err := heldWhileReading(ctx, srv, tpl, w, pre, i, scanned, strong)
			if err != nil {
				return nil, fmt.Errorf("probe statement %d: %w", i+1, err)
			}
			if !held {
				h.Measured = workload.HoldBrief
				h.Why = fmt.Sprintf("reads %s before it locks %s, and the read holds no lock that blocks the app", list(scanned), list(strong))
			}
		}
		holds = append(holds, h)
	}
	return holds, nil
}

func overlaps(a, b []string) bool {
	return slices.ContainsFunc(a, func(s string) bool { return slices.Contains(b, s) })
}

// heldWhileReading replays the migration up to statement i on a fresh copy,
// then runs it, in a transaction that is rolled back, with each table it
// read locked by a second session, so it pauses at that read. It reports
// whether, paused at some read, the statement already held one of its
// strong locks: then the lock is held while it reads, a long hold.
func heldWhileReading(ctx context.Context, srv *pg.Server, tpl *pg.Template, w *workload.Workload, pre []string, i int, scanned, strong []string) (bool, error) {
	for _, table := range scanned {
		held, err := pauseAt(ctx, srv, tpl, w, pre, i, table, strong)
		if err != nil || held {
			return held, err
		}
	}
	return false, nil
}

func pauseAt(ctx context.Context, srv *pg.Server, tpl *pg.Template, w *workload.Workload, pre []string, i int, table string, strong []string) (bool, error) {
	conn, done, err := fresh(ctx, srv, tpl, w, pre, i)
	if err != nil {
		return false, err
	}
	defer done()
	gate, err := srv.Connect(ctx, conn.Config().Database, "interlock:probe-gate")
	if err != nil {
		return false, err
	}
	defer func() { _ = gate.Close(context.WithoutCancel(ctx)) }()
	bctx, cancel := pg.Bounded(ctx)
	defer cancel()
	if _, err := gate.Exec(bctx, "BEGIN"); err != nil {
		return false, err
	}
	if _, err := gate.Exec(bctx, "LOCK TABLE "+pgx.Identifier{table}.Sanitize()+" IN ACCESS EXCLUSIVE MODE"); err != nil {
		// Another session's temporary table, say: the read cannot be
		// paused, so the hold stays long.
		return true, nil
	}
	var pid uint32
	if err := conn.QueryRow(bctx, "SELECT pg_backend_pid()").Scan(&pid); err != nil {
		return false, err
	}
	if _, err := conn.Exec(bctx, "BEGIN"); err != nil {
		return false, err
	}
	ran := make(chan error, 1)
	go func() { _, err := conn.Exec(bctx, w.Migration.Statements[i].SQL); ran <- err }()
	held := false
	for {
		var waiting bool
		var got []string
		err := gate.QueryRow(bctx, `
			SELECT EXISTS (SELECT 1 FROM pg_locks WHERE pid = $1 AND NOT granted),
			       coalesce(array_agg(c.relname) FILTER (WHERE l.granted AND l.mode IN
			         ('ShareUpdateExclusiveLock', 'ShareLock', 'ShareRowExclusiveLock', 'ExclusiveLock', 'AccessExclusiveLock')), '{}')
			FROM pg_locks l JOIN pg_class c ON c.oid = l.relation WHERE l.pid = $1`, pid).Scan(&waiting, &got)
		if err != nil {
			return false, err
		}
		if waiting {
			held = overlaps(got, strong)
			break
		}
		select {
		case err := <-ran:
			// It finished without reading the gated table: no pause, so
			// nothing to learn from this table. Its own outcome does not
			// matter; it is rolled back.
			_ = err
			_, _ = gate.Exec(bctx, "ROLLBACK")
			_, _ = conn.Exec(context.WithoutCancel(ctx), "ROLLBACK")
			return false, nil
		case <-bctx.Done():
			return false, bctx.Err()
		default:
		}
	}
	if _, err := gate.Exec(bctx, "ROLLBACK"); err != nil {
		return false, err
	}
	runErr := <-ran
	_ = runErr // rolled back below; its outcome does not matter
	_, _ = conn.Exec(context.WithoutCancel(ctx), "ROLLBACK")
	return held, nil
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
func apply(ctx context.Context, conn *pgx.Conn, sql string) (strong []string, err error) {
	ctx, cancel := context.WithTimeout(ctx, pg.SetupTimeout)
	defer cancel()
	if workload.NoTransaction(sql) {
		_, err := conn.Exec(ctx, sql)
		return nil, err
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }() // after Commit it does nothing
	if isDML(sql) {
		// On the tiny tables of a fixture the planner reads a whole table
		// even for a batch by primary key. With sequential scans priced out
		// it uses the index when one fits, as it would on a big table, and a
		// scan that still happens is one the statement cannot avoid.
		if _, err := tx.Exec(ctx, "SET LOCAL enable_seqscan = off"); err != nil {
			return nil, err
		}
	}
	if _, err := tx.Exec(ctx, sql); err != nil {
		return nil, err
	}
	if err := tx.QueryRow(ctx, `
		SELECT coalesce(array_agg(DISTINCT c.relname), '{}') FROM pg_locks l JOIN pg_class c ON c.oid = l.relation
		WHERE l.pid = pg_backend_pid() AND l.granted AND c.relkind IN ('r', 'p', 'm')
		  AND l.mode IN ('ShareUpdateExclusiveLock', 'ShareLock', 'ShareRowExclusiveLock', 'ExclusiveLock', 'AccessExclusiveLock')`).Scan(&strong); err != nil {
		return nil, err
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
func judge(sql string, before, after map[uint32]relation, strong bool) (hold, why string, scannedOnly []string) {
	if workload.NoTransaction(sql) {
		return workload.HoldBrief, "runs outside a transaction, so it is one step whatever it reads", nil
	}
	norm := workload.Normalize(sql)
	if strings.HasPrefix(norm, "ANALYZE") {
		// It samples the table while holding SHARE UPDATE EXCLUSIVE, and
		// sampling moves none of the counters read here.
		return workload.HoldLong, "samples the table", nil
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
		return workload.HoldLong, "rewrote " + list(rewritten), nil
	case len(scanned) > 0:
		return workload.HoldLong, "scanned " + list(scanned), scanned
	case truncate:
		return workload.HoldBrief, "empties the table without reading it", nil
	}
	return workload.HoldBrief, "no scan and no rewrite", nil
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
