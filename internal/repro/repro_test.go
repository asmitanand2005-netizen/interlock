package repro

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/asmitanand2005-netizen/interlock/internal/oracle"
	"github.com/asmitanand2005-netizen/interlock/internal/workload"
)

// Every stall in the corpus survives being written and read back, and the
// plan compiled from the file is the one that was explored. Labels are left
// out.
func TestRoundTrip(t *testing.T) {
	files, err := filepath.Glob("../../corpus/stall/*/*.yaml")
	if err != nil || len(files) == 0 {
		t.Fatalf("no corpus files (%v)", err)
	}
	ev := oracle.Event{Kind: oracle.QueueStall, Victim: &oracle.Party{Session: "writer", Step: "writer.1"}}
	for _, file := range files {
		w, err := workload.Load(file)
		if err != nil {
			t.Fatal(err)
		}
		plan, err := workload.Compile(w)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(t.TempDir(), "r.yaml")
		if err := New(plan, []string{"writer.1", "after.the.finding"}, ev).Write(path); err != nil {
			t.Fatal(err)
		}
		f, err := Load(path)
		if err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		if f.Workload.Expect != "" || f.Workload.ExpectFinding != "" || f.Workload.Mechanism != "" {
			t.Errorf("%s: a label was written", file)
		}
		if !reflect.DeepEqual(f.Schedule, []string{"writer.1"}) {
			t.Errorf("%s: schedule %v does not stop at the finding", file, f.Schedule)
		}
		again, err := workload.Compile(&f.Workload)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(again.Sessions, plan.Sessions) || !reflect.DeepEqual(again.Settings, plan.Settings) || again.LockTimeout != plan.LockTimeout {
			t.Errorf("%s: the plan changed", file)
		}
		if w.Expect == "" {
			t.Errorf("%s: writing a file changed the workload it came from", file)
		}
	}
}

// Any SQL text survives except for white space in front of it, and a file is
// never overwritten.
func TestWriteKeepsTheText(t *testing.T) {
	for _, sql := range []string{"\tSELECT 1;\nSELECT 2", "\nSELECT 1", "SELECT 'yes'\n\n", "no", "---", "SELECT 1 -- \\ \"x\" # y", "a\r\nb", "  x\n y\t"} {
		w := &workload.Workload{Version: 1, Name: "x", Setup: sql, Assert: []string{}, Sessions: map[string]workload.Session{"a": {Statements: []string{"SELECT 1"}}},
			Migration: workload.Migration{Settings: map[string]string{}, Group: []int{}, Statements: []workload.MigrationStmt{}}}
		path := filepath.Join(t.TempDir(), "r.yaml")
		f := New(&workload.Plan{Workload: w}, []string{"a.1"}, oracle.Event{Kind: oracle.QueueStall})
		if err := f.Write(path); err != nil {
			t.Errorf("%q: %v", sql, err)
			continue
		}
		got, err := Load(path)
		if err != nil || got.Workload.Setup != strings.TrimLeft(sql, " \t\r\n") {
			t.Errorf("%q came back as %q, %v", sql, got.Workload.Setup, err)
		}
		if err := f.Write(path); !errors.Is(err, os.ErrExist) {
			t.Errorf("a second write: %v", err)
		}
	}
}

func TestLoadIsStrict(t *testing.T) {
	const good = "version: 1\nfinding: {kind: queue-stall, mechanism: queue-behind-read, signature: x}\nschedule: [a.1]\nworkload:\n  version: 1\n  name: w\n  migration: {statements: []}\n  sessions: {a: {statements: [SELECT 1]}}\n"
	for _, c := range []struct{ name, body, want string }{
		{"good", good, ""},
		{"version", strings.Replace(good, "version: 1", "version: 2", 1), "version 2"},
		{"unknown key", good + "extra: 1\n", "extra"},
		{"no schedule", strings.Replace(good, "[a.1]", "[]", 1), "schedule is required"},
		{"no signature", strings.Replace(good, ", signature: x", "", 1), "signature is required"},
		{"bad workload", strings.Replace(good, "name: w", "name: ''", 1), "workload: name is required"},
		{"two documents", good + "---\n" + good, "more than one document"},
	} {
		path := filepath.Join(t.TempDir(), "r.yaml")
		if err := os.WriteFile(path, []byte(c.body), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := Load(path)
		if (err == nil) != (c.want == "") || (err != nil && !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%s: err %v, want %q", c.name, err, c.want)
		}
	}
}
