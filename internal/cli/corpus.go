package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"

	"github.com/asmitanand2005-netizen/interlock/internal/corpus"
	"github.com/asmitanand2005-netizen/interlock/internal/pg"
	"github.com/asmitanand2005-netizen/interlock/internal/probe"
	"github.com/asmitanand2005-netizen/interlock/internal/workload"
)

// corpusPath evaluates every workload under path against its label and
// prints one line per case as it finishes, then the totals.
func corpusPath(ctx context.Context, path, dsn string, maxK, budget int, out io.Writer) (code int, err error) {
	cases, err := corpus.Load(path)
	if err != nil {
		return ExitError, err
	}
	srv, err := pg.Open(ctx, dsn)
	if err != nil {
		return ExitError, err
	}
	defer func() { err = errors.Join(err, cleanupErr(srv.Close(context.WithoutCancel(ctx)))) }()

	sayf(out, "%d workloads, k <= %d, at most %d schedules each\n\n", len(cases), maxK, budget)
	const row = "%-44s %-38s %-38s %-11s %-3s %-24s %-10s %s\n"
	sayf(out, row, "workload", "expected", "found", "verdict", "k", "schedules (per k)", "confirmed", "search")
	start := time.Now()
	var results []corpus.Result
	for _, c := range cases {
		r := corpus.Evaluate(ctx, srv, c, maxK, budget)
		if ctx.Err() != nil {
			return ExitError, errors.Join(ctx.Err(), r.Err)
		}
		results = append(results, r)
		rel, rerr := filepath.Rel(path, filepath.FromSlash(c.Path))
		if rerr != nil {
			rel = c.Path
		}
		sayf(out, row, rowName(rel), c.Expected(), r.Saw(), r.Verdict, foundAt(r), schedules(r), confirmed(r), searchState(r))
		if r.Err != nil {
			sayf(out, "    %v\n", r.Err)
		}
		for _, c := range r.Confirmed {
			if !c.Confirmed {
				sayf(out, "    %s: %s\n", c.Event.Kind, c)
			}
		}
	}
	summary(out, results, time.Since(start))
	return corpusExit(results), nil
}

// corpusExit gives the corpus the same exit codes as explore. A stall that
// was expected and found is a result that matches its label, so it exits 0;
// a miss, a false alarm or an unconfirmed finding is 1. A broken run outranks
// both, and a search that did not finish is never a pass.
func corpusExit(results []corpus.Result) int {
	code := ExitPass
	for _, r := range results {
		switch {
		case r.Verdict == corpus.Error:
			return ExitError
		case r.Verdict == corpus.Incomplete:
			if code == ExitPass {
				code = ExitIncomplete
			}
		case !r.Verdict.OK() || !r.Refuted():
			code = ExitFindings
		}
	}
	return code
}

// rowName is a case's name in the table: its path with forward slashes and
// without the .yaml extension, in any case.
func rowName(rel string) string {
	name := filepath.ToSlash(rel)
	if ext := filepath.Ext(name); strings.EqualFold(ext, ".yaml") {
		name = strings.TrimSuffix(name, ext)
	}
	return name
}

// foundAt is the bound at which the finding showed up: the expected one, or
// the first failure when the expected one never did.
func foundAt(r corpus.Result) string {
	switch {
	case r.Search == nil:
		return "-"
	case r.Search.Stopped != nil:
		return fmt.Sprint(r.Search.Stopped.Preemptions)
	case r.Failing != nil:
		return fmt.Sprint(r.Failing.Preemptions)
	}
	return "-"
}

// schedules is the number run, then how many at each k.
func schedules(r corpus.Result) string {
	if r.Search == nil {
		return "-"
	}
	var per []string
	for _, b := range r.Search.Bounds {
		per = append(per, fmt.Sprint(b.Schedules))
	}
	return fmt.Sprintf("%d (%s)", r.Search.Runs, strings.Join(per, "+"))
}

// confirmed counts the workload's different findings that were confirmed.
func confirmed(r corpus.Result) string {
	if len(r.Confirmed) == 0 {
		return "-"
	}
	n := 0
	for _, c := range r.Confirmed {
		if c.Confirmed {
			n++
		}
	}
	return fmt.Sprintf("%d of %d", n, len(r.Confirmed))
}

func searchState(r corpus.Result) string {
	switch {
	case r.Search == nil || r.Err != nil:
		return "broken"
	case r.Search.Complete:
		s := "complete"
		if r.Search.GaveUp > 0 {
			s += fmt.Sprintf(", %d gave up safely", r.Search.GaveUp)
		}
		if r.Excused > 0 {
			s += fmt.Sprintf(", %d excused (the app would have waited anyway)", r.Excused)
		}
		return s
	case r.Search.Stopped != nil:
		s := "stopped at the finding"
		if f := r.Search.First; f.Number < r.Search.Stopped.Number {
			s += fmt.Sprintf("; schedule %d failed first: %s", f.Number, strings.Join(f.Report.Failures(), "; "))
		}
		return s
	}
	return "NOT complete: budget ran out"
}

// summary prints the totals per group and per mechanism, then how the
// stated holds compare with the measured ones.
func summary(out io.Writer, results []corpus.Result, elapsed time.Duration) {
	type count struct{ ok, all int }
	var groups []string
	perGroup, perMech, perConfirm := map[string]*count{}, map[string]*count{}, map[string]*count{}
	var total count
	add := func(m map[string]*count, k string, ok bool) bool {
		c, seen := m[k]
		if !seen {
			c = &count{}
			m[k] = c
		}
		c.all++
		if ok {
			c.ok++
		}
		return !seen
	}
	var holds, stated, safe, waited int
	var notes []string
	for _, r := range results {
		g := r.Case.Workload.Expect + "/" + r.Case.Group
		if add(perGroup, g, r.Verdict.OK()) {
			groups = append(groups, g)
		}
		for _, c := range r.Confirmed {
			add(perConfirm, g, c.Confirmed)
			total.all++
			if c.Confirmed {
				total.ok++
			}
		}
		if m := r.Case.Workload.Mechanism; m != "" {
			add(perMech, m, r.Verdict == corpus.Found)
		}
		if r.Case.Workload.Expect == "safe" && r.Search != nil {
			safe++
			if r.Search.AppWaited > 0 {
				waited++
			}
		}
		for _, h := range r.Holds {
			if h.Stated != "" {
				stated++
				if h.Stated == h.Measured {
					holds++
				}
			}
			if n := holdNote(h); n != "" {
				notes = append(notes, r.Case.Path+": "+n)
			}
		}
	}
	sayf(out, "\n%d workloads in %v\n", len(results), elapsed.Round(time.Second))
	for _, g := range groups {
		sayf(out, "  %-22s %d of %d as expected\n", g, perGroup[g].ok, perGroup[g].all)
	}
	for _, m := range workload.Mechanisms {
		if c := perMech[m]; c != nil {
			sayf(out, "  %-22s %d of %d found\n", m, c.ok, c.all)
		}
	}
	if total.all > 0 {
		sayf(out, "findings confirmed by taking the migration out: %d of %d\n", total.ok, total.all)
		for _, g := range groups {
			if c := perConfirm[g]; c != nil {
				sayf(out, "  %-22s %d of %d\n", g, c.ok, c.all)
			}
		}
	}
	if safe > 0 {
		// Every stall starts from an app statement that waits for the
		// migration, so a control where none ever does cannot raise one.
		sayf(out, "safe workloads where an app statement did wait for the migration: %d of %d\n", waited, safe)
	}
	sayf(out, "hold: measured, agreeing with the workloads in %d of %d statements\n", holds, stated)
	for _, n := range notes {
		sayf(out, "  %s\n", n)
	}
}

// holdNote reports a hold that needs a person's attention: one the
// workload states differently, or one that could not be measured.
func holdNote(h probe.Hold) string {
	switch {
	case h.Disagrees():
		return fmt.Sprintf("migration.%d states hold: %s, measured %s (%s)", h.Statement, h.Stated, h.Measured, h.Why)
	case h.Measured == "":
		if h.Stated == "" {
			return fmt.Sprintf("migration.%d has no hold, %s", h.Statement, h.Why)
		}
		return fmt.Sprintf("migration.%d runs as hold: %s, as stated; %s", h.Statement, h.Stated, h.Why)
	}
	return ""
}

// probed measures w's holds and prints them, and returns the plan to run.
func probed(ctx context.Context, srv *pg.Server, tpl *pg.Template, w *workload.Workload, out io.Writer) (*workload.Plan, error) {
	holds, err := probe.Measure(ctx, srv, tpl, w)
	if err != nil {
		return nil, err
	}
	for _, h := range holds {
		if n := holdNote(h); n != "" {
			sayf(out, "hold: %s\n", n)
		} else {
			sayf(out, "hold: migration.%d %s (%s)\n", h.Statement, h.Measured, h.Why)
		}
	}
	if err := probe.Unknown(w, holds); err != nil {
		return nil, err
	}
	return workload.Compile(probe.Apply(w, holds))
}
