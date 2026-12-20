package workload

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// setLockTimeoutRE matches SET [SESSION] lock_timeout = | TO value.
var setLockTimeoutRE = regexp.MustCompile(`(?is)^SET\s+(?:SESSION\s+)?lock_timeout\s*(?:=|\s+TO)\s*'?([^';]+?)'?$`)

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
	open := false
	for _, stmt := range SplitStatements(sql) {
		code := strings.TrimSpace(WithoutComments(stmt))
		if v := setLockTimeoutRE.FindStringSubmatch(code); v != nil {
			if len(m.Statements) > 0 || open {
				return m, fmt.Errorf("SET lock_timeout must come before the first statement: the engine applies it to the whole migration")
			}
			m.Settings = map[string]string{"lock_timeout": strings.TrimSpace(v[1])}
			continue
		}
		switch transactionEffect(stmt) {
		case txnBegin:
			if open || len(m.Group) > 0 {
				return m, fmt.Errorf("only one BEGIN ... COMMIT block is supported")
			}
			open = true
			continue
		case txnEnd:
			if !open {
				return m, fmt.Errorf("COMMIT without BEGIN")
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
