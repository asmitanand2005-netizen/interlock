package exec

import (
	"fmt"
	"sort"
	"strings"
)

// Outcome is how a statement stands once the executor has settled.
type Outcome string

const (
	Done    Outcome = "done"    // returned without error
	Failed  Outcome = "failed"  // returned an error (Code says which)
	Blocked Outcome = "blocked" // still waiting for a lock
)

// Statement is a statement that returned during a step.
type Statement struct {
	Step     string   `json:"step"`
	Outcome  Outcome  `json:"outcome"`
	Code     string   `json:"code,omitempty"`     // SQLSTATE when Failed, e.g. 55P03, 57014, 40P01
	Message  string   `json:"message,omitempty"`  // PostgreSQL's error message when Failed
	Timeout  bool     `json:"timeout,omitempty"`  // a lock_timeout abort: real (55P03) or played by migration.timeout (57014 after our cancel)
	Deadlock bool     `json:"deadlock,omitempty"` // SQLSTATE 40P01
	Skipped  []string `json:"skipped,omitempty"`  // migration steps dropped because their transaction was rolled back
	Retry    bool     `json:"retry,omitempty"`    // the migration's transaction was queued again (retry)
	// NotRun lists the later migration steps that will never be sent: the
	// migration stops at its first failure that is not retried.
	NotRun []string `json:"not_run,omitempty"`
	// Cycle and Waits come from a deadlock error's DETAIL, which names every
	// process in the cycle PostgreSQL broke: the sessions, sorted, and each
	// one's waiting lock (only relation locks carry a relation name). They
	// are known even when no poll saw the cycle.
	Cycle []string `json:"cycle,omitempty"`
	Waits []Lock   `json:"waits,omitempty"`
}

// SessionState is one session after the executor settled.
type SessionState struct {
	Name      string   `json:"name"`
	Pending   string   `json:"pending,omitempty"`    // step still waiting for a lock, or "" if none
	BlockedBy []string `json:"blocked_by,omitempty"` // sessions in pg_blocking_pids for Pending
	Tx        string   `json:"tx,omitempty"`         // idle, in-transaction or failed-transaction (only when Pending is "")
	Last      string   `json:"last,omitempty"`       // last statement of this session that returned
	// Hold is the migration's hold for Pending, or for its open transaction
	// when idle in one: brief, long or group. Empty for app sessions.
	Hold string `json:"hold,omitempty"`
}

// Lock is a pg_locks row with session names instead of pids.
type Lock struct {
	Session  string `json:"session"`
	LockType string `json:"locktype"`
	Relation string `json:"relation,omitempty"`
	Mode     string `json:"mode"`
	Granted  bool   `json:"granted"`
}

// Snapshot is the lock state of the run once every session has settled.
type Snapshot struct {
	Sessions []SessionState `json:"sessions"`
	Locks    []Lock         `json:"locks"`
}

// StepResult is everything observed for one schedule step.
type StepResult struct {
	Step     string      `json:"step"`
	Outcome  Outcome     `json:"outcome"`            // of the statement this step sent (for migration.timeout: of the cancelled statement)
	Finished []Statement `json:"finished,omitempty"` // every statement that returned during this step, sorted by step ID
	// Cycle lists the sessions of a wait-for cycle seen while settling, sorted.
	// PostgreSQL then broke it (deadlock error or queue rearrangement) before
	// the step ended.
	Cycle []string `json:"cycle,omitempty"`
	// Cycles lists every cycle seen while settling (Cycle is the first).
	// Two can form at once, through one session waiting on two others.
	Cycles [][]string `json:"cycles,omitempty"`
	// CycleLocks are the cycles' sessions' locks when each cycle was first
	// seen: who waited for what, before PostgreSQL broke it.
	CycleLocks []Lock `json:"cycle_locks,omitempty"`
	// CycleFrom says where the cycles came from: "poll" when the lock poll
	// saw them, "error" when it missed them and they are the ones the
	// deadlock errors name (then CycleLocks is empty), "" when there is none.
	CycleFrom string   `json:"cycle_from,omitempty"`
	Snapshot  Snapshot `json:"snapshot"`
}

// String renders the result as stable text: names, outcomes, SQLSTATE codes
// and locks, with no pids, timestamps or message text. Two runs of a schedule
// without deadlocks are deterministic exactly when their rendered steps are
// equal. A step that resolves a deadlock is the exception: which session
// PostgreSQL aborts depends on timing, so the victim, and with it the
// sessions' states and locks afterwards, can differ between runs. Compare
// such steps by Cycle, never by String.
func (r StepResult) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "step %s: %s\n", r.Step, r.Outcome)
	for _, f := range r.Finished {
		fmt.Fprintf(&b, "  returned %s: %s", f.Step, f.Outcome)
		switch {
		case f.Timeout:
			// A real 55P03 and a played 57014 are the same event, so they
			// render the same way.
			fmt.Fprintf(&b, " timeout")
		case f.Code != "":
			fmt.Fprintf(&b, " %s", f.Code)
		}
		if len(f.Skipped) > 0 {
			fmt.Fprintf(&b, " skipped %v", f.Skipped)
		}
		if f.Retry {
			fmt.Fprintf(&b, " retry")
		}
		if len(f.NotRun) > 0 {
			fmt.Fprintf(&b, " not run %v", f.NotRun)
		}
		b.WriteString("\n")
	}
	if len(r.Cycle) > 0 {
		fmt.Fprintf(&b, "  cycle %v\n", r.Cycle)
	}
	for _, s := range r.Snapshot.Sessions {
		if s.Pending != "" {
			fmt.Fprintf(&b, "  %s waits %s, blocked by %v\n", s.Name, s.Pending, s.BlockedBy)
		} else {
			fmt.Fprintf(&b, "  %s %s\n", s.Name, s.Tx)
		}
	}
	for _, l := range r.Snapshot.Locks {
		state := "granted"
		if !l.Granted {
			state = "waiting"
		}
		fmt.Fprintf(&b, "  lock %s %s %s %s %s\n", l.Session, state, l.Mode, l.LockType, l.Relation)
	}
	return b.String()
}

// Finish returns the statement that returned for step id, if it did.
func (r StepResult) Finish(id string) (Statement, bool) {
	for _, f := range r.Finished {
		if f.Step == id {
			return f, true
		}
	}
	return Statement{}, false
}

// Session returns the named session's state in the snapshot.
func (s Snapshot) Session(name string) SessionState {
	for _, st := range s.Sessions {
		if st.Name == name {
			return st
		}
	}
	return SessionState{}
}

// HasLock reports whether the snapshot holds a matching relation lock.
func (s Snapshot) HasLock(session, relation, mode string, granted bool) bool {
	for _, l := range s.Locks {
		if l.Session == session && l.LockType == "relation" && l.Relation == relation && l.Mode == mode && l.Granted == granted {
			return true
		}
	}
	return false
}

func sortLocks(locks []Lock) {
	sort.Slice(locks, func(i, j int) bool {
		a, b := locks[i], locks[j]
		if a.Session != b.Session {
			return a.Session < b.Session
		}
		if a.LockType != b.LockType {
			return a.LockType < b.LockType
		}
		if a.Relation != b.Relation {
			return a.Relation < b.Relation
		}
		if a.Mode != b.Mode {
			return a.Mode < b.Mode
		}
		return !a.Granted && b.Granted
	})
}
