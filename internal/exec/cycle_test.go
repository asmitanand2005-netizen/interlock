package exec

import (
	"reflect"
	"testing"
)

func TestFindCycles(t *testing.T) {
	cases := []struct {
		name  string
		graph map[string][]string
		want  [][]string
	}{
		{"empty", map[string][]string{}, nil},
		{"chain, no cycle", map[string][]string{"writer": {"migration"}, "migration": {"report"}}, nil},
		{"two-way", map[string][]string{"a": {"b"}, "b": {"a"}}, [][]string{{"a", "b"}}},
		{"three-way", map[string][]string{"c": {"a"}, "a": {"b"}, "b": {"c"}}, [][]string{{"a", "b", "c"}}},
		{"cycle plus a tail", map[string][]string{"w": {"a"}, "a": {"b"}, "b": {"a"}}, [][]string{{"a", "b"}}},
		{"diamond, no cycle", map[string][]string{"a": {"b", "c"}, "b": {"d"}, "c": {"d"}}, nil},
		{"two cycles through one session", map[string][]string{"a": {"b"}, "m": {"b"}, "b": {"a", "m"}},
			[][]string{{"a", "b"}, {"b", "m"}}},
		{"two cycles, one repeated from each start", map[string][]string{"a": {"b", "c"}, "b": {"a", "c"}, "c": {"a"}},
			[][]string{{"a", "b"}, {"a", "b", "c"}, {"a", "c"}}},
		{"self", map[string][]string{"a": {"a"}}, [][]string{{"a"}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := findCycles(c.graph); !reflect.DeepEqual(got, c.want) {
				t.Fatalf("findCycles = %v, want %v", got, c.want)
			}
		})
	}
}

// When the poll misses a cycle, the deadlock errors still name theirs: each
// once, in order, and nothing from statements that were not deadlock
// victims.
func TestErrorCycles(t *testing.T) {
	finished := []Statement{
		{Step: "a.3", Deadlock: true, Cycle: []string{"a", "b"}},
		{Step: "b.3", Outcome: Done},
		{Step: "c.2", Deadlock: true, Cycle: []string{"a", "b"}},
		{Step: "d.1", Deadlock: true, Cycle: []string{"c", "migration"}},
		{Step: "e.1", Deadlock: true},
	}
	got := errorCycles(finished)
	want := [][]string{{"a", "b"}, {"c", "migration"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if errorCycles(nil) != nil {
		t.Error("cycles from nothing")
	}
}
