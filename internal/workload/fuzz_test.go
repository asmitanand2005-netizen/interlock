package workload

import (
	"strings"
	"testing"
)

// FuzzParse feeds random bytes to the loader. Whatever the input, Parse must
// not panic, and anything it accepts must compile into a plan that keeps the
// loader's promises: unique step IDs, one step per app statement, the right
// number of migration steps, and no empty SQL.
//
// `go test` runs only the seed inputs below. To search for new failures:
// make fuzz (or go test -fuzz=FuzzParse ./internal/workload).
func FuzzParse(f *testing.F) {
	f.Add([]byte(example))
	f.Add([]byte("name: x\nsessions:\n  a:\n    statements: [BEGIN, SELECT 1, COMMIT]\n"))
	f.Add([]byte("name: x\nmigration:\n  statements:\n    - sql: CREATE INDEX i ON t (a)\n      hold: long\n    - sql: ALTER TABLE t ADD COLUMN b int\n    - sql: ALTER TABLE t ADD COLUMN c int\n  group: [2, 3]\nsessions:\n  a:\n    statements: [\"INSERT INTO t VALUES (1)\"]\n"))
	f.Add([]byte("name: x\nsessions:\n  a:\n    statements: [\"/* c */ BEGIN\", \"SELECT ';'\", \"-- x\\nCOMMIT\"]\n"))
	f.Add([]byte("name: [unterminated"))

	f.Fuzz(func(t *testing.T, data []byte) {
		w, err := Parse(data)
		if err != nil {
			return
		}
		p, err := Compile(w)
		if err != nil {
			t.Fatalf("Parse accepted a workload that Compile rejects: %v", err)
		}
		seen := map[string]bool{}
		counts := map[string]int{}
		for _, sp := range p.Sessions {
			for _, st := range sp.Steps {
				if seen[st.ID] {
					t.Fatalf("duplicate step ID %q", st.ID)
				}
				seen[st.ID] = true
				if strings.TrimSpace(st.SQL) == "" {
					t.Fatalf("step %s has no SQL", st.ID)
				}
				if st.Session != sp.Name || !strings.HasPrefix(st.ID, sp.Name+".") {
					t.Fatalf("step %s filed under session %s", st.ID, sp.Name)
				}
				counts[sp.Name]++
			}
		}
		for name, s := range w.Sessions {
			if counts[name] != len(s.Statements) {
				t.Fatalf("session %s: %d steps for %d statements", name, counts[name], len(s.Statements))
			}
		}
		if want := expectedMigrationSteps(w.Migration); counts[MigrationSession] != want {
			t.Fatalf("migration: %d steps, want %d", counts[MigrationSession], want)
		}
	})
}

// expectedMigrationSteps counts migration steps independently of Compile:
// one per statement, two more per long statement outside a group, and two
// more for the group's BEGIN and COMMIT.
func expectedMigrationSteps(m Migration) int {
	n := len(m.Statements)
	inGroup := map[int]bool{}
	for _, g := range m.Group {
		inGroup[g] = true
	}
	if len(m.Group) > 0 {
		n += 2
	}
	for i, s := range m.Statements {
		if !inGroup[i+1] && holdOf(s) == HoldLong {
			n += 2
		}
	}
	return n
}

// FuzzScanSQL checks the SQL scanner on random text: no panic, and its
// answers agree with each other.
func FuzzScanSQL(f *testing.F) {
	for _, s := range []string{
		"COMMIT", "/* a /* b */ c */ BEGIN", "SELECT 'x;y'; SELECT 2", "$a$ ; $a$", `"q;"`, "-- c\n;", "'unterminated", "$$",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, sql string) {
		code, n := scanSQL(sql)
		if n < 0 || n > strings.Count(code, ";")+1 {
			t.Fatalf("%q: %d statements but %d top-level semicolons", sql, n, strings.Count(code, ";"))
		}
		if k := keyword(sql); k != strings.ToUpper(k) {
			t.Fatalf("keyword %q not upper case", k)
		}
		if err := checkSingle("s", sql); (err == nil) != (n == 1) {
			t.Fatalf("checkSingle disagrees with the count %d: %v", n, err)
		}
		_ = IsConcurrently(sql)
		_ = GuessHold(sql)
	})
}
