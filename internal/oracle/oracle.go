package oracle

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/asmitanand2005-netizen/interlock/internal/exec"
	"github.com/asmitanand2005-netizen/interlock/internal/workload"
)

// Kind is what the oracle calls one observation.
type Kind string

const (
	// QueueStall: the migration waits for a lock on a relation and an app
	// statement on that relation is queued behind it, with no lock_timeout to
	// end the wait. The classic pile-up. A finding.
	QueueStall Kind = "queue-stall"
	// BoundedStall: the same pile-up, but the migration has lock_timeout set,
	// so it gives up after a bounded wait. Recorded, not a finding.
	BoundedStall Kind = "bounded-stall"
	// HeldLock: the migration holds a conflicting lock on the app's relation
	// for longer than one statement: a hold: long or group transaction, or a
	// brief statement stuck waiting for another lock with no lock_timeout.
	// (A lock taken by a group's instant last statement is not held across
	// the group: see BriefHeldLock.) A finding.
	HeldLock Kind = "held-lock"
	// BriefHeldLock: a hold: brief statement's own lock blocks the app (alone
	// in its transaction, or last in its group with only COMMIT to come), and
	// the statement either waits for nothing or waits under lock_timeout, so
	// the lock cannot last. Counted and reported, not a finding.
	BriefHeldLock Kind = "brief-held-lock"
	// Deadlock: PostgreSQL aborted a statement with 40P01 and the migration
	// was part of the cycle. A finding.
	Deadlock Kind = "deadlock"
	// AppDeadlock: a deadlock among app sessions only. The migration did not
	// cause it, so it is recorded but not a finding.
	AppDeadlock Kind = "app-deadlock"
	// AppBlocked: the migration's request is queued ahead of the app
	// statement, but another app session's granted lock conflicts with the
	// statement too, so it would wait even without the migration. Recorded,
	// not a finding: the app's own transaction is what blocks it.
	AppBlocked Kind = "app-blocked"
	// Unclassified: an app statement waits for the migration but not on a
	// relation lock the oracle can match (a row lock, say). Recorded, never a
	// finding: v1 covers relation locks only.
	Unclassified Kind = "unclassified"
)

// Finding reports whether this kind counts against a migration.
func (k Kind) Finding() bool {
	return k == QueueStall || k == HeldLock || k == Deadlock
}

// Party is one session's part in an event: the step that took or asked for
// a lock, and which lock.
type Party struct {
	Session  string `json:"session"`
	Step     string `json:"step"`
	Relation string `json:"relation,omitempty"`
	Mode     string `json:"mode"`
	Granted  bool   `json:"granted"`
}

// Event is one classified observation. Its kind, statement roles, relations
// and modes are its signature (see Key).
type Event struct {
	Kind Kind `json:"kind"`
	// Victim is the waiting app statement, and Blocker the migration step
	// whose lock it waits for (granted, or queued ahead of it).
	Victim  *Party `json:"victim,omitempty"`
	Blocker *Party `json:"blocker,omitempty"`
	// Hold is the migration's hold for Blocker: brief, long or group.
	Hold string `json:"hold,omitempty"`
	// MigrationWaiting says the migration was itself waiting for a lock
	// while it held Blocker's lock (for a brief hold, what keeps it held).
	MigrationWaiting bool `json:"migration_waiting,omitempty"`
	// Holders are what the migration itself waits behind, when it waits:
	// sessions in its pg_blocking_pids with a conflicting lock on the
	// relation it is waiting for.
	Holders []Party `json:"holders,omitempty"`
	// Cycle lists a deadlock's sessions, sorted; Waits are their locks when
	// the cycle was first seen. Victims are the statements PostgreSQL
	// aborted to break it; which ones depends on timing, so they are not
	// part of the signature.
	Cycle   []string `json:"cycle,omitempty"`
	Waits   []Party  `json:"waits,omitempty"`
	Victims []string `json:"victims,omitempty"`
	// Reason says why an event is Unclassified, as a clause that follows the
	// victim's session name: "waits on a transactionid lock, ...".
	Reason string `json:"reason,omitempty"`
	// Step is the index in the schedule of the step after which the event was
	// first seen, and StepID that step's ID.
	Step   int    `json:"step"`
	StepID string `json:"step_id"`
}

// Key is the event's signature as text: kind, statement roles, relations and
// modes. Two observations with the same key are the same event. Where in the
// schedule it was seen is not part of it. A deadlock is known by its sessions
// alone: PostgreSQL's choice of victim depends on timing.
func (e Event) Key() string {
	var b strings.Builder
	b.WriteString(string(e.Kind))
	party := func(tag string, p Party) {
		fmt.Fprintf(&b, " %s=%s/%s/%s/%s/%t", tag, p.Session, p.Step, p.Relation, p.Mode, p.Granted)
	}
	if e.Victim != nil {
		party("victim", *e.Victim)
	}
	if e.Blocker != nil {
		party("blocker", *e.Blocker)
	}
	if e.Hold != "" {
		fmt.Fprintf(&b, " hold=%s", e.Hold)
	}
	for _, h := range e.Holders {
		party("holder", h)
	}
	if len(e.Cycle) > 0 {
		fmt.Fprintf(&b, " cycle=%s", strings.Join(e.Cycle, ","))
	}
	if e.Reason != "" {
		fmt.Fprintf(&b, " reason=%q", e.Reason)
	}
	return b.String()
}

// Mechanism names how a finding came about, with the names the corpus uses
// (workload.Mechanisms), or "" for an event that is not a finding. A queue
// stall is told apart by the strongest lock the migration waits behind: one
// a write takes, or one a read takes (SELECT ... FOR UPDATE included). A
// held lock is told apart by what keeps it held: a wait for another table
// (held-while-waiting), the rest of its group, or its own statement.
func (e Event) Mechanism() string {
	switch e.Kind {
	case QueueStall:
		for _, h := range e.Holders {
			if h.Granted && strength(h.Mode) >= strength(RowExclusive) {
				return "queue-behind-write"
			}
		}
		return "queue-behind-read"
	case HeldLock:
		if e.MigrationWaiting && e.Blocker != nil && slices.ContainsFunc(e.Holders, func(h Party) bool {
			return h.Relation != e.Blocker.Relation
		}) {
			return "held-while-waiting"
		}
		if e.Hold == workload.HoldGroup {
			return "held-across-group"
		}
		return "held-lock"
	case Deadlock:
		return "deadlock"
	}
	return ""
}

// AcquiredBy names the step that took a granted relation lock; it returns
// "" when it does not know.
type AcquiredBy func(session, relation, mode string) string

// Edges classifies every app statement in snap that waits for the
// migration. App statements that wait only for other app sessions are not
// the migration's doing and are left out. bounded says whether the migration
// runs with lock_timeout. acquired may be nil; a holder's step then falls
// back to its session's last returned statement.
//
// The relation is what makes this work: the victim's waiting lock names a
// relation, and only the migration's locks on that same relation count. A
// migration that holds a lock on one table while it waits on another is a
// held lock on the first, never a queue stall on it.
func Edges(snap exec.Snapshot, bounded bool, acquired AcquiredBy) []Event {
	return edges(snap, bounded, acquired, "")
}

// edges is Edges told which step, if any, is a group's instant last
// statement (workload.Plan.InstantLast). Between that statement and COMMIT
// the engine can pause, which a deploy does not, so a lock only that
// statement took is judged as a brief statement's own.
func edges(snap exec.Snapshot, bounded bool, acquired AcquiredBy, instantLast string) []Event {
	states := map[string]exec.SessionState{}
	for _, s := range snap.Sessions {
		states[s.Name] = s
	}
	mig := states[workload.MigrationSession]
	locksOf := func(session string) []exec.Lock {
		var out []exec.Lock
		for _, l := range snap.Locks {
			if l.Session == session {
				out = append(out, l)
			}
		}
		sortLocks(out)
		return out
	}
	stepOf := func(session, relation, mode string, granted bool) string {
		st := states[session]
		if !granted {
			return st.Pending
		}
		if acquired != nil {
			if id := acquired(session, relation, mode); id != "" {
				return id
			}
		}
		if st.Last != "" {
			return st.Last
		}
		return st.Pending
	}

	var out []Event
	for _, v := range snap.Sessions {
		if v.Name == workload.MigrationSession || v.Pending == "" ||
			!slices.Contains(v.BlockedBy, workload.MigrationSession) {
			continue
		}
		e := Event{Victim: &Party{Session: v.Name, Step: v.Pending}}
		var wait *exec.Lock
		var other string
		for _, l := range locksOf(v.Name) {
			if l.Granted {
				continue
			}
			if l.LockType == "relation" {
				wait = &l
				break
			}
			if other == "" {
				other = l.LockType
			}
		}
		if wait == nil {
			e.Kind = Unclassified
			if other != "" {
				e.Reason = "waits on a " + other + " lock, not a relation lock"
			} else {
				e.Reason = "has no waiting lock in the snapshot"
			}
			out = append(out, e)
			continue
		}
		e.Victim.Relation, e.Victim.Mode = wait.Relation, wait.Mode

		// The migration's strongest conflicting lock on the relation, queued
		// and granted. One taken by the group's instant last statement counts
		// only when no earlier statement holds one that conflicts too.
		var queued, held, instant *exec.Lock
		for _, l := range locksOf(workload.MigrationSession) {
			if l.LockType != "relation" || l.Relation != wait.Relation || !Conflicts(l.Mode, wait.Mode) {
				continue
			}
			if !l.Granted && (queued == nil || strength(l.Mode) > strength(queued.Mode)) {
				queued = &l
			}
			if l.Granted && instantLast != "" && stepOf(mig.Name, l.Relation, l.Mode, true) == instantLast {
				if instant == nil || strength(l.Mode) > strength(instant.Mode) {
					instant = &l
				}
				continue
			}
			if l.Granted && (held == nil || strength(l.Mode) > strength(held.Mode)) {
				held = &l
			}
		}
		own := held == nil && instant != nil
		if own {
			held = instant
		}
		hold := mig.Hold
		// A granted lock blocks the victim whatever else is queued, so a
		// held lock is checked first: a group that holds SHARE from its
		// CREATE INDEX while its next statement queues for ACCESS EXCLUSIVE
		// blocks a writer by the lock it holds.
		switch {
		case held != nil:
			e.Blocker = &Party{Session: mig.Name, Relation: held.Relation, Mode: held.Mode, Granted: true,
				Step: stepOf(mig.Name, held.Relation, held.Mode, true)}
			e.MigrationWaiting = mig.Pending != ""
			switch {
			case own && (mig.Pending == "" || mig.Pending == instantLast && bounded):
				e.Kind = BriefHeldLock
				hold = workload.HoldBrief
			case mig.Hold == workload.HoldLong || mig.Hold == workload.HoldGroup:
				e.Kind = HeldLock
			case mig.Pending != "" && !bounded:
				e.Kind = HeldLock
			default:
				e.Kind = BriefHeldLock
			}
		case queued != nil && mig.Pending != "":
			e.Blocker = &Party{Session: mig.Name, Step: mig.Pending, Relation: queued.Relation, Mode: queued.Mode}
			// Queued behind the migration only if nothing else blocks it:
			// another app session's granted conflicting lock would make it
			// wait anyway.
			if apps := appHolders(snap, v.Name, *wait, stepOf); len(apps) > 0 {
				e.Kind = AppBlocked
				e.Hold = mig.Hold
				e.Holders = apps
				out = append(out, e)
				continue
			}
			e.Kind = QueueStall
			if bounded {
				e.Kind = BoundedStall
			}
		default:
			e.Kind = Unclassified
			e.Reason = "is blocked by the migration, which has no conflicting lock on " + wait.Relation
			out = append(out, e)
			continue
		}
		e.Hold = hold
		e.Holders = migrationHolders(snap, mig, locksOf, stepOf)
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key() < out[j].Key() })
	return out
}

// appHolders lists the granted locks of app sessions other than victim
// that conflict with the victim's waiting lock on the same relation.
func appHolders(snap exec.Snapshot, victim string, wait exec.Lock,
	stepOf func(session, relation, mode string, granted bool) string) []Party {
	var out []Party
	for _, l := range snap.Locks {
		if !l.Granted || l.LockType != "relation" || l.Relation != wait.Relation ||
			l.Session == victim || l.Session == workload.MigrationSession || !Conflicts(l.Mode, wait.Mode) {
			continue
		}
		out = append(out, Party{Session: l.Session, Relation: l.Relation, Mode: l.Mode, Granted: true,
			Step: stepOf(l.Session, l.Relation, l.Mode, true)})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Session != out[j].Session {
			return out[i].Session < out[j].Session
		}
		return out[i].Mode < out[j].Mode
	})
	return out
}

// migrationHolders lists what the migration waits behind: for its waiting
// relation lock, each session in its pg_blocking_pids with a conflicting
// lock on that relation, granted or queued ahead.
func migrationHolders(snap exec.Snapshot, mig exec.SessionState, locksOf func(string) []exec.Lock,
	stepOf func(session, relation, mode string, granted bool) string) []Party {
	if mig.Pending == "" {
		return nil
	}
	var want *exec.Lock
	for _, l := range locksOf(mig.Name) {
		if !l.Granted && l.LockType == "relation" {
			want = &l
			break
		}
	}
	if want == nil {
		return nil
	}
	var out []Party
	for _, name := range mig.BlockedBy {
		if name == mig.Name {
			continue
		}
		for _, l := range locksOf(name) {
			if l.LockType == "relation" && l.Relation == want.Relation && Conflicts(l.Mode, want.Mode) {
				out = append(out, Party{Session: name, Relation: l.Relation, Mode: l.Mode, Granted: l.Granted,
					Step: stepOf(name, l.Relation, l.Mode, l.Granted)})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Session != b.Session {
			return a.Session < b.Session
		}
		return a.Mode < b.Mode
	})
	return out
}

// strength ranks a mode, weakest first.
func strength(mode string) int { return slices.Index(Modes, mode) }

func sortLocks(locks []exec.Lock) {
	sort.Slice(locks, func(i, j int) bool {
		a, b := locks[i], locks[j]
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

// Report is the oracle's reading of one schedule's trace.
type Report struct {
	// Events lists each distinct event once, where it was first seen, in
	// schedule order.
	Events []Event `json:"events,omitempty"`
	// Timeouts are the migration statements aborted by lock_timeout (real or
	// played); Retry marks the ones that were queued again.
	Timeouts []exec.Statement `json:"timeouts,omitempty"`
	// Incomplete lists migration steps whose transaction failed for good,
	// and NotRun the later migration steps the engine then never sent.
	Incomplete []string `json:"incomplete,omitempty"`
	NotRun     []string `json:"not_run,omitempty"`
	// Waiting lists sessions still waiting when the trace ends.
	Waiting []string            `json:"waiting,omitempty"`
	Asserts []exec.AssertResult `json:"asserts,omitempty"`
	// Error is the trace's engine error, if the run stopped on one.
	Error string `json:"error,omitempty"`
	// Stuck: the schedule ended with nothing enabled and the workload not
	// finished, so some statement can never return.
	Stuck bool `json:"stuck,omitempty"`
}

// Analyze reads a trace step by step: it classifies the waits in each
// snapshot, records deadlocks and timeouts, and keeps track of which step
// took each granted relation lock so holders are named by the statement
// that locked, not just the session's latest one.
func Analyze(plan *workload.Plan, tr *exec.Trace) Report {
	rep := Report{Incomplete: tr.MigrationIncomplete, NotRun: tr.MigrationNotRun, Asserts: tr.Asserts, Error: tr.Error, Stuck: tr.Stuck}
	bounded := plan.LockTimeout != ""
	type lockKey struct{ session, relation, mode string }
	taken := map[lockKey]string{}
	acquired := func(session, relation, mode string) string { return taken[lockKey{session, relation, mode}] }
	seen := map[string]bool{}
	add := func(e Event, i int, id string) {
		k := e.Key()
		if seen[k] {
			return
		}
		seen[k] = true
		e.Step, e.StepID = i, id
		rep.Events = append(rep.Events, e)
	}

	var prev exec.Snapshot
	for i, r := range tr.Steps {
		// Who took each newly granted relation lock: the session's statement
		// sent or returned in this step, else the one it is still waiting
		// on (a statement can take one lock and wait for the next).
		now := map[lockKey]bool{}
		for _, l := range r.Snapshot.Locks {
			if l.LockType != "relation" || !l.Granted {
				continue
			}
			k := lockKey{l.Session, l.Relation, l.Mode}
			now[k] = true
			if _, ok := taken[k]; !ok {
				taken[k] = stepIn(r, l.Session)
			}
		}
		for k := range taken {
			if !now[k] {
				delete(taken, k)
			}
		}

		for _, f := range r.Finished {
			if f.Timeout {
				rep.Timeouts = append(rep.Timeouts, f)
			}
		}
		for _, e := range deadlocks(r, prev) {
			add(e, i, r.Step)
		}
		for _, e := range edges(r.Snapshot, bounded, acquired, plan.InstantLast()) {
			add(e, i, r.Step)
		}
		prev = r.Snapshot
	}
	for _, s := range prev.Sessions {
		if s.Pending != "" {
			rep.Waiting = append(rep.Waiting, s.Name)
		}
	}
	return rep
}

// stepIn names the statement of session that ran during step r: the step
// itself, one that returned in it, or the one still waiting.
func stepIn(r exec.StepResult, session string) string {
	if sessionOf(r.Step) == session && r.Step != workload.TimeoutStep {
		return r.Step
	}
	for _, f := range r.Finished {
		if sessionOf(f.Step) == session {
			return f.Step
		}
	}
	st := r.Snapshot.Session(session)
	if st.Pending != "" {
		return st.Pending
	}
	return st.Last
}

// sessionOf is the session part of a step ID: "report" for "report.2".
func sessionOf(step string) string {
	name, _, _ := strings.Cut(step, ".")
	return name
}

// deadlocks turns a step in which PostgreSQL raised 40P01 into one event
// per cycle. Several cycles can break in one step (two sessions each
// deadlocked with a third), and PostgreSQL may abort one statement per
// cycle, so every cycle and every victim is kept.
//
// The cycles come from two places. Each victim's error lists every process
// in its cycle, so the cycle is known even when no poll saw it. The polls
// add the cycles they saw: one that ended because another cycle's victim was
// aborted, or whose victim's error could not be read (messages not in
// English, say). Who waited for what comes from the polled locks when they
// show every wait, else from the error.
func deadlocks(r exec.StepResult, prev exec.Snapshot) []Event {
	var victims []exec.Statement
	for _, f := range r.Finished {
		if f.Deadlock {
			victims = append(victims, f)
		}
	}
	if len(victims) == 0 {
		return nil
	}
	type found struct {
		cycle   []string
		waits   []exec.Lock
		victims []string
	}
	var all []*found
	byCycle := func(c []string) *found {
		for _, d := range all {
			if slices.Equal(d.cycle, c) {
				return d
			}
		}
		return nil
	}
	polled := r.Cycles
	if len(polled) == 0 && len(r.Cycle) > 0 {
		polled = [][]string{r.Cycle}
	}
	for _, c := range polled {
		d := &found{cycle: c}
		for _, l := range r.CycleLocks {
			if slices.Contains(c, l.Session) {
				d.waits = append(d.waits, l)
			}
		}
		all = append(all, d)
	}
	for _, v := range victims {
		c := v.Cycle
		if len(c) == 0 {
			// No DETAIL: the polled cycle the victim's session is in.
			for _, d := range polled {
				if slices.Contains(d, sessionOf(v.Step)) {
					c = d
					break
				}
			}
		}
		d := byCycle(c)
		if d == nil || len(c) == 0 {
			d = &found{cycle: c}
			all = append(all, d)
		}
		if len(v.Waits) > 0 && !allWait(d.cycle, d.waits) {
			// Not polled, or polled too late: the locks are read just after
			// the cycle is seen, and PostgreSQL may break it in between.
			d.waits = v.Waits
		}
		d.victims = append(d.victims, v.Step)
	}

	var out []Event
	for _, d := range all {
		if len(d.victims) == 0 && !slices.ContainsFunc(victims, func(v exec.Statement) bool {
			return slices.Contains(d.cycle, sessionOf(v.Step))
		}) {
			// No victim in this cycle: PostgreSQL ended it without an
			// error, by reordering a wait queue (a soft cycle).
			continue
		}
		e := Event{Kind: AppDeadlock, Cycle: slices.Clone(d.cycle), Victims: d.victims}
		sort.Strings(e.Victims)
		migVictim := slices.ContainsFunc(d.victims, func(s string) bool { return sessionOf(s) == workload.MigrationSession })
		if slices.Contains(e.Cycle, workload.MigrationSession) || (len(e.Cycle) == 0 && migVictim) {
			e.Kind = Deadlock
		}
		for _, l := range d.waits {
			if l.Granted || l.LockType != "relation" || l.Relation == "" {
				continue
			}
			step := prev.Session(l.Session).Pending
			if sessionOf(r.Step) == l.Session {
				step = r.Step
			}
			e.Waits = append(e.Waits, Party{Session: l.Session, Step: step, Relation: l.Relation, Mode: l.Mode})
		}
		sort.Slice(e.Waits, func(i, j int) bool { return e.Waits[i].Session < e.Waits[j].Session })
		out = append(out, e)
	}
	return out
}

// allWait reports whether the locks hold a wait for every session in a cycle.
func allWait(cycle []string, locks []exec.Lock) bool {
	for _, s := range cycle {
		if !slices.ContainsFunc(locks, func(l exec.Lock) bool { return l.Session == s && !l.Granted }) {
			return false
		}
	}
	return len(cycle) > 0
}

// Findings returns the events that count against the migration.
func (r Report) Findings() []Event {
	var out []Event
	for _, e := range r.Events {
		if e.Kind.Finding() {
			out = append(out, e)
		}
	}
	return out
}

// Count returns how many distinct events of kind k the report holds.
func (r Report) Count(k Kind) int {
	n := 0
	for _, e := range r.Events {
		if e.Kind == k {
			n++
		}
	}
	return n
}

// Failures applies the pass policy for a schedule and lists every reason it
// does not pass; none means it passes. A schedule passes when it has no
// finding, no session is left waiting, the migration completed (retries
// included), every assert returned true and the engine reported no error.
// Brief held locks, bounded stalls and timeouts are counted elsewhere and
// never fail a schedule on their own.
func (r Report) Failures() []string {
	var out []string
	if r.Error != "" {
		out = append(out, "engine error: "+r.Error)
	}
	for _, e := range r.Findings() {
		out = append(out, fmt.Sprintf("%s after step %s", e.Kind, e.StepID))
	}
	if len(r.Waiting) > 0 {
		out = append(out, "sessions still waiting: "+strings.Join(r.Waiting, ", "))
	} else if r.Stuck {
		out = append(out, "the schedule ended with statements that can never return")
	}
	if len(r.Incomplete) > 0 {
		msg := "migration did not complete: " + strings.Join(r.Incomplete, ", ") + " failed"
		if len(r.NotRun) > 0 {
			msg += "; not run: " + strings.Join(r.NotRun, ", ")
		}
		out = append(out, msg)
	}
	for _, a := range r.Asserts {
		if !a.Passed {
			msg := "assert failed: " + a.SQL
			if a.Error != "" {
				msg += " (" + a.Error + ")"
			}
			out = append(out, msg)
		}
	}
	return out
}

// Pass reports whether the schedule passes the policy in Failures.
func (r Report) Pass() bool { return len(r.Failures()) == 0 }
