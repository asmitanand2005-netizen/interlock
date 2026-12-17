package explain

import (
	"fmt"
	"regexp"
	"strings"
	"text/tabwriter"

	"github.com/asmitanand2005-netizen/interlock/internal/oracle"
	"github.com/asmitanand2005-netizen/interlock/internal/workload"
)

// Text renders the oracle's report on one schedule: each event as a
// blocking chain, then the timeouts, the counts that are never hidden, and
// the result under the pass policy.
func Text(plan *workload.Plan, rep oracle.Report) string {
	var b strings.Builder
	for _, e := range rep.Events {
		b.WriteString(Event(plan, e))
		b.WriteString("\n")
	}
	for _, t := range rep.Timeouts {
		what := "not retried"
		if t.Retry {
			what = "queued again (retry)"
		}
		fmt.Fprintf(&b, "TIMEOUT %s gave up waiting for its lock (lock_timeout), %s\n", t.Step, what)
	}
	fmt.Fprintf(&b, "Counted, not findings: %d bounded stall(s), %d brief held lock(s), %d timeout(s)\n",
		rep.Count(oracle.BoundedStall), rep.Count(oracle.BriefHeldLock), len(rep.Timeouts))
	if failures := rep.Failures(); len(failures) > 0 {
		b.WriteString("RESULT: FAIL\n")
		for _, f := range failures {
			fmt.Fprintf(&b, "  %s\n", f)
		}
	} else {
		b.WriteString("RESULT: PASS\n")
	}
	return b.String()
}

// Event renders one event as a chain: who holds, who waits and for what,
// with each statement's SQL from the plan, then a sentence on why it lasts
// and, for findings, a fix keyed by the migration statement.
func Event(plan *workload.Plan, e oracle.Event) string {
	steps := plan.StepsByID()
	sql := func(id string) string { return stepSQL(steps, id) }
	var b strings.Builder

	on := ""
	if e.Victim != nil && e.Victim.Relation != "" {
		on = " on table " + e.Victim.Relation
	}
	if len(e.Cycle) > 0 {
		on = " between " + strings.Join(e.Cycle, " and ")
	}
	note := ""
	if !e.Kind.Finding() {
		note = " (recorded, not a finding)"
	}
	fmt.Fprintf(&b, "%s%s, seen after step %s%s\n", headline(e.Kind), on, e.StepID, note)

	// The table is written into memory, so its writes cannot fail.
	var table strings.Builder
	tw := tabwriter.NewWriter(&table, 0, 0, 2, ' ', 0)
	row := func(p oracle.Party, tail string) {
		verb := "waits"
		if p.Granted {
			verb = "holds"
		}
		mode := oracle.ModeName(p.Mode)
		if p.Relation != "" && (e.Victim == nil || p.Relation != e.Victim.Relation) {
			mode += " on " + p.Relation
		}
		_, _ = fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\t%s\t%s\n", p.Session, verb, mode, p.Step, sql(p.Step), tail)
	}
	switch e.Kind {
	case oracle.Deadlock, oracle.AppDeadlock:
		for _, w := range e.Waits {
			row(w, "")
		}
	case oracle.Unclassified:
		_, _ = fmt.Fprintf(tw, "  %s\twaits\t%s\t%s\t%s\n", e.Victim.Session, e.Victim.Step, sql(e.Victim.Step), "")
	default:
		for _, h := range e.Holders {
			row(h, "")
		}
		row(*e.Blocker, "")
		tail := "<- blocked by the migration's lock"
		switch {
		case e.Kind == oracle.AppBlocked:
			tail = "<- blocked by " + sessions(e.Holders) + "'s lock"
		case !e.Blocker.Granted:
			tail = "<- queued behind the migration"
		}
		row(*e.Victim, tail)
	}
	_ = tw.Flush()
	// tabwriter pads every cell but the last, so rows with an empty tail end
	// in spaces; trim them so golden files carry no trailing whitespace.
	for _, line := range strings.SplitAfter(table.String(), "\n") {
		if line != "" {
			b.WriteString(strings.TrimRight(line, " \n") + "\n")
		}
	}

	for _, line := range why(plan, e) {
		fmt.Fprintf(&b, "  %s\n", line)
	}
	if fix := fix(plan, e, func(id string) string { return fullSQL(steps, id) }); fix != "" {
		fmt.Fprintf(&b, "  Fix: %s\n", fix)
	}
	return b.String()
}

func headline(k oracle.Kind) string {
	switch k {
	case oracle.QueueStall:
		return "STALL"
	case oracle.BoundedStall:
		return "BOUNDED STALL"
	case oracle.HeldLock:
		return "HELD LOCK"
	case oracle.BriefHeldLock:
		return "BRIEF HELD LOCK"
	case oracle.Deadlock:
		return "DEADLOCK"
	case oracle.AppDeadlock:
		return "APP DEADLOCK"
	case oracle.AppBlocked:
		return "APP BLOCK"
	default:
		return "UNCLASSIFIED WAIT"
	}
}

// why says, in a sentence or two, why the wait lasts as long as it does.
func why(plan *workload.Plan, e oracle.Event) []string {
	holders := sessions(e.Holders)
	switch e.Kind {
	case oracle.QueueStall:
		until := "the migration gets its lock"
		if holders != "" {
			until = holders + " ends its transaction"
		}
		return []string{
			fmt.Sprintf("%s needs only %s, but PostgreSQL grants locks in queue order and the migration's %s request is ahead of it.",
				e.Victim.Session, oracle.ModeName(e.Victim.Mode), oracle.ModeName(e.Blocker.Mode)),
			"The migration has no lock_timeout, so the queue lasts until " + until + ".",
		}
	case oracle.BoundedStall:
		return []string{fmt.Sprintf("The migration has lock_timeout %s, so it gives up after at most that long and %s goes ahead.",
			plan.LockTimeout, e.Victim.Session)}
	case oracle.HeldLock, oracle.BriefHeldLock:
		mode := oracle.ModeName(e.Blocker.Mode)
		switch {
		case e.Hold == workload.HoldGroup:
			return []string{fmt.Sprintf("The migration keeps %s on %s until its group transaction commits (hold: group).", mode, e.Blocker.Relation)}
		case e.Hold == workload.HoldLong:
			return []string{fmt.Sprintf("The migration keeps %s on %s until its transaction commits (hold: long).", mode, e.Blocker.Relation)}
		case e.Kind == oracle.HeldLock:
			return []string{fmt.Sprintf("The migration took %s on %s and now waits for another lock with no lock_timeout, so it keeps %s locked until then.",
				mode, e.Blocker.Relation, e.Blocker.Relation)}
		case e.MigrationWaiting:
			return []string{fmt.Sprintf("A brief statement's own lock, kept while the statement waits for its next lock; lock_timeout %s bounds that wait, so the lock is released within it.", plan.LockTimeout)}
		default:
			return []string{"A brief statement's own lock, kept only while the statement runs; it waits for no other lock, so nothing holds the lock longer."}
		}
	case oracle.AppBlocked:
		h := e.Holders[0]
		return []string{
			fmt.Sprintf("%s's %s conflicts with %s's granted %s, so it would wait even without the migration; the migration's queued request is not what blocks it.",
				e.Victim.Session, oracle.ModeName(e.Victim.Mode), h.Session, oracle.ModeName(h.Mode)),
		}
	case oracle.Deadlock, oracle.AppDeadlock:
		out := []string{"PostgreSQL breaks a deadlock with 40P01; which statements it aborts depends on timing, so only the cycle is compared."}
		if len(e.Victims) > 0 {
			out = append(out, victimsPrefix+strings.Join(e.Victims, ", ")+".")
		} else if len(e.Cycle) > 0 {
			out = append(out, victimsPrefix+"none in this cycle; it ended when another cycle's victim was aborted.")
		}
		switch {
		case len(e.Cycle) == 0:
			out = append(out, "The cycle was broken before a poll saw it and the error did not name its processes, so who waited for what is unknown.")
		case len(e.Waits) == 0:
			out = append(out, "The cycle's waits are not relation locks (row locks, say), so they are not shown.")
		}
		return out
	default:
		return []string{e.Victim.Session + " " + e.Reason + "; v1 classifies relation locks only."}
	}
}

// victimsPrefix starts the line naming a deadlock's aborted statements.
// Which statements PostgreSQL aborts depends on timing, so tests that
// compare real runs leave this line out.
const victimsPrefix = "Aborted this run: "

// fix suggests the standard safe form for a finding. sql returns a step's
// full SQL: the advice reads the whole statement, never the shortened text
// shown in the chain.
func fix(plan *workload.Plan, e oracle.Event, sql func(string) string) string {
	switch e.Kind {
	case oracle.QueueStall:
		end := "keep app transactions on " + e.Victim.Relation + " short"
		if h := sessions(e.Holders); h != "" {
			end = "end " + h + "'s transaction before migrating"
		}
		return "set lock_timeout on the migration and allow retries (lock_timeout and retry in the workload), or " + end + "."
	case oracle.HeldLock:
		if e.Hold == workload.HoldBrief {
			return "set lock_timeout on the migration and allow retries, so a statement that waits gives up and releases what it holds."
		}
		if e.Hold == workload.HoldGroup {
			return "split the group into separate transactions, each with lock_timeout and retry."
		}
		return heldFix(sql(e.Blocker.Step))
	case oracle.Deadlock:
		return "take locks in the same order in the migration and the app, or have the migration lock every table it needs in its first statement."
	}
	return ""
}

var addConstraintRE = regexp.MustCompile(`ADD (CONSTRAINT \S+ )?(CHECK|FOREIGN KEY)`)

// heldFix picks the safe form for a long-held migration statement.
func heldFix(sql string) string {
	s := workload.Normalize(sql)
	switch {
	case strings.HasPrefix(s, "CREATE INDEX"), strings.HasPrefix(s, "CREATE UNIQUE INDEX"):
		return "use CREATE INDEX CONCURRENTLY, which takes SHARE UPDATE EXCLUSIVE and lets writes through; assert the index is valid afterwards."
	case strings.HasPrefix(s, "REINDEX"):
		return "use REINDEX CONCURRENTLY."
	case strings.HasPrefix(s, "REFRESH MATERIALIZED VIEW CONCURRENTLY"):
		return "commit right after the refresh (hold: brief): CONCURRENTLY keeps EXCLUSIVE on the view until COMMIT, which blocks other refreshes and DDL on it."
	case strings.HasPrefix(s, "REFRESH MATERIALIZED VIEW"):
		return "use REFRESH MATERIALIZED VIEW CONCURRENTLY (it needs a unique index on the view), and commit right after it."
	case strings.HasPrefix(s, "CLUSTER"):
		return "rebuild the table online instead (for example with pg_repack)."
	case strings.Contains(s, "SET NOT NULL"):
		return "add CHECK (col IS NOT NULL) NOT VALID, then VALIDATE CONSTRAINT, then SET NOT NULL, which then skips its scan; each DDL with lock_timeout."
	case addConstraintRE.MatchString(s) && !strings.Contains(s, " NOT VALID"):
		return "add the constraint NOT VALID with lock_timeout, then VALIDATE CONSTRAINT as its own step."
	case workload.IsTypeChange(sql):
		return "add a new column, backfill it in batches, then swap the names; each DDL with lock_timeout. (A binary-coercible change, such as varchar(n) to text, skips the rewrite and needs none of this.)"
	case workload.IsVolatileDefault(sql):
		return "add the column with no default (with lock_timeout), then SET DEFAULT so new rows get it, then backfill the existing rows in batches."
	default:
		return "keep the migration's transaction short, or move its slow part out of the locked transaction."
	}
}

func sessions(ps []oracle.Party) string {
	var names []string
	for _, p := range ps {
		if len(names) == 0 || names[len(names)-1] != p.Session {
			names = append(names, p.Session)
		}
	}
	return strings.Join(names, " and ")
}

var spaceRE = regexp.MustCompile(`\s+`)

// fullSQL is a step's whole SQL. A retry's cleanup step is not in the
// plan and is rebuilt from its statement.
func fullSQL(steps map[string]workload.Step, id string) string {
	st, ok := steps[id]
	if !ok {
		base, found := strings.CutSuffix(id, ".cleanup")
		if !found {
			return ""
		}
		if st, ok = workload.CleanupStep(steps[base], ""); !ok {
			return ""
		}
	}
	return st.SQL
}

// stepSQL is a step's SQL for display, on one line: comments dropped,
// whitespace collapsed, cut at 72 characters.
func stepSQL(steps map[string]workload.Step, id string) string {
	s := strings.TrimSpace(spaceRE.ReplaceAllString(workload.WithoutComments(fullSQL(steps, id)), " "))
	s = strings.TrimSuffix(s, ";")
	if r := []rune(s); len(r) > 72 {
		s = string(r[:69]) + "..."
	}
	return s
}
