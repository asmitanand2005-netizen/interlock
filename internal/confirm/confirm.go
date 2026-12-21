// Package confirm tests whether a finding is really the migration's doing,
// by intervention instead of by reading the lock views again.
//
// It replays the finding's own schedule on a fresh database up to the
// finding, checks that every step went as before and that the finding is
// there again, and then takes away one thing: the migration. Its waiting
// statement is cancelled, or its open transaction rolled back. If the
// migration was the cause, the app statement that was stuck goes through
// while every session that was not waiting stays exactly as it was.
//
// PostgreSQL has already broken a deadlock by the time it is reported, so a
// deadlock takes two runs: one shows it again, the other takes the migration
// away just before the step that closed the cycle and lets the cycle's app
// sessions finish.
package confirm

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/asmitanand2005-netizen/interlock/internal/exec"
	"github.com/asmitanand2005-netizen/interlock/internal/explore"
	"github.com/asmitanand2005-netizen/interlock/internal/oracle"
	"github.com/asmitanand2005-netizen/interlock/internal/pg"
	"github.com/asmitanand2005-netizen/interlock/internal/workload"
)

// Result is the outcome of one intervention. A finding that could not be
// confirmed keeps its place in every report, with Why saying what went
// against it.
type Result struct {
	Event     oracle.Event
	Confirmed bool
	// Untested marks a finding whose experiment never finished, because the
	// search broke first. It is neither confirmed nor shown not to be.
	Untested bool
	Why      string
}

// waitsAnyway is how an experiment says the victim still waited, for an
// app session, with the migration taken out.
const waitsAnyway = "still waits without the migration"

// WaitsAnyway reports whether the experiment showed the app statement would
// have waited even without the migration (for a row lock another app
// session holds, say): the finding is refuted, not just unconfirmed.
func (r Result) WaitsAnyway() bool {
	return !r.Confirmed && !r.Untested && strings.Contains(r.Why, waitsAnyway)
}

func (r Result) String() string {
	switch {
	case r.Confirmed:
		return "CONFIRMED: " + r.Why
	case r.Untested:
		return "NOT TESTED: " + r.Why
	}
	return "NOT CONFIRMED: " + r.Why
}

// remover takes the suspected cause out of a run; last is the step before it.
// Tests pass ones that take out nothing, or the wrong thing.
type remover func(ctx context.Context, e *exec.Executor, last exec.StepResult) (exec.StepResult, error)

func removeMigration(ctx context.Context, e *exec.Executor, _ exec.StepResult) (exec.StepResult, error) {
	return e.RemoveMigration(ctx)
}

// Finding confirms event ev, which the schedule run showed. An error means
// the engine broke, not that the finding is unconfirmed.
func Finding(ctx context.Context, srv *pg.Server, tpl *pg.Template, plan *workload.Plan, run *explore.Run, ev oracle.Event) (Result, error) {
	return intervene(ctx, srv, tpl, plan, run, ev, removeMigration)
}

// attempts bounds the replays of a schedule with a deadlock in it: which
// statement PostgreSQL aborts depends on timing, so a replay can go another
// way through no fault of the finding.
const attempts = 5

func intervene(ctx context.Context, srv *pg.Server, tpl *pg.Template, plan *workload.Plan, run *explore.Run, ev oracle.Event, remove remover) (res Result, err error) {
	if ev.Step < 0 || ev.Step >= len(run.Trace.Steps) {
		return res, fmt.Errorf("confirm %s: step %d is not in its schedule", ev.Kind, ev.Step)
	}
	x := experiment{srv: srv, tpl: tpl, plan: plan, steps: run.Trace.Steps, ev: ev, remove: remove}
	for range attempts {
		var other bool // another deadlock victim than in the recorded run
		if ev.Kind == oracle.Deadlock {
			res, other, err = x.deadlock(ctx)
		} else {
			res, other, err = x.stall(ctx)
		}
		if err != nil {
			return res, fmt.Errorf("confirm %s: %w", ev.Kind, err)
		}
		if !other {
			break
		}
	}
	res.Event = ev
	return res, nil
}

// experiment is one finding with what is needed to replay it.
type experiment struct {
	srv    *pg.Server
	tpl    *pg.Template
	plan   *workload.Plan
	steps  []exec.StepResult
	ev     oracle.Event
	remove remover
}

// onFresh runs f against a fresh database.
func (x experiment) onFresh(ctx context.Context, f func(*exec.Executor) error) (err error) {
	e, err := exec.Start(ctx, x.srv, x.tpl, x.plan, exec.Options{})
	if err != nil {
		return err
	}
	defer func() {
		if cerr := e.Close(context.WithoutCancel(ctx)); cerr != nil && err == nil {
			err = fmt.Errorf("close: %w", cerr)
		}
	}()
	return f(e)
}

// replay plays the first n recorded steps and compares each with what it did
// before. It returns why the replay differs, or "", and whether the
// difference is at a deadlock, where another try may go the recorded way.
func (x experiment) replay(ctx context.Context, e *exec.Executor, n int) (tr *exec.Trace, why string, other bool, err error) {
	tr = &exec.Trace{}
	for i := range x.steps[:n] {
		want := &x.steps[i]
		got, err := e.Step(ctx, want.Step)
		if err != nil {
			return tr, "", false, err
		}
		tr.Steps = append(tr.Steps, got)
		if o, w := explore.Observe(&got), explore.Observe(want); o != w {
			return tr, fmt.Sprintf("the replay went another way at %s: %s, was %s", want.Step, o, w), hasDeadlock(got) || hasDeadlock(*want), nil
		}
	}
	return tr, "", false, nil
}

func hasDeadlock(r exec.StepResult) bool {
	return slices.ContainsFunc(r.Finished, func(f exec.Statement) bool { return f.Deadlock })
}

// shownAgain reports whether the replay shows the finding at the same step.
func (x experiment) shownAgain(tr *exec.Trace) bool {
	return slices.ContainsFunc(oracle.Analyze(x.plan, tr).Events, func(e oracle.Event) bool {
		return e.Key() == x.ev.Key() && e.Step == x.ev.Step
	})
}

const notShown = "the replay did not show the finding again"

// stall replays up to the finding, takes the migration out and sees whether
// the victim goes through.
func (x experiment) stall(ctx context.Context) (res Result, other bool, err error) {
	err = x.onFresh(ctx, func(e *exec.Executor) error {
		tr, why, o, err := x.replay(ctx, e, x.ev.Step+1)
		if err != nil || why != "" {
			res.Why, other = why, o
			return err
		}
		if !x.shownAgain(tr) {
			res.Why = notShown
			return nil
		}
		last := tr.Steps[x.ev.Step]
		after, err := x.remove(ctx, e, last)
		if err != nil {
			return err
		}
		if res.Why = onlyMigrationRemoved(last.Snapshot, after); res.Why != "" {
			return nil
		}
		res.Confirmed, res.Why, err = x.released(ctx, e, last.Snapshot, after)
		return err
	})
	return res, other, err
}

// deadlock needs two runs, because PostgreSQL has broken the cycle by the
// time it is reported. The first shows that the closing step deadlocks with
// the migration there. The second takes the migration out just before that
// step and lets the app sessions of the cycle finish.
func (x experiment) deadlock(ctx context.Context) (res Result, other bool, err error) {
	err = x.onFresh(ctx, func(e *exec.Executor) error {
		tr, why, o, err := x.replay(ctx, e, x.ev.Step)
		if err != nil || why != "" {
			res.Why, other = why, o
			return err
		}
		// Its outcome is not compared: the victim may be another one.
		closing, err := e.Step(ctx, x.steps[x.ev.Step].Step)
		if err != nil {
			return err
		}
		tr.Steps = append(tr.Steps, closing)
		if !x.shownAgain(tr) {
			res.Why = notShown
		}
		return nil
	})
	if err != nil || res.Why != "" {
		return res, other, err
	}
	err = x.onFresh(ctx, func(e *exec.Executor) error {
		tr, why, o, err := x.replay(ctx, e, x.ev.Step)
		if err != nil || why != "" {
			res.Why, other = why, o
			return err
		}
		var last exec.StepResult // nothing has run when the first step closes the cycle
		if x.ev.Step > 0 {
			last = tr.Steps[x.ev.Step-1]
		}
		after, err := x.remove(ctx, e, last)
		if err != nil {
			return err
		}
		if res.Why = onlyMigrationRemoved(last.Snapshot, after); res.Why != "" {
			return nil
		}
		res.Confirmed, res.Why, err = x.finishCycle(ctx, e, after)
		return err
	})
	return res, other, err
}

// finishCycle plays the closing step, if it is the app's, and then the rest
// of the cycle's app sessions. Other app sessions run on only when the cycle
// has to wait for one.
func (x experiment) finishCycle(ctx context.Context, e *exec.Executor, r exec.StepResult) (bool, string, error) {
	inCycle := func(id string) bool { return slices.Contains(x.ev.Cycle, sessionOf(id)) }
	next := x.steps[x.ev.Step].Step
	if sessionOf(next) == workload.MigrationSession {
		next = ""
	}
	for {
		for _, f := range r.Finished {
			if f.Deadlock && inCycle(f.Step) {
				return false, fmt.Sprintf("%s was aborted by a deadlock without the migration too", f.Step), nil
			}
		}
		if next == "" {
			waiting := slices.ContainsFunc(r.Snapshot.Sessions, func(s exec.SessionState) bool {
				return s.Pending != "" && slices.Contains(x.ev.Cycle, s.Name)
			})
			enabled := e.Enabled()
			switch i := slices.IndexFunc(enabled, inCycle); {
			case i >= 0:
				next = enabled[i]
			case !waiting:
				return true, fmt.Sprintf("with the migration there, %s closes the cycle; with the migration taken out just before it, the app sessions of the cycle ran to their end without a deadlock", x.ev.StepID), nil
			case len(enabled) > 0:
				next = enabled[0]
			default:
				return false, "the cycle's app sessions did not finish without the migration", nil
			}
		}
		var err error
		if r, err = e.Step(ctx, next); err != nil {
			return false, "", err
		}
		next = ""
	}
}

// onlyMigrationRemoved checks the intervention itself: the migration holds
// and waits for nothing any more, and every app session that was not waiting
// is exactly as it was, locks included. It returns what is wrong, or "".
func onlyMigrationRemoved(before exec.Snapshot, after exec.StepResult) string {
	if m := after.Snapshot.Session(workload.MigrationSession); m.Pending != "" || m.Tx == "in-transaction" || m.Tx == "failed-transaction" {
		return "the migration was still there after it should have been removed"
	}
	for _, f := range after.Finished {
		if f.Code == "57014" && sessionOf(f.Step) != workload.MigrationSession {
			return fmt.Sprintf("%s was cancelled along with the migration", f.Step)
		}
	}
	for _, s := range before.Sessions {
		if s.Name == workload.MigrationSession || s.Pending != "" {
			continue
		}
		if !reflect.DeepEqual(s, after.Snapshot.Session(s.Name)) || !reflect.DeepEqual(granted(before, s.Name), granted(after.Snapshot, s.Name)) {
			return fmt.Sprintf("removing the migration also changed session %s", s.Name)
		}
	}
	return ""
}

func granted(s exec.Snapshot, session string) []exec.Lock {
	var out []exec.Lock
	for _, l := range s.Locks {
		if l.Session == session && l.Granted {
			out = append(out, l)
		}
	}
	return out
}

// released says whether the victim of a stall goes through once the
// migration is gone. It may then wait for app sessions that were themselves
// stuck behind the migration, for a row they both write: those are run on.
// If anything else keeps it waiting, the migration was not what held it.
func (x experiment) released(ctx context.Context, e *exec.Executor, before exec.Snapshot, r exec.StepResult) (bool, string, error) {
	v := x.ev.Victim
	var ran []string
	for {
		if f, ok := r.Finish(v.Step); ok {
			ok, why := wentThrough(f, before, ran)
			return ok, why, nil
		}
		next, why := runOn(v, before, r.Snapshot, e.Enabled())
		if why != "" {
			return false, why, nil
		}
		ran = append(ran, next)
		var err error
		if r, err = e.Step(ctx, next); err != nil {
			return false, "", err
		}
	}
}

// runOn picks the next step of a session the victim now waits for, directly
// or through others, or says why there is none.
func runOn(v *oracle.Party, before, now exec.Snapshot, enabled []string) (step, why string) {
	chain := []string{v.Session}
	for i := 0; i < len(chain); i++ {
		for _, b := range now.Session(chain[i]).BlockedBy {
			if !slices.Contains(before.Session(b).BlockedBy, workload.MigrationSession) {
				return "", fmt.Sprintf("%s %s, now for %s", v.Step, waitsAnyway, b)
			}
			if !slices.Contains(chain, b) {
				chain = append(chain, b)
			}
		}
	}
	for _, id := range enabled {
		if s := sessionOf(id); s != v.Session && slices.Contains(chain, s) {
			return id, ""
		}
	}
	return "", fmt.Sprintf("%s %s, and no session it waits for can go on", v.Step, waitsAnyway)
}

// wentThrough judges how the victim's statement ended. One that was itself
// cancelled was not released: the wrong statement was taken away.
func wentThrough(f exec.Statement, before exec.Snapshot, ran []string) (bool, string) {
	if f.Code == "57014" || f.Code == "40P01" {
		return false, fmt.Sprintf("%s was aborted (%s), not released", f.Step, f.Code)
	}
	how := "its transaction was rolled back"
	if before.Session(workload.MigrationSession).Pending != "" {
		how = "its wait was cancelled"
	}
	end := "went through"
	if f.Code != "" {
		end = "stopped waiting (it ended with error " + f.Code + ")"
	}
	if len(ran) > 0 {
		end += " after " + strings.Join(ran, ", ") + " of sessions that were stuck behind the migration too"
	}
	return true, fmt.Sprintf("with the migration taken out at this point (%s), %s %s; sessions that were not waiting stayed as they were", how, f.Step, end)
}

// Collector confirms the findings of a search as they come up.
type Collector struct {
	// Confirm tests one finding; Finding does it for real.
	Confirm func(*explore.Run, oracle.Event) (Result, error)
	// Found holds each different finding once, in the order they first came
	// up: with the schedule that confirmed it, or with the first that showed
	// it while none has.
	Found []Found
}

// Found is one finding, the schedule that showed it and how it was tested.
type Found struct {
	Run    *explore.Run
	Result Result
}

// Add tests the findings of a failing schedule and reports whether one of
// them is confirmed, now or before. One that was not confirmed is tested
// again in every schedule that shows it: a row another session has locked is
// not part of what tells two findings apart, so the next schedule may show
// the same one without that row in the way.
func (c *Collector) Add(run *explore.Run) (confirmed bool, err error) {
	at := func(e oracle.Event) int {
		return slices.IndexFunc(c.Found, func(f Found) bool { return f.Result.Event.Key() == e.Key() })
	}
	// All are noted before any is tested, so an error loses none.
	for _, e := range run.Report.Findings() {
		if at(e) < 0 {
			c.Found = append(c.Found, Found{run, Result{Event: e, Untested: true, Why: "the experiment did not finish"}})
		}
	}
	for _, e := range run.Report.Findings() {
		f := &c.Found[at(e)]
		if !f.Result.Confirmed {
			r, err := c.Confirm(run, e)
			if err != nil {
				return confirmed, err
			}
			if r.Confirmed || f.Run == run {
				*f = Found{run, r}
			}
		}
		confirmed = confirmed || f.Result.Confirmed
	}
	return confirmed, nil
}

// Excused reports whether every finding of a failing schedule was shown to
// be one the app would have waited for anyway. Such a schedule does not
// count against the migration; any other unconfirmed finding still does.
func (c *Collector) Excused(run *explore.Run) bool {
	fs := run.Report.Findings()
	for _, e := range fs {
		i := slices.IndexFunc(c.Found, func(f Found) bool { return f.Result.Event.Key() == e.Key() })
		if i < 0 || !c.Found[i].Result.WaitsAnyway() {
			return false
		}
	}
	return len(fs) > 0
}

func sessionOf(step string) string {
	s, _, _ := strings.Cut(step, ".")
	return s
}
