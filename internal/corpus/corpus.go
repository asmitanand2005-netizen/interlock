// Package corpus runs the labelled workloads under corpus/ and compares
// what the search finds with what each file expects.
//
// The labels never reach the engine. It explores a workload exactly as
// interlock explore does; the label only decides how long to keep looking
// (until the expected finding is confirmed) and how to score the outcome.
package corpus

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/asmitanand2005-netizen/interlock/internal/confirm"
	"github.com/asmitanand2005-netizen/interlock/internal/exec"
	"github.com/asmitanand2005-netizen/interlock/internal/explore"
	"github.com/asmitanand2005-netizen/interlock/internal/oracle"
	"github.com/asmitanand2005-netizen/interlock/internal/pg"
	"github.com/asmitanand2005-netizen/interlock/internal/probe"
	"github.com/asmitanand2005-netizen/interlock/internal/workload"
)

// Case is one corpus file.
type Case struct {
	Path string
	// Group is the folder the file is in: catalog, incident or noisy for
	// stalls, forms or negatives for safe controls.
	Group    string
	Workload *workload.Workload
}

// Load reads every .yaml file under path (or path itself), in path order,
// the extension in any case. Each one must state what it expects. A .yml
// file is refused rather than skipped, so a case cannot drop out unseen.
func Load(path string) ([]Case, error) {
	var cases []Case
	err := filepath.WalkDir(path, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		switch strings.ToLower(filepath.Ext(p)) {
		case ".yml":
			return fmt.Errorf("%s: name corpus workloads .yaml", p)
		case ".yaml":
		default:
			return nil
		}
		w, err := workload.Load(p)
		if err != nil {
			return err
		}
		switch {
		case w.Expect == "":
			return fmt.Errorf("%s: a corpus workload needs expect: stall or safe", p)
		case w.Expect == "stall" && (w.ExpectFinding == "" || w.Mechanism == ""):
			return fmt.Errorf("%s: expect: stall needs expect_finding and mechanism", p)
		}
		cases = append(cases, Case{Path: filepath.ToSlash(p), Group: filepath.Base(filepath.Dir(p)), Workload: w})
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(cases) == 0 {
		return nil, fmt.Errorf("no .yaml workloads under %s", path)
	}
	return cases, nil
}

// Verdict is how a result compares with the label.
type Verdict string

const (
	// Found: a stall, with the expected finding by the expected mechanism.
	Found Verdict = "found"
	// Passed: a safe workload whose search completed with no failure.
	Passed Verdict = "passed"
	// Missed: the search of a stall completed without the expected finding.
	Missed Verdict = "MISSED"
	// FalseAlarm: a finding on a safe workload.
	FalseAlarm Verdict = "FALSE ALARM"
	// Failed: a schedule of a safe workload failed without a finding: it
	// did not complete, or an assert was false.
	Failed Verdict = "FAILED"
	// Incomplete: the budget ran out first, so there is no answer.
	Incomplete Verdict = "INCOMPLETE"
	// Error: the run broke.
	Error Verdict = "ERROR"
)

// OK reports whether the result is what the label says.
func (v Verdict) OK() bool { return v == Found || v == Passed }

// Result is one evaluated case.
type Result struct {
	Case   Case
	Holds  []probe.Hold
	Search *explore.Result // nil when the run broke before the search
	Match  *oracle.Event   // the expected finding, when found
	// MatchRun is the schedule that showed Match, with Match's step index
	// in it: where Match was found, and what to reduce.
	MatchRun *explore.Run
	Verdict  Verdict
	// Confirmed holds one outcome for each different finding in the failing
	// schedules the search ran, the expected one included.
	Confirmed []confirm.Result
	// Failing is the first failing schedule that counts: one whose
	// findings were not all shown to be waits the app would have had
	// anyway. Excused counts the failing schedules that were.
	Failing *explore.Run
	Excused int
	Err     error
	Elapsed time.Duration
}

// Evaluate probes and explores one case. A broken run is a Result with
// Verdict Error, so the cases after it still run.
func Evaluate(ctx context.Context, srv *pg.Server, c Case, maxK, budget int) Result {
	return EvaluateWith(ctx, srv, c, Options{K: maxK, Budget: budget})
}

// Options set how EvaluateWith searches.
type Options struct {
	K, Budget int
	// DFS, if set, is called with the search's DFS before it starts.
	DFS func(*explore.DFS)
	// OnRun, if set, sees every schedule the search runs.
	OnRun func(plan *workload.Plan, trace *exec.Trace, rep oracle.Report, o explore.Outcome)
}

// EvaluateWith is Evaluate with hooks for measurements over the search.
func EvaluateWith(ctx context.Context, srv *pg.Server, c Case, opts Options) Result {
	start := time.Now()
	r := Result{Case: c}
	r.Err = r.run(ctx, srv, opts)
	r.Elapsed = time.Since(start)
	r.Verdict = r.judge()
	return r
}

func (r *Result) run(ctx context.Context, srv *pg.Server, o Options) (err error) {
	w := r.Case.Workload
	tpl, err := srv.NewTemplate(ctx, w.Setup)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, tpl.Drop(context.WithoutCancel(ctx))) }()
	if r.Holds, err = probe.Measure(ctx, srv, tpl, w); err != nil {
		return err
	}
	if err := probe.Unknown(w, r.Holds); err != nil {
		return err
	}
	plan, err := workload.Compile(probe.Apply(w, r.Holds))
	if err != nil {
		return err
	}
	findings := confirm.Collector{Confirm: func(run *explore.Run, e oracle.Event) (confirm.Result, error) {
		return confirm.Finding(ctx, srv, tpl, plan, run, e)
	}}
	// A stall workload is searched until the expected finding is confirmed, a
	// safe one until anything fails.
	opts := explore.Options{Budget: o.Budget, StopWhen: func(run *explore.Run) (bool, error) {
		_, err := findings.Add(run)
		if err != nil {
			return true, err
		}
		// A schedule whose findings the app would have waited for anyway
		// does not count, and the search goes on.
		if findings.Excused(run) {
			r.Excused++
			return false, nil
		}
		if r.Failing == nil {
			r.Failing = run
		}
		return w.Expect == "safe" || expected(w, findings.Found, true) != nil, nil
	}}
	if o.OnRun != nil {
		opts.OnRun = func(tr *exec.Trace, rep oracle.Report, out explore.Outcome) { o.OnRun(plan, tr, rep, out) }
	}
	dfs := explore.NewDFS(o.K)
	if o.DFS != nil {
		o.DFS(dfs)
	}
	r.Search, err = explore.Explore(ctx, srv, tpl, plan, dfs, opts)
	for _, f := range findings.Found {
		r.Confirmed = append(r.Confirmed, f.Result)
	}
	if w.Expect == "stall" {
		if r.Match = expected(w, findings.Found, true); r.Match == nil {
			r.Match = expected(w, findings.Found, false)
		}
		if r.Match != nil {
			key := r.Match.Key()
			i := slices.IndexFunc(findings.Found, func(f confirm.Found) bool { return f.Result.Event.Key() == key })
			r.MatchRun = findings.Found[i].Run
		}
	}
	return err
}

// Refuted reports whether every finding left unconfirmed was shown to be a
// wait the app would have had anyway, so none counts against the migration.
func (r Result) Refuted() bool {
	return !slices.ContainsFunc(r.Confirmed, func(c confirm.Result) bool { return !c.Confirmed && !c.WaitsAnyway() })
}

// AllConfirmed reports whether no finding was left unconfirmed.
func (r Result) AllConfirmed() bool {
	return !slices.ContainsFunc(r.Confirmed, func(c confirm.Result) bool { return !c.Confirmed })
}

// expected returns the finding that matches w's label, or nil. With confirmed
// it takes only one that was confirmed.
func expected(w *workload.Workload, found []confirm.Found, confirmed bool) *oracle.Event {
	for _, f := range found {
		e := f.Result.Event
		if (f.Result.Confirmed || !confirmed) && string(e.Kind) == w.ExpectFinding && e.Mechanism() == w.Mechanism {
			return &e
		}
	}
	return nil
}

func (r *Result) judge() Verdict {
	switch {
	case r.Err != nil:
		return Error
	case r.Match != nil:
		return Found
	case r.Case.Workload.Expect == "safe" && r.Failing != nil:
		if len(r.Failing.Report.Findings()) > 0 {
			return FalseAlarm
		}
		return Failed
	case !r.Search.Complete:
		return Incomplete
	case r.Case.Workload.Expect == "stall":
		return Missed
	}
	return Passed
}

// Saw says in a few words what the first failing schedule showed: the
// finding and its mechanism, or why it failed. "nothing" when none failed.
func (r Result) Saw() string {
	switch {
	case r.Match != nil:
		return describe(*r.Match)
	case r.Search == nil || r.Failing == nil:
		return "nothing"
	}
	if f := r.Failing.Report.Findings(); len(f) > 0 {
		return describe(f[0])
	}
	return strings.Join(r.Failing.Report.Failures(), "; ")
}

// Expected is the label in the same words as Saw.
func (c Case) Expected() string {
	if c.Workload.Expect == "safe" {
		return "nothing"
	}
	return label(c.Workload.ExpectFinding, c.Workload.Mechanism)
}

func describe(e oracle.Event) string { return label(string(e.Kind), e.Mechanism()) }

func label(kind, mechanism string) string {
	if kind == mechanism {
		return kind
	}
	return kind + " (" + mechanism + ")"
}
