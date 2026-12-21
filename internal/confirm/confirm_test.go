package confirm

import (
	"context"
	"errors"
	"slices"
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
	if !strings.HasPrefix(file, "testdata/") {
		file = "../../corpus/" + file
	}
	w, err := workload.Load(file + ".yaml")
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

// event returns the scene's last event of a kind.
func (s scene) event(t *testing.T, k oracle.Kind) oracle.Event {
	t.Helper()
	var found []oracle.Event
	for _, e := range s.run.Report.Events {
		if e.Kind == k {
			found = append(found, e)
		}
	}
	if len(found) == 0 {
		t.Fatalf("no event of kind %s in %+v", k, s.run.Report.Events)
	}
	return found[len(found)-1]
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
	{"deadlock the migration closes", "testdata/deadlock_by_migration",
		"app.1 app.2 migration.group.begin migration.1 app.3 migration.2", oracle.Deadlock},
	{"two writers of one row", "testdata/hot_row", "migration.1.begin migration.1 first.1 first.2 second.1", oracle.HeldLock},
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

// A deadlock that never happened is not confirmed, whichever step is named.
func TestForgedDeadlockIsNotConfirmed(t *testing.T) {
	s := play(t, stalls[0].file, stalls[0].schedule)
	for i, r := range s.run.Trace.Steps {
		forged := oracle.Event{Kind: oracle.Deadlock, Cycle: []string{"migration", "writer"}, Step: i, StepID: r.Step}
		if res := s.intervene(t, forged, removeMigration); res.Confirmed {
			t.Errorf("confirmed a deadlock at %s", r.Step)
		}
	}
}

// With a migration that only seems to be gone, the cycle closes all the same
// and the second run must see it.
func TestFinishCycleSeesADeadlock(t *testing.T) {
	s := play(t, stalls[3].file, stalls[3].schedule)
	ev := s.event(t, oracle.Deadlock)
	x := experiment{srv: s.srv, tpl: s.tpl, plan: s.plan, steps: s.run.Trace.Steps, ev: ev}
	err := x.onFresh(s.ctx, func(e *exec.Executor) error {
		tr, why, _, err := x.replay(s.ctx, e, ev.Step)
		if err != nil || why != "" {
			t.Fatal(why, err)
		}
		ok, why, err := x.finishCycle(s.ctx, e, tr.Steps[ev.Step-1])
		if ok || !strings.Contains(why, "aborted by a deadlock") {
			t.Errorf("%v: %s", ok, why)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// Only a difference at a deadlock is worth another try.
func TestReplayTellsAnotherVictim(t *testing.T) {
	s := play(t, stalls[3].file, stalls[3].schedule)
	closing := s.event(t, oracle.Deadlock).Step
	for _, c := range []struct {
		step int
		want bool
	}{{closing, true}, {0, false}} {
		steps := slices.Clone(s.run.Trace.Steps)
		steps[c.step].Outcome = "other"
		x := experiment{srv: s.srv, tpl: s.tpl, plan: s.plan, steps: steps}
		err := x.onFresh(s.ctx, func(e *exec.Executor) error {
			_, why, other, err := x.replay(s.ctx, e, len(steps))
			if why == "" || other != c.want {
				t.Errorf("step %d: another victim %v, want %v (%s)", c.step, other, c.want, why)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

// One signature, two answers: the fixer would wait for the editor's row in
// the first schedule and for nothing but the migration in the second. The
// first answer must not hide the second.
func TestCollectorTestsAnUnconfirmedFindingAgain(t *testing.T) {
	const file = "testdata/row_lock_unseen"
	s := play(t, file, "editor.1 editor.2 migration.1.begin migration.1 fixer.1")
	other := play(t, file, "migration.1.begin migration.1 fixer.1")
	c := Collector{Confirm: func(run *explore.Run, e oracle.Event) (Result, error) {
		return Finding(s.ctx, s.srv, s.tpl, s.plan, run, e)
	}}
	for _, x := range []struct {
		run  *explore.Run
		want bool
	}{{s.run, false}, {s.run, false}, {other.run, true}, {s.run, true}} {
		got, err := c.Add(x.run)
		if err != nil || got != x.want {
			t.Errorf("confirmed %v (%v), want %v", got, err, x.want)
		}
		if len(c.Found) != 1 {
			t.Fatalf("%d findings, want 1: %+v", len(c.Found), c.Found)
		}
	}
	if c.Found[0].Run != other.run || !c.Found[0].Result.Confirmed {
		t.Errorf("kept %+v", c.Found[0])
	}
}

// When a test breaks, every finding of the schedule is still there to report.
func TestCollectorKeepsAFindingItCouldNotTest(t *testing.T) {
	broken := errors.New("lost")
	c := Collector{Confirm: func(*explore.Run, oracle.Event) (Result, error) { return Result{}, broken }}
	_, err := c.Add(&explore.Run{Report: oracle.Report{Events: []oracle.Event{{Kind: oracle.QueueStall}, {Kind: oracle.HeldLock}}}})
	if !errors.Is(err, broken) || len(c.Found) != 2 || c.Found[0].Result.Confirmed || c.Found[0].Result.Event.Kind != oracle.QueueStall {
		t.Errorf("%v, %+v", err, c.Found)
	}
	// Neither was shown not to be caused by the migration.
	for _, f := range c.Found {
		if !f.Result.Untested || !strings.HasPrefix(f.Result.String(), "NOT TESTED") {
			t.Errorf("%+v reads %q", f, f.Result)
		}
	}
}

func TestWentThrough(t *testing.T) {
	for _, c := range []struct {
		name, code string
		want       bool
	}{
		{"finished", "", true},
		{"finished with its own error", "23505", true},
		{"cancelled instead", "57014", false},
		{"deadlocked instead", "40P01", false},
	} {
		if got, why := wentThrough(exec.Statement{Step: "writer.1", Code: c.code}, exec.Snapshot{}, nil); got != c.want {
			t.Errorf("%s: %v (%s)", c.name, got, why)
		}
	}
}

// Another app statement cancelled along with the migration spoils the
// experiment, even though the victim went through.
func TestOnlyMigrationRemoved(t *testing.T) {
	after := exec.StepResult{Finished: []exec.Statement{{Step: "migration.1", Code: "57014"}}}
	if why := onlyMigrationRemoved(exec.Snapshot{}, after); why != "" {
		t.Error(why)
	}
	after.Finished = append(after.Finished, exec.Statement{Step: "reader.1", Code: "57014"})
	if onlyMigrationRemoved(exec.Snapshot{}, after) == "" {
		t.Error("a cancelled app statement went unseen")
	}
}

// Only an experiment that showed the app would still wait, for an app
// session, refutes a finding; one that was not tested, or failed another
// way, does not.
func TestWaitsAnyway(t *testing.T) {
	for _, c := range []struct {
		r    Result
		want bool
	}{
		{Result{Why: "fixer.1 " + waitsAnyway + ", now for batch"}, true},
		{Result{Why: "writer.1 " + waitsAnyway + ", and no session it waits for can go on"}, true},
		{Result{Confirmed: true, Why: "writer.1 went through"}, false},
		{Result{Untested: true, Why: "the experiment did not finish"}, false},
		{Result{Why: "the migration's wait was not cancelled"}, false},
	} {
		if got := c.r.WaitsAnyway(); got != c.want {
			t.Errorf("%+v: %v, want %v", c.r, got, c.want)
		}
	}
}
