package oracle

import (
	"reflect"
	"slices"
	"testing"

	"github.com/asmitanand2005-netizen/interlock/internal/exec"
	"github.com/asmitanand2005-netizen/interlock/internal/workload"
)

// decodeSnapshot turns fuzz bytes into a lock snapshot: the migration and
// up to three app sessions, each maybe waiting, blocked by any others, with
// relation, row and other locks on two tables in all eight modes. Every byte
// string decodes to something, so the fuzzer never wastes an input.
func decodeSnapshot(data []byte) (exec.Snapshot, bool) {
	i := 0
	next := func() int {
		if i >= len(data) {
			return 0
		}
		i++
		return int(data[i-1])
	}
	bounded := next()%2 == 1
	names := []string{workload.MigrationSession, "a", "b", "c"}[:1+next()%4]
	holds := []string{workload.HoldBrief, workload.HoldLong, workload.HoldGroup}
	var snap exec.Snapshot
	for _, n := range names {
		st := exec.SessionState{Name: n}
		flags := next()
		if flags%2 == 1 {
			st.Pending = n + ".1"
		} else {
			st.Tx = "in-transaction"
		}
		if flags&2 != 0 {
			st.Last = n + ".0"
		}
		if n == workload.MigrationSession {
			st.Hold = holds[(flags>>2)%3]
		}
		for _, other := range names {
			if other != n && next()%2 == 1 {
				st.BlockedBy = append(st.BlockedBy, other)
			}
		}
		snap.Sessions = append(snap.Sessions, st)
	}
	types := []string{"relation", "relation", "relation", "transactionid", "virtualxid"}
	for n := next() % 10; n > 0; n-- {
		l := exec.Lock{
			Session:  names[next()%len(names)],
			LockType: types[next()%len(types)],
			Mode:     Modes[next()%len(Modes)],
			Granted:  next()%2 == 1,
		}
		if l.LockType == "relation" {
			l.Relation = []string{"orders", "customers"}[next()%2]
		}
		snap.Locks = append(snap.Locks, l)
	}
	return snap, bounded
}

func FuzzEdges(f *testing.F) {
	f.Add([]byte{0, 3, 1, 0, 2, 0, 1, 3, 0, 0, 1, 0, 5, 0, 0, 7, 0, 0, 1, 0, 1, 1, 0, 0, 2, 0, 0})
	f.Add([]byte{1, 2, 0, 1, 1, 0, 3, 0, 2, 1, 0, 4, 1, 0})
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, data []byte) {
		snap, bounded := decodeSnapshot(data)
		got := Edges(snap, bounded, nil)

		// Deterministic, and the order of sessions and locks in the
		// snapshot does not matter.
		if again := Edges(snap, bounded, nil); !reflect.DeepEqual(got, again) {
			t.Fatalf("two calls differ:\n%+v\n%+v", got, again)
		}
		shuffled := exec.Snapshot{Sessions: slices.Clone(snap.Sessions), Locks: slices.Clone(snap.Locks)}
		slices.Reverse(shuffled.Sessions)
		slices.Reverse(shuffled.Locks)
		if rev := Edges(shuffled, bounded, nil); !reflect.DeepEqual(got, rev) {
			t.Fatalf("order changed the result:\n%+v\n%+v", got, rev)
		}

		victims := map[string]bool{}
		for _, e := range got {
			v := snap.Session(e.Victim.Session)
			// Only waiting app statements blocked by the migration are victims,
			// each at most once.
			if v.Name == workload.MigrationSession || v.Pending == "" || v.Pending != e.Victim.Step ||
				!slices.Contains(v.BlockedBy, workload.MigrationSession) || victims[v.Name] {
				t.Fatalf("bad victim %+v in %+v", e.Victim, snap)
			}
			victims[v.Name] = true
			if e.Kind == Unclassified {
				if e.Blocker != nil || e.Reason == "" {
					t.Fatalf("unclassified event %+v", e)
				}
				continue
			}
			// Every classified event names a migration lock that is in the
			// snapshot, on the victim's relation, and conflicts with the
			// victim's own waiting lock.
			b := e.Blocker
			if b == nil || b.Session != workload.MigrationSession || b.Relation != e.Victim.Relation ||
				!Conflicts(b.Mode, e.Victim.Mode) {
				t.Fatalf("bad blocker in %+v", e)
			}
			if !slices.Contains(snap.Locks, lock(b.Session, b.Relation, b.Mode, b.Granted)) ||
				!slices.Contains(snap.Locks, lock(e.Victim.Session, e.Victim.Relation, e.Victim.Mode, false)) {
				t.Fatalf("event names locks not in the snapshot: %+v", e)
			}
			// Queue kinds come from a waiting migration lock, held kinds from
			// a granted one; lock_timeout decides bounded or not.
			switch e.Kind {
			case QueueStall, BoundedStall:
				if b.Granted || (e.Kind == QueueStall) == bounded {
					t.Fatalf("queue event %+v with bounded=%t", e, bounded)
				}
			case HeldLock, BriefHeldLock:
				if !b.Granted {
					t.Fatalf("held event without a granted lock: %+v", e)
				}
				if e.Kind == BriefHeldLock && e.Hold != workload.HoldBrief {
					t.Fatalf("brief held lock with hold %s", e.Hold)
				}
			case AppBlocked:
				// The migration's request is queued, yet an app session's
				// granted lock already conflicts with the victim, so the
				// victim would wait anyway: never a finding.
				if b.Granted || e.Kind.Finding() || len(e.Holders) == 0 {
					t.Fatalf("app-blocked event %+v", e)
				}
				for _, h := range e.Holders {
					if h.Session == workload.MigrationSession || h.Session == e.Victim.Session || !h.Granted ||
						h.Relation != e.Victim.Relation || !Conflicts(h.Mode, e.Victim.Mode) ||
						!slices.Contains(snap.Locks, lock(h.Session, h.Relation, h.Mode, true)) {
						t.Fatalf("app-blocked holder %+v does not block victim %+v", h, e.Victim)
					}
				}
				continue
			default:
				t.Fatalf("unexpected kind %s", e.Kind)
			}
			for _, h := range e.Holders {
				if !slices.Contains(snap.Session(workload.MigrationSession).BlockedBy, h.Session) {
					t.Fatalf("holder %s does not block the migration", h.Session)
				}
			}
		}
	})
}

// FuzzAnalyze runs whole traces of random snapshots through Analyze: no
// panic, events never repeat, and a findings-free report fails only for
// reasons other than findings.
func FuzzAnalyze(f *testing.F) {
	f.Add([]byte{0, 3, 1, 0, 2, 0, 1, 3, 0, 0, 1, 0, 5, 0, 0, 7, 0, 0, 1, 0, 1, 1, 0, 0, 2, 0, 0}, uint8(3))
	f.Fuzz(func(t *testing.T, data []byte, steps uint8) {
		n := int(steps%6) + 1
		chunk := len(data)/n + 1
		tr := &exec.Trace{}
		bounded := false
		for k := 0; k < n; k++ {
			lo := min(k*chunk, len(data))
			hi := min(lo+chunk, len(data))
			snap, b := decodeSnapshot(data[lo:hi])
			bounded = b
			r := exec.StepResult{Step: snap.Sessions[0].Name + ".1", Snapshot: snap}
			if k%2 == 1 && len(snap.Sessions) > 1 {
				cycle := []string{snap.Sessions[0].Name, snap.Sessions[1].Name}
				victim := exec.Statement{Step: snap.Sessions[1].Name + ".1", Outcome: exec.Failed, Deadlock: true}
				if k%4 == 3 {
					// No poll saw it; the error's DETAIL names it.
					victim.Cycle, victim.Waits = cycle, snap.Locks
				} else {
					r.Cycle, r.CycleLocks = cycle, snap.Locks
				}
				r.Finished = []exec.Statement{victim}
			}
			tr.Steps = append(tr.Steps, r)
		}
		plan := &workload.Plan{}
		if bounded {
			plan.LockTimeout = "1s"
		}
		rep := Analyze(plan, tr)
		keys := map[string]bool{}
		for _, e := range rep.Events {
			if keys[e.Key()] {
				t.Fatalf("event repeated: %s", e.Key())
			}
			keys[e.Key()] = true
			if e.Step < 0 || e.Step >= len(tr.Steps) || tr.Steps[e.Step].Step != e.StepID {
				t.Fatalf("bad step for %+v", e)
			}
			if (e.Kind == Deadlock || e.Kind == AppDeadlock) &&
				(e.Kind == Deadlock) != slices.Contains(e.Cycle, workload.MigrationSession) {
				t.Fatalf("deadlock kind %s does not match cycle %v", e.Kind, e.Cycle)
			}
		}
		if !reflect.DeepEqual(Analyze(plan, tr), rep) {
			t.Fatal("Analyze is not deterministic")
		}
	})
}
