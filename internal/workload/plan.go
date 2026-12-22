package workload

import (
	"fmt"
	"strings"
)

// StepKind says what a step sends to PostgreSQL.
type StepKind string

const (
	KindApp    StepKind = "app"    // an app statement, sent exactly as written
	KindSingle StepKind = "single" // a brief migration statement (CREATE INDEX CONCURRENTLY, say), alone in its own implicit transaction
	KindBegin  StepKind = "begin"  // BEGIN written by the engine
	KindDDL    StepKind = "ddl"    // a migration statement inside an engine-managed transaction
	KindCommit StepKind = "commit" // COMMIT written by the engine
)

// TimeoutStep is the extra schedulable step that plays the migration's
// lock_timeout firing. It is not part of any session's list.
const TimeoutStep = MigrationSession + ".timeout"

// Step is one schedulable unit: the executor sends SQL on Session's
// connection and waits until it returns or blocks on a lock.
type Step struct {
	ID      string   // stable name used in schedules, e.g. "report.2" or "migration.1.commit"
	Session string   // session that runs it
	SQL     string   // what is sent
	Kind    StepKind //
	Unit    int      // migration only: steps that share a transaction share a unit, so an abort skips the rest of it
	// Hold is how the migration holds this step's locks: brief (a lone
	// statement in its own implicit transaction), long (BEGIN, DDL, COMMIT
	// as separate steps) or group (several statements in one transaction).
	// Empty for app steps.
	Hold string
}

// SessionPlan is one session's steps in order.
type SessionPlan struct {
	Name  string
	Steps []Step
}

// Plan is a workload compiled into steps. The migration session comes first
// (when it has statements), then the app sessions in name order.
type Plan struct {
	Workload *Workload
	Sessions []SessionPlan
	// Settings are applied to the migration session with set_config at
	// connect, except lock_timeout, which the engine plays as a step.
	Settings map[string]string
	// LockTimeout is the fixture's migration lock_timeout ("" when unset).
	LockTimeout string
}

// Compile turns a validated workload into steps.
//
// Migration step IDs:
//   - hold brief, or a CONCURRENTLY statement that cannot run in a
//     transaction: one step "migration.N"
//   - hold long: "migration.N.begin", "migration.N", "migration.N.commit"
//   - group [a..b]: "migration.group.begin", "migration.a" ... "migration.b",
//     "migration.group.commit" (hold is ignored inside a group: the group's
//     own transaction is what holds the locks; but see InstantLast)
//
// App step IDs are "session.N", with N the 1-based statement number.
func Compile(w *Workload) (*Plan, error) {
	if err := w.Validate(); err != nil {
		return nil, err
	}
	p := &Plan{Workload: w, Settings: map[string]string{}}
	for k, v := range w.Migration.Settings {
		if k == "lock_timeout" {
			p.LockTimeout = v
			continue
		}
		p.Settings[k] = v
	}

	if len(w.Migration.Statements) > 0 {
		p.Sessions = append(p.Sessions, SessionPlan{Name: MigrationSession, Steps: migrationSteps(w.Migration)})
	}
	for _, name := range w.SessionNames() {
		sp := SessionPlan{Name: name}
		for i, sql := range w.Sessions[name].Statements {
			sp.Steps = append(sp.Steps, Step{
				ID:      fmt.Sprintf("%s.%d", name, i+1),
				Session: name,
				SQL:     strings.TrimSpace(sql),
				Kind:    KindApp,
			})
		}
		p.Sessions = append(p.Sessions, sp)
	}
	return p, nil
}

func migrationSteps(m Migration) []Step {
	var steps []Step
	unit := 0
	add := func(id, sql string, kind StepKind, hold string) {
		steps = append(steps, Step{ID: id, Session: MigrationSession, SQL: sql, Kind: kind, Unit: unit, Hold: hold})
	}
	inGroup := func(n int) bool {
		return len(m.Group) > 0 && n >= m.Group[0] && n <= m.Group[len(m.Group)-1]
	}

	for i, s := range m.Statements {
		n := i + 1
		sql := strings.TrimSpace(s.SQL)
		id := fmt.Sprintf("%s.%d", MigrationSession, n)
		switch {
		case inGroup(n):
			if n == m.Group[0] {
				unit++
				add(MigrationSession+".group.begin", "BEGIN", KindBegin, HoldGroup)
			}
			add(id, sql, KindDDL, HoldGroup)
			if n == m.Group[len(m.Group)-1] {
				add(MigrationSession+".group.commit", "COMMIT", KindCommit, HoldGroup)
			}
		case holdOf(s) == HoldLong:
			unit++
			add(id+".begin", "BEGIN", KindBegin, HoldLong)
			add(id, sql, KindDDL, HoldLong)
			add(id+".commit", "COMMIT", KindCommit, HoldLong)
		default:
			unit++
			add(id, sql, KindSingle, HoldBrief)
		}
	}
	return steps
}

// holdOf returns the statement's hold, falling back to the guess.
func holdOf(s MigrationStmt) string {
	if s.Hold != "" {
		return s.Hold
	}
	return GuessHold(s.SQL)
}

// InstantLast returns the step ID of the group's last statement when a lock
// that statement takes is held only for an instant: the statement is brief,
// and nothing but COMMIT follows it. Its own locks then last no longer than
// if it ran outside the group, while the locks of the statements before it
// are still held across it. "" when there is no such statement.
//
// COMMIT must have no work of its own to do, or the last statement's lock is
// held while it does it: a deferred constraint is checked there, for every
// row an earlier statement wrote. So every statement before the last must be
// plain DDL, which writes no rows of a table that has one.
func (p *Plan) InstantLast() string {
	if p.Workload == nil || len(p.Workload.Migration.Group) == 0 {
		return ""
	}
	m := p.Workload.Migration
	last := m.Group[len(m.Group)-1]
	if m.Statements[last-1].Hold != HoldBrief {
		return "" // long, or never measured nor stated
	}
	for _, n := range m.Group[:len(m.Group)-1] {
		switch keyword(m.Statements[n-1].SQL) {
		case "ALTER", "CREATE", "DROP", "COMMENT", "GRANT", "REVOKE":
		default:
			return ""
		}
	}
	return fmt.Sprintf("%s.%d", MigrationSession, last)
}

// StepsByID indexes every step of the plan by its ID.
func (p *Plan) StepsByID() map[string]Step {
	m := map[string]Step{}
	for _, s := range p.Sessions {
		for _, st := range s.Steps {
			m[st.ID] = st
		}
	}
	return m
}
