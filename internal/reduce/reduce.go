// Package reduce shrinks a workload that shows a finding to the statements
// the finding needs, by delta debugging (ddmin) over its statements.
//
// Every statement is a unit with a stable name: its session and its
// position in the original workload. A BEGIN's unit carries the COMMIT or
// ROLLBACK that closes it, so a transaction's boundaries go together;
// apart, ddmin could remove neither, since each alone leaves an invalid
// workload. A candidate keeps
// some units; its steps are renumbered, and the failing schedule is
// projected onto them: the same order, with the removed steps skipped. A
// candidate keeps the finding when the projected schedule shows an event
// with the original's signature (see Matches). One that is not a valid
// workload, or whose projected schedule names a step that cannot run, is
// unresolved: ddmin treats it as not keeping the finding, never as an
// error.
package reduce

import (
	"fmt"
	"slices"
	"strings"

	"github.com/asmitanand2005-netizen/interlock/internal/oracle"
	"github.com/asmitanand2005-netizen/interlock/internal/workload"
)

// Unit is one removable statement: the migration's or an app session's,
// by 1-based position in the original workload. A BEGIN's unit also
// removes the statement that closes its transaction.
type Unit struct {
	Session string
	N       int
}

func (u Unit) String() string { return fmt.Sprintf("%s.%d", u.Session, u.N) }

// Units lists the units of w: the migration's statements first, then each
// app session's in name order, without the statements that close a
// transaction (they go with their BEGIN).
func Units(w *workload.Workload) []Unit {
	var out []Unit
	for i := range w.Migration.Statements {
		out = append(out, Unit{workload.MigrationSession, i + 1})
	}
	for _, name := range w.SessionNames() {
		stmts := w.Sessions[name].Statements
		closers := map[int]bool{}
		for _, c := range workload.Transactions(stmts) {
			closers[c] = true
		}
		for i := range stmts {
			if !closers[i] {
				out = append(out, Unit{name, i + 1})
			}
		}
	}
	return out
}

// Candidate is the original workload with only some statements kept, and
// how its step IDs map to the original's.
type Candidate struct {
	Workload *workload.Workload
	ToNew    map[string]string // original step ID to the candidate's, for kept steps
	ToOld    map[string]string // the reverse
}

// Build makes the candidate of w that keeps the units in keep. Sessions left
// with no statement are dropped. It does not check that the result is a
// valid workload: workload.Compile does.
func Build(w *workload.Workload, keep []Unit) *Candidate {
	kept := map[Unit]bool{}
	for _, u := range keep {
		kept[u] = true
	}
	c := &Candidate{ToNew: map[string]string{}, ToOld: map[string]string{}}
	nw := *w
	nw.Sessions = map[string]workload.Session{}
	link := func(old, new string) { c.ToNew[old], c.ToOld[new] = new, old }

	m := w.Migration
	nm := m
	nm.Statements, nm.Group = nil, nil
	inGroup := func(n int) bool { return len(m.Group) > 0 && n >= m.Group[0] && n <= m.Group[len(m.Group)-1] }
	for i, s := range m.Statements {
		n := i + 1
		if !kept[Unit{workload.MigrationSession, n}] {
			continue
		}
		nm.Statements = append(nm.Statements, s)
		k := len(nm.Statements)
		old, new := fmt.Sprintf("%s.%d", workload.MigrationSession, n), fmt.Sprintf("%s.%d", workload.MigrationSession, k)
		link(old, new)
		link(old+".begin", new+".begin")
		link(old+".commit", new+".commit")
		link(old+".cleanup", new+".cleanup") // queued before a retry (workload.CleanupStep)
		if inGroup(n) {
			nm.Group = append(nm.Group, k)
		}
	}
	if len(nm.Group) > 0 {
		link(workload.MigrationSession+".group.begin", workload.MigrationSession+".group.begin")
		link(workload.MigrationSession+".group.commit", workload.MigrationSession+".group.commit")
	}
	if len(nm.Statements) > 0 {
		link(workload.TimeoutStep, workload.TimeoutStep)
	}
	nw.Migration = nm

	for _, name := range w.SessionNames() {
		var stmts []string
		all := w.Sessions[name].Statements
		for b, c := range workload.Transactions(all) {
			if kept[Unit{name, b + 1}] {
				kept[Unit{name, c + 1}] = true
			}
		}
		for i, sql := range all {
			if kept[Unit{name, i + 1}] {
				stmts = append(stmts, sql)
				link(fmt.Sprintf("%s.%d", name, i+1), fmt.Sprintf("%s.%d", name, len(stmts)))
			}
		}
		if len(stmts) > 0 {
			nw.Sessions[name] = workload.Session{Statements: stmts}
		}
	}
	c.Workload = &nw
	return c
}

// Project keeps the steps of schedule the candidate still has, renamed, in
// the same order.
func (c *Candidate) Project(schedule []string) []string {
	var out []string
	for _, id := range schedule {
		if n, ok := c.ToNew[id]; ok {
			out = append(out, n)
		}
	}
	return out
}

// Matches reports whether got, an event of a candidate, is the original
// finding orig: the same kind and, for a deadlock, the same cycle; for the
// others the same primary edge (victim and blocker: step, relation, mode)
// and, when orig had holders, at least one of them. Not the whole holder
// set, or ddmin could never drop a redundant second holder. toOld maps the
// candidate's step IDs back to the original's.
func Matches(orig, got oracle.Event, toOld map[string]string) bool {
	if orig.Kind != got.Kind {
		return false
	}
	if orig.Kind == oracle.Deadlock {
		return slices.Equal(orig.Cycle, got.Cycle)
	}
	same := func(a *oracle.Party, b *oracle.Party) bool {
		if a == nil || b == nil {
			return a == b
		}
		return a.Session == b.Session && a.Step == toOld[b.Step] && a.Relation == b.Relation && a.Mode == b.Mode && a.Granted == b.Granted
	}
	if !same(orig.Victim, got.Victim) || !same(orig.Blocker, got.Blocker) {
		return false
	}
	if len(orig.Holders) == 0 {
		return true
	}
	for i := range orig.Holders {
		for j := range got.Holders {
			if same(&orig.Holders[i], &got.Holders[j]) {
				return true
			}
		}
	}
	return false
}

// Statements is the number of statements in w, the migration's included.
func Statements(w *workload.Workload) int {
	n := len(w.Migration.Statements)
	for _, s := range w.Sessions {
		n += len(s.Statements)
	}
	return n
}

// Same reports whether a and b have the same statements in the same
// sessions, and if not, the first difference in a few words.
func Same(a, b *workload.Workload) (bool, string) {
	sqls := func(s []workload.MigrationStmt) []string {
		var out []string
		for _, x := range s {
			out = append(out, strings.TrimSpace(x.SQL))
		}
		return out
	}
	if !slices.Equal(sqls(a.Migration.Statements), sqls(b.Migration.Statements)) {
		return false, "different migration statements"
	}
	names := slices.Concat(a.SessionNames(), b.SessionNames())
	slices.Sort(names)
	for _, name := range slices.Compact(names) {
		x, y := trimmed(a.Sessions[name].Statements), trimmed(b.Sessions[name].Statements)
		switch {
		case len(y) == 0:
			return false, fmt.Sprintf("kept session %s (%d statements)", name, len(x))
		case len(x) == 0:
			return false, fmt.Sprintf("dropped session %s", name)
		case !slices.Equal(x, y):
			return false, fmt.Sprintf("session %s kept %q, the minimum has %q", name, x, y)
		}
	}
	return true, ""
}

func trimmed(xs []string) []string {
	out := make([]string, len(xs))
	for i, x := range xs {
		out[i] = strings.TrimSpace(x)
	}
	return out
}
