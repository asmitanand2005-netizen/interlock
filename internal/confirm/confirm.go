// Package confirm tests whether a finding is really the migration's doing,
// by intervention instead of by reading the lock views again.
//
// It replays the finding's own schedule on a fresh database up to the
// finding, checks that every step went as before and that the finding is
// there again, and then takes away one thing: the migration. Its waiting
// statement is cancelled, or its open transaction rolled back. If the
// migration was the cause, the app statement that was stuck goes through
// while every other session stays exactly as it was.
//
// PostgreSQL has already broken a deadlock by the time it is reported, so
// for one the migration is taken away just before the step that closed the
// cycle. That step then runs, and no deadlock may follow.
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
	Why       string
}

func (r Result) String() string {
	if r.Confirmed {
		return "CONFIRMED: " + r.Why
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

func intervene(ctx context.Context, srv *pg.Server, tpl *pg.Template, plan *workload.Plan, run *explore.Run, ev oracle.Event, remove remover) (res Result, err error) {
	res.Event = ev
	upTo := ev.Step + 1
	if ev.Kind == oracle.Deadlock {
		upTo = ev.Step
	}
	if upTo < 1 || upTo > len(run.Trace.Steps) {
		return res, fmt.Errorf("confirm %s: step %d is not in its schedule", ev.Kind, ev.Step)
	}
	e, err := exec.Start(ctx, srv, tpl, plan, exec.Options{})
	if err != nil {
		return res, err
	}
	defer func() {
		if cerr := e.Close(context.WithoutCancel(ctx)); cerr != nil && err == nil {
			err = fmt.Errorf("close: %w", cerr)
		}
	}()

	replay := &exec.Trace{}
	for i := 0; i < upTo; i++ {
		want := &run.Trace.Steps[i]
		got, err := e.Step(ctx, want.Step)
		if err != nil {
			return res, fmt.Errorf("confirm %s: %w", ev.Kind, err)
		}
		replay.Steps = append(replay.Steps, got)
		if o, w := explore.Observe(&got), explore.Observe(want); o != w {
			res.Why = fmt.Sprintf("the replay went another way at %s: %s, was %s", want.Step, o, w)
			return res, nil
		}
	}
	last := replay.Steps[upTo-1]
	if ev.Kind != oracle.Deadlock && !slices.ContainsFunc(oracle.Analyze(plan, replay).Events, func(x oracle.Event) bool { return x.Key() == ev.Key() }) {
		res.Why = "the replay did not show the finding again"
		return res, nil
	}

	after, err := remove(ctx, e, last)
	if err != nil {
		return res, fmt.Errorf("confirm %s: remove the migration: %w", ev.Kind, err)
	}
	if why := onlyMigrationRemoved(last.Snapshot, after); why != "" {
		res.Why = why
		return res, nil
	}
	if ev.Kind != oracle.Deadlock {
		res.Confirmed, res.Why = released(ev, after)
		return res, nil
	}
	closing := []exec.StepResult{after}
	if id := run.Trace.Steps[ev.Step].Step; sessionOf(id) != workload.MigrationSession {
		r, err := e.Step(ctx, id)
		if err != nil {
			return res, fmt.Errorf("confirm %s: %w", ev.Kind, err)
		}
		closing = append(closing, r)
	}
	res.Confirmed, res.Why = noDeadlock(ev, closing)
	return res, nil
}

// onlyMigrationRemoved checks the intervention itself: the migration holds
// and waits for nothing any more, and every app session that was not waiting
// is exactly as it was, locks included. It returns what is wrong, or "".
func onlyMigrationRemoved(before exec.Snapshot, after exec.StepResult) string {
	if m := after.Snapshot.Session(workload.MigrationSession); m.Pending != "" || m.Tx == "in-transaction" || m.Tx == "failed-transaction" {
		return "the migration was still there after it should have been removed"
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

// released says whether the victim of a stall went through once the
// migration was gone. A victim that was itself cancelled did not: that would
// be the wrong statement taken away.
func released(ev oracle.Event, after exec.StepResult) (bool, string) {
	v := ev.Victim
	f, ok := after.Finish(v.Step)
	switch {
	case !ok:
		s := after.Snapshot.Session(v.Session)
		return false, fmt.Sprintf("%s still waits without the migration, now for %s", v.Step, strings.Join(s.BlockedBy, " and "))
	case f.Code == "57014" || f.Code == "40P01":
		return false, fmt.Sprintf("%s was aborted (%s), not released", v.Step, f.Code)
	}
	how := "its transaction was rolled back"
	if ev.Kind == oracle.QueueStall {
		how = "its wait was cancelled"
	}
	end := "went through"
	if f.Code != "" {
		end = "stopped waiting (it ended with error " + f.Code + ")"
	}
	return true, fmt.Sprintf("with the migration taken out at this point (%s), %s %s; sessions that were not waiting stayed as they were", how, v.Step, end)
}

// noDeadlock says whether the cycle stayed open once the migration was gone:
// nothing was aborted, and no session of the cycle waits for the migration.
func noDeadlock(ev oracle.Event, steps []exec.StepResult) (bool, string) {
	for _, r := range steps {
		for _, f := range r.Finished {
			if f.Deadlock {
				return false, fmt.Sprintf("%s was aborted by a deadlock without the migration too", f.Step)
			}
		}
	}
	last := steps[len(steps)-1].Snapshot
	for _, name := range ev.Cycle {
		if name != workload.MigrationSession && slices.Contains(last.Session(name).BlockedBy, workload.MigrationSession) {
			return false, fmt.Sprintf("%s still waits for the migration", name)
		}
	}
	return true, fmt.Sprintf("with the migration taken out just before %s, no deadlock followed", ev.StepID)
}

func sessionOf(step string) string {
	s, _, _ := strings.Cut(step, ".")
	return s
}
