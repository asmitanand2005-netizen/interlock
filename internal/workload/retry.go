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
	concurrentNameRE     = regexp.MustCompile(`(?i)^\s*CREATE\s+(?:UNIQUE\s+)?INDEX\s+CONCURRENTLY\s+(?:IF\s+NOT\s+EXISTS\s+)?("(?:[^"]|"")+"|[A-Za-z_][\w$]*(?:\.[A-Za-z_][\w$]*)?)\s+ON\b`)
)

func isCreateIndexConcurrently(sql string) bool {
	code, _ := scanSQL(sql)
	return createConcurrentlyRE.MatchString(code)
}

// concurrentIndexName returns the index name of a CREATE INDEX CONCURRENTLY,
// or "" if the statement does not name one.
func concurrentIndexName(sql string) string {
	// Comments removed but literals kept: a "quoted" name must survive.
	m := concurrentNameRE.FindStringSubmatch(strings.TrimSpace(WithoutComments(sql)))
	if m == nil {
		return ""
	}
	return m[1]
}

// CleanupStep returns the step that must run before retrying st, if any: for
// a CREATE INDEX CONCURRENTLY, a DROP INDEX CONCURRENTLY IF EXISTS of its
// index. The step has ID "<st.ID>.cleanup" and shares st's unit.
func CleanupStep(st Step) (Step, bool) {
	if !isCreateIndexConcurrently(st.SQL) {
		return Step{}, false
	}
	name := concurrentIndexName(st.SQL)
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
