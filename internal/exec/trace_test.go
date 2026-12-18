package exec

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/asmitanand2005-netizen/interlock/internal/pg"
)

// The JSON trace holds every step sent, its outcome and the lock snapshot
// after it.
func TestRunWritesJSONTrace(t *testing.T) {
	ctx, srv, tpl, plan := fixture(t, "queue_stall")
	path := filepath.Join(t.TempDir(), "trace.json")
	schedule := []string{"report.1", "report.2", "migration.1", "writer.1", "report.3"}
	if _, err := Run(ctx, srv, tpl, plan, schedule, Options{TracePath: path}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	tr, err := ReadTrace(path)
	if err != nil {
		t.Fatal(err)
	}
	if tr.Version != TraceVersion || tr.Workload != "add-column-behind-open-read" || !reflect.DeepEqual(tr.Schedule, schedule) || len(tr.Steps) != 5 {
		t.Fatalf("trace header wrong: %s", data)
	}
	w := tr.Steps[3]
	if w.Step != "writer.1" || w.Outcome != Blocked ||
		!reflect.DeepEqual(w.Snapshot.Session("writer").BlockedBy, []string{"migration"}) ||
		!w.Snapshot.HasLock("migration", "orders", "AccessExclusiveLock", false) {
		t.Fatalf("writer.1 step in JSON: %+v", w)
	}
	if !strings.Contains(string(data), `"blocked_by"`) || tr.Error != "" {
		t.Fatalf("unexpected JSON:\n%s", data)
	}
}

// A run that stops early still writes its trace, with the reason.
func TestTraceWrittenOnError(t *testing.T) {
	ctx, srv, tpl, plan := fixture(t, "queue_stall")
	path := filepath.Join(t.TempDir(), "trace.json")
	if _, err := Run(ctx, srv, tpl, plan, []string{"report.1", "writer.2"}, Options{TracePath: path}); !errors.Is(err, ErrNotEnabled) {
		t.Fatalf("Run = %v, want ErrNotEnabled", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var tr Trace
	if err := json.Unmarshal(data, &tr); err != nil {
		t.Fatal(err)
	}
	if len(tr.Steps) != 1 || !strings.Contains(tr.Error, "not enabled") {
		t.Fatalf("trace after error: %s", data)
	}
}

// An engine error (here a step that never settles) leaves nothing behind once
// the executor is closed: no run database and no connection on the server.
func TestCleanupAfterEngineError(t *testing.T) {
	ctx, srv, tpl, plan := fixture(t, "slow")
	e, err := Start(ctx, srv, tpl, plan, Options{StepTimeout: 300 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	db := e.db
	if _, err := e.Step(ctx, "app.1"); !errors.Is(err, ErrEngine) {
		t.Fatalf("Step = %v, want ErrEngine", err)
	}
	if _, err := e.Step(ctx, "app.1"); !errors.Is(err, ErrEngine) {
		t.Fatalf("a broken executor must refuse further steps, got %v", err)
	}
	if err := e.Close(ctx); err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(ctx, pg.DSN())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var dbs, backends int
	if err := conn.QueryRow(ctx, "SELECT count(*) FROM pg_database WHERE datname = $1", db).Scan(&dbs); err != nil {
		t.Fatal(err)
	}
	if err := conn.QueryRow(ctx, "SELECT count(*) FROM pg_stat_activity WHERE datname = $1", db).Scan(&backends); err != nil {
		t.Fatal(err)
	}
	if dbs != 0 || backends != 0 {
		t.Fatalf("after Close: %d run databases, %d backends left", dbs, backends)
	}
}

// ReadTrace is strict: an unknown field or another version is an error.
func TestReadTraceIsStrict(t *testing.T) {
	dir := t.TempDir()
	for name, body := range map[string]string{
		"unknown": `{"version": 1, "workload": "w", "schedule": [], "steps": [], "colour": "red"}`,
		"version": `{"version": 2, "workload": "w", "schedule": [], "steps": []}`,
		"none":    `{"workload": "w", "schedule": [], "steps": []}`,
	} {
		path := filepath.Join(dir, name+".json")
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadTrace(path); err == nil {
			t.Errorf("%s: ReadTrace accepted %s", name, body)
		}
	}
}

// A schedule with a step after the workload has finished is refused, and
// the error names that first extra step.
func TestStepAfterTheEnd(t *testing.T) {
	ctx, srv, tpl, plan := fixture(t, "queue_stall")
	schedule := []string{"report.1", "report.2", "migration.1", "writer.1", "report.3", "report.9", "writer.9"}
	tr, err := Run(ctx, srv, tpl, plan, schedule, Options{})
	if !errors.Is(err, ErrNotEnabled) || !strings.Contains(err.Error(), "report.9") {
		t.Fatalf("err = %v, want ErrNotEnabled naming report.9", err)
	}
	if !slices.Equal(tr.Schedule, schedule) {
		t.Fatalf("trace schedule %v", tr.Schedule)
	}
}

// A schedule that stops while the migration still holds its lock is replayed
// as far as it goes.
func TestReplayOfAnUnfinishedSchedule(t *testing.T) {
	ctx, srv, tpl, plan := fixture(t, "group")
	trace, err := Replay(ctx, srv, tpl, plan, []string{"migration.group.begin", "migration.1", "writer.1"}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if !trace.Stuck || len(trace.Steps) != 3 || trace.Fingerprint != "" {
		t.Errorf("stuck %v, %d steps, fingerprint %q", trace.Stuck, len(trace.Steps), trace.Fingerprint)
	}
}
