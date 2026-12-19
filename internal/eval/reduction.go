package eval

import (
	"context"
	"errors"
	"path/filepath"
	"time"

	"github.com/asmitanand2005-netizen/interlock/internal/corpus"
	"github.com/asmitanand2005-netizen/interlock/internal/pg"
	"github.com/asmitanand2005-netizen/interlock/internal/probe"
	"github.com/asmitanand2005-netizen/interlock/internal/reduce"
	"github.com/asmitanand2005-netizen/interlock/internal/workload"
)

// Reduction is one finding shrunk by ddmin, scored against the workload it
// was generated from and searched again from scratch.
type Reduction struct {
	Path       string   `json:"path"`
	Before     int      `json:"before"` // statements
	After      int      `json:"after"`
	Kept       []string `json:"kept"` // the original statements kept, as session.N
	Tests      int      `json:"tests"`
	Unresolved int      `json:"unresolved"`
	// Core says the result is exactly the known minimal case; Why says how
	// it differs when not.
	Core bool   `json:"minimal_core"`
	Why  string `json:"why,omitempty"`
	// Rediscovered says a search of the reduced workload from scratch, with
	// no schedule, met the same finding, after Schedules schedules.
	Rediscovered bool    `json:"rediscovered"`
	Schedules    int     `json:"rediscover_schedules"`
	Seconds      float64 `json:"seconds"`
	Error        string  `json:"error,omitempty"`
}

// Reduced totals the reductions.
type Reduced struct {
	N            int     `json:"n"`
	MedianBefore float64 `json:"median_before"`
	MedianAfter  float64 `json:"median_after"`
	Core         int     `json:"minimal_core"`
	Rediscovered int     `json:"rediscovered"`
	Errors       int     `json:"errors"`
}

// reduction shrinks the finding the corpus search confirmed for c, using
// the holds it measured, so the steps are the ones the search ran.
func reduction(ctx context.Context, srv *pg.Server, c corpus.Case, r corpus.Result, cfg *Config) (red Reduction) {
	start := time.Now()
	red.Path = c.Path
	defer func() { red.Seconds = time.Since(start).Seconds() }()
	if r.Match == nil || r.MatchRun == nil {
		red.Error = "no finding to reduce"
		return red
	}
	w := probe.Apply(c.Workload, r.Holds)
	var res *reduce.Result
	err := withTemplate(ctx, srv, w.Setup, func(tpl *pg.Template) error {
		var err error
		if res, err = reduce.Reduce(ctx, srv, tpl, w, r.MatchRun.Schedule, *r.Match); err != nil {
			return err
		}
		red.Rediscovered, red.Schedules, err = reduce.Rediscover(ctx, srv, tpl, res, *r.Match, cfg.K, cfg.Budget)
		return err
	})
	if res != nil {
		red.Before, red.After, red.Tests, red.Unresolved = res.Before, res.After, res.Stats.Tests, res.Stats.Unresolved
		for _, u := range res.Kept {
			red.Kept = append(red.Kept, u.String())
		}
		base, lerr := workload.Load(filepath.Join(cfg.Corpus, cfg.Reduce.Minimum, filepath.Base(c.Path)))
		if lerr != nil {
			err = errors.Join(err, lerr)
		} else {
			red.Core, red.Why = reduce.Same(res.Candidate.Workload, base)
		}
	}
	if err != nil {
		red.Error = err.Error()
	}
	return red
}

func reduced(rs []Reduction) Reduced {
	var t Reduced
	var before, after []int
	for _, r := range rs {
		t.N++
		if r.Error != "" {
			t.Errors++
			continue
		}
		before, after = append(before, r.Before), append(after, r.After)
		if r.Core {
			t.Core++
		}
		if r.Rediscovered {
			t.Rediscovered++
		}
	}
	t.MedianBefore, t.MedianAfter = Median(before), Median(after)
	return t
}

// withTemplate builds a template from setup, calls f and drops it.
func withTemplate(ctx context.Context, srv *pg.Server, setup string, f func(*pg.Template) error) (err error) {
	tpl, err := srv.NewTemplate(ctx, setup)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, tpl.Drop(context.WithoutCancel(ctx))) }()
	return f(tpl)
}
