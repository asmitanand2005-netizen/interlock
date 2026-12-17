package exec

import (
	"context"
	"fmt"
	"strings"

	"github.com/asmitanand2005-netizen/interlock/internal/pg"
	"github.com/asmitanand2005-netizen/interlock/internal/workload"
)

// Trace is the record of one schedule run from start to finish.
type Trace struct {
	Steps       []StepResult
	Fingerprint string // database state after the last step
}

// String renders every step, for comparing runs.
func (t *Trace) String() string {
	var b strings.Builder
	for _, s := range t.Steps {
		b.WriteString(s.String())
	}
	return b.String()
}

// Run executes a whole schedule on a fresh database and closes it. The
// schedule must finish the workload: every session sends every step and
// nothing is left waiting.
func Run(ctx context.Context, srv *pg.Server, tpl *pg.Template, plan *workload.Plan, schedule []string, opts Options) (*Trace, error) {
	e, err := Start(ctx, srv, tpl, plan, opts)
	if err != nil {
		return nil, err
	}
	defer e.Close(context.WithoutCancel(ctx))

	t := &Trace{}
	for _, id := range schedule {
		r, err := e.Step(ctx, id)
		if err != nil {
			return t, err
		}
		t.Steps = append(t.Steps, r)
	}
	if !e.Finished() {
		return t, fmt.Errorf("schedule ended before the workload finished (enabled: %v)", e.Enabled())
	}
	if t.Fingerprint, err = e.Fingerprint(ctx); err != nil {
		return t, err
	}
	return t, nil
}
