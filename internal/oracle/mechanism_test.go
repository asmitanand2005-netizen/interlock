package oracle

import (
	"slices"
	"testing"

	"github.com/asmitanand2005-netizen/interlock/internal/workload"
)

func TestMechanism(t *testing.T) {
	holder := func(modes ...string) []Party {
		var out []Party
		for _, m := range modes {
			out = append(out, Party{Mode: m, Granted: true})
		}
		return out
	}
	for _, c := range []struct {
		name string
		e    Event
		want string
	}{
		{"open read", Event{Kind: QueueStall, Holders: holder(AccessShare)}, "queue-behind-read"},
		{"select for update", Event{Kind: QueueStall, Holders: holder(AccessShare, RowShare)}, "queue-behind-read"},
		{"open write", Event{Kind: QueueStall, Holders: holder(AccessShare, RowExclusive)}, "queue-behind-write"},
		{"a write only queued ahead", Event{Kind: QueueStall, Holders: []Party{{Mode: AccessShare, Granted: true}, {Mode: RowExclusive}}}, "queue-behind-read"},
		{"long statement", Event{Kind: HeldLock, Hold: workload.HoldLong}, "held-lock"},
		{"brief statement stuck", Event{Kind: HeldLock, Hold: workload.HoldBrief}, "held-lock"},
		{"group", Event{Kind: HeldLock, Hold: workload.HoldGroup}, "held-across-group"},
		{"group waiting for another table", Event{Kind: HeldLock, Hold: workload.HoldGroup, MigrationWaiting: true,
			Blocker: &Party{Relation: "orders"}, Holders: []Party{{Relation: "customers", Mode: AccessShare, Granted: true}}}, "held-while-waiting"},
		{"group waiting on the same table", Event{Kind: HeldLock, Hold: workload.HoldGroup, MigrationWaiting: true,
			Blocker: &Party{Relation: "orders"}, Holders: []Party{{Relation: "orders", Mode: AccessShare, Granted: true}}}, "held-across-group"},
		{"deadlock", Event{Kind: Deadlock}, "deadlock"},
		{"not a finding", Event{Kind: BoundedStall, Holders: holder(AccessShare)}, ""},
	} {
		got := c.e.Mechanism()
		if got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
		if (got != "") != c.e.Kind.Finding() || (got != "" && !slices.Contains(workload.Mechanisms, got)) {
			t.Errorf("%s: mechanism %q for a %s", c.name, got, c.e.Kind)
		}
	}
}
