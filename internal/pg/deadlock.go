package pg

import (
	"context"
	"regexp"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
)

// DeadlockWait is one line of a deadlock error's DETAIL. When PostgreSQL
// breaks a deadlock it raises 40P01 in the victim, and the DETAIL lists the
// whole cycle it found, one waiting process per line:
//
//	Process 81 waits for AccessExclusiveLock on relation 16385 of database 16384; blocked by process 82.
//	Process 82 waits for RowExclusiveLock on relation 16390 of database 16384; blocked by process 81.
//
// The cycle is therefore known from the error alone, even when no poll saw
// it before PostgreSQL broke it.
type DeadlockWait struct {
	PID     uint32 // the waiting backend
	Blocker uint32 // the backend it waits for
	Mode    string // e.g. AccessExclusiveLock, as in pg_locks
	// LockType is "relation" for a relation lock; otherwise the first word
	// of PostgreSQL's description ("transaction", "tuple", ...).
	LockType string
	RelOID   uint32 // the relation's OID when LockType is relation
}

var (
	deadlockLineRE   = regexp.MustCompile(`^Process (\d+) waits for (\w+) on (.+); blocked by process (\d+)\.$`)
	relationTargetRE = regexp.MustCompile(`^relation (\d+) of database \d+$`)
)

// ParseDeadlock reads a 40P01 DETAIL. Lines it does not recognise are
// skipped, so a server whose messages are not in English (lc_messages)
// yields nothing and the caller falls back to what it polled.
func ParseDeadlock(detail string) []DeadlockWait {
	var out []DeadlockWait
	for _, line := range strings.Split(detail, "\n") {
		m := deadlockLineRE.FindStringSubmatch(strings.TrimSpace(line))
		if m == nil {
			continue
		}
		pid, err1 := strconv.ParseUint(m[1], 10, 32)
		blocker, err2 := strconv.ParseUint(m[4], 10, 32)
		if err1 != nil || err2 != nil {
			continue
		}
		w := DeadlockWait{PID: uint32(pid), Blocker: uint32(blocker), Mode: m[2]}
		if r := relationTargetRE.FindStringSubmatch(m[3]); r != nil {
			oid, err := strconv.ParseUint(r[1], 10, 32)
			if err != nil {
				continue
			}
			w.LockType, w.RelOID = "relation", uint32(oid)
		} else {
			w.LockType = lockTypeOf(m[3])
		}
		out = append(out, w)
	}
	return out
}

// lockTypeOf maps PostgreSQL's description of a lock target to the
// locktype pg_locks would show for it, so waits read from an error and from
// a poll use the same words.
func lockTypeOf(target string) string {
	word, _, _ := strings.Cut(target, " ")
	switch {
	case strings.HasPrefix(target, "virtual transaction"):
		return "virtualxid"
	case strings.HasPrefix(target, "extension of relation"):
		return "extend"
	case strings.HasPrefix(target, "speculative token"):
		return "spectoken"
	case word == "transaction":
		return "transactionid"
	}
	return word // tuple, page, object, advisory, ...
}

// relationNameSQL names relation c the way every report does: bare in public
// and in temp schemas (whose number varies by backend), schema-qualified
// everywhere else, so same-named tables in two schemas stay apart.
const relationNameSQL = `CASE WHEN n.nspname = 'public' OR n.nspname LIKE 'pg\_temp\_%' THEN c.relname ELSE n.nspname || '.' || c.relname END`

// RelationNames looks up relation OIDs in the database conn is connected to
// and returns their names as Locks names them. Unknown OIDs are left out.
func RelationNames(ctx context.Context, conn *pgx.Conn, oids []uint32) (map[uint32]string, error) {
	out := map[uint32]string{}
	if len(oids) == 0 {
		return out, nil
	}
	ctx, cancel := Bounded(ctx)
	defer cancel()
	rows, err := conn.Query(ctx, `
		SELECT c.oid, `+relationNameSQL+`
		FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE c.oid = ANY($1)`, oids)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var oid uint32
		var name string
		if err := rows.Scan(&oid, &name); err != nil {
			return nil, err
		}
		out[oid] = name
	}
	return out, rows.Err()
}
