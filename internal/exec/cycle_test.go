package exec

import (
	"reflect"
	"testing"
)

func TestFindCycle(t *testing.T) {
	cases := []struct {
		name  string
		graph map[string][]string
		want  []string
	}{
		{"empty", map[string][]string{}, nil},
		{"chain, no cycle", map[string][]string{"writer": {"migration"}, "migration": {"report"}}, nil},
		{"two-way", map[string][]string{"a": {"b"}, "b": {"a"}}, []string{"a", "b"}},
		{"three-way", map[string][]string{"c": {"a"}, "a": {"b"}, "b": {"c"}}, []string{"a", "b", "c"}},
		{"cycle plus a tail", map[string][]string{"w": {"a"}, "a": {"b"}, "b": {"a"}}, []string{"a", "b"}},
		{"diamond, no cycle", map[string][]string{"a": {"b", "c"}, "b": {"d"}, "c": {"d"}}, nil},
		{"self", map[string][]string{"a": {"a"}}, []string{"a"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := findCycle(c.graph); !reflect.DeepEqual(got, c.want) {
				t.Fatalf("findCycle = %v, want %v", got, c.want)
			}
		})
	}
}
