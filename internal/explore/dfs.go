package explore

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/asmitanand2005-netizen/interlock/internal/exec"
	"github.com/asmitanand2005-netizen/interlock/internal/workload"
)

// ErrDiverged reports that replaying a prefix observed something other than
// what the first run of that prefix did: the engine is not deterministic
// for this schedule, so the tree it explored cannot be trusted.
var ErrDiverged = errors.New("prefix replay diverged")

// Scheduler decides the steps of each schedule. Explore calls Next before
// each schedule, Choose before each step of it (and once more when it ends,
// with nothing to choose), and End with the schedule's outcome.
type Scheduler interface {
	// Next reports whether there is another schedule to run.
	Next() bool
	// Choose returns the next step, or "" to end the schedule. last is what
	// the previous step observed (nil at the start) and enabled what may
	// run now; when enabled is empty it must return "".
	Choose(last *exec.StepResult, enabled []string) (string, error)
	// End records the outcome of the schedule that just ran.
	End(o Outcome)
	// Preemptions is the preemption count of the schedule that just ran.
	Preemptions() int
	// Bound is the preemption bound of the pass in progress.
	Bound() int
}

// node is one prefix of a schedule: the steps from the root to it.
type node struct {
	obs      string           // what the step into this node observed ("" at the root)
	enabled  []string         // what was enabled after it; nil until a run got here
	children map[string]*node // by step id
	pre      int              // preemptions on the path to here
	session  string           // session of the step into this node ("" at the root)
	done     int              // highest bound whose schedules below are all run; -1 none
}

// DFS is bounded depth-first search over schedules with an iterative
// preemption bound. A preemption is a switch away from a session that could
// still run: choosing another session's step while the previous step's
// session has an enabled step. Pass k runs every schedule with exactly k
// preemptions: those with fewer ran in earlier passes and are not run
// again.
type DFS struct {
	maxK  int
	k     int
	root  *node
	path  []string // the forced prefix of the schedule in progress
	cur   *node
	step  string // the step chosen at cur, not yet observed
	depth int
	last  *node // the leaf the schedule in progress ended at
	// Complete lists, for each bound, whether its pass finished.
	completed []bool
	rank      map[string]int // session order for ties; nil keeps the executor's
	// Replays counts the schedules that replayed at least one step of a
	// prefix an earlier schedule ran, and Checked the replayed steps whose
	// observation was compared with the first run's. A difference ends the
	// search with ErrDiverged, so every replay counted here matched. Both
	// count steps that ran, so a schedule the budget cut off adds nothing.
	Replays, Checked int
	replaying        bool // the schedule in progress has replayed a step
}

// NewDFS returns a DFS that runs passes k = 0 to maxK.
func NewDFS(maxK int) *DFS {
	return &DFS{maxK: maxK, root: &node{done: -1}}
}

// NewDFSOrdered is NewDFS with the sessions tried in the given order where
// the executor's order (migration first, then sessions by name) would
// decide. Which schedule comes first depends on that order, so running
// several orders shows how much the time to a finding owes to it. Sessions
// not listed keep their place after the listed ones.
func NewDFSOrdered(maxK int, sessions []string) *DFS {
	d := NewDFS(maxK)
	d.rank = map[string]int{}
	for i, s := range sessions {
		d.rank[s] = i
	}
	return d
}

// Bound is the pass in progress (maxK+1 once every pass has finished).
func (d *DFS) Bound() int { return d.k }

// Completed reports whether the pass for bound k finished.
func (d *DFS) Completed(k int) bool { return k < len(d.completed) && d.completed[k] }

// Next finds the next schedule with work left under the current bound, and
// moves to the next bound when there is none.
func (d *DFS) Next() bool {
	for d.k <= d.maxK {
		if p, ok := d.pick(d.root); ok {
			d.path, d.cur, d.step, d.depth, d.last, d.replaying = p, d.root, "", 0, nil, false
			return true
		}
		d.completed = append(d.completed, true)
		d.k++
	}
	return false
}

// pick returns the steps to an unrun schedule below n within the current
// bound, or false when every one has run. A child no run has reached yet
// ends the path: the run itself goes on from there.
func (d *DFS) pick(n *node) ([]string, bool) {
	if n.enabled == nil {
		return nil, true // no run has reached n yet
	}
	if n.done >= d.k {
		return nil, false
	}
	for _, id := range d.order(n) {
		pre := n.pre + d.cost(n, id)
		if pre > d.k {
			continue
		}
		c := n.children[id]
		if c == nil {
			return []string{id}, true
		}
		if p, ok := d.pick(c); ok {
			return append([]string{id}, p...), true
		}
	}
	n.done = d.k
	return nil, false
}

// order lists n's enabled steps with the one that continues the last
// session first; the rest keep the executor's order (migration first, then
// sessions by name), or the DFS's own session order. migration.timeout
// never continues a session: it is time passing while the migration waits,
// not the migration running.
func (d *DFS) order(n *node) []string {
	out := slices.Clone(n.enabled)
	if d.rank != nil {
		rank := func(id string) int {
			if r, ok := d.rank[sessionOf(id)]; ok {
				return r
			}
			return len(d.rank)
		}
		slices.SortStableFunc(out, func(a, b string) int { return rank(a) - rank(b) })
	}
	for i, id := range out {
		if id != workload.TimeoutStep && sessionOf(id) == n.session {
			copy(out[1:i+1], out[:i])
			out[0] = id
			break
		}
	}
	return out
}

// cost is 1 when choosing id at n switches away from a session that could
// still run, else 0. A migration waiting for a lock cannot run: its only
// enabled step, migration.timeout, is time passing, so switching away from
// it is free, as CHESS treats a blocked thread. Choosing migration.timeout
// while the last session could go on is a switch like any other.
func (d *DFS) cost(n *node, id string) int { return preemption(n.session, n.enabled, id) }

// preemption is 1 when choosing id from enabled switches away from session,
// the session of the previous step, while it could still run; else 0.
func preemption(session string, enabled []string, id string) int {
	if session == "" || (id != workload.TimeoutStep && sessionOf(id) == session) {
		return 0
	}
	for _, e := range enabled {
		if e != workload.TimeoutStep && sessionOf(e) == session {
			return 1
		}
	}
	return 0
}

// Choose follows the forced prefix, checking each replayed step against
// what was first observed there, then extends the schedule with the first
// step that keeps within the bound.
func (d *DFS) Choose(last *exec.StepResult, enabled []string) (string, error) {
	if d.step != "" {
		obs := Observe(last)
		c := d.cur.children[d.step]
		switch {
		case c == nil:
			if d.cur.children == nil {
				d.cur.children = map[string]*node{}
			}
			c = &node{obs: obs, pre: d.cur.pre + d.cost(d.cur, d.step), session: sessionOf(d.step), done: -1}
			d.cur.children[d.step] = c
		case c.obs != obs:
			return "", fmt.Errorf("%w after step %d (%s): first run saw %q, this one %q", ErrDiverged, d.depth, d.step, c.obs, obs)
		default:
			d.Checked++
			if !d.replaying {
				d.replaying = true
				d.Replays++
			}
		}
		d.cur = c
	}
	n := d.cur
	if n.enabled == nil {
		n.enabled = slices.Clone(enabled)
		if n.enabled == nil {
			n.enabled = []string{}
		}
	} else if !slices.Equal(n.enabled, enabled) {
		return "", fmt.Errorf("%w after step %d: first run had enabled %v, this one %v", ErrDiverged, d.depth, n.enabled, enabled)
	}
	if len(enabled) == 0 {
		d.step, d.last = "", n
		return "", nil
	}
	var id string
	if d.depth < len(d.path) {
		id = d.path[d.depth]
	} else {
		// Past the forced prefix every node is new, so the step that
		// continues the last session (or, failing that, the first enabled
		// one) costs nothing.
		id = d.order(n)[0]
	}
	d.step = id
	d.depth++
	return id, nil
}

// End marks the leaf as run: no later pass runs it again.
func (d *DFS) End(Outcome) {
	if d.last != nil {
		d.last.done = math.MaxInt
	}
}

// Preemptions is the preemption count of the schedule that just ran.
func (d *DFS) Preemptions() int {
	if d.last == nil {
		return 0
	}
	return d.last.pre
}

// Observe describes what a step observed, for comparing replays: its
// outcome and every statement that returned in it, with its error code.
// Lock snapshots are not compared: they are what the outcomes follow from.
func Observe(r *exec.StepResult) string {
	if r == nil {
		return ""
	}
	var b strings.Builder
	b.WriteString(string(r.Outcome))
	for _, f := range r.Finished {
		fmt.Fprintf(&b, " %s=%s", f.Step, f.Outcome)
		if f.Code != "" {
			b.WriteString(":" + f.Code)
		}
	}
	return b.String()
}

func sessionOf(id string) string {
	s, _, _ := strings.Cut(id, ".")
	return s
}
