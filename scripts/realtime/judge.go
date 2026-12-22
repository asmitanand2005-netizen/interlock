package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"sort"
	"strconv"
	"time"

	"github.com/asmitanand2005-netizen/interlock/internal/pg"
	"github.com/asmitanand2005-netizen/interlock/internal/workload"
)

// maxCopies bounds -copies.
const maxCopies = 4

// instant is the longest lock wait that still counts as nothing: a quick
// statement holds its lock for a few milliseconds even on a busy machine, and
// the cheapest scan of a big table takes at least twice this.
const instant = 100 * time.Millisecond

// trialRows is the size of the quick check that a layout suits a workload.
const trialRows = 200_000

// setupLimit bounds building the big tables.
const setupLimit = 15 * time.Minute

type options struct {
	rows, plays, copies int
	deploy              string
	tolerate            time.Duration
}

// The judge's answers.
const (
	stall    = "stall"
	rowStall = "row-stall"
	bounded  = "bounded"
	safe     = "safe"
	unjudged = "not judged"
)

type verdict struct {
	answer, why, timing string
	played, directed    int
	notes               []string
}

type judge struct {
	srv  *pg.Server
	opts options
	// The last big template, kept because generated workloads share one.
	tpl   *pg.Template
	setup string
}

func (j *judge) close(ctx context.Context) {
	if j.tpl != nil {
		_ = j.tpl.Drop(ctx)
		j.tpl = nil
	}
}

// finding is one wait the migration caused.
type finding struct {
	kind string // stall, rowStall or bounded
	step string
	text string
}

// limits are the waits a play may show and still be safe.
type limits struct {
	queue time.Duration // behind a migration that is itself waiting
	work  time.Duration // behind one that is running, and for rows
}

// limitsFor sets the bound of a queue wait: an instant, and as long again as
// the lock_timeout, or as tolerate when that is shorter.
func limitsFor(timeout, tolerate time.Duration) limits {
	return limits{queue: min(timeout, tolerate) + instant, work: instant}
}

// worst orders the answers, the one that says most first.
var worst = []string{stall, rowStall, bounded, safe}

// caused lists the waits in with that are more than an instant and not in
// without, the same timing with the migration left out: the worst kind first,
// the longest of a kind first. A wait counts only by what it adds to the
// statement's waits for locks of any kind, since one that queues behind the
// migration for a table may wait as long for a row without it.
func caused(with, without outcome, l limits) []finding {
	type sized struct {
		finding
		d time.Duration
	}
	var found []sized
	if len(with.deadlocks) > 0 && len(without.deadlocks) == 0 {
		found = append(found, sized{finding{stall, "deadlock", fmt.Sprintf("PostgreSQL broke a deadlock in %v, and none without the migration", with.deadlocks)}, time.Hour})
	}
	for _, id := range slices.Sorted(maps.Keys(with.waits)) {
		w, base := with.waits[id], without.waits[id]
		ms := func(d time.Duration) string { return strconv.FormatInt(d.Milliseconds(), 10) + " ms" }
		switch extra := w.total() - base.total(); {
		case w.Work > l.work && extra > l.work:
			found = append(found, sized{finding{stall, id, fmt.Sprintf("%s waited %s for a table lock, %s of it while the migration ran; %s for any lock without the migration", id, ms(w.table()), ms(w.Work), ms(base.total()))}, w.Work})
		case w.Queue > l.queue && extra > l.queue:
			found = append(found, sized{finding{stall, id, fmt.Sprintf("%s waited %s for a table lock, %s of it while the migration waited for one too; %s for any lock without the migration", id, ms(w.table()), ms(w.Queue), ms(base.total()))}, w.Queue})
		case w.Queue > l.work && extra > l.work:
			found = append(found, sized{finding{bounded, id, fmt.Sprintf("%s waited %s for a table lock while the migration waited for one too, which its lock_timeout ends; %s for any lock without the migration", id, ms(w.table()), ms(base.total()))}, w.Queue})
		case w.Row > l.work && extra > l.work:
			found = append(found, sized{finding{rowStall, id, fmt.Sprintf("%s waited %s for a row lock; %s for any lock without the migration", id, ms(w.Row), ms(base.total()))}, w.Row})
		}
	}
	sort.SliceStable(found, func(a, b int) bool {
		ka, kb := slices.Index(worst, found[a].kind), slices.Index(worst, found[b].kind)
		return ka < kb || ka == kb && found[a].d > found[b].d
	})
	out := make([]finding, len(found))
	for i, f := range found {
		out[i] = f.finding
	}
	return out
}

func (j *judge) script(w *workload.Workload) (*script, error) {
	if j.opts.copies > maxCopies {
		return nil, fmt.Errorf("-copies is at most %d", maxCopies)
	}
	s := &script{units: migrationUnits(w.Migration, j.opts.deploy), retry: w.Migration.Retry}
	for _, k := range slices.Sorted(maps.Keys(w.Migration.Settings)) {
		s.settings = append(s.settings, fmt.Sprintf("SELECT set_config('%s', '%s', false)", k, w.Migration.Settings[k]))
	}
	for c := range j.opts.copies {
		for _, name := range w.SessionNames() {
			if c > 0 {
				s.sessions = append(s.sessions, w.Sessions[name].Statements)
				s.names = append(s.names, fmt.Sprintf("%s#%d", name, c+1))
				continue
			}
			s.sessions = append(s.sessions, w.Sessions[name].Statements)
			s.names = append(s.names, name)
		}
	}
	return s, nil
}

// template builds a database from setup and tidies it, so the first scan of a
// copy costs what every later one does.
func (j *judge) template(ctx context.Context, setup string) (*pg.Template, error) {
	tpl, err := j.srv.NewTemplate(ctx, "")
	if err != nil {
		return nil, err
	}
	err = func() error {
		ctx, cancel := context.WithTimeout(ctx, setupLimit)
		defer cancel()
		c, err := j.srv.Connect(ctx, tpl.Name, "realtime:setup")
		if err != nil {
			return err
		}
		defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
		if err := execSQL(ctx, c, setup); err != nil {
			return fmt.Errorf("setup: %w", err)
		}
		return execSQL(ctx, c, "VACUUM (ANALYZE)")
	}()
	if err != nil {
		return nil, errors.Join(err, tpl.Drop(context.WithoutCancel(ctx)))
	}
	return tpl, nil
}

// alone runs the migration, then each app session, each by itself on its own
// copy, and returns the migration's play and what each app statement said.
func (j *judge) alone(ctx context.Context, p *player) (outcome, map[string]string, error) {
	t := timing{apps: make([]appTiming, len(p.s.sessions))}
	for i, st := range p.s.sessions {
		t.apps[i].pause = make([]time.Duration, len(st))
	}
	mig, err := p.play(ctx, t, true)
	if err != nil {
		return mig, nil, err
	}
	errs := map[string]string{}
	for i := range p.s.sessions {
		o, err := p.play(ctx, t, false, i)
		if err != nil {
			return mig, nil, err
		}
		maps.Copy(errs, o.appErrs)
	}
	return mig, errs, nil
}

// layoutFor finds the way to grow the tables in which the migration and the
// app still do what they do on the small ones, on tables of trialRows rows.
func (j *judge) layoutFor(ctx context.Context, w *workload.Workload, s *script) (layout, error) {
	try := func(setup string) (string, error) {
		tpl, err := j.template(ctx, setup)
		if err != nil {
			return "", err
		}
		defer func() { _ = tpl.Drop(context.WithoutCancel(ctx)) }()
		mig, errs, err := j.alone(ctx, &player{srv: j.srv, tpl: tpl, s: s})
		if err != nil {
			return "", err
		}
		for k, e := range errs { // names of keys differ, the kind of error does not
			errs[k] = e[max(0, len(e)-len("(SQLSTATE 00000)")):]
		}
		return fmt.Sprintf("migration: %s; app: %v", sqlState(mig.migErr), errs), nil
	}
	small, err := try(w.Setup)
	if err != nil {
		return above, err
	}
	var why error
	for _, l := range []layout{above, below} {
		setup, _ := scale(w.Setup, min(trialRows, j.opts.rows), l)
		got, err := try(setup)
		if err == nil && got == small {
			return l, nil
		}
		if err == nil {
			err = fmt.Errorf("on small tables: %s; on bigger ones: %s", small, got)
		}
		why = errors.Join(why, err)
	}
	return above, fmt.Errorf("the tables cannot be grown without changing what the workload does: %w", why)
}

// judge answers for one workload.
func (j *judge) judge(ctx context.Context, w *workload.Workload, r *rand.Rand) verdict {
	v, err := j.try(ctx, w, r)
	if err != nil {
		return verdict{answer: unjudged, why: err.Error(), played: v.played, directed: v.directed}
	}
	return v
}

func (j *judge) try(ctx context.Context, w *workload.Workload, r *rand.Rand) (verdict, error) {
	var v verdict
	s, err := j.script(w)
	if err != nil {
		return v, err
	}
	if len(s.units) == 0 {
		return v, errors.New("no migration")
	}
	l, err := j.layoutFor(ctx, w, s)
	if err != nil {
		return v, err
	}
	setup, grown := scale(w.Setup, j.opts.rows, l)
	if j.tpl == nil || j.setup != setup {
		j.close(ctx)
		if j.tpl, err = j.template(ctx, setup); err != nil {
			return v, err
		}
		j.setup = setup
	}
	p := &player{srv: j.srv, tpl: j.tpl, s: s}
	mig, _, err := j.alone(ctx, p)
	if err != nil {
		return v, err
	}
	if mig.migErr != nil {
		return v, fmt.Errorf("the migration fails on its own: %w", mig.migErr)
	}
	timeout, err := j.lockTimeout(ctx, p)
	if err != nil {
		return v, err
	}
	lim := limitsFor(timeout, j.opts.tolerate)
	pause := lim.queue + 5*instant
	all := make([]int, len(s.sessions))
	for i := range all {
		all[i] = i
	}
	timings := directed(s.sessions, mig.starts, pause, r)
	v.directed = len(timings)
	notes := map[string]bool{}
	best := verdict{answer: safe}
	for v.played < j.opts.plays {
		t := random(s.sessions, mig.length, pause, r)
		if v.played < len(timings) {
			t = timings[v.played]
		}
		v.played++
		with, err := p.play(ctx, t, true, all...)
		if err != nil {
			return v, err
		}
		if c := sqlState(with.migErr); with.migErr != nil && c != lockNotAvailable && c != deadlockDetected {
			notes["the migration failed beside the app: "+firstLine(with.migErr.Error())] = true
		}
		if len(caused(with, outcome{}, lim)) == 0 {
			continue
		}
		without, err := p.play(ctx, t, false, all...)
		if err != nil {
			return v, err
		}
		found := caused(with, without, lim)
		if len(found) == 0 || slices.Index(worst, found[0].kind) >= slices.Index(worst, best.answer) {
			continue
		}
		// Once could be the machine: it must come back.
		seen := 1
		for range 2 {
			again, err := p.play(ctx, t, true, all...)
			if err != nil {
				return v, err
			}
			if f := caused(again, without, lim); len(f) > 0 && f[0].kind == found[0].kind {
				seen++
			}
		}
		if seen < 2 {
			notes["seen once and not again: "+found[0].text] = true
			continue
		}
		best = verdict{answer: found[0].kind, timing: t.describe(s.names),
			why: fmt.Sprintf("%s (%d of 3 runs)", found[0].text, seen)}
		if best.answer == stall {
			break // the others are looked past: a stall says more
		}
	}
	best.played, best.directed = v.played, v.directed
	best.notes = slices.Sorted(maps.Keys(notes))
	if grown == 0 && best.answer != stall {
		return best, errors.New("no table could be grown, so a long statement would look instant, and no other stall was seen")
	}
	return best, nil
}

// lockTimeout asks the server what the migration's settings make of
// lock_timeout; no timeout is 0.
func (j *judge) lockTimeout(ctx context.Context, p *player) (time.Duration, error) {
	c, err := p.open(ctx, "postgres", "settings")
	if err != nil {
		return 0, err
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	for _, q := range p.s.settings {
		if err := execSQL(ctx, c, q); err != nil {
			return 0, err
		}
	}
	var ms int
	err = c.QueryRow(ctx, "SELECT setting::int FROM pg_settings WHERE name = 'lock_timeout'").Scan(&ms)
	return time.Duration(ms) * time.Millisecond, err
}
