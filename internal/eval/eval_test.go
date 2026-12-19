package eval

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/asmitanand2005-netizen/interlock/internal/pg"
)

// A small evaluation end to end: the classic queue stall, a held index
// lock, and a safe control where the writer is queued behind the migration
// but also blocked by an app session's lock. Ours calls the control safe;
// the cruder oracle that counts any wait for the migration does not.
func TestRunSmall(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	cfg := &Config{Version: 1, Corpus: "testdata/corpus", K: 2, Budget: 200, Baseline: []string{"stall"}, Resets: 2}
	cfg.Random.Schedules, cfg.Random.Seed = 30, 1
	cfg.Orders.Count, cfg.Orders.Seed = 3, 1
	rep, err := Run(ctx, pg.DSN(), cfg, "", io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	tot := rep.Totals
	if len(rep.Cases) != 3 || tot.Stalls != 2 || tot.StallsFound != 2 || tot.Safe != 1 || tot.FalseAlarms != 0 || tot.Errors != 0 {
		t.Fatalf("totals %+v\ncases %+v", tot, rep.Cases)
	}
	if tot.SafeCouldAlarm != 1 || tot.CrudeBlockedByMigAlarms != 1 || tot.CrudeAnyWaitAlarms != 1 {
		t.Errorf("the control's waits: %+v", tot)
	}
	if tot.Findings == 0 || tot.Confirmed != tot.Findings || tot.Holds != 3 || tot.HoldsAgree != 3 || tot.Replays == 0 || tot.Checked == 0 {
		t.Errorf("totals %+v", tot)
	}
	stalls := map[string]Case{}
	for _, c := range rep.Cases {
		if c.Expect == "stall" {
			stalls[c.Path] = c
			if c.K != 1 || !c.AnyWait || !c.BlockedByMig {
				t.Errorf("stall case %+v", c)
			}
		}
	}

	if len(rep.Baseline) != 2 {
		t.Fatalf("baseline %+v", rep.Baseline)
	}
	hits := 0
	for _, b := range rep.Baseline {
		r := b.Random
		if b.Error != "" || r.Schedules != 30 || r.Distinct < 1 || r.Distinct > 30 || r.Lo > r.P || r.P > r.Hi {
			t.Errorf("%s: random %+v (%s)", b.Path, r, b.Error)
		}
		if r.Hits > 0 && (r.FirstHit < 1 || r.Expected != 30/float64(r.Hits)) {
			t.Errorf("%s: random %+v", b.Path, r)
		}
		hits += r.Hits
		// The executor's order finds the stall where the corpus search
		// did, since both stop at the first schedule with it.
		stall := stalls[b.Path]
		if bd := b.Bounded; bd.Default != stall.Schedules || len(bd.Orders) != 3 || bd.Missed != 0 ||
			float64(bd.Min) > bd.Median || bd.Median > float64(bd.Max) {
			t.Errorf("%s: bounded %+v, corpus search %d schedules", b.Path, bd, stall.Schedules)
		}
	}
	// The held index lock needs one switch out of a short transaction:
	// random scheduling meets it (5 of 20 when this was written).
	if hits == 0 {
		t.Error("random scheduling never hit either stall in 30 schedules each")
	}
	if len(rep.Reset) != 2 || rep.Reset[0].MedianMS <= 0 || rep.Reset[1].MedianMS <= 0 {
		t.Errorf("reset %+v", rep.Reset)
	}
	if rep.Postgres == "" || rep.Squawk != nil {
		t.Errorf("postgres %q, squawk %+v", rep.Postgres, rep.Squawk)
	}
}

// A baseline group that names no workload is refused before anything runs,
// not reported as an empty comparison.
func TestRunRefusesAnUnknownBaselineGroup(t *testing.T) {
	cfg := &Config{Version: 1, Corpus: "testdata/corpus", K: 2, Budget: 10, Baseline: []string{"noisy"}, Resets: 1}
	cfg.Random.Schedules, cfg.Orders.Count = 1, 1
	if _, err := Run(context.Background(), pg.DSN(), cfg, "", io.Discard); err == nil || !strings.Contains(err.Error(), `baseline group "noisy"`) {
		t.Errorf("got %v", err)
	}
}
