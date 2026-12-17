package exec

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/asmitanand2005-netizen/interlock/internal/workload"
)

// session is one database connection plus the goroutine that runs its
// statements. The executor never calls the connection directly while a
// statement is in flight: it sends SQL on reqs and later reads the result on
// res. That is what lets the executor poll pg_locks while the statement is
// still waiting inside PostgreSQL.
type session struct {
	name  string
	conn  *pgx.Conn
	pid   uint32 // backend process id, from pg_backend_pid()
	steps []workload.Step
	next  int // index of the next step to send

	reqs   chan string
	res    chan error // buffered (1), so the goroutine never blocks on a result nobody reads yet
	exited chan struct{}

	inflight  *workload.Step // the step whose statement has been sent and has not returned
	blocked   bool           // inflight is waiting for a lock (as of the last settle)
	cancelled bool           // the executor cancelled inflight to play migration.timeout
	last      string         // ID of the last statement that returned
	sentHold  string         // hold of the last step sent (for the migration's open transaction)
}

// loop runs each statement it receives and reports how it ended. It uses the
// simple query protocol: no prepared statements, and the text is sent exactly
// as written, which is what a migration tool or psql would do.
func (s *session) loop(ctx context.Context) {
	defer close(s.exited)
	for sql := range s.reqs {
		_, err := s.conn.PgConn().Exec(ctx, sql).ReadAll()
		s.res <- err
	}
}

// hasNext reports whether the session still has a step to send.
func (s *session) hasNext() bool { return s.next < len(s.steps) }

// txStatus is the transaction status from the last ReadyForQuery message:
// 'I' idle, 'T' in a transaction, 'E' in a failed transaction. It is only
// read while no statement is in flight, after the result was received on res,
// so the read never races the session goroutine.
func (s *session) txStatus() byte { return s.conn.PgConn().TxStatus() }
