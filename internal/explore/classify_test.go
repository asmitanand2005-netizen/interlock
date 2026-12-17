package explore

import (
	"testing"

	"github.com/asmitanand2005-netizen/interlock/internal/exec"
	"github.com/asmitanand2005-netizen/interlock/internal/oracle"
	"github.com/asmitanand2005-netizen/interlock/internal/workload"
)

// The pass policy, case by case, on reports built by hand.
func TestClassify(t *testing.T) {
	w, err := workload.Parse([]byte(`version: 1
name: c
setup: CREATE TABLE t (id int)
migration:
  settings: {lock_timeout: 1s}
  retry: 1
  statements:
    - sql: ALTER TABLE t ADD COLUMN a int
sessions:
  app:
    statements: [SELECT 1]
`))
	if err != nil {
		t.Fatal(err)
	}
	plan, err := workload.Compile(w)
	if err != nil {
		t.Fatal(err)
	}
	timeout := exec.Statement{Step: "migration.1", Outcome: exec.Failed, Code: "55P03", Timeout: true}
	gaveUp := oracle.Report{Timeouts: []exec.Statement{timeout, timeout}, Incomplete: []string{"migration.1"}}
	for _, c := range []struct {
		name string
		rep  oracle.Report
		want Outcome
	}{
		{"clean", oracle.Report{}, Pass},
		{"retried once, completed", oracle.Report{Timeouts: []exec.Statement{timeout}}, Pass},
		{"timeout beyond retry: gave up safely", gaveUp, GaveUpSafely},
		{"fair but incomplete", oracle.Report{Timeouts: []exec.Statement{timeout}, Incomplete: []string{"migration.1"}}, Fail},
		{"stall", oracle.Report{Events: []oracle.Event{{Kind: oracle.QueueStall}}}, Fail},
		{"stall while giving up", oracle.Report{Events: []oracle.Event{{Kind: oracle.HeldLock}}, Timeouts: gaveUp.Timeouts, Incomplete: gaveUp.Incomplete}, Fail},
		{"left waiting", oracle.Report{Waiting: []string{"app"}}, Fail},
		{"left waiting while giving up", oracle.Report{Waiting: []string{"app"}, Timeouts: gaveUp.Timeouts, Incomplete: gaveUp.Incomplete}, Fail},
		{"assert failed", oracle.Report{Asserts: []exec.AssertResult{{SQL: "SELECT false"}}}, Fail},
		{"bounded stall counted, not failed", oracle.Report{Events: []oracle.Event{{Kind: oracle.BoundedStall}}}, Pass},
	} {
		if got := Classify(plan, c.rep); got != c.want {
			t.Errorf("%s: Classify = %s, want %s", c.name, got, c.want)
		}
	}
}
