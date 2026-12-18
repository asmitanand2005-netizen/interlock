package exec

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/asmitanand2005-netizen/interlock/internal/pg"
	"github.com/asmitanand2005-netizen/interlock/internal/workload"
)

// TraceVersion is the version of the trace format written by WriteJSON.
const TraceVersion = 1

// Trace is the record of one schedule run from start to finish. The oracle
// reads it, and Run writes it as JSON when Options.TracePath is set.
type Trace struct {
	// Version is the trace format's version (TraceVersion).
	Version     int          `json:"version"`
	Workload    string       `json:"workload"`
	Schedule    []string     `json:"schedule"`
	Steps       []StepResult `json:"steps"`
	Error       string       `json:"error,omitempty"`       // why the run stopped early, if it did
	Fingerprint string       `json:"fingerprint,omitempty"` // database state once the workload finished
	// MigrationIncomplete lists migration steps whose transaction failed for
	// good (empty: the migration completed).
	MigrationIncomplete []string `json:"migration_incomplete,omitempty"`
	// MigrationNotRun lists the migration steps never sent because the
	// migration stopped at that failure.
	MigrationNotRun []string `json:"migration_not_run,omitempty"`
	// Asserts are the workload's assert queries, run once the schedule has
	// finished and the migration completed.
	Asserts []AssertResult `json:"asserts,omitempty"`
	// Stuck is set when the schedule ended with statements that can never
	// return: nothing was enabled, yet the workload had not finished.
	Stuck bool `json:"stuck,omitempty"`
	// EnabledAtEnd is what was enabled when the schedule ended.
	EnabledAtEnd []string `json:"enabled_at_end,omitempty"`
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

// ReadTrace reads a trace written by WriteJSON. It is strict: an unknown
// field or another format version is an error, never silently ignored.
func ReadTrace(path string) (*Trace, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var t Trace
	if err := dec.Decode(&t); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if t.Version != TraceVersion {
		return nil, fmt.Errorf("%s: trace version %d, this interlock reads version %d", path, t.Version, TraceVersion)
	}
	return &t, nil
}

// Run executes a whole schedule on a fresh database and closes it. The
// schedule must finish the workload: every session sends every step and
// nothing is left waiting.
func Run(ctx context.Context, srv *pg.Server, tpl *pg.Template, plan *workload.Plan, schedule []string, opts Options) (*Trace, error) {
	trace, err := Replay(ctx, srv, tpl, plan, schedule, opts)
	if err == nil && trace.Stuck {
		err = fmt.Errorf("schedule ended before the workload finished (enabled: %v)", trace.EnabledAtEnd)
	}
	return trace, err
}

// Replay executes exactly the given steps on a fresh database and closes it.
// Unlike Run it accepts a schedule that leaves the workload stuck, which is
// how a stall that never resolves ends.
func Replay(ctx context.Context, srv *pg.Server, tpl *pg.Template, plan *workload.Plan, schedule []string, opts Options) (*Trace, error) {
	next := 0
	trace, err := RunWith(ctx, srv, tpl, plan, func(_ *StepResult, enabled []string) (string, error) {
		if next == len(schedule) || len(enabled) == 0 {
			return "", nil
		}
		next++
		return schedule[next-1], nil
	}, opts)
	trace.Schedule = schedule
	if err != nil {
		return trace, err
	}
	if next < len(schedule) {
		// Nothing was enabled any more, yet the schedule went on.
		return trace, fmt.Errorf("%w: %s (enabled: [])", ErrNotEnabled, schedule[next])
	}
	return trace, nil
}

// Chooser picks the next step of a schedule as it runs. last is what the
// previous step observed (nil before the first step) and enabled what may
// run now. It returns "" to end the schedule; when nothing is enabled it is
// still called, so it sees the last step, and must return "".
type Chooser func(last *StepResult, enabled []string) (string, error)

// RunWith executes a schedule chosen step by step on a fresh database and
// closes it. The schedule ends when choose returns "" or nothing is enabled.
// A workload that has not finished by then is stuck (Trace.Stuck): some
// statement waits forever, which the oracle reports. Asserts run only when
// the workload finished and the migration completed.
func RunWith(ctx context.Context, srv *pg.Server, tpl *pg.Template, plan *workload.Plan, choose Chooser, opts Options) (trace *Trace, err error) {
	trace = &Trace{Version: TraceVersion, Workload: plan.Workload.Name, Schedule: []string{}, Steps: []StepResult{}}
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

	var last *StepResult
	for {
		enabled := e.Enabled()
		id, err := choose(last, enabled)
		if err != nil {
			return trace, err
		}
		if id == "" || len(enabled) == 0 {
			break
		}
		trace.Schedule = append(trace.Schedule, id)
		r, err := e.Step(ctx, id)
		if r.Step != "" {
			// Kept even when the step failed: whatever it saw before the
			// failure is what a person debugging the run needs.
			trace.Steps = append(trace.Steps, r)
			last = &trace.Steps[len(trace.Steps)-1]
		}
		if err != nil {
			return trace, err
		}
	}
	trace.Stuck = !e.Finished()
	trace.EnabledAtEnd = e.Enabled()
	trace.MigrationIncomplete = e.MigrationIncomplete()
	trace.MigrationNotRun = e.MigrationNotRun()
	if !trace.Stuck && len(trace.MigrationIncomplete) == 0 {
		if trace.Asserts, err = e.CheckAsserts(ctx); err != nil {
			return trace, err
		}
	}
	if trace.Stuck {
		// No final state to describe, and an open transaction may hold a lock
		// that reading the tables would wait for.
		return trace, nil
	}
	if trace.Fingerprint, err = e.Fingerprint(ctx); err != nil {
		return trace, err
	}
	return trace, nil
}
