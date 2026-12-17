package exec

import (
	"fmt"
	"slices"
	"sort"
)

// findCycles returns every elementary cycle in a wait-for graph, each as its
// sessions sorted by name, the list sorted and without repeats. Two
// sessions can deadlock with a third at the same moment (both wait on one
// session that then waits on both), and each such cycle is its own
// deadlock. The graphs are tiny (at most four sessions), so a plain search
// from every start node is enough: a cycle is recorded from its smallest
// node only, so each is found once.
func findCycles(waitsFor map[string][]string) [][]string {
	nodes := make([]string, 0, len(waitsFor))
	for n := range waitsFor {
		nodes = append(nodes, n)
	}
	sort.Strings(nodes)
	seen := map[string]bool{}
	var out [][]string
	for _, start := range nodes {
		var path []string
		on := map[string]bool{}
		var visit func(n string)
		visit = func(n string) {
			path = append(path, n)
			on[n] = true
			for _, m := range waitsFor[n] {
				switch {
				case m == start:
					c := append([]string(nil), path...)
					sort.Strings(c)
					if k := fmt.Sprint(c); !seen[k] {
						seen[k] = true
						out = append(out, c)
					}
				case m > start && !on[m]:
					visit(m)
				}
			}
			path = path[:len(path)-1]
			on[n] = false
		}
		visit(start)
	}
	slices.SortFunc(out, slices.Compare[[]string])
	return out
}
