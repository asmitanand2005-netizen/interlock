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
	"github.com/asmitanand2005-netizen/interlock/internal/oracle"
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
       interlock check [flags] workload.yaml|dir
       interlock replay [flags] reproduction.yaml
       interlock reduce -o small.yaml reproduction.yaml
       interlock corpus [flags] dir
       interlock eval [flags] eval.yaml

explore runs the workload's schedules with bounded depth-first search, with
preemption bound k = 0, 1, ... up to -k, and applies the pass policy. Each
finding is then tested: its schedule runs again and the migration is taken
out, which must release the app. The search stops at the first one this
confirms, or at a schedule that fails for another reason. One that is not
confirmed is reported, exits 1 and does not stop it, so such a search can run
to its budget. With -o one finding is also written to a reproduction file.
check does the same search with the k and budget written in the workload file
(check: {k: 2, budget: 200}). It is meant for CI. Given a folder, it checks
every .yaml file in it and its subfolders, and exits with the most serious
code (2, then 1, then 3).
replay runs the one schedule in a reproduction file.
reduce shrinks the workload in a reproduction file to the statements its
finding needs (delta debugging over statements; a BEGIN goes with its
COMMIT) and writes the result, with its schedule, to -o.
corpus does the same for every workload under dir and compares what it
finds with what each file expects.

Exit codes: 0 pass (search complete), 1 findings, 2 usage, setup or engine
error, 3 search incomplete. For replay, 0 means the finding showed up again and
was confirmed, 1 that it was not. For corpus, 0 means every result is the
expected one, and 1 that a stall was missed, a safe workload failed or a
finding was not confirmed.
eval runs the evaluation fixed in eval.yaml (the corpus with measurements
over every schedule, bounded search against random scheduling, reset timing
and, with -squawk, the linter on the same migrations) and writes eval.json
and eval.md to -o. It exits 0 once they are written, whatever they say.

Flags:
`

// Main runs the command with args (without the program name) and returns
// the exit code. ctx is cancelled on Ctrl-C; every run's database is
// dropped on the way out.
func Main(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || !slices.Contains([]string{"explore", "check", "replay", "reduce", "corpus", "eval"}, args[0]) {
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
	if cmd == "reduce" {
		fs.StringVar(&reproPath, "o", "", "the reproduction file to write the reduced workload to")
	}
	if cmd == "explore" {
		fs.BoolVar(&all, "all", false, "run every schedule instead of stopping at the first confirmed finding or other failure")
		fs.StringVar(&reproPath, "o", "", "write the first confirmed finding (or the first, if none is confirmed) to this reproduction file")
	}
	squawk, outDir := "", "results"
	if cmd == "eval" {
		fs.StringVar(&squawk, "squawk", "", "path of a squawk binary to compare with (skipped when empty)")
		fs.StringVar(&outDir, "o", outDir, "folder to write eval.json and eval.md to")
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
	case "reduce":
		code, err = reducePath(ctx, fs.Arg(0), *dsn, reproPath, stdout)
	case "eval":
		code, err = evalPath(ctx, fs.Arg(0), *dsn, squawk, outDir, stdout)
	case "check":
		code, err = checkAll(ctx, fs.Arg(0), *dsn, stdout)
	default:
		code, err = explorePath(ctx, fs.Arg(0), *dsn, maxK, explore.Options{Budget: budget, All: all}, reproPath, stdout)
	}
	if err != nil {
		if cleanlyInterrupted(ctx, err) {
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

// checkAll checks one workload file, or every .yaml file under a folder, in
// path order. For a folder the exit code is the most serious one: a broken
// run (2), then a finding (1), then an incomplete search (3). A broken file
// does not stop the others, and a .yml file counts as broken, so a check
// cannot be skipped by its file name.
func checkAll(ctx context.Context, path, dsn string, out io.Writer) (int, error) {
	info, err := os.Stat(path)
	if err != nil {
		return ExitError, err
	}
	if !info.IsDir() {
		return checkPath(ctx, path, dsn, out)
	}
	files, yml, err := workloadFiles(path)
	if err != nil {
		return ExitError, err
	}
	if len(files)+len(yml) == 0 {
		return ExitError, fmt.Errorf("%s: no .yaml workloads", path)
	}
	rank := map[int]int{ExitPass: 0, ExitIncomplete: 1, ExitFindings: 2, ExitError: 3}
	worst := ExitPass
	var summary []string
	for _, f := range files {
		sayf(out, "== %s\n", filepath.ToSlash(f))
		code, err := checkOne(ctx, f, dsn, out)
		if err != nil {
			// Also a cleanup that failed after the search had its result.
			code = ExitError
			sayf(out, "error: %v\n", err)
			if ctx.Err() != nil {
				return ExitError, err
			}
		}
		sayln(out)
		summary = append(summary, fmt.Sprintf("  exit %d  %s", code, filepath.ToSlash(f)))
		if rank[code] > rank[worst] {
			worst = code
		}
	}
	for _, f := range yml {
		sayf(out, "== %s\nerror: rename it to .yaml; checks run only .yaml files\n\n", filepath.ToSlash(f))
		summary = append(summary, fmt.Sprintf("  exit %d  %s", ExitError, filepath.ToSlash(f)))
		worst = ExitError
	}
	sayf(out, "%d checks:\n%s\n", len(files)+len(yml), strings.Join(summary, "\n"))
	return worst, nil
}

// workloadFiles lists the .yaml files under a folder and, apart, the .yml
// ones, in path order, subfolders included, as corpus does: a check must not
// be skipped because of the folder it is in. The extension is matched in any
// case, so FOO.YAML is not skipped on a file system that tells cases apart.
// A link to a folder is refused, since the walk does not follow it.
func workloadFiles(dir string) (yaml, yml []string, err error) {
	// The trailing separator makes a dir that is itself a link be followed.
	err = filepath.WalkDir(dir+string(filepath.Separator), func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if d.Type()&fs.ModeSymlink != 0 {
			// A link to nothing is left to the loader, if it is a workload.
			if info, err := os.Stat(p); err == nil && info.IsDir() {
				return fmt.Errorf("%s is a link to a folder, which a check does not follow; check that folder on its own", p)
			}
		}
		switch strings.ToLower(filepath.Ext(p)) {
		case ".yaml":
			yaml = append(yaml, filepath.Clean(p))
		case ".yml":
			yml = append(yml, filepath.Clean(p))
		}
		return nil
	})
	return yaml, yml, err
}

// checkOne checks one file of a folder; tests replace it.
var checkOne = checkPath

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
	findings := confirm.Collector{Confirm: func(run *explore.Run, e oracle.Event) (confirm.Result, error) {
		return confirm.Finding(ctx, srv, tpl, plan, run, e)
	}}
	// A finding that is not confirmed does not end the search: the app would
	// have waited anyway, and a real stall may come later. A schedule that
	// would fail without its findings too does end it.
	var shown *explore.Run // the failing schedule to explain
	failing := 0           // failing schedules that count: not excused
	opts.StopWhen = func(run *explore.Run) (bool, error) {
		confirmed, err := findings.Add(run)
		rest := run.Report
		rest.Events = nil
		real := confirmed || explore.Classify(plan, rest) == explore.Fail
		if real && shown == nil {
			shown = run
		}
		if err != nil || real || !findings.Excused(run) {
			failing++
		}
		return real, err
	}
	res, err := explore.Explore(ctx, srv, tpl, plan, explore.NewDFS(maxK), opts)
	return conclude(out, plan, res, findings.Found, shown, failing, maxK, opts, reproPath, err)
}

// conclude prints the search's result, saves the reproduction file and picks
// the exit code. What was found is printed even when the search then broke
// with err.
func conclude(out io.Writer, plan *workload.Plan, res *explore.Result, found []confirm.Found, shown *explore.Run, failing, maxK int, opts explore.Options, reproPath string, err error) (int, error) {
	if err != nil && (res == nil || res.Failed == 0) {
		return ExitError, err
	}
	if shown == nil {
		shown = res.First
	}
	report(out, plan, res, shown, maxK, opts, err != nil)
	confirmed := 0
	slices.SortStableFunc(found, func(a, b confirm.Found) int {
		switch {
		case a.Run == shown && b.Run != shown:
			return -1
		case a.Run != shown && b.Run == shown:
			return 1
		}
		return 0
	})
	for _, f := range found {
		if f.Run != shown {
			sayf(out, "\nalso found by schedule %d: %s\n\n%s", f.Run.Number, strings.Join(f.Run.Schedule, " "), explain.Event(plan, f.Result.Event))
		}
		sayf(out, "%s: %s\n", f.Result.Event.Kind, f.Result)
		if f.Result.Confirmed {
			confirmed++
		}
	}
	if n := len(found); n > 0 && confirmed == 0 && err == nil {
		sayf(out, "\nNo finding was confirmed (%d not confirmed): the migration was not shown to be the cause.\n", n)
	}
	if excused := res.Failed - failing; excused > 0 && err == nil {
		sayf(out, "%d failing schedules had only findings the app would have waited for anyway; they do not count.\n", excused)
	}
	// After an error an unconfirmed finding may simply not have been tested.
	if reproPath != "" && (err == nil || confirmed > 0) {
		err = errors.Join(err, writeRepro(reproPath, plan, found, out))
	}
	if err != nil {
		return ExitError, err
	}
	switch {
	case failing > 0:
		return ExitFindings, nil
	case !res.Complete:
		return ExitIncomplete, nil
	}
	return ExitPass, nil
}

// writeRepro saves the first confirmed finding, or the first one when none is.
func writeRepro(path string, plan *workload.Plan, found []confirm.Found, out io.Writer) error {
	if len(found) == 0 {
		sayf(out, "%s not written: no finding\n", path)
		return nil
	}
	i := max(0, slices.IndexFunc(found, func(f confirm.Found) bool { return f.Result.Confirmed }))
	if err := repro.New(plan, found[i].Run.Schedule, found[i].Result.Event).Write(path); err != nil {
		return err
	}
	sayf(out, "wrote %s\n", path)
	return nil
}

// cleanlyInterrupted reports whether err ended a run that was interrupted
// and whose databases were all dropped: not when a drop or the server's
// close failed, wherever that happened.
func cleanlyInterrupted(ctx context.Context, err error) bool {
	return ctx.Err() != nil && !errors.Is(err, errCleanup) && !errors.Is(err, pg.ErrDropFailed)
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

// report prints the coverage achieved, then the verdict. shown is the failing
// schedule to explain, if any failed.
func report(out io.Writer, plan *workload.Plan, res *explore.Result, shown *explore.Run, maxK int, opts explore.Options, broken bool) {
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
		if res.Stopped == nil && !res.Complete && !broken {
			sayf(out, "the search is not complete: the budget of %d schedules ran out\n", opts.Budget)
		}
		sayf(out, "FAIL: found at k=%d after %v\n", shown.Preemptions, shown.After.Round(time.Millisecond))
		sayf(out, "schedule: %s\n\n", strings.Join(shown.Schedule, " "))
		say(out, explain.Text(plan, shown.Report))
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
