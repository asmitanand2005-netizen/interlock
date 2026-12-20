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

// expectedMigrationSteps counts migration steps without Compile's helpers:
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
		hold := s.Hold
		if hold == "" {
			hold = GuessHold(s.SQL)
		}
		if !inGroup[i+1] && hold == HoldLong {
			n += 2
		}
	}
	return n
}

// FuzzScanSQL checks the SQL scanner on random text. Beyond "no panic", the
// property is that text hidden in a comment, a string literal or a dollar
// quote never changes the answer: SELECT 1 followed by any hidden text is
// still one SELECT statement, and never CONCURRENTLY.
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
		_ = NoTransaction(sql)
		_ = GuessHold(sql)

		hidden := []string{
			"SELECT 1 -- " + strings.NewReplacer("\n", " ", "\r", " ").Replace(sql),
			"SELECT 1 /* " + strings.ReplaceAll(sql, "*", "") + " */", // no * left, so no */ can end it early
			"SELECT '" + strings.ReplaceAll(sql, "'", "''") + "'",
			`SELECT "` + strings.ReplaceAll(sql, `"`, `""`) + `"`,
		}
		if !strings.Contains(sql, "$q$") {
			hidden = append(hidden, "SELECT $q$"+sql+"$q$")
		}
		for _, h := range hidden {
			if _, n := scanSQL(h); n != 1 || keyword(h) != "SELECT" || NoTransaction(h) {
				t.Fatalf("hidden text changed the answer for %q: %d statements, keyword %q, concurrently %v",
					h, n, keyword(h), NoTransaction(h))
			}
		}
	})
}

// FuzzSplitStatements checks the splitter a migration file is read with.
// Whatever the script, each piece is one statement by the scanner's own
// count, non-empty and trimmed, the pieces come in the script's order, and
// there are as many as the scanner counts statements.
func FuzzSplitStatements(f *testing.F) {
	for _, s := range []string{
		"SET lock_timeout = '2s'; ALTER TABLE a ADD COLUMN x int;",
		"-- h;\nSELECT 1; /* a; */ SELECT 2",
		"CREATE FUNCTION f() RETURNS int LANGUAGE sql AS $$ SELECT 1; $$; SELECT 3",
		`SELECT ";"; SELECT 'x;y'`, "'unterminated; x", ";;;", "",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, sql string) {
		pieces := SplitStatements(sql)
		if _, n := scanSQL(sql); len(pieces) != n {
			t.Fatalf("%q: %d pieces, but the scanner counts %d statements: %q", sql, len(pieces), n, pieces)
		}
		at := 0
		for _, p := range pieces {
			if p == "" || p != strings.Trim(p, sqlSpace) {
				t.Fatalf("%q: piece %q is empty or untrimmed", sql, p)
			}
			if _, n := scanSQL(p); n != 1 {
				t.Fatalf("%q: piece %q holds %d statements", sql, p, n)
			}
			i := strings.Index(sql[at:], p)
			if i < 0 {
				t.Fatalf("%q: piece %q is not in the script after offset %d", sql, p, at)
			}
			at += i + len(p)
		}
	})
}
