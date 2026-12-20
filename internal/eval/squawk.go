package eval

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/asmitanand2005-netizen/interlock/internal/corpus"
	"github.com/asmitanand2005-netizen/interlock/internal/workload"
)

// Squawk is the linter run over every corpus migration, next to what
// Interlock found on the same workload.
type Squawk struct {
	Version string      `json:"version"`
	Rows    []SquawkRow `json:"rows"`
	// Traffic are the traffic-dependent workloads, apart from the counts.
	Traffic []SquawkRow `json:"traffic,omitempty"`
	// NeverRaised lists the configured lock rules squawk raised on no
	// migration at all, corpus or traffic: a rule that does not exist, or
	// is misspelled, quietly counts nothing and shows up here.
	NeverRaised []string `json:"never_raised,omitempty"`
	// Over stall workloads: how many squawk gave a lock warning for, and
	// how many Interlock found. Over safe controls: how many squawk gave a
	// lock warning for (Interlock's own false alarms are in Totals).
	StallsWarned int `json:"stalls_warned"`
	Stalls       int `json:"stalls"`
	SafeWarned   int `json:"safe_warned"`
	Safe         int `json:"safe"`
}

// SquawkRow is one migration.
type SquawkRow struct {
	Path      string   `json:"path"`
	Expect    string   `json:"expect"`
	Interlock string   `json:"interlock"` // what Interlock saw
	OK        bool     `json:"interlock_ok"`
	Rules     []string `json:"rules"`      // every rule squawk raised, once each
	LockRules []string `json:"lock_rules"` // those in the config's lock list
}

// MigrationSQL writes w's migration as a deploy would run it: the
// lock_timeout setting first, a group inside BEGIN and COMMIT, every other
// statement on its own.
func MigrationSQL(w *workload.Workload) string {
	var b strings.Builder
	if v := w.Migration.Settings["lock_timeout"]; v != "" {
		fmt.Fprintf(&b, "SET lock_timeout = '%s';\n", v)
	}
	in := func(n int) bool { return slices.Contains(w.Migration.Group, n) }
	for i, s := range w.Migration.Statements {
		n := i + 1
		if in(n) && !in(n-1) {
			b.WriteString("BEGIN;\n")
		}
		sql := strings.TrimRight(strings.TrimSpace(s.SQL), ";")
		// A -- comment on the last line would swallow the semicolon and
		// merge the next statement into this one.
		if lines := strings.Split(sql, "\n"); strings.Contains(lines[len(lines)-1], "--") {
			fmt.Fprintf(&b, "%s\n;\n", sql)
		} else {
			fmt.Fprintf(&b, "%s;\n", sql)
		}
		if in(n) && !in(n+1) {
			b.WriteString("COMMIT;\n")
		}
	}
	return b.String()
}

func runSquawk(ctx context.Context, bin string, cases []corpus.Case, results []Case, lockRules []string) (*Squawk, error) {
	v, err := exec.CommandContext(ctx, bin, "--version").Output()
	if err != nil {
		return nil, fmt.Errorf("squawk --version: %w", err)
	}
	dir, err := os.MkdirTemp("", "interlock-squawk")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	sq := &Squawk{Version: strings.TrimSpace(string(v))}
	for i, c := range cases {
		path := filepath.Join(dir, fmt.Sprintf("%02d.sql", i))
		if err := os.WriteFile(path, []byte(MigrationSQL(c.Workload)), 0o644); err != nil {
			return nil, err
		}
		rules, err := lint(ctx, bin, path)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", c.Path, err)
		}
		row := SquawkRow{Path: c.Path, Expect: c.Workload.Expect, Interlock: results[i].Saw, OK: results[i].OK, Rules: rules}
		for _, r := range rules {
			if slices.Contains(lockRules, r) {
				row.LockRules = append(row.LockRules, r)
			}
		}
		warned := len(row.LockRules) > 0
		if row.Expect == "stall" {
			sq.Stalls++
			if warned {
				sq.StallsWarned++
			}
		} else {
			sq.Safe++
			if warned {
				sq.SafeWarned++
			}
		}
		sq.Rows = append(sq.Rows, row)
	}
	return sq, nil
}

// lint runs squawk on one file and returns the rules it raised, sorted and
// once each. squawk exits 1 when it finds something, so the exit status is
// not an error as long as its report reads.
func lint(ctx context.Context, bin, path string) ([]string, error) {
	out, err := exec.CommandContext(ctx, bin, "--reporter", "json", path).Output()
	var issues []struct {
		Rule    string `json:"rule_name"`
		Message string `json:"message"`
	}
	if len(strings.TrimSpace(string(out))) == 0 && err == nil {
		return nil, nil
	}
	if jerr := json.Unmarshal(out, &issues); jerr != nil {
		return nil, fmt.Errorf("squawk report: %w", errors.Join(err, jerr))
	}
	var rules []string
	for _, x := range issues {
		// squawk could not parse the file, so it judged nothing: that must
		// not read as "no lock warning".
		if x.Rule == "syntax-error" {
			return nil, fmt.Errorf("squawk could not parse %s: %s", path, x.Message)
		}
		if !slices.Contains(rules, x.Rule) {
			rules = append(rules, x.Rule)
		}
	}
	slices.Sort(rules)
	return rules, nil
}

// neverRaised returns the rules in want that no row raised.
func neverRaised(want []string, rows ...[]SquawkRow) []string {
	var out []string
	for _, rule := range want {
		raised := false
		for _, rs := range rows {
			raised = raised || slices.ContainsFunc(rs, func(r SquawkRow) bool { return slices.Contains(r.Rules, rule) })
		}
		if !raised {
			out = append(out, rule)
		}
	}
	return out
}
