// Package cli is the interlock command: argument parsing, the run itself
// and the exit code, kept out of package main so tests can call it.
package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/asmitanand2005-netizen/interlock/internal/explain"
	"github.com/asmitanand2005-netizen/interlock/internal/explore"
	"github.com/asmitanand2005-netizen/interlock/internal/pg"
	"github.com/asmitanand2005-netizen/interlock/internal/workload"
)

// Exit codes. A broken run never exits 0: an engine error is 2, and a
// search that did not finish is 3, never a pass.
const (
	ExitPass       = 0 // the search completed and no schedule failed
	ExitFindings   = 1 // some schedule failed the pass policy
	ExitError      = 2 // usage, setup or engine error, divergence, interrupt
	ExitIncomplete = 3 // the budget ran out before the search completed
)

const usage = `usage: interlock explore [flags] workload.yaml

Explores the workload's schedules with bounded depth-first search, with
preemption bound k = 0, 1, ... up to -k, and applies the pass policy.

Exit codes: 0 pass (search complete), 1 findings, 2 usage, setup or engine
error, 3 search incomplete.

Flags:
`

// Main runs the command with args (without the program name) and returns
// the exit code. ctx is cancelled on Ctrl-C; every run's database is
// dropped on the way out.
func Main(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] != "explore" {
		fmt.Fprint(stderr, usage)
		return ExitError
	}
	fs := flag.NewFlagSet("explore", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprint(stderr, usage)
		fs.PrintDefaults()
	}
	maxK := fs.Int("k", 2, "largest preemption bound")
	budget := fs.Int("budget", 1000, "most schedules to run")
	all := fs.Bool("all", false, "run every schedule instead of stopping at the first failure")
	dsn := fs.String("dsn", pg.DSN(), "PostgreSQL connection string (default from INTERLOCK_DSN)")
	if err := fs.Parse(args[1:]); err != nil {
		return ExitError
	}
	if fs.NArg() != 1 || *maxK < 0 || *budget < 1 {
		fs.Usage()
		return ExitError
	}
	code, err := explorePath(ctx, fs.Arg(0), *dsn, *maxK, explore.Options{Budget: *budget, All: *all}, stdout)
	if err != nil {
		if ctx.Err() != nil {
			fmt.Fprintln(stderr, "interlock: interrupted; the run's databases were dropped")
		} else {
			fmt.Fprintf(stderr, "interlock: %v\n", err)
		}
		return ExitError
	}
	return code
}

func explorePath(ctx context.Context, path, dsn string, maxK int, opts explore.Options, out io.Writer) (code int, err error) {
	w, err := workload.Load(path)
	if err != nil {
		return ExitError, err
	}
	plan, err := workload.Compile(w)
	if err != nil {
		return ExitError, err
	}
	srv, err := pg.Open(ctx, dsn)
	if err != nil {
		return ExitError, err
	}
	// Cleanup runs even after Ctrl-C, so it must not use the cancelled ctx.
	cleanup := context.WithoutCancel(ctx)
	defer func() { err = errors.Join(err, srv.Close(cleanup)) }()
	tpl, err := srv.NewTemplate(ctx, w.Setup)
	if err != nil {
		return ExitError, err
	}
	defer func() { err = errors.Join(err, tpl.Drop(cleanup)) }()

	steps := 0
	for _, sp := range plan.Sessions {
		steps += len(sp.Steps)
	}
	fmt.Fprintf(out, "workload %s: %d sessions, %d steps\n", w.Name, len(plan.Sessions), steps)
	res, err := explore.Explore(ctx, srv, tpl, plan, explore.NewDFS(maxK), opts)
	if err != nil {
		return ExitError, err
	}
	report(out, plan, res, maxK, opts)
	switch {
	case res.Failed > 0:
		return ExitFindings, nil
	case !res.Complete:
		return ExitIncomplete, nil
	}
	return ExitPass, nil
}

// report prints the coverage achieved, then the verdict.
func report(out io.Writer, plan *workload.Plan, res *explore.Result, maxK int, opts explore.Options) {
	for _, b := range res.Bounds {
		state := "complete"
		if !b.Complete {
			state = "not complete"
		}
		fmt.Fprintf(out, "k=%d: %d schedules, %s\n", b.K, b.Schedules, state)
	}
	fmt.Fprintf(out, "%d schedules run in %v: %d passed, %d gave up safely, %d failed\n",
		res.Runs, res.Elapsed.Round(time.Millisecond), res.Passed, res.GaveUp, res.Failed)
	switch {
	case res.Failed > 0:
		f := res.First
		fmt.Fprintf(out, "FAIL: found at k=%d after %v\n", f.Preemptions, res.FirstFailAt.Round(time.Millisecond))
		fmt.Fprintf(out, "schedule: %s\n\n", strings.Join(f.Schedule, " "))
		fmt.Fprint(out, explain.Text(plan, f.Report))
	case !res.Complete:
		fmt.Fprintf(out, "INCOMPLETE: the budget of %d schedules ran out before the search at k<=%d finished; no failure in the schedules run\n", opts.Budget, maxK)
	default:
		fmt.Fprintf(out, "PASS: no failure in any schedule with at most %d preemptions; search complete (%d schedules)\n", maxK, res.Runs)
	}
}
