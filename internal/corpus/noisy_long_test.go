package corpus

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/asmitanand2005-netizen/interlock/internal/explore"
	"github.com/asmitanand2005-netizen/interlock/internal/oracle"
	"github.com/asmitanand2005-netizen/interlock/internal/pg"
	"github.com/asmitanand2005-netizen/interlock/internal/probe"
	"github.com/asmitanand2005-netizen/interlock/internal/workload"
)

// Noise must not add a bug: every finding in every schedule of a noisy
// variant with at most 1 preemption is one its base case has too. This runs
// many schedules, so only with INTERLOCK_LONG=1 (make test-long).
func TestNoiseAddsNoBug(t *testing.T) {
	if os.Getenv("INTERLOCK_LONG") == "" {
		t.Skip("set INTERLOCK_LONG=1 to run it (several minutes)")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Minute)
	defer cancel()
	srv, err := pg.Open(ctx, pg.DSN())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = srv.Close(context.WithoutCancel(ctx)) }()
	for _, v := range Variants {
		t.Run(v.Base, func(t *testing.T) {
			base := loadBase(t, v.Base)
			noisy, err := Noisy(base, v.Seed)
			if err != nil {
				t.Fatal(err)
			}
			want, _ := allFindings(t, ctx, srv, base, 2)
			got, runs := allFindings(t, ctx, srv, noisy, 1)
			t.Logf("base %v; noisy %v in %d schedules", want, got, runs)
			for f := range got {
				if !want[f] {
					t.Errorf("the noise adds %s", f)
				}
			}
			if !got[label(base.ExpectFinding, base.Mechanism)] {
				t.Error("the noisy variant lost the expected finding")
			}
		})
	}
}

// allFindings returns every finding in every schedule up to bound k.
func allFindings(t *testing.T, ctx context.Context, srv *pg.Server, w *workload.Workload, k int) (map[string]bool, int) {
	t.Helper()
	tpl, err := srv.NewTemplate(ctx, w.Setup)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := tpl.Drop(context.WithoutCancel(ctx)); err != nil {
			t.Error(err)
		}
	}()
	holds, err := probe.Measure(ctx, srv, tpl, w)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := workload.Compile(probe.Apply(w, holds))
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	res, err := explore.Explore(ctx, srv, tpl, plan, explore.NewDFS(k), explore.Options{Budget: 5000, StopWhen: func(rep oracle.Report) bool {
		for _, e := range rep.Findings() {
			found[describe(e)] = true
		}
		return false
	}})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Complete {
		t.Fatalf("%s: search not complete after %d schedules", w.Name, res.Runs)
	}
	return found, res.Runs
}
