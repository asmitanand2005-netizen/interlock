package reduce

import (
	"context"
	"errors"
	"slices"

	"github.com/asmitanand2005-netizen/interlock/internal/exec"
	"github.com/asmitanand2005-netizen/interlock/internal/explore"
	"github.com/asmitanand2005-netizen/interlock/internal/oracle"
	"github.com/asmitanand2005-netizen/interlock/internal/pg"
	"github.com/asmitanand2005-netizen/interlock/internal/workload"
)

// deadlockTries is how often a candidate of a deadlock is run before it
// counts as losing it: which session PostgreSQL aborts depends on timing,
// and the steps after the cycle with it, as when confirming a finding.
const deadlockTries = 3

// NewTest tests candidates of w on copies of tpl: each candidate follows
// schedule, cut at the finding ev, projected onto its own steps, and keeps
// the finding when an event of that run matches ev. w must carry the holds
// the original ran with (probe.Apply), so the candidates' step names follow
// from the same holds. The setup is never reduced, so one template serves
// every candidate.
func NewTest(ctx context.Context, srv *pg.Server, tpl *pg.Template, w *workload.Workload, schedule []string, ev oracle.Event) Test {
	prefix := schedule[:min(ev.Step+1, len(schedule))]
	return func(keep []Unit) (Outcome, error) {
		c := Build(w, keep)
		plan, err := workload.Compile(c.Workload)
		if err != nil {
			return Unresolved, nil
		}
		tries := 1
		if ev.Kind == oracle.Deadlock {
			tries = deadlockTries
		}
		for range tries {
			o, err := tryOnce(ctx, srv, tpl, plan, c, prefix, ev)
			if err != nil || o != Gone {
				return o, err
			}
		}
		return Gone, nil
	}
}

// tryOnce runs one attempt at a candidate; tests replace it.
var tryOnce = try

func try(ctx context.Context, srv *pg.Server, tpl *pg.Template, plan *workload.Plan, c *Candidate, prefix []string, ev oracle.Event) (Outcome, error) {
	trace, err := exec.Replay(ctx, srv, tpl, plan, c.Project(prefix), exec.Options{})
	switch {
	case errors.Is(err, exec.ErrNotEnabled):
		return Unresolved, nil
	case err != nil:
		return Gone, err
	}
	rep := oracle.Analyze(plan, trace)
	// A candidate in which an app statement fails (a ROLLBACK TO whose
	// SAVEPOINT was removed, say) is not a valid workload, by the same rule
	// as the search.
	if explore.ScheduleAppError(plan, trace, rep) != nil {
		return Unresolved, nil
	}
	if slices.ContainsFunc(rep.Findings(), func(e oracle.Event) bool { return Matches(ev, e, c.ToOld) }) {
		return Kept, nil
	}
	return Gone, nil
}

// Result is a finished reduction.
type Result struct {
	Candidate *Candidate // the reduced workload and its step names
	Schedule  []string   // the original schedule up to the finding, projected onto it
	Kept      []Unit     // the original statements it keeps
	Before    int        // statements before
	After     int        // and after
	Stats     Stats
}

// Reduce shrinks w (with its measured holds applied) around the finding ev
// shown by schedule.
func Reduce(ctx context.Context, srv *pg.Server, tpl *pg.Template, w *workload.Workload, schedule []string, ev oracle.Event) (*Result, error) {
	units := Units(w)
	kept, st, err := DDMin(units, NewTest(ctx, srv, tpl, w, schedule, ev))
	if err != nil {
		return nil, err
	}
	c := Build(w, kept)
	return &Result{
		Candidate: c,
		Schedule:  c.Project(schedule[:min(ev.Step+1, len(schedule))]),
		Kept:      kept,
		Before:    Statements(w),
		After:     Statements(c.Workload),
		Stats:     st,
	}, nil
}

// Rediscover searches the reduced workload from scratch, without its
// schedule, and reports whether some schedule shows the original finding
// again, and after how many schedules. Rerunning the saved schedule would
// always succeed and prove nothing; this asks whether the reduced case
// still leads a search to the same bug. tpl must hold r's setup, which is
// the original's.
func Rediscover(ctx context.Context, srv *pg.Server, tpl *pg.Template, r *Result, ev oracle.Event, maxK, budget int) (found bool, schedules int, err error) {
	plan, err := workload.Compile(r.Candidate.Workload)
	if err != nil {
		return false, 0, err
	}
	res, err := explore.Explore(ctx, srv, tpl, plan, explore.NewDFS(maxK), explore.Options{Budget: budget,
		StopWhen: func(run *explore.Run) (bool, error) {
			if slices.ContainsFunc(run.Report.Findings(), func(e oracle.Event) bool { return Matches(ev, e, r.Candidate.ToOld) }) {
				found = true
				return true, nil
			}
			return false, nil
		}})
	if err != nil {
		return false, 0, err
	}
	return found, res.Runs, nil
}
