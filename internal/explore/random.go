package explore

import (
	"math/rand/v2"
	"strings"

	"github.com/asmitanand2005-netizen/interlock/internal/exec"
)

// Random is the random-scheduling baseline: each step picks one of the
// enabled steps uniformly at random, from a seeded source so a run can be
// repeated. It never runs out of schedules; the budget ends it, so its
// search is never complete. Schedules may repeat; Distinct counts the
// different ones.
type Random struct {
	rng      *rand.Rand
	session  string // session of the previous step
	pre      int
	schedule []string
	seen     map[string]bool
	// Distinct is the number of different schedules run so far.
	Distinct int
}

// NewRandom returns a Random scheduler seeded with seed.
func NewRandom(seed uint64) *Random {
	return &Random{rng: rand.New(rand.NewPCG(seed, 0)), seen: map[string]bool{}}
}

// Next always has another schedule.
func (r *Random) Next() bool {
	r.session, r.pre, r.schedule = "", 0, nil
	return true
}

// Choose picks one enabled step at random.
func (r *Random) Choose(_ *exec.StepResult, enabled []string) (string, error) {
	if len(enabled) == 0 {
		return "", nil
	}
	id := enabled[r.rng.IntN(len(enabled))]
	r.pre += preemption(r.session, enabled, id)
	r.session = sessionOf(id)
	r.schedule = append(r.schedule, id)
	return id, nil
}

// End counts the schedule if it is new.
func (r *Random) End(Outcome) {
	if k := strings.Join(r.schedule, " "); !r.seen[k] {
		r.seen[k] = true
		r.Distinct++
	}
}

// Preemptions is the preemption count of the schedule that just ran, by the
// same rule DFS bounds.
func (r *Random) Preemptions() int { return r.pre }

// Bound is 0: random scheduling has no preemption bound. Explore's per-bound
// counts then show how many schedules had each preemption count.
func (r *Random) Bound() int { return 0 }
