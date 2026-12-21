package explore

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/asmitanand2005-netizen/interlock/internal/exec"
	"github.com/asmitanand2005-netizen/interlock/internal/oracle"
	"github.com/asmitanand2005-netizen/interlock/internal/pg"
	"github.com/asmitanand2005-netizen/interlock/internal/workload"
)

// Outcome is what the pass policy says about one schedule.
type Outcome string

const (
	// Pass: no finding, every session finished, the migration completed
	// and every assert returned true.
	Pass Outcome = "pass"
	// GaveUpSafely: lock_timeout fired more often than retry allows while
	// the holder stayed open, so the migration gave up, and nothing
	// stalled. Not a finding: lock_timeout promises no stall, not
	// completion.
	GaveUpSafely Outcome = "gave-up-safely"
	// Fail: a finding (a stall, a held-lock block, a deadlock with the
	// migration), a session left waiting, or a fair schedule that did not
	// complete or failed an assert.
	Fail Outcome = "fail"
)

// Classify applies the pass policy to one schedule's report. A schedule is
// fair when lock_timeout never made the migration give up: every timeout
// was followed by a retry. Only a fair schedule must complete.
func Classify(plan *workload.Plan, rep oracle.Report) Outcome {
	if len(rep.Findings()) > 0 || len(rep.Waiting) > 0 || rep.Stuck {
		return Fail
	}
	if rep.Pass() {
		return Pass
	}
	if !Fair(plan, rep) && rep.Error == "" && len(failedAsserts(rep)) == 0 {
		return GaveUpSafely
	}
	return Fail
}

// ErrAppStatement is an app statement that failed for a reason that is not
// part of running concurrently: a typo, a missing table or column, a broken
// constraint. Such a statement does not do what the workload says (a typo
// takes no lock at all), so a run that ignored it could pass a workload
// that never tested what it claims.
var ErrAppStatement = errors.New("app statement failed")

// AppError describes an app statement AppFailure returned.
func AppError(st *exec.Statement) error {
	if cancelled(st) {
		return fmt.Errorf("%w: %s: %s (SQLSTATE %s); a real timer cancelled it, and app sessions run without timers", ErrAppStatement, st.Step, st.Message, st.Code)
	}
	return fmt.Errorf("%w: %s: %s (SQLSTATE %s); every app statement must succeed in every order (only a data error the session rolls back after is accepted)", ErrAppStatement, st.Step, st.Message, st.Code)
}

// ScheduleAppError is the error that ends a search at this schedule
// because an app statement failed, or nil. A finding the schedule showed
// stands even if an app statement failed afterwards (a queued INSERT that
// then hits a duplicate key), unless a timer cancelled one: a real timer
// would have changed what the schedule showed.
func ScheduleAppError(plan *workload.Plan, tr *exec.Trace, rep oracle.Report) error {
	failed := appFailures(plan, tr)
	for _, st := range failed {
		if cancelled(st) {
			return AppError(st)
		}
	}
	if len(failed) == 0 || len(rep.Findings()) > 0 {
		return nil
	}
	return AppError(failed[0])
}

// cancelled reports whether a statement was cancelled by a timer:
// statement_timeout (57014) or a real lock_timeout (55P03 with "canceling
// statement", where NOWAIT's says "could not obtain lock"). The engine
// cancels only the migration, so in an app session this is a real timer,
// however it was set: in a function's SET clause, a DO block, the role.
// The test reads PostgreSQL's English message, as the deadlock detail does.
func cancelled(st *exec.Statement) bool {
	switch st.Code {
	case "57014", "57P05", "25P03": // statement_timeout; idle_session_timeout; idle_in_transaction_session_timeout
		return true
	}
	return st.Code == "55P03" && strings.HasPrefix(st.Message, "canceling statement")
}

// handledClasses are the SQLSTATE classes of errors an app handles by
// rolling back: cardinality (21), data (22), integrity (23), WITH CHECK
// OPTION (44) and PL/pgSQL's RAISE (P0).
var handledClasses = []string{"21", "22", "23", "44", "P0"}

// AppFailure returns the first app statement in the trace that failed with
// an error other than a lock or concurrency outcome: a deadlock or
// serialization failure (class 40), NOWAIT's 55P03, or 25P02 for a
// statement after an error in the same transaction (the first error is
// itself checked). A data error (handledClasses, such as a duplicate key)
// that the session handles, by rolling back (to a savepoint or the whole
// transaction) as its next statement, is accepted; a typo (class 42) is
// not, since it means the statement never did what the workload says. A
// statement cancelled by a timer is always returned (see cancelled).
func AppFailure(plan *workload.Plan, tr *exec.Trace) *exec.Statement {
	if failed := appFailures(plan, tr); len(failed) > 0 {
		return failed[0]
	}
	return nil
}

// appFailures returns every app statement AppFailure would report, in
// trace order.
func appFailures(plan *workload.Plan, tr *exec.Trace) []*exec.Statement {
	var out []*exec.Statement
	next := map[string]string{}
	for _, sp := range plan.Sessions {
		for i := 0; i+1 < len(sp.Steps); i++ {
			next[sp.Steps[i].ID] = sp.Steps[i+1].SQL
		}
	}
	for _, step := range tr.Steps {
		for i, st := range step.Finished {
			if st.Outcome != exec.Failed || sessionOf(st.Step) == workload.MigrationSession {
				continue
			}
			dataErr := len(st.Code) == 5 && slices.Contains(handledClasses, st.Code[:2])
			switch {
			case cancelled(&st):
			case strings.HasPrefix(st.Code, "40"), st.Code == "55P03", st.Code == "25P02":
				continue
			case dataErr && workload.RollsBack(next[st.Step]):
				continue
			}
			out = append(out, &step.Finished[i])
		}
	}
	return out
}

// Fair reports whether every lock_timeout was retried. The engine retries a
// timed-out unit until retry is used up (a CREATE INDEX CONCURRENTLY's
// cleanup step counts against its unit too) and then gives up; the timeout
// it gives up on is the one not retried.
func Fair(_ *workload.Plan, rep oracle.Report) bool {
	for _, t := range rep.Timeouts {
		if !t.Retry {
			return false
		}
	}
	return true
}

func failedAsserts(rep oracle.Report) []exec.AssertResult {
	var out []exec.AssertResult
	for _, a := range rep.Asserts {
		if !a.Passed {
			out = append(out, a)
		}
	}
	return out
}

// Options bound an exploration.
type Options struct {
	// Budget is the most schedules to run; the search is incomplete when it
	// runs out first. 0 means 1000.
	Budget int
	// All runs every schedule instead of stopping at a failing one.
	All bool
	// StopWhen, if set, is called for every failing schedule and decides
	// whether it ends the search; the others are counted and the search goes
	// on. nil stops at the first. It never changes the order in which
	// schedules run, and an error from it ends the search.
	StopWhen func(*Run) (bool, error)
	// OnSchedule, if set, is called after each schedule with its steps and
	// outcome.
	OnSchedule func(schedule []string, o Outcome)
	// OnRun, if set, is called after each schedule with everything it
	// observed, its report and its outcome, for measurements over every
	// schedule rather than the failing ones.
	OnRun func(trace *exec.Trace, rep oracle.Report, o Outcome)
	// Exec is passed to every run.
	Exec exec.Options
}

// Bound is what one pass of a preemption bound did.
type Bound struct {
	K         int  `json:"k"`
	Schedules int  `json:"schedules"` // schedules run in this pass: those with exactly K preemptions
	Complete  bool `json:"complete"`  // every schedule with at most K preemptions ran
}

// Run is one schedule that failed, kept to explain and replay it.
type Run struct {
	Number      int           `json:"number"` // 1 for the first schedule run
	Schedule    []string      `json:"schedule"`
	Preemptions int           `json:"preemptions"`
	Report      oracle.Report `json:"report"`
	Trace       *exec.Trace   `json:"-"` // what each step observed
	After       time.Duration `json:"-"` // time from the start of the search
}

// Result is the outcome of an exploration.
type Result struct {
	Bounds    []Bound `json:"bounds"`
	Runs      int     `json:"runs"`
	Passed    int     `json:"passed"`
	GaveUp    int     `json:"gave_up_safely"`
	Failed    int     `json:"failed"`
	AppWaited int     `json:"app_waited"` // schedules in which some app statement waited for the migration
	Complete  bool    `json:"complete"`   // every schedule within the largest bound ran
	First     *Run    `json:"first,omitempty"`
	Stopped   *Run    `json:"stopped,omitempty"` // the failing schedule that ended the search, if one did
	Elapsed   time.Duration
}

// Explore runs schedules chosen by sched until it has none left, the budget
// runs out, or (unless opts.All) a failing schedule ends it: see StopWhen. An engine error, a
// divergence or a cancelled ctx ends it with an error.
func Explore(ctx context.Context, srv *pg.Server, tpl *pg.Template, plan *workload.Plan, sched Scheduler, opts Options) (*Result, error) {
	if opts.Budget <= 0 {
		opts.Budget = 1000
	}
	start := time.Now()
	res := &Result{}
	bound := func(k int) *Bound {
		for len(res.Bounds) <= k {
			res.Bounds = append(res.Bounds, Bound{K: len(res.Bounds)})
		}
		return &res.Bounds[k]
	}
	finish := func() {
		res.Elapsed = time.Since(start)
		if d, ok := sched.(*DFS); ok {
			// A finished pass is listed even when it had no schedule of its
			// own to run.
			for i := 0; d.Completed(i); i++ {
				bound(i)
			}
			for i := range res.Bounds {
				res.Bounds[i].Complete = d.Completed(i)
			}
		}
	}
	for {
		if err := ctx.Err(); err != nil {
			finish()
			return res, err
		}
		if !sched.Next() {
			res.Complete = true
			break
		}
		bound(sched.Bound())
		if res.Runs == opts.Budget {
			break
		}
		trace, err := exec.RunWith(ctx, srv, tpl, plan, sched.Choose, opts.Exec)
		res.Runs++
		if err != nil {
			finish()
			if errors.Is(err, ErrDiverged) {
				return res, err
			}
			return res, fmt.Errorf("schedule %d (%v): %w", res.Runs, trace.Schedule, err)
		}
		rep := oracle.Analyze(plan, trace)
		if err := ScheduleAppError(plan, trace, rep); err != nil {
			finish()
			return res, fmt.Errorf("schedule %d (%v): %w", res.Runs, trace.Schedule, err)
		}
		o := Classify(plan, rep)
		if slices.ContainsFunc(rep.Events, func(e oracle.Event) bool { return e.Victim != nil }) {
			res.AppWaited++
		}
		sched.End(o)
		bound(sched.Preemptions()).Schedules++
		if opts.OnSchedule != nil {
			opts.OnSchedule(trace.Schedule, o)
		}
		if opts.OnRun != nil {
			opts.OnRun(trace, rep, o)
		}
		switch o {
		case Pass:
			res.Passed++
		case GaveUpSafely:
			res.GaveUp++
		case Fail:
			res.Failed++
			run := &Run{Number: res.Runs, Schedule: trace.Schedule, Preemptions: sched.Preemptions(), Report: rep, Trace: trace, After: time.Since(start)}
			if res.First == nil {
				res.First = run
			}
			stop := true
			if opts.StopWhen != nil {
				if stop, err = opts.StopWhen(run); err != nil {
					finish()
					return res, err
				}
			}
			if stop && !opts.All {
				res.Stopped = run
			}
		}
		if res.Stopped != nil {
			break
		}
	}
	finish()
	return res, nil
}
