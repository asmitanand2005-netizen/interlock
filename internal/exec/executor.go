package exec

import (
	"context"
	"errors"
	"fmt"
	"sort"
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
	// deadlock check. The default, 1s, would cost a second per deadlock case.
	deadlockTimeout = "50ms"
)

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

	broken error // set after an engine error; every later call fails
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
	s := &session{
		name: sp.Name, conn: conn, steps: sp.Steps,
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
		if err := pg.CancelBackend(ctx, e.monitor, e.mig.pid); err != nil {
			return StepResult{}, e.fail(fmt.Errorf("cancel migration: %w", err))
		}
		// pg_cancel_backend only sends a signal and returns at once. Until the
		// signal lands, pg_locks still shows the old wait, and settle would
		// call that stable. So wait here for the cancelled statement itself
		// to return. The run was settled, so the wait cannot end any other
		// way than with 57014.
		select {
		case err := <-e.mig.res:
			st, herr := e.handle(ctx, e.mig, err)
			if herr != nil {
				return StepResult{}, e.fail(herr)
			}
			early = append(early, st)
		case <-time.After(e.opts.StepTimeout):
			return StepResult{}, e.fail(fmt.Errorf("%w: cancelled migration did not return within %v", ErrEngine, e.opts.StepTimeout))
		}
	} else {
		name, _, _ := strings.Cut(id, ".")
		s := e.byName[name]
		if s == nil || s.inflight != nil || !s.hasNext() || s.steps[s.next].ID != id {
			return StepResult{}, fmt.Errorf("%w: %s (enabled: %v)", ErrNotEnabled, id, e.Enabled())
		}
		st := s.steps[s.next]
		s.next++
		s.inflight = &st
		s.blocked = false
		sent = st.ID
		s.reqs <- st.SQL
	}

	res := StepResult{Step: id, Outcome: Blocked}
	finished, cycle, err := e.settle(ctx)
	if err != nil {
		return res, e.fail(fmt.Errorf("step %s: %w", id, err))
	}
	finished = append(early, finished...)
	sort.Slice(finished, func(i, j int) bool { return finished[i].Step < finished[j].Step })
	res.Finished, res.Cycle = finished, cycle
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
// PostgreSQL's deadlock check runs deadlock_timeout (50ms) after the wait
// starts and either aborts one session (40P01) or reorders a wait queue, so
// the executor keeps polling until the cycle is gone.
func (e *Executor) settle(ctx context.Context) ([]Statement, []string, error) {
	deadline := time.Now().Add(e.opts.StepTimeout)
	var finished []Statement
	var cycle []string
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
		allWaiting := true
		for _, s := range flying {
			if !waiting[s.pid] || len(s.res) > 0 {
				allWaiting = false
			}
		}

		if allWaiting {
			// 3. Who waits for whom? Stable only without a cycle.
			blockers, err := pg.BlockingPIDs(ctx, e.monitor, pids)
			if err != nil {
				return nil, nil, fmt.Errorf("%w: %w", ErrEngine, err)
			}
			graph := map[string][]string{}
			complete := true
			for _, s := range flying {
				if len(blockers[s.pid]) == 0 {
					complete = false // just granted; look again
				}
				for _, b := range blockers[s.pid] {
					other := e.byPID[b]
					if other == nil {
						return nil, nil, fmt.Errorf("%w: %s is blocked by backend %d, which is not part of the run (another client, or autovacuum left on)", ErrEngine, s.name, b)
					}
					graph[s.name] = append(graph[s.name], other.name)
				}
			}
			if c := findCycle(graph); c != nil {
				if cycle == nil {
					cycle = c
				}
			} else if complete {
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
	return finished, cycle, nil
}

// handle records a returned statement. When a migration statement inside an
// engine-managed transaction fails (a lock_timeout abort, the played
// migration.timeout, or any other error), the engine rolls the transaction
// back at once, which releases its locks, and skips the rest of that
// transaction's steps. Re-running it (retry) is M2's job.
func (e *Executor) handle(ctx context.Context, s *session, err error) (Statement, error) {
	st := *s.inflight
	s.inflight, s.blocked = nil, false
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
	r.Timeout = r.Code == codeLockNotAvailable || (r.Code == codeQueryCanceled && cancelled)
	r.Deadlock = r.Code == codeDeadlock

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
	return r, nil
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
		st := SessionState{Name: s.name}
		if s.inflight != nil {
			st.Pending = s.inflight.ID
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
	for _, l := range locks {
		snap.Locks = append(snap.Locks, Lock{
			Session: e.byPID[l.PID].name, LockType: l.LockType, Relation: l.Relation, Mode: l.Mode, Granted: l.Granted,
		})
	}
	sortLocks(snap.Locks)
	return snap, nil
}

// Fingerprint describes the run database's schema and data (see
// pg.Fingerprint). Call it when no statement is in flight.
func (e *Executor) Fingerprint(ctx context.Context) (string, error) {
	return pg.Fingerprint(ctx, e.monitor)
}

// Close drops the run database and stops every session. DROP DATABASE ...
// WITH (FORCE) terminates any backend still waiting, so Close works even
// after an engine error left statements in flight.
func (e *Executor) Close(ctx context.Context) error {
	err := e.tpl.DropRun(ctx, e.db)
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
