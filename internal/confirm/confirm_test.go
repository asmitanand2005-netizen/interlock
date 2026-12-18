package confirm

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asmitanand2005-netizen/interlock/internal/exec"
	"github.com/asmitanand2005-netizen/interlock/internal/explore"
	"github.com/asmitanand2005-netizen/interlock/internal/oracle"
	"github.com/asmitanand2005-netizen/interlock/internal/pg"
	"github.com/asmitanand2005-netizen/interlock/internal/probe"
	"github.com/asmitanand2005-netizen/interlock/internal/workload"
)

// scene is one played schedule of a corpus workload.
type scene struct {
	ctx  context.Context
	srv  *pg.Server
	tpl  *pg.Template
	plan *workload.Plan
	run  *explore.Run
}

func play(t *testing.T, file, schedule string) scene {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	t.Cleanup(cancel)
	w, err := workload.Load(filepath.Join("../../corpus", file+".yaml"))
	if err != nil {
		t.Fatal(err)
	}
	srv, err := pg.Open(ctx, pg.DSN())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := srv.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	tpl, err := srv.NewTemplate(ctx, w.Setup)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := tpl.Drop(context.Background()); err != nil {
			t.Error(err)
		}
	})
	holds, err := probe.Measure(ctx, srv, tpl, w)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := workload.Compile(probe.Apply(w, holds))
	if err != nil {
		t.Fatal(err)
	}
	trace, err := exec.Replay(ctx, srv, tpl, plan, strings.Fields(schedule), exec.Options{})
	if err != nil {
		t.Fatal(err)
	}
	return scene{ctx, srv, tpl, plan, &explore.Run{Schedule: trace.Schedule, Trace: trace, Report: oracle.Analyze(plan, trace)}}
}

// event returns the scene's only event of a kind.
func (s scene) event(t *testing.T, k oracle.Kind) oracle.Event {
	t.Helper()
	var found []oracle.Event
	for _, e := range s.run.Report.Events {
		if e.Kind == k {
			found = append(found, e)
		}
	}
	if len(found) != 1 {
		t.Fatalf("%d events of kind %s in %+v", len(found), k, s.run.Report.Events)
	}
	return found[0]
}

func (s scene) intervene(t *testing.T, e oracle.Event, r remover) Result {
	t.Helper()
	res, err := intervene(s.ctx, s.srv, s.tpl, s.plan, s.run, e, r)
	if err != nil {
		t.Fatal(err)
	}
	t.Log(res)
	return res
}

// stalls are one schedule for each way a migration is taken out: a waiting
// statement, an idle transaction, a transaction that waits, and a deadlock.
var stalls = []struct {
	name, file, schedule string
	kind                 oracle.Kind
}{
	{"queue stall", "stall/catalog/01_add_column", "report.1 report.2 migration.1 writer.1 report.3", oracle.QueueStall},
	{"held lock", "stall/catalog/03_create_index", "migration.1.begin migration.1 checkout.1 checkout.2", oracle.HeldLock},
	{"held while waiting", "stall/catalog/09_hold_one_wait_on_another",
		"report.1 report.2 migration.group.begin migration.1 migration.2 writer.1", oracle.HeldLock},
	{"deadlock", "stall/incident/03_autumn_collation_rollback", "api.1 api.2 migration.1.begin migration.1 api.3", oracle.Deadlock},
}

func TestFindingsAreConfirmed(t *testing.T) {
	for _, c := range stalls {
		t.Run(c.name, func(t *testing.T) {
			s := play(t, c.file, c.schedule)
			res, err := Finding(s.ctx, s.srv, s.tpl, s.plan, s.run, s.event(t, c.kind))
			if err != nil || !res.Confirmed {
				t.Errorf("%v, err %v", res, err)
			}
		})
	}
}

// An intervention that takes out nothing must confirm nothing.
func TestTakingOutNothingConfirmsNothing(t *testing.T) {
	nothing := func(_ context.Context, _ *exec.Executor, last exec.StepResult) (exec.StepResult, error) {
		return exec.StepResult{Snapshot: last.Snapshot}, nil
	}
	for _, c := range stalls {
		t.Run(c.name, func(t *testing.T) {
			s := play(t, c.file, c.schedule)
			if res := s.intervene(t, s.event(t, c.kind), nothing); res.Confirmed {
				t.Error("confirmed although the migration was never taken out")
			}
		})
	}
}

// Ending the open read also releases the writer, and the migration finishes
// and is gone too. It was not the migration that was taken out, though.
func TestTakingOutTheHolderConfirmsNothing(t *testing.T) {
	s := play(t, stalls[0].file, stalls[0].schedule)
	res := s.intervene(t, s.event(t, oracle.QueueStall), func(ctx context.Context, e *exec.Executor, _ exec.StepResult) (exec.StepResult, error) {
		return e.Step(ctx, "report.3")
	})
	if res.Confirmed || !strings.Contains(res.Why, "changed session report") {
		t.Errorf("%v", res)
	}
}

// These app statements are in the queue behind the migration, but another app
// session would keep them waiting anyway. An oracle that called them stalls
// would be wrong, and the intervention says so.
func TestAppsOwnWaitsAreNotConfirmed(t *testing.T) {
	for _, c := range []struct {
		file, schedule string
		kind           oracle.Kind
	}{
		{"safe/negatives/05_blocked_by_app_and_migration", "batch.1 batch.2 migration.1 writer.1 batch.3", oracle.AppBlocked},
		{"safe/negatives/06_row_lock_wait", "editor.1 editor.2 migration.1 fixer.1 editor.3", oracle.Unclassified},
	} {
		t.Run(c.file, func(t *testing.T) {
			s := play(t, c.file, c.schedule)
			if res := s.intervene(t, s.event(t, c.kind), removeMigration); res.Confirmed || !strings.Contains(res.Why, "still waits without the migration") {
				t.Errorf("%v", res)
			}
		})
	}
}

// The finding has to come back before anything is taken out.
func TestReplayMustMatch(t *testing.T) {
	s := play(t, stalls[0].file, stalls[0].schedule)
	ev := s.event(t, oracle.QueueStall)
	other := ev
	other.Hold = "long"
	if res := s.intervene(t, other, removeMigration); res.Confirmed || !strings.Contains(res.Why, "did not show the finding again") {
		t.Errorf("a finding that is not there: %v", res)
	}
	s.run.Trace.Steps[2].Outcome = exec.Done
	if res := s.intervene(t, ev, removeMigration); res.Confirmed || !strings.Contains(res.Why, "went another way at migration.1") {
		t.Errorf("a replay that differs: %v", res)
	}
	ev.Step = 99
	if _, err := intervene(s.ctx, s.srv, s.tpl, s.plan, s.run, ev, removeMigration); err == nil {
		t.Error("a step outside the schedule must be an error")
	}
}

func TestReleased(t *testing.T) {
	ev := oracle.Event{Kind: oracle.QueueStall, Victim: &oracle.Party{Session: "writer", Step: "writer.1"}}
	for _, c := range []struct {
		name string
		f    []exec.Statement
		want bool
	}{
		{"finished", []exec.Statement{{Step: "writer.1", Outcome: exec.Done}}, true},
		{"finished with its own error", []exec.Statement{{Step: "writer.1", Outcome: exec.Failed, Code: "23505"}}, true},
		{"cancelled instead", []exec.Statement{{Step: "writer.1", Outcome: exec.Failed, Code: "57014"}}, false},
		{"another statement finished", []exec.Statement{{Step: "reader.1", Outcome: exec.Done}}, false},
	} {
		if got, why := released(ev, exec.StepResult{Finished: c.f}); got != c.want {
			t.Errorf("%s: %v (%s)", c.name, got, why)
		}
	}
}

func TestNoDeadlock(t *testing.T) {
	ev := oracle.Event{Kind: oracle.Deadlock, Cycle: []string{"a", "migration"}}
	waits := exec.Snapshot{Sessions: []exec.SessionState{{Name: "a", Pending: "a.3", BlockedBy: []string{"migration"}}}}
	for _, c := range []struct {
		name string
		r    exec.StepResult
		want bool
	}{
		{"gone", exec.StepResult{Finished: []exec.Statement{{Step: "a.3", Outcome: exec.Done}}}, true},
		{"deadlock anyway", exec.StepResult{Finished: []exec.Statement{{Step: "a.3", Outcome: exec.Failed, Code: "40P01", Deadlock: true}}}, false},
		{"still waits for the migration", exec.StepResult{Snapshot: waits}, false},
	} {
		if got, why := noDeadlock(ev, []exec.StepResult{c.r}); got != c.want {
			t.Errorf("%s: %v (%s)", c.name, got, why)
		}
	}
}
