package workload

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const located = `version: 1
name: lines
setup: CREATE TABLE t (id int)
migration:
  settings: {lock_timeout: 2s}
  retry: 1
  statements:
    - sql: ALTER TABLE t ADD COLUMN a int
    - sql: ALTER TABLE t ADD COLUMN b int
sessions:
  app:
    statements:
      - BEGIN
      - SELECT 1
      - COMMIT
assert:
  - SELECT true
`

// Every kind of error names the line it is about.
func TestErrorsNameTheirLine(t *testing.T) {
	for _, c := range []struct {
		name, from, to string
		line           int
		want           string
	}{
		{"unknown field", "  retry: 1", "  retri: 1", 6, "field retri not found"},
		{"migration statement", "ADD COLUMN b int", "ADD COLUMN b int\n      hold: forever", 9, "migration statement 2"},
		{"session statement", "      - SELECT 1\n", "      - BEGIN\n", 14, "session app statement 2: BEGIN inside"},
		{"session ends open", "      - COMMIT\n", "      - SELECT 2\n", 11, "session app ends inside an open transaction"},
		{"setting", "{lock_timeout: 2s}", "{lock_timeout: 2s, statement_timeout: 1s}", 5, "statement_timeout is a real timer"},
		{"retry", "  retry: 1", "  retry: -1", 6, "migration.retry"},
		{"assert", "  - SELECT true", "  - SELECT 1; SELECT 2", 17, "assert 1"},
		{"version", "version: 1", "version: 2", 1, "version 2"},
		{"no version", "version: 1\n", "", 1, "version is required"},
		{"expect", "assert:", "expect: maybe\nassert:", 16, "expect \"maybe\""},
		{"session named name", "  app:\n    statements:\n      - BEGIN\n      - SELECT 1\n      - COMMIT\n",
			"  name:\n    statements:\n      - BEGIN\n      - SELECT 1\n", 11, "session name ends inside"},
		{"two yaml errors", "  retry: 1", "  retry: x\n  retri: 1", 6, "cannot unmarshal"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if !strings.Contains(located, c.from) {
				t.Fatalf("fixture has no %q", c.from)
			}
			src := strings.Replace(located, c.from, c.to, 1)
			_, err := Parse([]byte(src))
			var le *LineError
			if !errors.As(err, &le) || le.Line != c.line || !strings.Contains(le.Msg, c.want) {
				t.Fatalf("err = %v, want line %d with %q", err, c.line, c.want)
			}
			path := filepath.Join(t.TempDir(), "w.yaml")
			if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := Load(path); err == nil || !strings.HasPrefix(err.Error(), fmt.Sprintf("%s:%d: ", path, c.line)) {
				t.Fatalf("Load error = %v, want it to start with %s:%d: ", err, path, c.line)
			}
		})
	}
	if _, err := Parse([]byte(located)); err != nil {
		t.Fatalf("the fixture itself: %v", err)
	}
}
