package explore

import (
	"context"
	"errors"
	"fmt"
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
// fair when lock_timeout fired at most retry times for each migration unit;
// only a fair schedule must complete.
func Classify(plan *workload.Plan, rep oracle.Report) Outcome {
	if len(rep.Findings()) > 0 || len(rep.Waiting) > 0 {
		return Fail
	}
	if rep.Pass() {
		return Pass
	}
	if !Fair(plan, rep) && len(rep.Incomplete) > 0 && rep.Error == "" && len(failedAsserts(rep)) == 0 {
		return GaveUpSafely
	}
	return Fail
}

// Fair reports whether lock_timeout fired at most retry times for every
// migration unit.
func Fair(plan *workload.Plan, rep oracle.Report) bool {
	unit := map[string]int{}
	for _, sp := range plan.Sessions {
		for _, st := range sp.Steps {
			unit[st.ID] = st.Unit
		}
	}
	fired := map[int]int{}
	for _, t := range rep.Timeouts {
		fired[unit[t.Step]]++
	}
	for _, n := range fired {
		if n > plan.Workload.Migration.Retry {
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
	// All runs every schedule instead of stopping at the first that fails.
	All bool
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
	Schedule    []string      `json:"schedule"`
	Preemptions int           `json:"preemptions"`
	Report      oracle.Report `json:"report"`
}

// Result is the outcome of an exploration.
type Result struct {
	Bounds      []Bound `json:"bounds"`
	Runs        int     `json:"runs"`
	Passed      int     `json:"passed"`
	GaveUp      int     `json:"gave_up_safely"`
	Failed      int     `json:"failed"`
	Complete    bool    `json:"complete"` // every schedule within the largest bound ran
	First       *Run    `json:"first,omitempty"`
	Elapsed     time.Duration
	FirstFailAt time.Duration // time to the first failing schedule
}

// Explore runs schedules chosen by sched until it has none left, the budget
// runs out, or (unless opts.All) a schedule fails. An engine error, a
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
		o := Classify(plan, rep)
		sched.End(o)
		bound(sched.Preemptions()).Schedules++
		switch o {
		case Pass:
			res.Passed++
		case GaveUpSafely:
			res.GaveUp++
		case Fail:
			res.Failed++
			if res.First == nil {
				res.First = &Run{Schedule: trace.Schedule, Preemptions: sched.Preemptions(), Report: rep}
				res.FirstFailAt = time.Since(start)
			}
		}
		if o == Fail && !opts.All {
			break
		}
	}
	finish()
	return res, nil
}
