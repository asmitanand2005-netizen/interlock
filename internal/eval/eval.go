// Package eval runs the whole evaluation: every corpus workload with
// measurements over every schedule, bounded search against random
// scheduling on the noisy variants, the reset timing, and squawk over the
// same migrations. Everything it reports comes from these runs; the config
// that bounds them is fixed in a committed file first.
package eval

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"path/filepath"
	"runtime/debug"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/asmitanand2005-netizen/interlock/internal/corpus"
	"github.com/asmitanand2005-netizen/interlock/internal/exec"
	"github.com/asmitanand2005-netizen/interlock/internal/explore"
	"github.com/asmitanand2005-netizen/interlock/internal/oracle"
	"github.com/asmitanand2005-netizen/interlock/internal/pg"
	"github.com/asmitanand2005-netizen/interlock/internal/probe"
	"github.com/asmitanand2005-netizen/interlock/internal/workload"
)

// Report is everything one evaluation measured, written as eval.json.
type Report struct {
	Version  int       `json:"version"`
	Commit   string    `json:"commit"` // the binary's VCS revision, with "+dirty" when the tree had changes
	Postgres string    `json:"postgres"`
	Started  time.Time `json:"started"`
	Seconds  float64   `json:"seconds"`
	Config   Config    `json:"config"`
	Cases    []Case    `json:"cases"`
	Traffic  []Case    `json:"traffic,omitempty"` // the traffic-dependent workloads, apart from the corpus
	Totals   Totals    `json:"totals"`
	Baseline []Compare `json:"baseline"`
	// Reductions are the reduced findings, and Reduced their totals.
	Reductions []Reduction `json:"reductions,omitempty"`
	Reduced    Reduced     `json:"reduced"`
	Reset      []Reset     `json:"reset"`
	Squawk     *Squawk     `json:"squawk,omitempty"` // nil when squawk was not given
}

// Case is one corpus workload's evaluation.
type Case struct {
	Path     string `json:"path"`
	Group    string `json:"group"`    // the folder under the corpus root, such as stall/catalog
	Expect   string `json:"expect"`   // stall or safe
	Expected string `json:"expected"` // the label, as finding (mechanism)
	Saw      string `json:"saw"`
	Verdict  string `json:"verdict"`
	OK       bool   `json:"ok"`
	K        int    `json:"k"` // preemptions of the schedule with the expected finding; -1 when none
	// Schedules is how many ran; PerK how many with each preemption count.
	Schedules int   `json:"schedules"`
	PerK      []int `json:"per_k"`
	Complete  bool  `json:"complete"`
	// Findings is how many different findings the search met, Confirmed how
	// many of them taking the migration out confirmed.
	Findings  int `json:"findings"`
	Confirmed int `json:"confirmed"`
	// Counts of schedules: an app statement waited for the migration; a
	// brief held-lock; a bounded stall; the migration gave up safely.
	AppWaited      int `json:"app_waited"`
	BriefHeldLocks int `json:"brief_held_locks"`
	BoundedStalls  int `json:"bounded_stalls"`
	GaveUp         int `json:"gave_up_safely"`
	// The two cruder oracles over the same snapshots: does any schedule show
	// an app statement waiting at all, or waiting with the migration among
	// its blockers.
	AnyWait      bool `json:"crude_any_wait"`
	BlockedByMig bool `json:"crude_blocked_by_migration"`
	// Replays and Checked are the DFS's prefix replays and the replayed
	// steps compared with the first run; a difference would have ended the
	// search with an error.
	Replays int `json:"replays"`
	Checked int `json:"checked_steps"`
	// Holds and HoldsAgree count the migration statements whose hold was
	// measured and those agreeing with the workload's stated hold.
	Holds         int      `json:"holds"`
	HoldsAgree    int      `json:"holds_agree"`
	Disagreements []string `json:"hold_disagreements,omitempty"`
	Error         string   `json:"error,omitempty"`
	Seconds       float64  `json:"seconds"`
}

// Totals sums the cases.
type Totals struct {
	Groups     []Count `json:"groups"`     // as expected, per group
	Mechanisms []Count `json:"mechanisms"` // stalls found, per labelled mechanism
	// Stalls found out of stall workloads (X/Y), false alarms out of safe
	// controls (F/S), and how many safe controls could raise one at all.
	StallsFound int `json:"stalls_found"`
	Stalls      int `json:"stalls"`
	FalseAlarms int `json:"false_alarms"`
	Safe        int `json:"safe"`
	// SafeCouldAlarm counts safe controls where some app statement waited
	// for the migration, so a false alarm was possible at all; SafeFailed
	// those with a failing schedule but no finding.
	SafeCouldAlarm int `json:"safe_could_alarm"`
	SafeFailed     int `json:"safe_failed_without_finding"`
	Confirmed      int `json:"confirmed"`
	Findings       int `json:"findings"`
	HoldsAgree     int `json:"holds_agree"`
	Holds          int `json:"holds"`
	Replays        int `json:"replays"`
	Checked        int `json:"checked_steps"`
	// Over the safe controls: schedules that gave up safely, and schedules
	// with a brief held-lock.
	GaveUp         int `json:"gave_up_safely"`
	BriefHeldLocks int `json:"brief_held_locks"`
	// The cruder oracles: false alarms on safe controls, stalls found.
	CrudeAnyWaitAlarms      int `json:"crude_any_wait_false_alarms"`
	CrudeBlockedByMigAlarms int `json:"crude_blocked_by_migration_false_alarms"`
	CrudeAnyWaitFound       int `json:"crude_any_wait_stalls_found"`
	CrudeBlockedByMigFound  int `json:"crude_blocked_by_migration_stalls_found"`
	Errors                  int `json:"errors"`
}

// Count is n of total.
type Count struct {
	Name  string `json:"name"`
	N     int    `json:"n"`
	Total int    `json:"total"`
}

// Compare is bounded search against random scheduling on one workload.
// A hit is a schedule whose report holds the labelled finding (kind and
// mechanism), confirmed or not, by the same rule for both.
type Compare struct {
	Path   string `json:"path"`
	Random struct {
		Schedules int     `json:"schedules"`
		Hits      int     `json:"hits"`
		Distinct  int     `json:"distinct"`
		P         float64 `json:"p"`
		Lo        float64 `json:"lo"`
		Hi        float64 `json:"hi"`
		Expected  float64 `json:"expected_schedules"` // 1/p, 0 when there was no hit
		FirstHit  int     `json:"first_hit"`          // 0 when none
		Seconds   float64 `json:"seconds"`
	} `json:"random"`
	Bounded struct {
		Default  int      `json:"default_order"` // schedules to the first hit in the executor's order; 0 when none
		Orders   []int    `json:"orders"`        // the same under each session order; 0 when none
		Sessions []string `json:"sessions"`      // the sessions the orders permute
		Median   float64  `json:"median"`        // over the orders that hit
		Min      int      `json:"min"`
		Max      int      `json:"max"`
		Missed   int      `json:"missed"` // orders that found no hit within the budget
		Replays  int      `json:"replays"`
		Checked  int      `json:"checked_steps"`
		K        []int    `json:"k"` // preemptions of each order's first hit
		Seconds  float64  `json:"seconds"`
	} `json:"bounded"`
	Error string `json:"error,omitempty"`
}

// Reset is the median time of one database reset with a strategy.
type Reset struct {
	Strategy string  `json:"strategy"`
	Runs     int     `json:"runs"`
	MedianMS float64 `json:"median_ms"`
}

// Run evaluates cfg against the server at dsn, printing progress to out.
// squawk is the path of a squawk binary, or "" to skip that comparison.
func Run(ctx context.Context, dsn string, cfg *Config, squawk string, out io.Writer) (*Report, error) {
	start := time.Now()
	rep := &Report{Version: 1, Commit: commit(), Started: start.UTC().Truncate(time.Second), Config: *cfg}
	cases, err := corpus.Load(cfg.Corpus)
	if err != nil {
		return nil, err
	}
	for _, g := range cfg.Baseline {
		if !slices.ContainsFunc(cases, func(c corpus.Case) bool { return c.Group == g }) {
			return nil, fmt.Errorf("baseline group %q matches no workload under %s", g, cfg.Corpus)
		}
	}
	if rep.Postgres, err = serverVersion(ctx, dsn); err != nil {
		return nil, err
	}
	srv, err := pg.Open(ctx, dsn)
	if err != nil {
		return nil, err
	}
	defer func() { _ = srv.Close(context.WithoutCancel(ctx)) }()

	say(out, "reset timing, %d runs per strategy\n", cfg.Resets)
	if rep.Reset, err = resets(ctx, srv, cases[0].Workload.Setup, cfg.Resets); err != nil {
		return nil, err
	}
	results := map[string]corpus.Result{}
	for i, c := range cases {
		cr, r := evaluate(ctx, srv, c, cfg.Corpus, cfg)
		results[c.Path] = r
		say(out, "[%d/%d] %s: %s, %d schedules, %.1fs\n", i+1, len(cases), cr.Path, cr.Verdict, cr.Schedules, cr.Seconds)
		rep.Cases = append(rep.Cases, cr)
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	rep.Totals = total(rep.Cases)
	var traffic []corpus.Case
	if cfg.Traffic != "" {
		if traffic, err = corpus.Load(cfg.Traffic); err != nil {
			return nil, err
		}
		for _, c := range traffic {
			cr, _ := evaluate(ctx, srv, c, cfg.Traffic, cfg)
			say(out, "traffic %s: %s, %d schedules\n", cr.Path, cr.Verdict, cr.Schedules)
			rep.Traffic = append(rep.Traffic, cr)
		}
	}
	for _, c := range cases {
		if !slices.Contains(cfg.Baseline, c.Group) {
			continue
		}
		cmp := compare(ctx, srv, c, cfg)
		say(out, "baseline %s: random %d of %d, bounded median %.1f (default order %d)\n",
			cmp.Path, cmp.Random.Hits, cmp.Random.Schedules, cmp.Bounded.Median, cmp.Bounded.Default)
		rep.Baseline = append(rep.Baseline, cmp)
		rep.Totals.Replays += cmp.Bounded.Replays
		rep.Totals.Checked += cmp.Bounded.Checked
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	for _, c := range cases {
		if !slices.Contains(cfg.Reduce.Groups, c.Group) {
			continue
		}
		red := reduction(ctx, srv, c, results[c.Path], cfg)
		say(out, "reduce %s: %d to %d statements, minimal core %s, found again %s\n", red.Path, red.Before, red.After, yes(red.Core), yes(red.Rediscovered))
		rep.Reductions = append(rep.Reductions, red)
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	rep.Reduced = reduced(rep.Reductions)
	if squawk != "" {
		say(out, "squawk\n")
		if rep.Squawk, err = runSquawk(ctx, squawk, cases, rep.Cases, cfg.Squawk.LockRules); err != nil {
			return nil, err
		}
		t, err := runSquawk(ctx, squawk, traffic, rep.Traffic, cfg.Squawk.LockRules)
		if err != nil {
			return nil, err
		}
		rep.Squawk.Traffic = t.Rows
		rep.Squawk.NeverRaised = neverRaised(cfg.Squawk.LockRules, rep.Squawk.Rows, t.Rows)
	}
	rep.Seconds = time.Since(start).Seconds()
	return rep, nil
}

// evaluate runs one corpus case as interlock corpus does, watching every
// schedule. root is the folder (or file) the case was loaded from.
func evaluate(ctx context.Context, srv *pg.Server, c corpus.Case, root string, cfg *Config) (Case, corpus.Result) {
	cr := Case{Path: c.Path, Group: groupOf(root, c.Path), Expect: c.Workload.Expect, Expected: c.Expected(), K: -1}
	var dfs *explore.DFS
	r := corpus.EvaluateWith(ctx, srv, c, corpus.Options{
		K: cfg.K, Budget: cfg.Budget,
		DFS: func(d *explore.DFS) { dfs = d },
		OnRun: func(plan *workload.Plan, tr *exec.Trace, rep oracle.Report, o explore.Outcome) {
			if slices.ContainsFunc(rep.Events, func(e oracle.Event) bool { return e.Victim != nil }) {
				cr.AppWaited++
			}
			if rep.Count(oracle.BriefHeldLock) > 0 {
				cr.BriefHeldLocks++
			}
			if rep.Count(oracle.BoundedStall) > 0 {
				cr.BoundedStalls++
			}
			waited, mig := crude(tr)
			cr.AnyWait = cr.AnyWait || waited
			cr.BlockedByMig = cr.BlockedByMig || mig
		},
	})
	cr.Saw, cr.Verdict, cr.OK = r.Saw(), string(r.Verdict), r.Verdict.OK()
	cr.Seconds = r.Elapsed.Seconds()
	if r.Err != nil {
		cr.Error = r.Err.Error()
	}
	if s := r.Search; s != nil {
		cr.Schedules, cr.Complete, cr.GaveUp = s.Runs, s.Complete, s.GaveUp
		for _, b := range s.Bounds {
			cr.PerK = append(cr.PerK, b.Schedules)
		}
	}
	cr.K = matchK(r)
	cr.Findings = len(r.Confirmed)
	for _, x := range r.Confirmed {
		if x.Confirmed {
			cr.Confirmed++
		}
	}
	if dfs != nil {
		cr.Replays, cr.Checked = dfs.Replays, dfs.Checked
	}
	for _, h := range r.Holds {
		if h.Measured == "" {
			continue
		}
		cr.Holds++
		if h.Stated == "" || h.Stated == h.Measured {
			cr.HoldsAgree++
		} else {
			cr.Disagreements = append(cr.Disagreements, fmt.Sprintf("statement %d states %s, measured %s (%s)", h.Statement, h.Stated, h.Measured, h.Why))
		}
	}
	return cr, r
}

// groupOf names a case's group: its folder relative to root, such as
// "stall/catalog", or the folder's own name when the case is root itself
// or sits directly in it.
func groupOf(root, path string) string {
	dir := filepath.Dir(path)
	if rel, err := filepath.Rel(root, dir); err == nil && rel != "." && !strings.HasPrefix(rel, "..") {
		return filepath.ToSlash(rel)
	}
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	return filepath.Base(dir)
}

// matchK is the preemption count of the schedule that showed the expected
// finding. Not the schedule that ended the search: an unconfirmed match does
// not end it, and the first failing schedule may hold another finding.
func matchK(r corpus.Result) int {
	if r.MatchRun == nil {
		return -1
	}
	return r.MatchRun.Preemptions
}

// crude applies the two cruder oracles to every snapshot of a schedule: an
// app statement waiting for any lock, and one waiting with the migration
// among its blockers.
func crude(tr *exec.Trace) (anyWait, blockedByMig bool) {
	for _, st := range tr.Steps {
		for _, s := range st.Snapshot.Sessions {
			if s.Name == workload.MigrationSession || s.Pending == "" {
				continue
			}
			anyWait = true
			if slices.Contains(s.BlockedBy, workload.MigrationSession) {
				blockedByMig = true
			}
		}
	}
	return anyWait, blockedByMig
}

func total(cases []Case) Totals {
	var t Totals
	groups := map[string]*Count{}
	mechs := map[string]*Count{}
	var gnames, mnames []string
	add := func(m map[string]*Count, names *[]string, name string, ok bool) {
		c := m[name]
		if c == nil {
			c = &Count{Name: name}
			m[name] = c
			*names = append(*names, name)
		}
		c.Total++
		if ok {
			c.N++
		}
	}
	for _, c := range cases {
		add(groups, &gnames, c.Group, c.OK)
		if c.Error != "" {
			t.Errors++
		}
		t.Confirmed += c.Confirmed
		t.Findings += c.Findings
		t.Holds += c.Holds
		t.HoldsAgree += c.HoldsAgree
		t.Replays += c.Replays
		t.Checked += c.Checked
		switch c.Expect {
		case "stall":
			t.Stalls++
			if c.OK {
				t.StallsFound++
			}
			mech := c.Expected
			if i := strings.Index(mech, "("); i >= 0 {
				mech = strings.TrimSuffix(mech[i+1:], ")")
			}
			add(mechs, &mnames, mech, c.OK)
			if c.AnyWait {
				t.CrudeAnyWaitFound++
			}
			if c.BlockedByMig {
				t.CrudeBlockedByMigFound++
			}
		case "safe":
			t.Safe++
			switch c.Verdict {
			case string(corpus.FalseAlarm):
				t.FalseAlarms++
			case string(corpus.Failed):
				t.SafeFailed++
			}
			if c.AppWaited > 0 {
				t.SafeCouldAlarm++
			}
			t.GaveUp += c.GaveUp
			t.BriefHeldLocks += c.BriefHeldLocks
			if c.AnyWait {
				t.CrudeAnyWaitAlarms++
			}
			if c.BlockedByMig {
				t.CrudeBlockedByMigAlarms++
			}
		}
	}
	for _, n := range gnames {
		t.Groups = append(t.Groups, *groups[n])
	}
	for _, n := range mnames {
		t.Mechanisms = append(t.Mechanisms, *mechs[n])
	}
	return t
}

// compare runs random scheduling and bounded search under several session
// orders on one workload, all on one template with the measured holds.
func compare(ctx context.Context, srv *pg.Server, c corpus.Case, cfg *Config) (cmp Compare) {
	cmp.Path = c.Path
	w := c.Workload
	hit := func(rep oracle.Report) bool { return Hit(w, rep) }
	err := withPlan(ctx, srv, w, func(tpl *pg.Template, plan *workload.Plan) error {
		// Random: R schedules, never stopping at a failure.
		start := time.Now()
		rnd := explore.NewRandom(cfg.Random.Seed)
		n := 0
		_, err := explore.Explore(ctx, srv, tpl, plan, rnd, explore.Options{All: true, Budget: cfg.Random.Schedules,
			OnRun: func(_ *exec.Trace, rep oracle.Report, _ explore.Outcome) {
				n++
				if hit(rep) {
					cmp.Random.Hits++
					if cmp.Random.FirstHit == 0 {
						cmp.Random.FirstHit = n
					}
				}
			}})
		if err != nil {
			return fmt.Errorf("random: %w", err)
		}
		r := &cmp.Random
		r.Schedules, r.Distinct, r.Seconds = n, rnd.Distinct, time.Since(start).Seconds()
		r.P = float64(r.Hits) / float64(max(1, n))
		r.Lo, r.Hi = Wilson(r.Hits, n)
		if r.Hits > 0 {
			r.Expected = 1 / r.P
		}

		// Bounded: the executor's order, then each seeded session order.
		start = time.Now()
		first := func(d *explore.DFS) (int, int, error) {
			var found *explore.Run
			_, err := explore.Explore(ctx, srv, tpl, plan, d, explore.Options{Budget: cfg.Budget,
				StopWhen: func(run *explore.Run) (bool, error) {
					if hit(run.Report) {
						found = run
						return true, nil
					}
					return false, nil
				}})
			if err != nil || found == nil {
				return 0, -1, err
			}
			return found.Number, found.Preemptions, nil
		}
		b := &cmp.Bounded
		count := func(d *explore.DFS) { b.Replays, b.Checked = b.Replays+d.Replays, b.Checked+d.Checked }
		d := explore.NewDFS(cfg.K)
		if b.Default, _, err = first(d); err != nil {
			return fmt.Errorf("bounded: %w", err)
		}
		count(d)
		b.Sessions = sessions(w)
		var hits []int
		for i := range cfg.Orders.Count {
			order := slices.Clone(b.Sessions)
			rand.New(rand.NewPCG(cfg.Orders.Seed, uint64(i))).Shuffle(len(order), func(a, b int) { order[a], order[b] = order[b], order[a] })
			d := explore.NewDFSOrdered(cfg.K, order)
			n, k, err := first(d)
			if err != nil {
				return fmt.Errorf("bounded, order %v: %w", order, err)
			}
			count(d)
			b.Orders = append(b.Orders, n)
			b.K = append(b.K, k)
			if n == 0 {
				b.Missed++
			} else {
				hits = append(hits, n)
			}
		}
		if len(hits) > 0 {
			b.Median, b.Min, b.Max = Median(hits), slices.Min(hits), slices.Max(hits)
		}
		b.Seconds = time.Since(start).Seconds()
		return nil
	})
	if err != nil {
		cmp.Error = err.Error()
	}
	return cmp
}

// Hit reports whether a schedule's report holds w's labelled finding: the
// same kind and mechanism, confirmed or not.
func Hit(w *workload.Workload, rep oracle.Report) bool {
	return slices.ContainsFunc(rep.Findings(), func(e oracle.Event) bool {
		return string(e.Kind) == w.ExpectFinding && e.Mechanism() == w.Mechanism
	})
}

// sessions lists the migration and the app sessions in the executor's order.
func sessions(w *workload.Workload) []string {
	out := []string{workload.MigrationSession}
	var apps []string
	for name := range w.Sessions {
		apps = append(apps, name)
	}
	sort.Strings(apps)
	return append(out, apps...)
}

// withPlan builds w's template, measures its holds and calls f with the
// compiled plan, dropping the template after.
func withPlan(ctx context.Context, srv *pg.Server, w *workload.Workload, f func(*pg.Template, *workload.Plan) error) (err error) {
	tpl, err := srv.NewTemplate(ctx, w.Setup)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, tpl.Drop(context.WithoutCancel(ctx))) }()
	holds, err := probe.Measure(ctx, srv, tpl, w)
	if err != nil {
		return err
	}
	if err := probe.Unknown(w, holds); err != nil {
		return err
	}
	plan, err := workload.Compile(probe.Apply(w, holds))
	if err != nil {
		return err
	}
	return f(tpl, plan)
}

func resets(ctx context.Context, srv *pg.Server, setup string, runs int) (out []Reset, err error) {
	tpl, err := srv.NewTemplate(ctx, setup)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, tpl.Drop(context.WithoutCancel(ctx))) }()
	for _, s := range []pg.Strategy{pg.WALLog, pg.FileCopy} {
		var us []int
		for range runs {
			d, err := tpl.TimeReset(ctx, s)
			if err != nil {
				return nil, err
			}
			us = append(us, int(d.Microseconds()))
		}
		out = append(out, Reset{Strategy: string(s), Runs: runs, MedianMS: Median(us) / 1000})
	}
	return out, nil
}

func serverVersion(ctx context.Context, dsn string) (string, error) {
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return "", err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	var v string
	err = conn.QueryRow(ctx, "SHOW server_version").Scan(&v)
	return v, err
}

// commit is the VCS revision the binary was built from, as go build stamps
// it, with "+dirty" for uncommitted changes; "unknown" without one (go run).
func commit() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "unknown"
	}
	rev, dirty := "unknown", false
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			rev = s.Value
		case "vcs.modified":
			dirty = s.Value == "true"
		}
	}
	if dirty {
		rev += "+dirty"
	}
	return rev
}

// say prints progress; a terminal or pipe that cannot take it leaves no one
// to tell, so the error is dropped on purpose.
func say(out io.Writer, format string, a ...any) { _, _ = fmt.Fprintf(out, format, a...) }
