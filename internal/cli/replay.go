package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/asmitanand2005-netizen/interlock/internal/confirm"
	"github.com/asmitanand2005-netizen/interlock/internal/exec"
	"github.com/asmitanand2005-netizen/interlock/internal/explain"
	"github.com/asmitanand2005-netizen/interlock/internal/explore"
	"github.com/asmitanand2005-netizen/interlock/internal/oracle"
	"github.com/asmitanand2005-netizen/interlock/internal/pg"
	"github.com/asmitanand2005-netizen/interlock/internal/repro"
	"github.com/asmitanand2005-netizen/interlock/internal/workload"
)

// replayPath runs a reproduction file's schedule and says whether its
// finding shows up again and is confirmed again.
func replayPath(ctx context.Context, path, dsn string, out io.Writer) (code int, err error) {
	f, err := repro.Load(path)
	if err != nil {
		return ExitError, err
	}
	plan, err := workload.Compile(&f.Workload)
	if err != nil {
		return ExitError, fmt.Errorf("%s: %w", path, err)
	}
	srv, err := pg.Open(ctx, dsn)
	if err != nil {
		return ExitError, err
	}
	cleanup := context.WithoutCancel(ctx)
	defer func() { err = errors.Join(err, cleanupErr(srv.Close(cleanup))) }()
	tpl, err := srv.NewTemplate(ctx, f.Workload.Setup)
	if err != nil {
		return ExitError, err
	}
	defer func() { err = errors.Join(err, cleanupErr(tpl.Drop(cleanup))) }()

	sayf(out, "replay %s: %s\n", f.Workload.Name, f.Finding.Kind)
	sayf(out, "schedule: %s\n\n", strings.Join(f.Schedule, " "))
	trace, err := exec.Replay(ctx, srv, tpl, plan, f.Schedule, exec.Options{})
	if err != nil {
		return ExitError, err
	}
	rep := oracle.Analyze(plan, trace)
	// The same rule as the search: a timer that cancelled an app statement
	// voids the schedule, finding or not.
	if err := explore.ScheduleAppError(plan, trace, rep); err != nil {
		return ExitError, err
	}
	// The schedule stops at the finding, so there is no pass or fail to
	// report, only whether the finding is there.
	for _, e := range rep.Findings() {
		sayln(out, explain.Event(plan, e))
	}
	for _, e := range rep.Findings() {
		if e.Key() != f.Finding.Signature || string(e.Kind) != f.Finding.Kind || e.Mechanism() != f.Finding.Mechanism {
			continue
		}
		sayln(out, "REPRODUCED: the recorded finding showed up again")
		run := &explore.Run{Schedule: f.Schedule, Report: rep, Trace: trace}
		r, err := confirm.Finding(ctx, srv, tpl, plan, run, e)
		if err != nil {
			return ExitError, err
		}
		sayf(out, "%s: %s\n", e.Kind, r)
		if !r.Confirmed {
			return ExitFindings, nil
		}
		return ExitPass, nil
	}
	sayf(out, "NOT REPRODUCED: the schedule ran, but not with the recorded finding (%s)\n", f.Finding.Signature)
	return ExitFindings, nil
}
