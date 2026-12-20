package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/asmitanand2005-netizen/interlock/internal/exec"
	"github.com/asmitanand2005-netizen/interlock/internal/explain"
	"github.com/asmitanand2005-netizen/interlock/internal/oracle"
	"github.com/asmitanand2005-netizen/interlock/internal/pg"
	"github.com/asmitanand2005-netizen/interlock/internal/reduce"
	"github.com/asmitanand2005-netizen/interlock/internal/repro"
	"github.com/asmitanand2005-netizen/interlock/internal/workload"
)

// reducePath shrinks the workload in a reproduction file to the statements
// its finding needs and writes the result as a new reproduction file.
func reducePath(ctx context.Context, path, dsn, outPath string, out io.Writer) (code int, err error) {
	if outPath == "" {
		return ExitError, errors.New("-o is required: the reproduction file to write")
	}
	if _, err := os.Lstat(outPath); !errors.Is(err, fs.ErrNotExist) {
		return ExitError, fmt.Errorf("-o %s: the file exists already (or cannot be checked); name a new one", outPath)
	}
	if d, err := os.Stat(filepath.Dir(outPath)); err != nil || !d.IsDir() {
		return ExitError, fmt.Errorf("-o %s: its folder does not exist", outPath)
	}
	f, err := repro.Load(path)
	if err != nil {
		return ExitError, err
	}
	w := &f.Workload
	plan, err := workload.Compile(w)
	if err != nil {
		return ExitError, fmt.Errorf("%s: %w", path, err)
	}
	srv, err := pg.Open(ctx, dsn)
	if err != nil {
		return ExitError, err
	}
	cleanup := context.WithoutCancel(ctx)
	defer func() { err = errors.Join(err, cleanupErr(srv.Close(cleanup))) }()
	tpl, err := srv.NewTemplate(ctx, w.Setup)
	if err != nil {
		return ExitError, err
	}
	defer func() { err = errors.Join(err, cleanupErr(tpl.Drop(cleanup))) }()

	// The file names the finding by its signature; the replay gives the
	// event itself, with its step.
	ev, err := finding(ctx, srv, tpl, plan, f.Schedule, func(e oracle.Event) bool { return e.Key() == f.Finding.Signature })
	if err != nil {
		return ExitError, err
	}
	if ev == nil {
		sayf(out, "NOT REPRODUCED: the schedule ran, but not with the recorded finding (%s); nothing to reduce\n", f.Finding.Signature)
		return ExitFindings, nil
	}
	sayf(out, "reduce %s: %s, %d statements\n", w.Name, ev.Kind, reduce.Statements(w))
	res, err := reduce.Reduce(ctx, srv, tpl, w, f.Schedule, *ev)
	if err != nil {
		return ExitError, err
	}
	small, err := workload.Compile(res.Candidate.Workload)
	if err != nil {
		return ExitError, err
	}
	got, err := finding(ctx, srv, tpl, small, res.Schedule, func(e oracle.Event) bool { return reduce.Matches(*ev, e, res.Candidate.ToOld) })
	if err != nil {
		return ExitError, err
	}
	if got == nil {
		return ExitError, errors.New("the reduced workload did not show the finding again")
	}
	sayf(out, "%d to %d statements after %d candidates (%d unresolved)\n", res.Before, res.After, res.Stats.Tests, res.Stats.Unresolved)
	var kept []string
	for _, u := range res.Kept {
		kept = append(kept, u.String())
	}
	sayf(out, "kept: %s\nschedule: %s\n\n%s", strings.Join(kept, " "), strings.Join(res.Schedule, " "), explain.Event(small, *got))
	if err := repro.New(small, res.Schedule, *got).Write(outPath); err != nil {
		return ExitError, err
	}
	sayf(out, "wrote %s\n", outPath)
	return ExitPass, nil
}

// finding replays schedule and returns the first finding match accepts, or
// nil when none shows.
func finding(ctx context.Context, srv *pg.Server, tpl *pg.Template, plan *workload.Plan, schedule []string, match func(oracle.Event) bool) (*oracle.Event, error) {
	trace, err := exec.Replay(ctx, srv, tpl, plan, schedule, exec.Options{})
	if err != nil {
		return nil, err
	}
	fs := oracle.Analyze(plan, trace).Findings()
	if i := slices.IndexFunc(fs, match); i >= 0 {
		return &fs[i], nil
	}
	return nil, nil
}
