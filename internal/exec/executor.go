package exec

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/asmitanand2005-netizen/interlock/internal/pg"
	"github.com/asmitanand2005-netizen/interlock/internal/workload"
)

const (
	// engineLockTimeout is the real lock_timeout on every session. It is
	// deliberately huge: a fixture's lock_timeout is played as the
	// migration.timeout step, never as a real timer, so a real timer must
	// never fire first. The per-step timeout below catches anything stuck.
	engineLockTimeout = "1h"
	// deadlockTimeout is how long a waiter sleeps before running PostgreSQL's
	// deadlock check, and so how long the poll has to see a cycle before
	// PostgreSQL breaks it. The default, 1s, would cost a second per deadlock
	// case. 50ms was too short on a busy machine: the poll, starved of CPU,
	// missed cycles (a second cycle closing in the same step, which the error
	// does not name, was then lost); 200ms gave none missed in 150 runs under
	// the same load.
	deadlockTimeout = "200ms"
)

// offTimers are set to 0 on every session.
var offTimers = []string{"statement_timeout", "idle_in_transaction_session_timeout", "idle_session_timeout", "transaction_timeout"}

// removedStep names the step in which RemoveMigration took the migration out.
const removedStep = workload.MigrationSession + ".removed"

// SQLSTATE codes the executor reacts to.
const (
	codeLockNotAvailable = "55P03" // lock_timeout expired
	codeQueryCanceled    = "57014" // pg_cancel_backend
	codeDeadlock         = "40P01"
)

// Options tune one executor. The zero value is the normal setting.
type Options struct {
	Strategy    pg.Strategy   // how the run database is copied; default FILE_COPY
	Poll        time.Duration // pg_locks polling interval; default 2ms
	StepTimeout time.Duration // hard limit for one step to settle; default 5s
	// RunTimeout bounds the whole run: every workload statement is sent
	// with a context that expires this long after Start. It is the limit for
	// a statement waiting for a lock across several steps; default 2 minutes.
	RunTimeout time.Duration
	// TracePath, when set, makes Run write the schedule's JSON trace there,
	// also when the run ends in an error.
	TracePath string
	// RealLockTimeout applies the fixture's lock_timeout as a real setting
	// instead of offering the migration.timeout step. Only the test that
	// compares the two ways uses it.
	RealLockTimeout bool
}

func (o Options) withDefaults() Options {
	if o.Strategy == "" {
		o.Strategy = pg.FileCopy
	}
	if o.Poll == 0 {
		o.Poll = 2 * time.Millisecond
	}
	if o.StepTimeout == 0 {
		o.StepTimeout = 5 * time.Second
	}
	if o.RunTimeout == 0 {
		o.RunTimeout = 2 * time.Minute
	}
	return o
}

// ErrNotEnabled means a schedule named a step that cannot run now: it is not
// its session's next step, or its session is still waiting for a lock.
var ErrNotEnabled = errors.New("step not enabled")

// ErrEngine marks a failure of the engine or its environment (a step that
// never settled, a lost connection, a blocker outside the run). It is never
// a finding about the workload.
var ErrEngine = errors.New("engine error")

// Executor runs one plan on one fresh database, one step at a time.
type Executor struct {
	srv     *pg.Server
	tpl     *pg.Template
	plan    *workload.Plan
	opts    Options
	db      string
	monitor *pgx.Conn // reads pg_locks; never runs workload SQL
	cancel  context.CancelFunc

	order  []*session // migration first, then app sessions by name
	byName map[string]*session
	byPID  map[uint32]*session
	mig    *session // nil when the workload has no migration statements

	// units holds each migration transaction's steps as compiled, so a retry
	// can queue a fresh copy. attempts counts retries per unit.
	units    map[int][]workload.Step
	attempts map[int]int
	// indexExisted records, per unit, whether a CREATE INDEX CONCURRENTLY's
	// index already existed before its latest attempt. Only an index the
	// failed attempt created itself is dropped before the retry.
	indexExisted map[int]bool
	// indexSchema records, per unit, the schema a CREATE INDEX CONCURRENTLY
	// builds its index in (its table's), so the cleanup names that index
	// exactly.
	indexSchema map[int]string
	// incomplete lists migration steps whose transaction failed for good:
	// a non-timeout error, or a timeout with no retries left. The migration
	// stops there, and notRun lists the steps it then never sent.
	incomplete []string
	notRun     []string

	// cycleLocks holds the locks of the sessions in the wait-for cycles of
	// the current step, taken when each cycle was first seen (before
	// PostgreSQL broke it).
	cycleLocks []Lock

	broken   error // set after an engine error; every later call fails
	closed   bool  // Close ran; a second Close returns its error again
	closeErr error // what the first Close returned
	// uncommitted names relations the monitor cannot see yet (created in a
	// transaction not yet committed, which pg.Locks names "oid:<n>"). Their
	// oids differ from run to run, so each gets "uncommitted#<k>" in the
	// order first seen, which a schedule makes the same every run.
	uncommitted map[string]string
}

// Start creates a fresh run database from tpl and connects every session.
func Start(ctx context.Context, srv *pg.Server, tpl *pg.Template, plan *workload.Plan, opts Options) (*Executor, error) {
	opts = opts.withDefaults()
	db, err := tpl.NewRun(ctx, opts.Strategy)
	if err != nil {
		return nil, err
	}
	// The session goroutines outlive any one call, so they get their own
	// context: it expires after RunTimeout, and Close cancels it.
	loopCtx, cancel := context.WithTimeout(context.Background(), opts.RunTimeout)
	e := &Executor{
		srv: srv, tpl: tpl, plan: plan, opts: opts, db: db, cancel: cancel,
		byName: map[string]*session{}, byPID: map[uint32]*session{},
		units: map[int][]workload.Step{}, attempts: map[int]int{}, indexExisted: map[int]bool{}, indexSchema: map[int]string{},
	}
	for _, sp := range plan.Sessions {
		if sp.Name == workload.MigrationSession {
			for _, st := range sp.Steps {
				e.units[st.Unit] = append(e.units[st.Unit], st)
			}
		}
	}
	if e.monitor, err = srv.Connect(ctx, db, "interlock:monitor"); err != nil {
		_ = e.Close(context.WithoutCancel(ctx)) // the start error is the one to report
		return nil, err
	}
	for _, sp := range plan.Sessions {
		s, err := e.connect(ctx, sp)
		if err != nil {
			_ = e.Close(context.WithoutCancel(ctx)) // the start error is the one to report
			return nil, fmt.Errorf("session %s: %w", sp.Name, err)
		}
		e.order = append(e.order, s)
		e.byName[s.name] = s
		e.byPID[s.pid] = s
		if s.name == workload.MigrationSession {
			e.mig = s
		}
		// loopCtx deliberately does not inherit ctx: the goroutine must
		// outlive this call. It has its own deadline (RunTimeout) and Close
		// cancels it.
		go s.loop(loopCtx) //nolint:contextcheck // see above
	}
	return e, nil
}

func (e *Executor) connect(ctx context.Context, sp workload.SessionPlan) (*session, error) {
	conn, err := e.srv.Connect(ctx, e.db, "interlock:"+sp.Name)
	if err != nil {
		return nil, err
	}
	settings := map[string]string{
		"deadlock_timeout": deadlockTimeout,
		"lock_timeout":     engineLockTimeout,
	}
	if sp.Name == workload.MigrationSession {
		for k, v := range e.plan.Settings {
			settings[k] = v
		}
		if e.opts.RealLockTimeout && e.plan.LockTimeout != "" {
			settings["lock_timeout"] = e.plan.LockTimeout
		}
	}
	ctx, cancel := pg.Bounded(ctx)
	defer cancel()
	keys := make([]string, 0, len(settings))
	for k := range settings {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		// set_config with parameters, so a value can never inject SQL.
		if _, err := conn.Exec(ctx, "SELECT set_config($1, $2, false)", k, settings[k]); err != nil {
			conn.Close(ctx)
			return nil, fmt.Errorf("set %s: %w", k, err)
		}
	}
	// Every other timer is switched off, so a server, database or role
	// default cannot fire one during the pauses between steps. A timer the
	// server does not know (transaction_timeout arrived in PostgreSQL 17)
	// is simply not in pg_settings.
	if _, err := conn.Exec(ctx, `SELECT set_config(name, '0', false) FROM pg_settings WHERE name = ANY($1)`, offTimers); err != nil {
		conn.Close(ctx)
		return nil, fmt.Errorf("switch off timers: %w", err)
	}
	s := &session{
		// A copy: retries insert steps, and the plan is shared by every run.
		name: sp.Name, conn: conn, steps: slices.Clone(sp.Steps),
		reqs: make(chan string), res: make(chan error, 1), exited: make(chan struct{}),
	}
	if err := conn.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&s.pid); err != nil {
		conn.Close(ctx)
		return nil, err
	}
	return s, nil
}

// Enabled lists the steps that may run next: each session's next step if it
// has no statement in flight, plus migration.timeout while the migration is
// waiting for a lock and its fixture sets lock_timeout.
func (e *Executor) Enabled() []string {
	var ids []string
	for _, s := range e.order {
		if s.inflight == nil && s.hasNext() {
			ids = append(ids, s.steps[s.next].ID)
		}
	}
	if e.timeoutEnabled() {
		ids = append(ids, workload.TimeoutStep)
	}
	return ids
}

func (e *Executor) timeoutEnabled() bool {
	return e.mig != nil && e.mig.inflight != nil && e.mig.blocked &&
		e.plan.LockTimeout != "" && !e.opts.RealLockTimeout
}

// Finished reports whether every session has sent every step and nothing is
// still in flight.
func (e *Executor) Finished() bool {
	for _, s := range e.order {
		if s.inflight != nil || s.hasNext() {
			return false
		}
	}
	return true
}

// Step runs one schedule step: it sends the step's statement, waits until
// every session has settled, and returns what it observed.
func (e *Executor) Step(ctx context.Context, id string) (StepResult, error) {
	if e.broken != nil {
		return StepResult{}, e.broken
	}
	var sent string       // the statement this step is about
	var early []Statement // statements collected before settle (the cancelled one)
	if id == workload.TimeoutStep {
		if !e.timeoutEnabled() {
			return StepResult{}, fmt.Errorf("%w: %s (enabled: %v)", ErrNotEnabled, id, e.Enabled())
		}
		sent = e.mig.inflight.ID
		e.mig.cancelled = true
		st, err := e.cancelMigration(ctx)
		if err != nil {
			return StepResult{}, e.fail(err)
		}
		early = append(early, st)
	} else {
		name, _, _ := strings.Cut(id, ".")
		s := e.byName[name]
		if s == nil || s.inflight != nil || !s.hasNext() || s.steps[s.next].ID != id {
			return StepResult{}, fmt.Errorf("%w: %s (enabled: %v)", ErrNotEnabled, id, e.Enabled())
		}
		st := s.steps[s.next]
		if s == e.mig {
			if err := e.noteIndex(ctx, st); err != nil {
				return StepResult{}, e.fail(err)
			}
		}
		s.next++
		s.inflight = &st
		s.sentHold = st.Hold
		s.blocked = false
		sent = st.ID
		s.reqs <- st.SQL
	}

	return e.observe(ctx, id, sent, early)
}

// cancelMigration cancels the migration's waiting statement and returns how
// it ended.
//
// pg_cancel_backend only sends a signal and returns at once. Until the
// signal lands, pg_locks still shows the old wait, and settle would call
// that stable. So this waits for the cancelled statement itself to return.
// The run was settled, so the wait cannot end any other way than with 57014.
func (e *Executor) cancelMigration(ctx context.Context) (Statement, error) {
	if err := pg.CancelBackend(ctx, e.monitor, e.mig.pid); err != nil {
		return Statement{}, fmt.Errorf("cancel migration: %w", err)
	}
	select {
	case err := <-e.mig.res:
		return e.handle(ctx, e.mig, err)
	case <-time.After(e.opts.StepTimeout):
		return Statement{}, fmt.Errorf("%w: cancelled migration did not return within %v", ErrEngine, e.opts.StepTimeout)
	}
}

// RemoveMigration takes the migration out of the run and changes nothing
// else: its waiting statement is cancelled, its open transaction is rolled
// back, and its remaining steps are dropped. It then waits until every app
// session has settled and returns what it observed, as step
// "migration.removed".
func (e *Executor) RemoveMigration(ctx context.Context) (StepResult, error) {
	if e.broken != nil {
		return StepResult{}, e.broken
	}
	var early []Statement
	if e.mig != nil {
		if e.mig.inflight != nil {
			// Not marked as a lock_timeout, so it is never retried.
			st, err := e.cancelMigration(ctx)
			if err != nil {
				return StepResult{}, e.fail(err)
			}
			early = append(early, st)
		}
		if e.mig.txStatus() != 'I' {
			if err := e.syncExec(e.mig, "ROLLBACK"); err != nil {
				return StepResult{}, e.fail(fmt.Errorf("%w: roll back the migration: %w", ErrEngine, err))
			}
		}
		e.mig.next = len(e.mig.steps)
	}
	return e.observe(ctx, removedStep, "", early)
}

// observe waits until the run settles after step id and records what
// happened. sent is the statement the step is about, and early holds the
// statements that returned before settling began.
func (e *Executor) observe(ctx context.Context, id, sent string, early []Statement) (StepResult, error) {
	res := StepResult{Step: id, Outcome: Blocked}
	if sent == "" {
		res.Outcome = Done
	}
	e.cycleLocks = nil
	finished, cycles, err := e.settle(ctx)
	if err != nil {
		return res, e.fail(fmt.Errorf("step %s: %w", id, err))
	}
	finished = append(early, finished...)
	sort.Slice(finished, func(i, j int) bool { return finished[i].Step < finished[j].Step })
	res.Finished, res.Cycles, res.CycleLocks = finished, cycles, e.cycleLocks
	switch {
	case len(cycles) > 0:
		res.CycleFrom = "poll"
	default:
		// A poll starved of CPU can miss a cycle PostgreSQL has already
		// broken; the deadlock errors still name theirs.
		if res.Cycles = errorCycles(finished); len(res.Cycles) > 0 {
			res.CycleFrom = "error"
		}
	}
	if len(res.Cycles) > 0 {
		res.Cycle = res.Cycles[0]
	}
	if f, ok := res.Finish(sent); ok {
		res.Outcome = f.Outcome
	}
	if res.Snapshot, err = e.snapshot(ctx); err != nil {
		return res, e.fail(err)
	}
	return res, nil
}

// Wait blocks until the named session's in-flight statement returns, then
// settles. Only the RealLockTimeout comparison needs it: there a real timer,
// not a step, ends the migration's wait.
func (e *Executor) Wait(ctx context.Context, name string) ([]Statement, error) {
	if e.broken != nil {
		return nil, e.broken
	}
	s := e.byName[name]
	if s == nil || s.inflight == nil {
		return nil, nil
	}
	var first Statement
	select {
	case err := <-s.res:
		st, herr := e.handle(ctx, s, err)
		if herr != nil {
			return nil, e.fail(herr)
		}
		first = st
	case <-time.After(e.opts.StepTimeout):
		return nil, e.fail(fmt.Errorf("%w: session %s did not return within %v", ErrEngine, name, e.opts.StepTimeout))
	}
	rest, _, err := e.settle(ctx)
	if err != nil {
		return nil, e.fail(err)
	}
	return append([]Statement{first}, rest...), nil
}

// settle polls until the run is stable: every in-flight statement has either
// returned or is waiting for a lock, and the waits form no cycle. Only then
// is the next step sent, so a schedule always meets the same state.
//
// Why this is stable: a waiting statement can only be released when another
// session commits, rolls back or errors. If every in-flight statement is
// waiting and none of them is in a cycle, nothing can change until the
// executor sends another step. A cycle is a deadlock in the making:
// PostgreSQL's deadlock check runs deadlock_timeout (200ms) after the wait
// starts and either aborts one session (40P01) or reorders a wait queue, so
// the executor keeps polling until the cycle is gone.
func (e *Executor) settle(ctx context.Context) ([]Statement, [][]string, error) {
	deadline := time.Now().Add(e.opts.StepTimeout)
	var finished []Statement
	var cycles [][]string
	for {
		// 1. Collect every statement that has returned.
		for _, s := range e.order {
			if s.inflight == nil {
				continue
			}
			select {
			case err := <-s.res:
				st, herr := e.handle(ctx, s, err)
				if herr != nil {
					return nil, nil, herr
				}
				finished = append(finished, st)
			default:
			}
		}

		var flying []*session
		var pids []uint32
		for _, s := range e.order {
			if s.inflight != nil {
				flying = append(flying, s)
				pids = append(pids, s.pid)
			}
		}
		if len(flying) == 0 {
			break
		}

		// 2. Are all of them waiting for a lock?
		waiting, err := pg.WaitingPIDs(ctx, e.monitor, pids)
		if err != nil {
			return nil, nil, fmt.Errorf("%w: %w", ErrEngine, err)
		}
		var stuck []*session
		var stuckPIDs []uint32
		for _, s := range flying {
			if waiting[s.pid] && len(s.res) == 0 {
				stuck = append(stuck, s)
				stuckPIDs = append(stuckPIDs, s.pid)
			}
		}
		allWaiting := len(stuck) == len(flying)

		// 3. Who waits for whom? Checked whenever two or more statements
		// wait, even while another still runs: a cycle can form beside a
		// slow statement, and PostgreSQL breaks it 200ms later. The run is
		// stable only when everything waits and there is no cycle.
		if len(stuck) >= 2 || allWaiting {
			blockers, err := pg.BlockingPIDs(ctx, e.monitor, stuckPIDs)
			if err != nil {
				return nil, nil, fmt.Errorf("%w: %w", ErrEngine, err)
			}
			graph := map[string][]string{}
			complete := true
			for _, s := range stuck {
				if len(blockers[s.pid]) == 0 {
					complete = false // just granted; look again
				}
				for _, b := range blockers[s.pid] {
					other := e.byPID[b]
					if other == nil && !allWaiting {
						// Only looking for cycles while something still runs:
						// a passing outside holder is not fatal yet.
						complete = false
						continue
					}
					if other == nil {
						return nil, nil, fmt.Errorf("%w: %s is blocked by backend %d, which is not part of the run (another client, or autovacuum left on)", ErrEngine, s.name, b)
					}
					graph[s.name] = append(graph[s.name], other.name)
				}
			}
			if cs := findCycles(graph); cs != nil {
				// Every cycle seen while settling is kept, with the locks of
				// its sessions as first seen.
				for _, c := range cs {
					if forgetPolledCycles {
						continue
					}
					if !slices.ContainsFunc(cycles, func(o []string) bool { return slices.Equal(o, c) }) {
						cycles = append(cycles, c)
						if err := e.captureCycleLocks(ctx, c); err != nil {
							return nil, nil, err
						}
					}
				}
			} else if allWaiting && complete {
				for _, s := range flying {
					s.blocked = true
				}
				break
			}
		}

		if time.Now().After(deadline) {
			return nil, nil, fmt.Errorf("%w: run did not settle within %v (in flight: %s)", ErrEngine, e.opts.StepTimeout, describe(flying))
		}
		time.Sleep(e.opts.Poll)
	}
	sort.Slice(finished, func(i, j int) bool { return finished[i].Step < finished[j].Step })
	slices.SortFunc(cycles, slices.Compare[[]string])
	return finished, cycles, nil
}

// handle records a returned statement. When a migration statement fails,
// the engine rolls its transaction back at once (which releases its locks)
// and skips the rest of that transaction's steps. If the failure was a
// lock_timeout (real or played) and the workload allows retries, it then
// queues a fresh copy of the whole transaction as the migration's next steps,
// with the same step IDs, so a schedule simply names them again. A failed
// CREATE INDEX CONCURRENTLY gets a cleanup step first (see
// workload.CleanupStep). Any other failure, or a timeout with no retries
// left, means the migration did not complete, and it stops there: a real
// migration tool stops at its first error, so no later statement runs.
func (e *Executor) handle(ctx context.Context, s *session, err error) (Statement, error) {
	st := *s.inflight
	s.inflight, s.blocked = nil, false
	s.last = st.ID
	cancelled := s.cancelled
	s.cancelled = false

	r := Statement{Step: st.ID, Outcome: Done}
	if err == nil {
		return r, nil
	}
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		// Not an SQL error: the connection itself failed.
		return r, fmt.Errorf("%w: %s: %w", ErrEngine, st.ID, err)
	}
	r.Outcome, r.Code, r.Message = Failed, pgErr.Code, pgErr.Message
	// A 55P03 is the migration's lock_timeout only when the real timer runs;
	// otherwise every session waits up to the engine's 1h, so a 55P03 comes
	// from NOWAIT. (With the real timer the two cannot be told apart.)
	realTimeout := r.Code == codeLockNotAvailable && s == e.mig && e.opts.RealLockTimeout && e.plan.LockTimeout != ""
	r.Timeout = realTimeout || (r.Code == codeQueryCanceled && cancelled)
	r.Deadlock = r.Code == codeDeadlock
	if r.Deadlock {
		if err := e.readDeadlock(ctx, &r, pgErr.Detail); err != nil {
			return r, err
		}
	}

	if s.name != workload.MigrationSession {
		return r, nil
	}
	if st.Kind != workload.KindSingle && s.txStatus() != 'I' {
		if rerr := e.syncExec(s, "ROLLBACK"); rerr != nil {
			return r, fmt.Errorf("%w: rollback after %s: %w", ErrEngine, st.ID, rerr)
		}
	}
	for s.hasNext() && s.steps[s.next].Unit == st.Unit {
		r.Skipped = append(r.Skipped, s.steps[s.next].ID)
		s.next++
	}
	if r.Timeout && e.attempts[st.Unit] < e.plan.Workload.Migration.Retry {
		e.attempts[st.Unit]++
		r.Retry = true
		var again []workload.Step
		for _, u := range e.units[st.Unit] {
			if c, ok := workload.CleanupStep(u, e.indexSchema[u.Unit]); ok && !e.indexExisted[u.Unit] {
				again = append(again, c)
			}
			again = append(again, u)
		}
		s.steps = slices.Concat(s.steps[:s.next], again, s.steps[s.next:])
		return r, nil
	}
	e.incomplete = append(e.incomplete, st.ID)
	for s.hasNext() {
		r.NotRun = append(r.NotRun, s.steps[s.next].ID)
		s.next++
	}
	e.notRun = append(e.notRun, r.NotRun...)
	return r, nil
}

// readDeadlock fills a deadlock victim's Cycle and Waits from the error's
// DETAIL, naming each process by its session and each relation by name.
// A process outside the run is named external:<pid>.
func (e *Executor) readDeadlock(ctx context.Context, r *Statement, detail string) error {
	waits := pg.ParseDeadlock(detail)
	name := func(pid uint32) string {
		if s := e.byPID[pid]; s != nil {
			return s.name
		}
		return fmt.Sprintf("external:%d", pid)
	}
	var oids []uint32
	for _, w := range waits {
		if w.LockType == "relation" {
			oids = append(oids, w.RelOID)
		}
	}
	rels, err := pg.RelationNames(ctx, e.monitor, oids)
	if err != nil {
		return fmt.Errorf("%w: name the deadlock's relations: %w", ErrEngine, err)
	}
	for _, w := range waits {
		for _, n := range []string{name(w.PID), name(w.Blocker)} {
			if !slices.Contains(r.Cycle, n) {
				r.Cycle = append(r.Cycle, n)
			}
		}
		rel := ""
		if w.LockType == "relation" {
			// Named as pg.Locks names it, by oid when the monitor cannot see
			// the relation (created in a transaction not yet committed).
			if rel = rels[w.RelOID]; rel == "" {
				rel = e.relationName(fmt.Sprintf("oid:%d", w.RelOID))
			}
		}
		r.Waits = append(r.Waits, Lock{Session: name(w.PID), LockType: w.LockType, Relation: rel, Mode: w.Mode})
	}
	sort.Strings(r.Cycle)
	sortLocks(r.Waits)
	return nil
}

// noteIndex records, before a CREATE INDEX CONCURRENTLY step runs, which
// schema its index will live in and whether a relation of that name is
// already there. PostgreSQL creates the index in its table's schema, so the
// table is resolved first, through the migration's own search_path, and the
// name is looked up in that schema alone: the bare name could match an index
// in another one. The session is idle here, so its goroutine is not using
// the connection.
func (e *Executor) noteIndex(ctx context.Context, st workload.Step) error {
	t, ok := workload.ConcurrentIndex(st.SQL)
	if !ok {
		return nil
	}
	qctx, cancel := pg.Bounded(ctx)
	defer cancel()
	var schema string
	var exists bool
	err := e.mig.conn.QueryRow(qctx, `
		SELECT n.nspname, EXISTS (SELECT 1 FROM pg_class i WHERE i.relnamespace = c.relnamespace AND i.relname = $2)
		FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE c.oid = to_regclass($1)`, t.Table, t.Index).Scan(&schema, &exists)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		// The table does not resolve, so the CREATE fails for good and
		// there is nothing to clean up.
		schema, exists = "", true
	case err != nil:
		return fmt.Errorf("%w: look up the table of index %s: %w", ErrEngine, t.Index, err)
	}
	e.indexSchema[st.Unit], e.indexExisted[st.Unit] = schema, exists
	return nil
}

// MigrationIncomplete lists the migration steps whose transaction failed for
// good. Empty means every migration transaction that ran committed.
func (e *Executor) MigrationIncomplete() []string { return slices.Clone(e.incomplete) }

// MigrationNotRun lists the migration steps never sent because the
// migration stopped at a failure.
func (e *Executor) MigrationNotRun() []string { return slices.Clone(e.notRun) }

// captureCycleLocks records the locks of the sessions in a cycle.
func (e *Executor) captureCycleLocks(ctx context.Context, cycle []string) error {
	var pids []uint32
	for _, name := range cycle {
		pids = append(pids, e.byName[name].pid)
	}
	locks, err := pg.Locks(ctx, e.monitor, pids)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrEngine, err)
	}
	// Captures of different cycles in one step may see a session at two
	// moments; keep only its latest locks, so it never has two waits.
	named := e.namedLocks(locks)
	e.cycleLocks = slices.DeleteFunc(e.cycleLocks, func(l Lock) bool { return slices.Contains(cycle, l.Session) })
	e.cycleLocks = append(e.cycleLocks, named...)
	sortLocks(e.cycleLocks)
	return nil
}

// relationName turns pg's "oid:<n>" for an uncommitted relation into its
// stable label; other names pass through.
func (e *Executor) relationName(rel string) string {
	if !strings.HasPrefix(rel, "oid:") {
		return rel
	}
	if e.uncommitted == nil {
		e.uncommitted = map[string]string{}
	}
	if _, ok := e.uncommitted[rel]; !ok {
		e.uncommitted[rel] = fmt.Sprintf("uncommitted#%d", len(e.uncommitted)+1)
	}
	return e.uncommitted[rel]
}

func (e *Executor) namedLocks(locks []pg.Lock) []Lock {
	// A granted lock on an uncommitted relation matters only when someone
	// waits for that relation; otherwise it is the creating transaction's
	// own bookkeeping (its new table's toast table and indexes included),
	// and is left out so it takes no label.
	waited := map[string]bool{}
	for _, l := range locks {
		if !l.Granted {
			waited[l.Relation] = true
		}
	}
	locks = slices.DeleteFunc(slices.Clone(locks), func(l pg.Lock) bool {
		return l.Granted && strings.HasPrefix(l.Relation, "oid:") && !waited[l.Relation]
	})
	// Sorted by oid first, so labels are handed out in creation order when
	// several new relations appear in one snapshot.
	sort.SliceStable(locks, func(i, j int) bool { return oidOf(locks[i].Relation) < oidOf(locks[j].Relation) })
	out := make([]Lock, 0, len(locks))
	for _, l := range locks {
		out = append(out, Lock{
			Session: e.byPID[l.PID].name, LockType: l.LockType, Relation: e.relationName(l.Relation), Mode: l.Mode, Granted: l.Granted,
		})
	}
	sortLocks(out)
	return out
}

// syncExec runs one statement on an idle session and waits for it. Used only
// for the engine's own ROLLBACK, which never waits for a lock.
func (e *Executor) syncExec(s *session, sql string) error {
	s.reqs <- sql
	select {
	case err := <-s.res:
		return err
	case <-time.After(e.opts.StepTimeout):
		return fmt.Errorf("%s did not return within %v", sql, e.opts.StepTimeout)
	}
}

func (e *Executor) snapshot(ctx context.Context) (Snapshot, error) {
	var snap Snapshot
	pids := make([]uint32, 0, len(e.order))
	for _, s := range e.order {
		pids = append(pids, s.pid)
	}
	blockers, err := pg.BlockingPIDs(ctx, e.monitor, pids)
	if err != nil {
		return snap, fmt.Errorf("%w: %w", ErrEngine, err)
	}
	for _, s := range e.order {
		st := SessionState{Name: s.name, Last: s.last}
		if s.inflight != nil {
			st.Pending = s.inflight.ID
			st.Hold = s.inflight.Hold
			for _, b := range blockers[s.pid] {
				name := fmt.Sprintf("external:%d", b) // settle already rejects these; kept safe anyway
				if other := e.byPID[b]; other != nil {
					name = other.name
				}
				st.BlockedBy = append(st.BlockedBy, name)
			}
			sort.Strings(st.BlockedBy)
		} else {
			switch s.txStatus() {
			case 'T':
				st.Tx = "in-transaction"
				if s.name == workload.MigrationSession {
					st.Hold = s.sentHold // the open engine transaction's hold
				}
			case 'E':
				st.Tx = "failed-transaction"
			default:
				st.Tx = "idle"
			}
		}
		snap.Sessions = append(snap.Sessions, st)
	}
	locks, err := pg.Locks(ctx, e.monitor, pids)
	if err != nil {
		return snap, fmt.Errorf("%w: %w", ErrEngine, err)
	}
	snap.Locks = e.namedLocks(locks)
	return snap, nil
}

// CheckAsserts runs each of the workload's assert queries on the run
// database, with the migration's settings (its search_path above all), so
// an assert names objects the way the migration did. A query that fails or
// returns anything but true does not pass; that is a result about the
// workload, not an engine error.
func (e *Executor) CheckAsserts(ctx context.Context) ([]AssertResult, error) {
	var out []AssertResult
	for _, a := range e.plan.Workload.Assert {
		r := AssertResult{SQL: a}
		ok, err := e.assert(ctx, a)
		var pgErr *pgconn.PgError
		switch {
		case errors.As(err, &pgErr):
			r.Error = pgErr.Message
		case err != nil:
			return out, fmt.Errorf("%w: assert: %w", ErrEngine, err)
		default:
			r.Passed = ok != nil && *ok
		}
		out = append(out, r)
	}
	return out, nil
}

// assert runs one assert on the monitor connection inside a transaction
// that sets the migration's settings with SET LOCAL semantics and is rolled
// back, so the monitor's own settings never change.
func (e *Executor) assert(ctx context.Context, sql string) (ok *bool, err error) {
	actx, cancel := pg.Bounded(ctx)
	defer cancel()
	tx, err := e.monitor.Begin(actx)
	if err != nil {
		return nil, err
	}
	defer func() {
		if rerr := tx.Rollback(actx); rerr != nil && err == nil {
			err = rerr
		}
	}()
	keys := make([]string, 0, len(e.plan.Settings))
	for k := range e.plan.Settings {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if _, err := tx.Exec(actx, "SELECT set_config($1, $2, true)", k, e.plan.Settings[k]); err != nil {
			return nil, err
		}
	}
	err = tx.QueryRow(actx, "SELECT ("+workload.AssertQuery(sql)+")::bool").Scan(&ok)
	return ok, err
}

// Fingerprint describes the run database's schema and data (see
// pg.Fingerprint). Call it when no statement is in flight.
func (e *Executor) Fingerprint(ctx context.Context) (string, error) {
	return pg.Fingerprint(ctx, e.monitor)
}

// Close drops the run database and stops every session, even when an engine
// error left statements in flight: DROP DATABASE ... WITH (FORCE) terminates
// any backend still waiting.
func (e *Executor) Close(ctx context.Context) error {
	if e.closed {
		return e.closeErr
	}
	e.closed = true
	err := e.tpl.DropRun(ctx, e.db)
	defer func() { e.closeErr = err }()
	for _, s := range e.order {
		close(s.reqs)
	}
	e.cancel()
	ctx, cancel := pg.Bounded(ctx)
	defer cancel()
	for _, s := range e.order {
		<-s.exited
		_ = s.conn.Close(ctx) // the database is gone; a close error changes nothing
	}
	if e.monitor != nil {
		_ = e.monitor.Close(ctx)
	}
	return err
}

func (e *Executor) fail(err error) error {
	if !errors.Is(err, ErrEngine) {
		err = fmt.Errorf("%w: %w", ErrEngine, err)
	}
	e.broken = err
	return err
}

func describe(ss []*session) string {
	var parts []string
	for _, s := range ss {
		parts = append(parts, s.inflight.ID)
	}
	return strings.Join(parts, ", ")
}

// oidOf returns n for "oid:<n>", and 0 for any other name.
func oidOf(rel string) uint64 {
	n, err := strconv.ParseUint(strings.TrimPrefix(rel, "oid:"), 10, 32)
	if err != nil || !strings.HasPrefix(rel, "oid:") {
		return 0
	}
	return n
}

// forgetPolledCycles makes settle act as a poll that saw no cycle in time,
// while it still waits for PostgreSQL to break the cycle. Only tests set it:
// a starved poll cannot be made on demand.
var forgetPolledCycles = false

// errorCycles returns the cycles the deadlock errors among finished name,
// each once, sorted, in the order the statements appear.
func errorCycles(finished []Statement) [][]string {
	var out [][]string
	for _, f := range finished {
		if f.Deadlock && len(f.Cycle) > 0 && !slices.ContainsFunc(out, func(c []string) bool { return slices.Equal(c, f.Cycle) }) {
			out = append(out, slices.Clone(f.Cycle))
		}
	}
	return out
}
