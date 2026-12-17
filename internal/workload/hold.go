package workload

import (
	"regexp"
	"strings"
)

// GuessHold guesses from the statement text whether a migration statement
// holds its lock for an instant (brief) or for a scan, rewrite or build
// (long). It is a fallback for hand-written workloads only: catalog fixtures
// state hold explicitly, because the guess cannot see context. For example
// SET NOT NULL skips its scan when a validated CHECK (col IS NOT NULL)
// already exists, so the right answer there is brief, but this guess says
// long.
func GuessHold(sql string) string {
	s := Normalize(sql)
	switch {
	case noTransactionRE.MatchString(s):
		return HoldBrief // runs as one plain step outside any transaction
	case strings.HasPrefix(s, "CREATE INDEX"), strings.HasPrefix(s, "CREATE UNIQUE INDEX"):
		return HoldLong // builds the index while holding SHARE
	case strings.HasPrefix(s, "VACUUM FULL"), strings.HasPrefix(s, "CLUSTER"),
		strings.HasPrefix(s, "REFRESH MATERIALIZED VIEW"), strings.HasPrefix(s, "REINDEX"):
		// REFRESH ... CONCURRENTLY included: it runs the view's query under
		// EXCLUSIVE and keeps that lock until COMMIT.
		return HoldLong
	case !strings.HasPrefix(s, "ALTER TABLE"):
		return HoldBrief
	case strings.Contains(s, " NOT VALID"):
		return HoldBrief // skips the scan; validation comes later
	case strings.Contains(s, "VALIDATE CONSTRAINT"):
		return HoldLong // scans the table (under SHARE UPDATE EXCLUSIVE)
	case strings.Contains(s, "SET TABLESPACE"), strings.Contains(s, "SET LOGGED"), strings.Contains(s, "SET UNLOGGED"):
		return HoldLong // copies or rewrites the table
	case typeChangeRE.MatchString(s):
		return HoldLong // ALTER COLUMN ... TYPE rewrites the table
	case strings.Contains(s, "SET NOT NULL"):
		return HoldLong // scans every row
	case addConstraintRE.MatchString(s):
		return HoldLong // a validating constraint scans the table
	case strings.Contains(s, "ADD COLUMN") && strings.Contains(s, "DEFAULT") && volatileRE.MatchString(s):
		return HoldLong // a volatile default forces a rewrite
	case strings.Contains(s, "ADD COLUMN") && rewritingColumnRE.MatchString(s):
		return HoldLong // fills every row, or builds an index
	default:
		return HoldBrief
	}
}

var (
	spaceRE         = regexp.MustCompile(`\s+`)
	typeChangeRE    = regexp.MustCompile(`ALTER (COLUMN )?\S+ (SET DATA )?TYPE `)
	addConstraintRE = regexp.MustCompile(`ADD (CONSTRAINT \S+ )?(CHECK|FOREIGN KEY|UNIQUE|PRIMARY KEY|EXCLUDE)`)
	// serial and identity columns fill every row from a sequence; GENERATED
	// ... STORED computes every row; PRIMARY KEY and UNIQUE build an index.
	rewritingColumnRE = regexp.MustCompile(`\b(SMALLSERIAL|BIGSERIAL|SERIAL|SERIAL2|SERIAL4|SERIAL8|GENERATED|PRIMARY KEY|UNIQUE)\b`)
	volatileRE        = regexp.MustCompile(`CLOCK_TIMESTAMP\(|RANDOM\(|GEN_RANDOM_UUID\(|NEXTVAL\(|TIMEOFDAY\(`)
)

// IsVolatileDefault reports whether sql adds a column whose default is a
// volatile function call, which makes PostgreSQL rewrite the table. A
// constant default has been metadata only since PostgreSQL 11.
func IsVolatileDefault(sql string) bool {
	s := Normalize(sql)
	return strings.Contains(s, "ADD COLUMN") && strings.Contains(s, "DEFAULT") && volatileRE.MatchString(s)
}

// Normalize upper-cases sql, drops its comments and the contents of its
// literals, and collapses whitespace, so rules can match on keywords.
func Normalize(sql string) string {
	sql, _ = scanSQL(sql) // drop comments and literal contents
	return strings.TrimSpace(spaceRE.ReplaceAllString(strings.ToUpper(sql), " "))
}
