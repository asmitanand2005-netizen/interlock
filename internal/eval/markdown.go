package eval

import (
	"fmt"
	"slices"
	"strings"
)

// Markdown renders the report as the tables in results/eval.md. Every
// number in it is read from r.
func Markdown(r *Report) string {
	var b strings.Builder
	p := func(format string, a ...any) { fmt.Fprintf(&b, format, a...) }
	c := r.Config
	t := r.Totals

	p("# Evaluation\n\n")
	p("Written by `make eval` from `results/eval.json`. Commit `%s`, PostgreSQL %s, run %s, %.0f s in all.\n\n", r.Commit, r.Postgres, r.Started.Format("2006-01-02 15:04 UTC"), r.Seconds)
	p("Fixed in `eval.yaml` before the run: k <= %d, a budget of %d schedules per search for every scheduler, %d random schedules per workload (seed %d), %d session orders for bounded search (seed %d).\n\n",
		c.K, c.Budget, c.Random.Schedules, c.Random.Seed, c.Orders.Count, c.Orders.Seed)

	p("## Summary\n\n")
	p("| Measure | Result |\n| --- | --- |\n")
	p("| Stall workloads found, with the labelled finding and mechanism | %d of %d |\n", t.StallsFound, t.Stalls)
	p("| False alarms on safe controls | %d of %d |\n", t.FalseAlarms, t.Safe)
	p("| Safe controls where an app statement waited for the migration (a false alarm was possible) | %d of %d |\n", t.SafeCouldAlarm, t.Safe)
	p("| Safe controls failing without a finding | %d of %d |\n", t.SafeFailed, t.Safe)
	p("| Cruder oracle \"any app statement waits\": false alarms on safe controls | %d of %d |\n", t.CrudeAnyWaitAlarms, t.Safe)
	p("| Cruder oracle \"an app statement waits for the migration\": false alarms on safe controls | %d of %d |\n", t.CrudeBlockedByMigAlarms, t.Safe)
	p("| Findings confirmed by taking the migration out | %d of %d |\n", t.Confirmed, t.Findings)
	p("| Measured hold agreeing with the workload | %d of %d statements |\n", t.HoldsAgree, t.Holds)
	p("| Prefix replays, all matching (steps compared) | %d (%d) |\n", t.Replays, t.Checked)
	p("| Safe-control schedules that gave up safely | %d |\n", t.GaveUp)
	p("| Safe-control schedules with a brief held-lock | %d |\n", t.BriefHeldLocks)
	p("| Runs that broke | %d |\n\n", t.Errors)

	p("| Group | As expected |\n| --- | --- |\n")
	for _, g := range t.Groups {
		p("| %s | %d of %d |\n", g.Name, g.N, g.Total)
	}
	p("\n| Mechanism | Found |\n| --- | --- |\n")
	for _, m := range t.Mechanisms {
		p("| %s | %d of %d |\n", m.Name, m.N, m.Total)
	}
	p("\nThe cruder oracles on the stall workloads, over the schedules the search ran: \"any app statement waits\" fired on %d of %d, \"waits for the migration\" on %d of %d.\n\n",
		t.CrudeAnyWaitFound, t.Stalls, t.CrudeBlockedByMigFound, t.Stalls)

	p("## Safe controls\n\n")
	p("Counts are schedules.\n\n")
	p("| Workload | Verdict | Schedules | App waited for the migration | Brief held-lock | Bounded stall | Gave up safely | Crude: any wait | Crude: waits for migration |\n")
	p("| --- | --- | --- | --- | --- | --- | --- | --- | --- |\n")
	for _, x := range r.Cases {
		if x.Expect != "safe" {
			continue
		}
		p("| %s | %s | %d | %d | %d | %d | %d | %s | %s |\n", x.Path, x.Verdict, x.Schedules, x.AppWaited, x.BriefHeldLocks, x.BoundedStalls, x.GaveUp, yes(x.AnyWait), yes(x.BlockedByMig))
	}

	if len(r.Baseline) > 0 {
		p("\n## Bounded search against random scheduling\n\n")
		p("A hit is a schedule whose report holds the labelled finding (kind and mechanism), by the same rule for both. Random runs %d schedules per workload without stopping; p is its share of hits, with a Wilson 95%% interval. Bounded search stops at its first hit; it ran in the executor's order and under %d seeded session orders, each with the same budget of %d.\n\n",
			c.Random.Schedules, c.Orders.Count, c.Budget)
		p("| Workload | Random hits | p (95%% CI) | 1/p | Distinct schedules | Random first hit | Bounded, executor's order | Bounded over orders: median (min to max) | Orders without a hit | Wall time random / bounded (s) |\n")
		p("| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |\n")
		for _, x := range r.Baseline {
			if x.Error != "" {
				p("| %s | error: %s | | | | | | | | |\n", x.Path, x.Error)
				continue
			}
			inv := "-"
			if x.Random.Expected > 0 {
				inv = fmt.Sprintf("%.1f", x.Random.Expected)
			}
			orders := "none"
			if x.Bounded.Missed < len(x.Bounded.Orders) {
				orders = fmt.Sprintf("%.1f (%d to %d)", x.Bounded.Median, x.Bounded.Min, x.Bounded.Max)
			}
			p("| %s | %d of %d | %.3f (%.3f to %.3f) | %s | %d | %s | %s | %s | %d | %.0f / %.0f |\n",
				x.Path, x.Random.Hits, x.Random.Schedules, x.Random.P, x.Random.Lo, x.Random.Hi, inv, x.Random.Distinct,
				nth(x.Random.FirstHit), nth(x.Bounded.Default), orders, x.Bounded.Missed,
				x.Random.Seconds, x.Bounded.Seconds)
		}
	}

	if len(r.Reductions) > 0 {
		d := r.Reduced
		p("\n## Reduction\n\n")
		p("Each finding the search confirmed is shrunk by ddmin over statements, keeping the finding's primary edge and one of its holders (a deadlock: its cycle). The result is compared with the case the workload was generated from, the known minimum, and searched again from scratch with no schedule (k <= %d, budget %d).\n\n", c.K, c.Budget)
		p("Median %.1f statements before, %.1f after. The known minimal case recovered in %d of %d. Found again from scratch in %d of %d (%.0f%%). Errors: %d.\n\n",
			d.MedianBefore, d.MedianAfter, d.Core, d.N, d.Rediscovered, d.N, pct(d.Rediscovered, d.N), d.Errors)
		p("| Workload | Before | After | Candidates run (unresolved) | Minimal case | Found again (schedules) | Seconds |\n| --- | --- | --- | --- | --- | --- | --- |\n")
		for _, x := range r.Reductions {
			if x.Error != "" {
				p("| %s | error: %s | | | | | %.0f |\n", x.Path, x.Error, x.Seconds)
				continue
			}
			core := "yes"
			if !x.Core {
				core = "no: " + x.Why
			}
			p("| %s | %d | %d | %d (%d) | %s | %s (%d) | %.0f |\n", x.Path, x.Before, x.After, x.Tests, x.Unresolved, core, yes(x.Rediscovered), x.Schedules, x.Seconds)
		}
	}

	p("\n## Reset time\n\n| Strategy | Runs | Median ms |\n| --- | --- | --- |\n")
	for _, x := range r.Reset {
		p("| %s | %d | %.1f |\n", x.Strategy, x.Runs, x.MedianMS)
	}

	if s := r.Squawk; s != nil {
		p("\n## squawk on the same migrations\n\n")
		p("%s. A lock warning is one of the rules listed in `eval.yaml`; every rule raised is shown. squawk gave a lock warning on %d of %d stall workloads and on %d of %d safe controls.\n\n",
			s.Version, s.StallsWarned, s.Stalls, s.SafeWarned, s.Safe)
		p("| Workload | Expected | Interlock | squawk lock warnings | Other squawk rules |\n| --- | --- | --- | --- | --- |\n")
		for _, x := range s.Rows {
			var other []string
			for _, rule := range x.Rules {
				if !slices.Contains(x.LockRules, rule) {
					other = append(other, rule)
				}
			}
			p("| %s | %s | %s | %s | %s |\n", x.Path, x.Expect, x.Interlock, list(x.LockRules), list(other))
		}
		if len(s.Traffic) > 0 {
			p("\nWorkloads where the right answer depends on the traffic (`%s`, written for this comparison, not part of the corpus numbers above):\n\n", c.Traffic)
			p("| Workload | Expected | Interlock | As expected | squawk lock warnings | Other squawk rules |\n| --- | --- | --- | --- | --- | --- |\n")
			for _, x := range s.Traffic {
				var other []string
				for _, rule := range x.Rules {
					if !slices.Contains(x.LockRules, rule) {
						other = append(other, rule)
					}
				}
				p("| %s | %s | %s | %s | %s | %s |\n", x.Path, x.Expect, x.Interlock, yes(x.OK), list(x.LockRules), list(other))
			}
		}
		if len(s.NeverRaised) > 0 {
			p("\nLock rules listed in `eval.yaml` that squawk never raised on any of these migrations (a misspelled name would show here): %s.\n", strings.Join(s.NeverRaised, ", "))
		}
	}

	p("\n## Every workload\n\n")
	p("| Workload | Expected | Saw | Verdict | k | Schedules (per k) | Complete | Confirmed |\n| --- | --- | --- | --- | --- | --- | --- | --- |\n")
	for _, x := range r.Cases {
		k := "-"
		if x.K >= 0 {
			k = fmt.Sprint(x.K)
		}
		conf := "-"
		if x.Findings > 0 {
			conf = fmt.Sprintf("%d of %d", x.Confirmed, x.Findings)
		}
		p("| %s | %s | %s | %s | %s | %d %v | %s | %s |\n", x.Path, x.Expected, x.Saw, x.Verdict, k, x.Schedules, x.PerK, yes(x.Complete), conf)
	}
	for _, x := range r.Cases {
		for _, d := range x.Disagreements {
			p("\nHold disagreement in %s: %s\n", x.Path, d)
		}
		if x.Error != "" {
			p("\nError in %s: %s\n", x.Path, x.Error)
		}
	}
	return b.String()
}

func yes(v bool) string {
	if v {
		return "yes"
	}
	return "no"
}

func nth(n int) string {
	if n == 0 {
		return "none"
	}
	return fmt.Sprint(n)
}

func list(xs []string) string {
	if len(xs) == 0 {
		return "-"
	}
	return strings.Join(xs, ", ")
}

func pct(n, total int) float64 {
	if total == 0 {
		return 0
	}
	return 100 * float64(n) / float64(total)
}
