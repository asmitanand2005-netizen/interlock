package corpus

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/asmitanand2005-netizen/interlock/internal/exec"
	"github.com/asmitanand2005-netizen/interlock/internal/oracle"
	"github.com/asmitanand2005-netizen/interlock/internal/pg"
	"github.com/asmitanand2005-netizen/interlock/internal/workload"
)

// A control that never gets into the situation it is named after proves
// nothing. For each hard negative, one schedule is played that does, and
// the situation is checked in the lock snapshot of the step after it.
func TestNegativesAreHard(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	srv, err := pg.Open(ctx, pg.DSN())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = srv.Close(context.Background()) }()

	holds := func(s exec.Snapshot, session, relation, mode string, granted bool) bool {
		return slices.ContainsFunc(s.Locks, func(l exec.Lock) bool {
			return l.Session == session && l.Relation == relation && l.Mode == mode && l.Granted == granted
		})
	}
	blockedBy := func(s exec.Snapshot, session string) []string { return s.Session(session).BlockedBy }
	for _, c := range []struct {
		file, schedule string
		step           int // index of the step whose snapshot shows it
		hard           func(exec.Snapshot, oracle.Report) bool
	}{
		{"01_app_waits_on_app", "closer.1 closer.2 auditor.1 auditor.2 migration.1.begin migration.1 auditor.3 migration.1.commit closer.3 auditor.4", 6,
			func(s exec.Snapshot, _ oracle.Report) bool {
				return holds(s, "migration", "orders", oracle.Share, true) && slices.Equal(blockedBy(s, "auditor"), []string{"closer"})
			}},
		{"02_concurrent_index_waits", "report.1 report.2 migration.1 writer.1 report.3", 3,
			func(s exec.Snapshot, _ oracle.Report) bool {
				return slices.Equal(blockedBy(s, "migration"), []string{"report"}) && s.Session("writer").Pending == ""
			}},
		{"03_queued_with_no_victim", "report.1 report.2 migration.1 report.3", 2,
			func(s exec.Snapshot, _ oracle.Report) bool {
				return holds(s, "migration", "orders", oracle.AccessExclusive, false)
			}},
		{"04_for_update_and_create_index", "migration.1.begin migration.1 picker.1 picker.2 migration.1.commit picker.3 report.1 report.2 report.3", 3,
			func(s exec.Snapshot, _ oracle.Report) bool {
				return holds(s, "migration", "orders", oracle.Share, true) && holds(s, "picker", "orders", oracle.RowShare, true)
			}},
		{"05_blocked_by_app_and_migration", "batch.1 batch.2 migration.1 writer.1 batch.3", 3,
			func(s exec.Snapshot, rep oracle.Report) bool {
				return slices.Contains(blockedBy(s, "writer"), "migration") && rep.Count(oracle.AppBlocked) == 1
			}},
		{"06_row_lock_wait", "editor.1 editor.2 migration.1 fixer.1 editor.3", 3,
			func(s exec.Snapshot, rep oracle.Report) bool {
				return slices.Contains(blockedBy(s, "fixer"), "migration") && rep.Count(oracle.Unclassified) == 1
			}},
		{"07_bounded_queue", "report.1 report.2 migration.1 reader.1 writer.1 report.3", 4,
			func(s exec.Snapshot, rep oracle.Report) bool { return rep.Count(oracle.BoundedStall) == 2 }},
	} {
		t.Run(c.file, func(t *testing.T) {
			w, err := workload.Load("../../corpus/safe/negatives/" + c.file + ".yaml")
			if err != nil {
				t.Fatal(err)
			}
			plan, err := workload.Compile(w)
			if err != nil {
				t.Fatal(err)
			}
			tpl, err := srv.NewTemplate(ctx, w.Setup)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := tpl.Drop(context.WithoutCancel(ctx)); err != nil {
					t.Error(err)
				}
			}()
			tr, err := exec.Run(ctx, srv, tpl, plan, strings.Fields(c.schedule), exec.Options{})
			if err != nil {
				t.Fatalf("%v\n%s", err, tr)
			}
			rep := oracle.Analyze(plan, tr)
			if !c.hard(tr.Steps[c.step].Snapshot, rep) {
				t.Errorf("the schedule does not reach the situation the control is about\nevents %+v\n%s", rep.Events, tr)
			}
			if f := rep.Failures(); len(f) > 0 {
				t.Errorf("a safe schedule failed: %v", f)
			}
		})
	}
}
