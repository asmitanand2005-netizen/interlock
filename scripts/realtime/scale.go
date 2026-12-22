package main

import (
	"fmt"
	"regexp"
	"strconv"

	"github.com/asmitanand2005-netizen/interlock/internal/workload"
)

// layout is where the rows that scale adds go.
type layout int

const (
	// above numbers the rows 1 to n, so a table keeps only positive values.
	above layout = iota
	// below keeps the last number and adds the new ones under 1, for a
	// workload whose app inserts keys just above the last one.
	below
)

var seriesRE = regexp.MustCompile(`(?i)\bgenerate_series\s*\(\s*1\s*,\s*(\d+)\s*\)`)

// scale grows each table that setup fills from one generate_series(1, n) to
// rows rows, and says how many it grew. A statement with two series is left
// alone, since their product would be far more.
func scale(setup string, rows int, l layout) (string, int) {
	grown, out := 0, ""
	for _, st := range workload.SplitStatements(setup) {
		if m := seriesRE.FindAllStringSubmatch(st, -1); len(m) == 1 {
			if last, err := strconv.Atoi(m[0][1]); err == nil && last < rows {
				from, to := 1, rows
				if l == below {
					from, to = last-rows+1, last
				}
				st = seriesRE.ReplaceAllLiteralString(st, fmt.Sprintf("generate_series(%d, %d)", from, to))
				grown++
			}
		}
		out += st + ";\n"
	}
	return out, grown
}
