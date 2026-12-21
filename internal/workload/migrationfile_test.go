package workload

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestSplitStatements(t *testing.T) {
	sql := `-- header; not a statement
SET lock_timeout = '2s';
ALTER TABLE a ADD COLUMN note text DEFAULT 'x; y';  -- trailing; comment
/* a; block */ CREATE FUNCTION f() RETURNS int LANGUAGE sql AS $$ SELECT 1; $$;
SELECT ";" FROM a
`
	want := []string{
		"-- header; not a statement\nSET lock_timeout = '2s'",
		"ALTER TABLE a ADD COLUMN note text DEFAULT 'x; y'",
		"-- trailing; comment\n/* a; block */ CREATE FUNCTION f() RETURNS int LANGUAGE sql AS $$ SELECT 1; $$",
		`SELECT ";" FROM a`,
	}
	if got := SplitStatements(sql); !slices.Equal(got, want) {
		t.Errorf("got %q\nwant %q", got, want)
	}
	if got := SplitStatements("-- nothing\n;;  /* here */ ;"); len(got) != 0 {
		t.Errorf("comments only: %q", got)
	}
}

func TestMigrationFromSQL(t *testing.T) {
	m, err := MigrationFromSQL(`SET lock_timeout TO '2s';
ALTER TABLE a ADD COLUMN x int;
BEGIN;
ALTER TABLE a ADD COLUMN y int;
ALTER TABLE b ADD COLUMN z int;
COMMIT;
CREATE INDEX CONCURRENTLY a_x ON a (x);
`)
	if err != nil {
		t.Fatal(err)
	}
	if m.Settings["lock_timeout"] != "2s" || len(m.Statements) != 4 || !slices.Equal(m.Group, []int{2, 3}) {
		t.Errorf("%+v", m)
	}
	if m.Statements[3].SQL != "CREATE INDEX CONCURRENTLY a_x ON a (x)" || m.Statements[0].Hold != "" {
		t.Errorf("statements %+v", m.Statements)
	}
	for name, sql := range map[string]string{
		"timeout late":   "ALTER TABLE a ADD COLUMN x int; SET lock_timeout = '2s';",
		"two groups":     "BEGIN; ALTER TABLE a ADD COLUMN x int; COMMIT; BEGIN; ALTER TABLE a ADD COLUMN y int; COMMIT;",
		"open":           "BEGIN; ALTER TABLE a ADD COLUMN x int;",
		"stray commit":   "ALTER TABLE a ADD COLUMN x int; COMMIT;",
		"empty group":    "BEGIN; COMMIT; ALTER TABLE a ADD COLUMN x int;",
		"savepoint":      "BEGIN; SAVEPOINT s; ALTER TABLE a ADD COLUMN x int; COMMIT;",
		"no statements":  "-- nothing here\n",
		"timeout inside": "BEGIN; SET lock_timeout = '2s'; ALTER TABLE a ADD COLUMN x int; COMMIT;",
		"bare unit":      "SET lock_timeout = 2s; ALTER TABLE a ADD COLUMN x int;",
		"read only":      "BEGIN READ ONLY; ALTER TABLE a ADD COLUMN x int; COMMIT;",
		"isolation":      "START TRANSACTION ISOLATION LEVEL SERIALIZABLE; ALTER TABLE a ADD COLUMN x int; COMMIT;",
		"vertical tab":   "BEGIN\vWORK; ALTER TABLE a ADD COLUMN x int; COMMIT;",
		"rollback":       "BEGIN; ALTER TABLE a ADD COLUMN x int; ROLLBACK;",
		"abort":          "BEGIN; ALTER TABLE a ADD COLUMN x int; ABORT;",
		"escape string":  "ALTER TABLE a ADD COLUMN x text DEFAULT E'it\\'s; here';",
	} {
		if _, err := MigrationFromSQL(sql); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// A workload can name its migration's file, read relative to itself, and
// then gets the same migration as one that lists it.
func TestLoadReadsTheMigrationFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "migrations"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "migrations", "0001.sql"), []byte("SET lock_timeout = '2s';\nALTER TABLE orders ADD COLUMN status text;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	body := "version: 1\nname: w\nsetup: CREATE TABLE orders (id int)\nmigration:\n  file: %s\n  retry: 3\nsessions:\n  report:\n    statements: [SELECT 1]\n"
	write := func(name, file string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(strings.Replace(body, "%s", file, 1)), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	w, err := Load(write("ok.yaml", "migrations/0001.sql"))
	if err != nil {
		t.Fatal(err)
	}
	if m := w.Migration; m.Settings["lock_timeout"] != "2s" || m.Retry != 3 || len(m.Statements) != 1 || m.Statements[0].SQL != "ALTER TABLE orders ADD COLUMN status text" || m.File != "" {
		t.Errorf("%+v", m)
	}
	if _, err := Load(write("missing.yaml", "migrations/none.sql")); err == nil {
		t.Error("a missing migration file was accepted")
	}
	both := strings.Replace(body, "  retry: 3\n", "  retry: 3\n  statements:\n    - sql: ALTER TABLE orders ADD COLUMN x int\n", 1)
	p := filepath.Join(dir, "both.yaml")
	if err := os.WriteFile(p, []byte(strings.Replace(both, "%s", "migrations/0001.sql", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(p); err == nil || !strings.Contains(err.Error(), "leave out statements") {
		t.Errorf("file and statements both: %v", err)
	}
	if _, err := Parse([]byte(strings.Replace(body, "%s", "migrations/0001.sql", 1))); err == nil {
		t.Error("Parse with no folder read a migration file")
	}
}

// A workload that holds both a file name and statements, as a hand-written
// reproduction might, is refused wherever it is validated.
func TestValidateRefusesFileAndStatements(t *testing.T) {
	w := &Workload{Version: 1, Name: "w",
		Migration: Migration{File: "0001.sql", Statements: []MigrationStmt{{SQL: "ALTER TABLE a ADD COLUMN x int"}}},
		Sessions:  map[string]Session{"a": {Statements: []string{"SELECT 1"}}}}
	if err := w.Validate(); err == nil || !strings.Contains(err.Error(), "not both") {
		t.Errorf("got %v", err)
	}
}

// The timeout is read the way PostgreSQL reads it: a quoted string, or a bare
// whole number of milliseconds.
func TestMigrationFromSQLReadsTheTimeoutAsPostgresDoes(t *testing.T) {
	for sql, want := range map[string]string{
		"SET lock_timeout = '2s'; ALTER TABLE a ADD COLUMN x int;":         "2s",
		"SET lock_timeout TO '500ms'; ALTER TABLE a ADD COLUMN x int;":     "500ms",
		"SET SESSION lock_timeout = 3000; ALTER TABLE a ADD COLUMN x int;": "3000",
	} {
		m, err := MigrationFromSQL(sql)
		if err != nil || m.Settings["lock_timeout"] != want {
			t.Errorf("%q: %v, %v; want %s", sql, m.Settings, err, want)
		}
	}
	// Only a real escape string is refused: not a comment that mentions one,
	// not an ordinary string that ends in e, not one inside a dollar-quoted
	// body, which splits correctly.
	for _, sql := range []string{
		"-- no E'...' here\nALTER TABLE a ADD COLUMN x int;",
		"ALTER TABLE t ADD COLUMN grade text DEFAULT 'e';",
		"COMMENT ON TABLE t IS 'vitamin e';",
		"CREATE FUNCTION f() RETURNS text LANGUAGE sql AS $$ SELECT E'a' $$;",
	} {
		if _, err := MigrationFromSQL(sql); err != nil {
			t.Errorf("%q: %v", sql, err)
		}
	}
}

// BEGIN with no options, in any of its spellings, opens the group.
func TestMigrationFromSQLAcceptsPlainBegin(t *testing.T) {
	for _, begin := range []string{"BEGIN", "begin work", "BEGIN TRANSACTION", "START   TRANSACTION", "BEGIN\fWORK"} {
		m, err := MigrationFromSQL(begin + "; ALTER TABLE a ADD COLUMN x int; COMMIT;")
		if err != nil || len(m.Group) != 1 {
			t.Errorf("%q: %+v, %v", begin, m, err)
		}
	}
}

// Whitespace is PostgreSQL 16's: form feed separates words, vertical tab is
// not whitespace at all (the server refuses it), and COMMIT spelled with a
// form feed still closes the block.
func TestPostgresWhitespace(t *testing.T) {
	if got := SplitStatements("SELECT 1;\v"); len(got) != 2 || got[1] != "\v" {
		t.Errorf("a trailing vertical tab is a statement to PostgreSQL: %q", got)
	}
	if got := SplitStatements("SELECT 1;\f"); len(got) != 1 {
		t.Errorf("a trailing form feed is whitespace: %q", got)
	}
	if m, err := MigrationFromSQL("BEGIN; ALTER TABLE a ADD COLUMN x int; COMMIT\fWORK;"); err != nil || len(m.Group) != 1 {
		t.Errorf("COMMIT with a form feed: %+v, %v", m, err)
	}
}

// An unquoted lock_timeout in a file is an SQL integer, so a leading zero
// changes nothing (PostgreSQL gives 10ms for 010); quoted, it is refused,
// since the setting's own parser would read it as octal.
func TestFileTimeoutLeadingZero(t *testing.T) {
	m, err := MigrationFromSQL("SET lock_timeout = 010; ALTER TABLE a ADD COLUMN x int;")
	if err != nil || m.Settings["lock_timeout"] != "10" {
		t.Errorf("unquoted 010: %v, %v", m.Settings, err)
	}
	w := &Workload{Version: Version, Name: "x", Migration: Migration{Settings: map[string]string{"lock_timeout": "010"}, Statements: []MigrationStmt{{SQL: "ALTER TABLE a ADD COLUMN x int"}}},
		Sessions: map[string]Session{"a": {Statements: []string{"SELECT 1"}}}}
	if err := w.Validate(); err == nil {
		t.Error("quoted '010' accepted")
	}
}

// COMMIT PREPARED is not a COMMIT: in a migration file it is refused, not
// read as the end of the block.
func TestFileCommitPrepared(t *testing.T) {
	if _, err := MigrationFromSQL("BEGIN; ALTER TABLE a ADD COLUMN x int; COMMIT PREPARED 'p';"); err == nil || !strings.Contains(err.Error(), "two-phase") {
		t.Errorf("got %v", err)
	}
}
