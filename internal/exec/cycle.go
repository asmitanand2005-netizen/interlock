package exec

import "sort"

// findCycle returns the sessions of one cycle in a wait-for graph (session ->
// sessions it waits for), sorted by name, or nil if the graph has none.
//
// It is a depth-first search with three colours: white (not visited), grey
// (on the current path) and black (finished). Reaching a grey node again means
// the path loops back on itself: a cycle. Nodes are visited in sorted order so
// the same graph always reports the same cycle.
func findCycle(waitsFor map[string][]string) []string {
	const (
		white = iota
		grey
		black
	)
	colour := map[string]int{}
	var path []string
	var found []string

	var visit func(n string) bool
	visit = func(n string) bool {
		colour[n] = grey
		path = append(path, n)
		next := append([]string(nil), waitsFor[n]...)
		sort.Strings(next)
		for _, m := range next {
			switch colour[m] {
			case grey:
				// The cycle is the part of the path from m to the end.
				for i := range path {
					if path[i] == m {
						found = append([]string(nil), path[i:]...)
						break
					}
				}
				return true
			case white:
				if visit(m) {
					return true
				}
			}
		}
		path = path[:len(path)-1]
		colour[n] = black
		return false
	}

	nodes := make([]string, 0, len(waitsFor))
	for n := range waitsFor {
		nodes = append(nodes, n)
	}
	sort.Strings(nodes)
	for _, n := range nodes {
		if colour[n] == white && visit(n) {
			sort.Strings(found)
			return found
		}
	}
	return nil
}
