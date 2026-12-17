package exec

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/asmitanand2005-netizen/interlock/internal/pg"
	"github.com/asmitanand2005-netizen/interlock/internal/workload"
)

// Trace is the record of one schedule run from start to finish. It is also
// what Run writes as JSON when Options.TracePath is set: a run that diverged
// or failed is debugged from it, and M2's explanation is built from the same
// data.
type Trace struct {
	Workload    string       `json:"workload"`
	Schedule    []string     `json:"schedule"`
	Steps       []StepResult `json:"steps"`
	Error       string       `json:"error,omitempty"`       // why the run stopped early, if it did
	Fingerprint string       `json:"fingerprint,omitempty"` // database state after the last step
	// MigrationIncomplete lists migration steps whose transaction failed for
	// good (empty: the migration completed).
	MigrationIncomplete []string `json:"migration_incomplete,omitempty"`
	// MigrationNotRun lists the migration steps never sent because the
	// migration stopped at that failure.
	MigrationNotRun []string `json:"migration_not_run,omitempty"`
	// Asserts are the workload's assert queries, run once the schedule has
	// finished and the migration completed.
	Asserts []AssertResult `json:"asserts,omitempty"`
}

// AssertResult is one assert query and what it returned.
type AssertResult struct {
	SQL    string `json:"sql"`
	Passed bool   `json:"passed"`
	Error  string `json:"error,omitempty"` // the query failed (wrong SQL, missing column...)
}

// String renders every step, for comparing runs.
func (t *Trace) String() string {
	var b strings.Builder
	for _, s := range t.Steps {
		b.WriteString(s.String())
	}
	return b.String()
}

// WriteJSON writes the trace to path, indented so a person can read it.
func (t *Trace) WriteJSON(path string) error {
	data, err := json.MarshalIndent(t, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o644)
}

// Run executes a whole schedule on a fresh database and closes it. The
// schedule must finish the workload: every session sends every step and
// nothing is left waiting.
func Run(ctx context.Context, srv *pg.Server, tpl *pg.Template, plan *workload.Plan, schedule []string, opts Options) (trace *Trace, err error) {
	trace = &Trace{Workload: plan.Workload.Name, Schedule: schedule, Steps: []StepResult{}}
	if opts.TracePath != "" {
		// Written on every exit path, errors included: that is when a trace
		// is most useful.
		defer func() {
			if err != nil {
				trace.Error = err.Error()
			}
			if werr := trace.WriteJSON(opts.TracePath); werr != nil {
				err = errors.Join(err, fmt.Errorf("write trace: %w", werr))
			}
		}()
	}

	e, err := Start(ctx, srv, tpl, plan, opts)
	if err != nil {
		return trace, err
	}
	defer func() {
		// A failed cleanup could leak a database into later runs, so it is
		// reported unless an earlier error already is.
		if cerr := e.Close(context.WithoutCancel(ctx)); cerr != nil && err == nil {
			err = fmt.Errorf("close: %w", cerr)
		}
	}()

	for _, id := range schedule {
		r, err := e.Step(ctx, id)
		if r.Step != "" {
			// Kept even when the step failed: whatever it saw before the
			// failure is what a person debugging the run needs.
			trace.Steps = append(trace.Steps, r)
		}
		if err != nil {
			return trace, err
		}
	}
	if !e.Finished() {
		return trace, fmt.Errorf("schedule ended before the workload finished (enabled: %v)", e.Enabled())
	}
	trace.MigrationIncomplete = e.MigrationIncomplete()
	trace.MigrationNotRun = e.MigrationNotRun()
	if len(trace.MigrationIncomplete) == 0 {
		if trace.Asserts, err = e.CheckAsserts(ctx); err != nil {
			return trace, err
		}
	}
	if trace.Fingerprint, err = e.Fingerprint(ctx); err != nil {
		return trace, err
	}
	return trace, nil
}
