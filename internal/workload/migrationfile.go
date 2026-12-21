package workload

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// setLockTimeoutRE matches SET [SESSION] lock_timeout = | TO value; the
// value is checked apart, the way PostgreSQL reads it.
var setLockTimeoutRE = regexp.MustCompile(`(?is)^SET\s+(?:SESSION\s+)?lock_timeout\s*(?:=|\s+TO)\s*(.*?)\s*$`)

// timeoutValueRE is a value PostgreSQL accepts for lock_timeout: a quoted
// string ('2s') or a bare whole number of milliseconds (2000). A bare 2s is
// a syntax error there, so a deploy would run the migration with no timeout.
var timeoutValueRE = regexp.MustCompile(`^(?:'([^']*)'|([0-9]+))$`)

// escapeStringRE finds an E'...' string, which the scanner does not read
// (a backslash can escape its quote), so a file holding one is refused
// rather than split in the wrong place.
var escapeStringRE = regexp.MustCompile(`(?i)(?:^|[^a-z0-9_$])e'`)

// readMigrationFile fills the migration from its file, when it names one.
func (w *Workload) readMigrationFile(dir string) error {
	m := &w.Migration
	if m.File == "" {
		return nil
	}
	if len(m.Statements) > 0 || len(m.Settings) > 0 || len(m.Group) > 0 {
		return fmt.Errorf("migration.file: leave out statements, settings and group; they come from the file")
	}
	if dir == "" {
		return fmt.Errorf("migration.file %s: only a workload loaded from a file can name one", m.File)
	}
	data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(m.File)))
	if err != nil {
		return fmt.Errorf("migration.file: %w", err)
	}
	got, err := MigrationFromSQL(string(data))
	if err != nil {
		return fmt.Errorf("migration.file %s: %w", m.File, err)
	}
	m.Settings, m.Statements, m.Group = got.Settings, got.Statements, got.Group
	m.File = "" // read; from here on the statements are the migration
	return nil
}

// MigrationFromSQL reads a migration script as a deploy would run it. SET
// lock_timeout before the first statement becomes the lock_timeout setting
// (the engine plays it as a step); one BEGIN ... COMMIT becomes the group;
// every other statement runs on its own, in its own transaction. Holds are
// left to be measured.
func MigrationFromSQL(sql string) (Migration, error) {
	var m Migration
	// Literal contents are blanked first, so 'e' or 'vitamin e' is not taken
	// for the start of one, and an E'...' inside a dollar-quoted body (which
	// splits correctly) is not seen.
	if code, _ := scanSQL(sql); escapeStringRE.MatchString(code) {
		return m, fmt.Errorf("escape strings (E'...') are not supported in a migration file: write the value with standard quoting")
	}
	open := false
	for _, stmt := range SplitStatements(sql) {
		code := strings.TrimSpace(WithoutComments(stmt))
		if v := setLockTimeoutRE.FindStringSubmatch(code); v != nil {
			if len(m.Statements) > 0 || open {
				return m, fmt.Errorf("SET lock_timeout must come before the first statement: the engine applies it to the whole migration")
			}
			val := timeoutValueRE.FindStringSubmatch(v[1])
			if val == nil {
				return m, fmt.Errorf("SET lock_timeout %s: write it quoted, as in '2s', or as a whole number of milliseconds (an unquoted unit is a syntax error in PostgreSQL)", v[1])
			}
			value := strings.TrimSpace(val[1])
			if val[2] != "" {
				// An unquoted number is an SQL integer, so 010 is ten.
				value = strings.TrimLeft(val[2], "0")
				if value == "" {
					value = "0"
				}
			}
			m.Settings = map[string]string{"lock_timeout": value}
			continue
		}
		switch transactionEffect(stmt) {
		case txnBegin:
			if open || len(m.Group) > 0 {
				return m, fmt.Errorf("only one BEGIN ... COMMIT block is supported")
			}
			// The engine opens the group's transaction itself, with no
			// options, so READ ONLY or an isolation level would be lost.
			switch strings.Join(words(code), " ") {
			case "BEGIN", "BEGIN WORK", "BEGIN TRANSACTION", "START TRANSACTION":
			default:
				return m, fmt.Errorf("%q: options on BEGIN are not supported in a migration file", code)
			}
			open = true
			continue
		case txnEnd:
			if twoPhase(stmt) {
				return m, fmt.Errorf("%q: two-phase commit is not supported (inside a transaction block PostgreSQL refuses it)", code)
			}
			if !open {
				return m, fmt.Errorf("%q without BEGIN", code)
			}
			if w := strings.Fields(strings.ToUpper(code)); w[0] == "ROLLBACK" || w[0] == "ABORT" {
				return m, fmt.Errorf("%q undoes the transaction; only a block that ends in COMMIT is supported", code)
			}
			if len(m.Group) == 0 {
				return m, fmt.Errorf("BEGIN ... COMMIT with nothing in it")
			}
			open = false
			continue
		case txnChain, txnSavepoint:
			return m, fmt.Errorf("%q is not supported in a migration file", code)
		}
		m.Statements = append(m.Statements, MigrationStmt{SQL: stmt})
		if open {
			m.Group = append(m.Group, len(m.Statements))
		}
	}
	switch {
	case open:
		return m, fmt.Errorf("BEGIN without COMMIT")
	case len(m.Statements) == 0:
		return m, fmt.Errorf("no statements")
	}
	return m, nil
}
