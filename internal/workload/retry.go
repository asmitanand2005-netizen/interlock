package workload

import (
	"regexp"
	"strings"
)

// A CREATE INDEX CONCURRENTLY that fails part-way (cancelled while it waits
// for older transactions, for example) leaves an INVALID index behind, and
// running the same statement again would fail with "already exists". So its
// retry starts with a cleanup step that drops the leftover index.

var (
	createConcurrentlyRE = regexp.MustCompile(`(?i)^\s*CREATE\s+(UNIQUE\s+)?INDEX\s+CONCURRENTLY\b`)
	// The index name, then the table after ON, which may be schema
	// qualified. An index name itself cannot be qualified: PostgreSQL puts
	// the index in its table's schema.
	concurrentNameRE = regexp.MustCompile(`(?i)^\s*CREATE\s+(?:UNIQUE\s+)?INDEX\s+CONCURRENTLY\s+(?:IF\s+NOT\s+EXISTS\s+)?(` + identRE + `)\s+ON\s+(?:ONLY\s+)?(?:(` + identRE + `)\s*\.\s*)?(?:` + identRE + `)`)
	// Statements whose cancelled attempt leaves state a plain retry trips on.
	noRetryConcurrentlyRE = regexp.MustCompile(`^REINDEX .*CONCURRENTLY|DETACH PARTITION .*CONCURRENTLY`)
)

// identRE is one SQL identifier: quoted (with "" for a quote) or plain.
const identRE = `"(?:[^"]|"")+"|[\p{L}_][\p{L}\p{N}_$]*`

func isCreateIndexConcurrently(sql string) bool {
	code, _ := scanSQL(sql)
	return createConcurrentlyRE.MatchString(code)
}

// concurrentIndexName returns the index name of a CREATE INDEX CONCURRENTLY,
// qualified with its table's schema when the table is qualified, or "" if
// the statement does not name the index.
func concurrentIndexName(sql string) string {
	// Comments removed but literals kept: a "quoted" name must survive.
	m := concurrentNameRE.FindStringSubmatch(strings.TrimSpace(WithoutComments(sql)))
	if m == nil {
		return ""
	}
	if m[2] != "" {
		return m[2] + "." + m[1]
	}
	return m[1]
}

// ConcurrentIndex returns the index a CREATE INDEX CONCURRENTLY builds, as a
// name to_regclass and DROP INDEX accept, or "" for any other statement.
func ConcurrentIndex(sql string) string {
	if !isCreateIndexConcurrently(sql) {
		return ""
	}
	return concurrentIndexName(sql)
}

// CleanupStep returns the step that drops what a failed attempt of st left
// behind: for a CREATE INDEX CONCURRENTLY, a DROP INDEX CONCURRENTLY IF
// EXISTS of its index. The step has ID "<st.ID>.cleanup" and shares st's
// unit. The executor queues it only when the index did not exist before the
// failed attempt, so an index from setup is never dropped.
func CleanupStep(st Step) (Step, bool) {
	name := ConcurrentIndex(st.SQL)
	if name == "" {
		return Step{}, false
	}
	return Step{
		ID:      st.ID + ".cleanup",
		Session: st.Session,
		SQL:     "DROP INDEX CONCURRENTLY IF EXISTS " + name,
		Kind:    KindSingle,
		Unit:    st.Unit,
		Hold:    HoldBrief,
	}, true
}
