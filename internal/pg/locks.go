package pg

import (
	"context"
	"sort"

	"github.com/jackc/pgx/v5"
)

// WaitingPIDs returns which of pids are waiting for a lock right now: they
// have at least one row in pg_locks with granted = false.
//
// We read pg_locks, not pg_stat_activity.wait_event_type. When a holder
// commits, PostgreSQL grants the waiter's lock inside the holder's COMMIT,
// before COMMIT returns to us, so pg_locks.granted is already true. The
// waiter's wait_event_type is cleared only when the waiter process next gets
// CPU time, which can be a moment later. Reading granted removes that race.
func WaitingPIDs(ctx context.Context, conn *pgx.Conn, pids []uint32) (map[uint32]bool, error) {
	ctx, cancel := Bounded(ctx)
	defer cancel()
	rows, err := conn.Query(ctx,
		`SELECT DISTINCT pid FROM pg_locks WHERE NOT granted AND pid = ANY($1)`, pids)
	if err != nil {
		return nil, err
	}
	waiting := map[uint32]bool{}
	for rows.Next() {
		var pid uint32
		if err := rows.Scan(&pid); err != nil {
			return nil, err
		}
		waiting[pid] = true
	}
	return waiting, rows.Err()
}

// BlockingPIDs returns pg_blocking_pids for each of pids. pg_blocking_pids
// lists both hard blockers (a granted conflicting lock) and soft ones (a
// conflicting request ahead in the wait queue), which is exactly how an
// insert queued behind a waiting ALTER shows up.
func BlockingPIDs(ctx context.Context, conn *pgx.Conn, pids []uint32) (map[uint32][]uint32, error) {
	ctx, cancel := Bounded(ctx)
	defer cancel()
	rows, err := conn.Query(ctx,
		`SELECT p, pg_blocking_pids(p) FROM unnest($1::int[]) AS p`, pids)
	if err != nil {
		return nil, err
	}
	out := map[uint32][]uint32{}
	for rows.Next() {
		var pid uint32
		var blockers []uint32
		if err := rows.Scan(&pid, &blockers); err != nil {
			return nil, err
		}
		sort.Slice(blockers, func(i, j int) bool { return blockers[i] < blockers[j] })
		out[pid] = blockers
	}
	return out, rows.Err()
}

// Lock is one row of pg_locks, with the relation's name in place of its OID.
type Lock struct {
	PID      uint32
	LockType string // relation, transactionid, virtualxid, ...
	Relation string // empty unless LockType is relation; schema-qualified outside public (and outside temp schemas, whose number varies by backend), so same-named tables stay apart
	Mode     string // e.g. AccessShareLock
	Granted  bool
}

// Locks returns the relation locks held or requested by pids on user tables
// and indexes, plus every ungranted lock of any type. A relation created in
// a transaction that has not committed is not in the monitor's pg_class
// yet; its locks are kept, named "oid:<oid>", rather than dropped. A
// waited-for relation outside this database (a shared catalog has database
// 0) is named "db<database>:<oid>". conn must be connected
// to the run database, since relation names are looked up in its pg_class.
// System catalog locks are left out: DDL touches many of them and they are
// not part of any story Interlock tells.
func Locks(ctx context.Context, conn *pgx.Conn, pids []uint32) ([]Lock, error) {
	ctx, cancel := Bounded(ctx)
	defer cancel()
	rows, err := conn.Query(ctx, `
		SELECT l.pid, l.locktype,
		       CASE WHEN l.locktype <> 'relation' THEN ''
		            WHEN l.database <> (SELECT oid FROM pg_database WHERE datname = current_database())
		                 THEN 'db' || l.database || ':' || l.relation
		            WHEN c.oid IS NULL THEN 'oid:' || l.relation
		            ELSE `+relationNameSQL+` END,
		       l.mode, l.granted
		FROM pg_locks l
		LEFT JOIN pg_class c ON c.oid = l.relation AND l.database = (SELECT oid FROM pg_database WHERE datname = current_database())
		LEFT JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE l.pid = ANY($1)
		  AND (NOT l.granted OR (l.locktype = 'relation'
		       AND l.database = (SELECT oid FROM pg_database WHERE datname = current_database())
		       AND (n.nspname IS NULL OR n.nspname NOT IN ('pg_catalog', 'information_schema', 'pg_toast'))))`,
		pids)
	if err != nil {
		return nil, err
	}
	var locks []Lock
	for rows.Next() {
		var l Lock
		if err := rows.Scan(&l.PID, &l.LockType, &l.Relation, &l.Mode, &l.Granted); err != nil {
			return nil, err
		}
		locks = append(locks, l)
	}
	return locks, rows.Err()
}

// CancelBackend asks PostgreSQL to cancel the statement running on pid. A
// statement waiting for a lock fails with SQLSTATE 57014 (query_canceled).
func CancelBackend(ctx context.Context, conn *pgx.Conn, pid uint32) error {
	ctx, cancel := Bounded(ctx)
	defer cancel()
	_, err := conn.Exec(ctx, `SELECT pg_cancel_backend($1)`, pid)
	return err
}
