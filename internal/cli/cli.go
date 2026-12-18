// Package cli is the interlock command: argument parsing, the run itself
// and the exit code, kept out of package main so tests can call it.
package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/asmitanand2005-netizen/interlock/internal/confirm"
	"github.com/asmitanand2005-netizen/interlock/internal/explain"
	"github.com/asmitanand2005-netizen/interlock/internal/explore"
	"github.com/asmitanand2005-netizen/interlock/internal/pg"
	"github.com/asmitanand2005-netizen/interlock/internal/repro"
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
       interlock check [flags] workload.yaml
       interlock replay [flags] reproduction.yaml
       interlock corpus [flags] dir

explore runs the workload's schedules with bounded depth-first search, with
preemption bound k = 0, 1, ... up to -k, and applies the pass policy. Each
finding is then confirmed: its schedule runs again and the migration is taken
out, which must release the app. With -o the first finding is also written to
a reproduction file.
check does the same search with the k and budget written in the workload file
(check: {k: 2, budget: 200}). It is meant for CI.
replay runs the one schedule in a reproduction file.
corpus does the same for every workload under dir and compares what it
finds with what each file expects.

Exit codes: 0 pass (search complete), 1 findings, 2 usage, setup or engine
error, 3 search incomplete. For replay, 0 means the finding showed up again and
was confirmed, 1 that it was not. For corpus, 0 means every result is the
expected one, and 1 that a stall was missed, a safe workload failed or a
finding was not confirmed.

Flags:
`

// Main runs the command with args (without the program name) and returns
// the exit code. ctx is cancelled on Ctrl-C; every run's database is
// dropped on the way out.
func Main(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || !slices.Contains([]string{"explore", "check", "replay", "corpus"}, args[0]) {
		say(stderr, usage)
		return ExitError
	}
	cmd := args[0]
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		say(stderr, usage)
		fs.PrintDefaults()
	}
	maxK, budget, all, reproPath := 2, 1000, false, ""
	if cmd == "explore" || cmd == "corpus" {
		fs.IntVar(&maxK, "k", maxK, "largest preemption bound")
		fs.IntVar(&budget, "budget", budget, "most schedules to run (for corpus: per workload)")
	}
	if cmd == "explore" {
		fs.BoolVar(&all, "all", false, "run every schedule instead of stopping at the first failure")
		fs.StringVar(&reproPath, "o", "", "write the first finding to this reproduction file")
	}
	dsn := fs.String("dsn", pg.DSN(), "PostgreSQL connection string (default from INTERLOCK_DSN)")
	if err := fs.Parse(args[1:]); err != nil {
		return ExitError
	}
	if fs.NArg() != 1 || maxK < 0 || budget < 1 {
		fs.Usage()
		return ExitError
	}
	var code int
	var err error
	switch cmd {
	case "corpus":
		code, err = corpusPath(ctx, fs.Arg(0), *dsn, maxK, budget, stdout)
	case "replay":
		code, err = replayPath(ctx, fs.Arg(0), *dsn, stdout)
	case "check":
		code, err = checkPath(ctx, fs.Arg(0), *dsn, stdout)
	default:
		code, err = explorePath(ctx, fs.Arg(0), *dsn, maxK, explore.Options{Budget: budget, All: all}, reproPath, stdout)
	}
	if err != nil {
		if ctx.Err() != nil && !errors.Is(err, errCleanup) {
			sayln(stderr, "interlock: interrupted; the run's databases were dropped")
		} else {
			sayf(stderr, "interlock: %v\n", err)
		}
		return ExitError
	}
	return code
}

func explorePath(ctx context.Context, path, dsn string, maxK int, opts explore.Options, reproPath string, out io.Writer) (int, error) {
	w, err := workload.Load(path)
	if err != nil {
		return ExitError, err
	}
	if reproPath != "" {
		// Found out now, not after a long search.
		if _, err := os.Lstat(reproPath); !errors.Is(err, fs.ErrNotExist) {
			return ExitError, fmt.Errorf("-o %s: the file exists already (or cannot be checked); name a new one", reproPath)
		}
		if d, err := os.Stat(filepath.Dir(reproPath)); err != nil || !d.IsDir() {
			return ExitError, fmt.Errorf("-o %s: its folder does not exist", reproPath)
		}
	}
	return search(ctx, w, dsn, maxK, opts, reproPath, out)
}

// checkPath is explore with the search written in the file, so a check
// cannot quietly cover less than it did when it was written.
func checkPath(ctx context.Context, path, dsn string, out io.Writer) (int, error) {
	w, err := workload.Load(path)
	if err != nil {
		return ExitError, err
	}
	if w.Check == nil {
		return ExitError, fmt.Errorf("%s: no check: add check: {k: 2, budget: 200}, with a budget large enough for the search to complete", path)
	}
	return search(ctx, w, dsn, *w.Check.K, explore.Options{Budget: w.Check.Budget}, "", out)
}

func search(ctx context.Context, w *workload.Workload, dsn string, maxK int, opts explore.Options, reproPath string, out io.Writer) (code int, err error) {
	srv, err := pg.Open(ctx, dsn)
	if err != nil {
		return ExitError, err
	}
	// Cleanup runs even after Ctrl-C, so it must not use the cancelled ctx.
	cleanup := context.WithoutCancel(ctx)
	defer func() { err = errors.Join(err, cleanupErr(srv.Close(cleanup))) }()
	tpl, err := srv.NewTemplate(ctx, w.Setup)
	if err != nil {
		return ExitError, err
	}
	defer func() { err = errors.Join(err, cleanupErr(tpl.Drop(cleanup))) }()

	plan, err := probed(ctx, srv, tpl, w, out)
	if err != nil {
		return ExitError, err
	}
	steps := 0
	for _, sp := range plan.Sessions {
		steps += len(sp.Steps)
	}
	sayf(out, "workload %s: %d sessions, %d steps\n", w.Name, len(plan.Sessions), steps)
	var findings confirm.Collector
	opts.OnFail = findings.Add
	res, err := explore.Explore(ctx, srv, tpl, plan, explore.NewDFS(maxK), opts)
	if err != nil {
		return ExitError, err
	}
	report(out, plan, res, maxK, opts)
	// Written first, but neither step may cost the other.
	var werr error
	if reproPath != "" {
		werr = writeRepro(reproPath, plan, findings.Found, out)
	}
	for _, f := range findings.Found {
		if f.Run != res.First {
			sayf(out, "\nalso found by schedule %d: %s\n\n%s", f.Run.Number, strings.Join(f.Run.Schedule, " "), explain.Event(plan, f.Event))
		}
		if _, err := confirmFinding(ctx, srv, tpl, plan, f, out); err != nil {
			return ExitError, errors.Join(werr, err)
		}
	}
	if werr != nil {
		return ExitError, werr
	}
	switch {
	case res.Failed > 0:
		return ExitFindings, nil
	case !res.Complete:
		return ExitIncomplete, nil
	}
	return ExitPass, nil
}

// confirmFinding prints whether f was confirmed, and why not if it was not.
func confirmFinding(ctx context.Context, srv *pg.Server, tpl *pg.Template, plan *workload.Plan, f confirm.Found, out io.Writer) (bool, error) {
	r, err := confirm.Finding(ctx, srv, tpl, plan, f.Run, f.Event)
	if err != nil {
		return false, err
	}
	sayf(out, "%s: %s\n", f.Event.Kind, r)
	return r.Confirmed, nil
}

func writeRepro(path string, plan *workload.Plan, found []confirm.Found, out io.Writer) error {
	if len(found) == 0 {
		sayf(out, "%s not written: no finding\n", path)
		return nil
	}
	if err := repro.New(plan, found[0].Run.Schedule, found[0].Event).Write(path); err != nil {
		return err
	}
	sayf(out, "wrote %s\n", path)
	return nil
}

// errCleanup marks an error from dropping the run's databases or closing
// the server, so an interrupt is not reported as cleanly undone.
var errCleanup = errors.New("cleanup failed")

func cleanupErr(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%w: %w", errCleanup, err)
}

// report prints the coverage achieved, then the verdict.
func report(out io.Writer, plan *workload.Plan, res *explore.Result, maxK int, opts explore.Options) {
	for _, b := range res.Bounds {
		state := "complete"
		if !b.Complete {
			state = "not complete"
		}
		sayf(out, "k=%d: %d schedules, %s\n", b.K, b.Schedules, state)
	}
	sayf(out, "%d schedules run in %v: %d passed, %d gave up safely, %d failed\n",
		res.Runs, res.Elapsed.Round(time.Millisecond), res.Passed, res.GaveUp, res.Failed)
	switch {
	case res.Failed > 0:
		f := res.First
		sayf(out, "FAIL: found at k=%d after %v\n", f.Preemptions, res.FirstFailAt.Round(time.Millisecond))
		sayf(out, "schedule: %s\n\n", strings.Join(f.Schedule, " "))
		say(out, explain.Text(plan, f.Report))
	case !res.Complete:
		sayf(out, "INCOMPLETE: the budget of %d schedules ran out before the search at k<=%d finished; no failure in the schedules run\n", opts.Budget, maxK)
	default:
		sayf(out, "PASS: no failure in any schedule with at most %d preemptions; search complete (%d schedules)\n", maxK, res.Runs)
	}
}

// Output goes to a terminal or a pipe; if writing it fails there is no one
// left to tell, so the error is dropped on purpose.
func say(w io.Writer, a ...any)                 { _, _ = fmt.Fprint(w, a...) }
func sayln(w io.Writer, a ...any)               { _, _ = fmt.Fprintln(w, a...) }
func sayf(w io.Writer, format string, a ...any) { _, _ = fmt.Fprintf(w, format, a...) }
