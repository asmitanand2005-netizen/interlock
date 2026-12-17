package workload

import (
	"regexp"
	"strings"
	"unicode/utf8"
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
	concurrentNameRE = regexp.MustCompile(`(?i)^\s*CREATE\s+(?:UNIQUE\s+)?INDEX\s+CONCURRENTLY\s+(?:IF\s+NOT\s+EXISTS\s+)?(` + identRE + `)\s+ON\s+(?:ONLY\s+)?(?:(` + identRE + `)\s*\.\s*)?(` + identRE + `)`)
	// Statements whose cancelled attempt leaves state a plain retry trips on.
	noRetryConcurrentlyRE = regexp.MustCompile(`^REINDEX .*CONCURRENTLY|DETACH PARTITION .*CONCURRENTLY`)
)

// identRE is one SQL identifier: quoted (with "" for a quote) or plain. A
// plain one starts with a letter, _ or any non-ASCII character and goes on
// with those, digits and $, as PostgreSQL's lexer reads it.
const identRE = `"(?:[^"]|"")+"|[A-Za-z_\x{80}-\x{10FFFF}][A-Za-z0-9_$\x{80}-\x{10FFFF}]*`

// IndexTarget is what a CREATE INDEX CONCURRENTLY builds.
type IndexTarget struct {
	// Table is the table as written, schema included when given, ready for
	// to_regclass: "orders", "app.orders", "\"Odd\".orders".
	Table string
	// Index is the index's name as PostgreSQL stores it: quotes removed, or
	// folded to lower case when unquoted, and cut to 63 bytes.
	Index string
	// written is the index name qualified with the table's schema as
	// written, the best name available without asking the database.
	written string
}

func isCreateIndexConcurrently(sql string) bool {
	code, _ := scanSQL(sql)
	return createConcurrentlyRE.MatchString(code)
}

// ConcurrentIndex returns what a CREATE INDEX CONCURRENTLY builds; ok is
// false for any other statement, and for one that does not name its index.
func ConcurrentIndex(sql string) (t IndexTarget, ok bool) {
	if !isCreateIndexConcurrently(sql) {
		return IndexTarget{}, false
	}
	// Comments removed but literals kept: a "quoted" name must survive.
	m := concurrentNameRE.FindStringSubmatch(strings.TrimSpace(WithoutComments(sql)))
	if m == nil {
		return IndexTarget{}, false
	}
	t = IndexTarget{Table: m[3], Index: identName(m[1]), written: m[1]}
	if m[2] != "" {
		t.Table = m[2] + "." + m[3]
		t.written = m[2] + "." + m[1]
	}
	return t, true
}

// identName turns an identifier as written into the name PostgreSQL stores:
// a quoted one loses its quotes (and "" becomes "), a plain one is folded to
// lower case (ASCII only, as PostgreSQL does), and either is cut to 63 bytes.
func identName(ident string) string {
	if strings.HasPrefix(ident, `"`) {
		ident = strings.ReplaceAll(ident[1:len(ident)-1], `""`, `"`)
	} else {
		ident = strings.Map(func(r rune) rune {
			if r >= 'A' && r <= 'Z' {
				return r + ('a' - 'A')
			}
			return r
		}, ident)
	}
	const maxIdent = 63 // NAMEDATALEN - 1
	if len(ident) > maxIdent {
		// Cut at a character boundary: back up while the first byte cut off
		// continues the character before it.
		n := maxIdent
		for n > 0 && !utf8.RuneStart(ident[n]) {
			n--
		}
		ident = ident[:n]
	}
	return ident
}

// QuoteIdent quotes a name for SQL, doubling any quote inside it.
func QuoteIdent(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

// CleanupStep returns the step that drops what a failed attempt of st left
// behind: for a CREATE INDEX CONCURRENTLY, a DROP INDEX CONCURRENTLY IF
// EXISTS of its index. schema is the schema the executor found the index's
// table in; the index is then named exactly there. With schema "" (a
// report that has no database to ask) the name is the one written in the
// statement. The step has ID "<st.ID>.cleanup" and shares st's unit. The
// executor queues it only when no relation of the index's name existed in
// that schema before the failed attempt, so an index from setup is never
// dropped.
func CleanupStep(st Step, schema string) (Step, bool) {
	t, ok := ConcurrentIndex(st.SQL)
	if !ok {
		return Step{}, false
	}
	name := t.written
	if schema != "" {
		name = QuoteIdent(schema) + "." + QuoteIdent(t.Index)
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
