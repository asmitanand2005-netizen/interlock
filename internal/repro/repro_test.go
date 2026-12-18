package repro

import (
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
		if err := New(plan, []string{"writer.1"}, ev).Write(path); err != nil {
			t.Fatal(err)
		}
		f, err := Load(path)
		if err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		if f.Workload.Expect != "" || f.Workload.ExpectFinding != "" || f.Workload.Mechanism != "" {
			t.Errorf("%s: a label was written", file)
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
