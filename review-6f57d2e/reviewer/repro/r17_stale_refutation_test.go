// F17. Copy into internal/confirm/ of a scratch tree and run:
//   go test ./internal/confirm -run TestStaleRefutation
// (the package's TestMain wants INTERLOCK_DSN set, the test itself uses no database)
// PREDICTED: FAIL. The second schedule's own experiment did not refute the finding, yet it is excused.
package confirm

import (
	"testing"

	"github.com/asmitanand2005-netizen/interlock/internal/explore"
	"github.com/asmitanand2005-netizen/interlock/internal/oracle"
)

func TestStaleRefutation(t *testing.T) {
	e := oracle.Event{Kind: oracle.QueueStall, Victim: &oracle.Party{Session: "v", Step: "v.1"}}
	first := &explore.Run{Report: oracle.Report{Events: []oracle.Event{e}}}
	second := &explore.Run{Report: oracle.Report{Events: []oracle.Event{e}}}
	why := map[*explore.Run]string{
		first:  "v.1 " + waitsAnyway + ", now for h",
		second: "v.1 was aborted (40P01), not released",
	}
	c := Collector{Confirm: func(r *explore.Run, ev oracle.Event) (Result, error) {
		return Result{Event: ev, Why: why[r]}, nil
	}}
	for _, r := range []*explore.Run{first, second} {
		if _, err := c.Add(r); err != nil {
			t.Fatal(err)
		}
	}
	if c.Excused(second) {
		t.Error("a schedule whose own experiment failed another way was excused by an earlier schedule's refutation")
	}
}
