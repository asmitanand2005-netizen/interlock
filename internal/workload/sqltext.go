package workload

import (
	"fmt"
	"regexp"
	"strings"
)

// scanSQL reads one workload statement the way PostgreSQL's lexer splits
// text, just enough to answer two questions: what is the code once comments
// and the contents of literals are removed, and how many statements does the
// text hold?
//
// It understands -- line comments, nested /* */ comments, 'strings' (a doubled
// quote is an escape), "quoted identifiers" and $tag$ dollar quotes $tag$. Comments
// become a space and literal contents become a placeholder, so a word such as
// CONCURRENTLY inside a comment or string is never mistaken for SQL.
func scanSQL(sql string) (code string, statements int) {
	code, statements, _ = scan(sql, false)
	return code, statements
}

// WithoutComments returns sql with comments replaced by a space and every
// literal kept as written.
func WithoutComments(sql string) string {
	code, _, _ := scan(sql, true)
	return code
}

// sqlSpace is the whitespace PostgreSQL 16's lexer skips: space, tab,
// newline, carriage return and form feed. Not vertical tab: the server
// answers "syntax error at or near" one.
const sqlSpace = " \t\n\r\f"

// scan also returns the byte offsets of the semicolons that end statements,
// the ones outside comments, literals and dollar quotes.
func scan(sql string, keepLiterals bool) (code string, statements int, ends []int) {
	var b strings.Builder
	nonEmpty := false // current statement has code
	end := func() {
		if nonEmpty {
			statements++
		}
		nonEmpty = false
	}
	for i := 0; i < len(sql); {
		c := sql[i]
		switch {
		case c == '-' && strings.HasPrefix(sql[i:], "--"):
			// A line comment ends at \n or a bare \r, as in PostgreSQL.
			j := strings.IndexAny(sql[i:], "\n\r")
			if j < 0 {
				j = len(sql) - i
			}
			i += j
			b.WriteByte(' ')
		case c == '/' && strings.HasPrefix(sql[i:], "/*"):
			depth := 0
			for i < len(sql) {
				if strings.HasPrefix(sql[i:], "/*") {
					depth++
					i += 2
					continue
				}
				if strings.HasPrefix(sql[i:], "*/") {
					depth--
					i += 2
					if depth == 0 {
						break
					}
					continue
				}
				i++
			}
			b.WriteByte(' ')
		case c == '\'' || c == '"':
			j := i + 1
			for j < len(sql) {
				if sql[j] == c {
					if j+1 < len(sql) && sql[j+1] == c { // doubled quote is an escape
						j += 2
						continue
					}
					break
				}
				j++
			}
			end := j + 1
			if end > len(sql) {
				end = len(sql) // unterminated
			}
			if keepLiterals {
				b.WriteString(sql[i:end])
			} else {
				b.WriteByte(c)
				b.WriteString("x")
				b.WriteByte(c)
			}
			nonEmpty = true
			i = j + 1
		case c == '$':
			// A $ that continues an identifier (col$a$) is part of the
			// name, not the start of a dollar quote.
			if tag := dollarTagRE.FindString(sql[i:]); tag != "" && (i == 0 || !identByte(sql[i-1])) {
				rest := sql[i+len(tag):]
				j := strings.Index(rest, tag)
				if j < 0 {
					j = len(rest) - len(tag) // unterminated: swallow the rest
				}
				stop := i + len(tag) + j + len(tag)
				if keepLiterals {
					b.WriteString(sql[i:min(stop, len(sql))])
				} else {
					b.WriteString("$x$")
				}
				nonEmpty = true
				i = stop
				continue
			}
			b.WriteByte(c)
			nonEmpty = true
			i++
		case c == ';':
			end()
			ends = append(ends, i)
			b.WriteByte(c)
			i++
		default:
			if !strings.ContainsRune(sqlSpace, rune(c)) {
				nonEmpty = true
			}
			b.WriteByte(c)
			i++
		}
	}
	end()
	return b.String(), statements, ends
}

// SplitStatements cuts a SQL script into its statements at the semicolons
// PostgreSQL would end them at, not those inside comments, strings, quoted
// names or dollar quotes. Each is trimmed and loses its semicolon; a piece
// holding only comments or space is dropped.
func SplitStatements(sql string) []string {
	_, _, ends := scan(sql, true)
	var out []string
	start := 0
	for _, e := range append(ends, len(sql)) {
		piece := strings.Trim(sql[start:e], sqlSpace)
		if _, n := scanSQL(piece); n > 0 {
			out = append(out, piece)
		}
		start = e + 1
	}
	return out
}

// identByte reports whether b can be part of an unquoted identifier
// (letters, digits, _, $, and any byte of a non-ASCII character).
func identByte(b byte) bool {
	return b == '_' || b == '$' || b >= 0x80 || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

var dollarTagRE = regexp.MustCompile(`^\$([A-Za-z_][A-Za-z0-9_]*)?\$`)

// checkSingle rejects a workload statement that is empty or that holds more
// than one SQL statement. One step must be one statement: "INSERT ...;
// COMMIT" would end a transaction behind the loader's back.
func checkSingle(where, sql string) error {
	code, n := scanSQL(sql)
	switch {
	case escapeStringRE.MatchString(code):
		// The scanner does not read E'...' (a backslash can escape its
		// quote), so it could count two statements as one and let a COMMIT
		// past the transaction checks.
		return fmt.Errorf("%s: escape strings (E'...') are not supported: write the value with standard quoting", where)
	case OutlivesRun(sql):
		return fmt.Errorf("%s: this changes the server, a role or a database, which outlives the run", where)
	case twoPhase(sql):
		// COMMIT PREPARED is not a COMMIT: inside a transaction it fails
		// and leaves the transaction open.
		return fmt.Errorf("%s: two-phase commit (PREPARE TRANSACTION, COMMIT or ROLLBACK PREPARED) is not supported", where)
	case n == 0:
		return fmt.Errorf("%s is empty", where)
	case n > 1:
		return fmt.Errorf("%s holds %d statements; give each its own step", where, n)
	}
	return nil
}

// keyword returns the first word of a statement in upper case, ignoring
// comments.
func keyword(sql string) string {
	if w := words(sql); len(w) > 0 {
		return w[0]
	}
	return ""
}

// words returns a statement's words in upper case, comments removed and
// literal contents replaced, split at spaces, semicolons and parentheses.
func words(sql string) []string {
	code, _ := scanSQL(sql)
	return strings.FieldsFunc(strings.ToUpper(code), func(r rune) bool {
		return strings.ContainsRune(sqlSpace, r) || r == ';' || r == '('
	})
}

// What a statement does to a session's transaction.
type txnEffect int

const (
	txnNone      txnEffect = iota // not transaction control
	txnBegin                      // BEGIN or START TRANSACTION
	txnEnd                        // COMMIT or ROLLBACK: the transaction is over
	txnChain                      // COMMIT or ROLLBACK AND CHAIN: ends it and opens the next at once
	txnSavepoint                  // SAVEPOINT, RELEASE, ROLLBACK TO: stays inside the transaction
)

// transactionEffect reads the transaction control statements PostgreSQL
// accepts: BEGIN / START TRANSACTION; COMMIT, END, ROLLBACK and ABORT, each
// with optional WORK or TRANSACTION and AND [NO] CHAIN; SAVEPOINT; RELEASE
// [SAVEPOINT]; and ROLLBACK [WORK | TRANSACTION] TO [SAVEPOINT], which undoes
// work back to a savepoint but leaves the transaction open.
func transactionEffect(sql string) txnEffect {
	w := words(sql)
	if len(w) == 0 {
		return txnNone
	}
	switch w[0] {
	case "BEGIN", "START":
		return txnBegin
	case "SAVEPOINT", "RELEASE":
		return txnSavepoint
	case "COMMIT", "END", "ROLLBACK", "ABORT":
		rest := w[1:]
		if len(rest) > 0 && (rest[0] == "WORK" || rest[0] == "TRANSACTION") {
			rest = rest[1:]
		}
		if len(rest) > 0 && rest[0] == "TO" && w[0] == "ROLLBACK" {
			return txnSavepoint
		}
		if len(rest) >= 2 && rest[0] == "AND" && rest[1] == "CHAIN" {
			return txnChain
		}
		return txnEnd
	}
	return txnNone
}

// RollsBack reports whether a statement is ROLLBACK or ABORT, to a
// savepoint or of the whole transaction.
func RollsBack(sql string) bool {
	k := keyword(sql)
	return k == "ROLLBACK" || k == "ABORT"
}

// twoPhase reports whether a statement is PREPARE TRANSACTION, COMMIT
// PREPARED or ROLLBACK PREPARED.
func twoPhase(sql string) bool {
	w := words(sql)
	return len(w) >= 2 && (w[0] == "PREPARE" && w[1] == "TRANSACTION" || (w[0] == "COMMIT" || w[0] == "ROLLBACK") && w[1] == "PREPARED")
}

// noTransactionRE matches the statements PostgreSQL refuses to run inside a
// transaction block: the CONCURRENTLY forms of CREATE and DROP INDEX,
// REINDEX and DETACH PARTITION; every VACUUM; REINDEX of a whole schema,
// database or system; CLUSTER with no table; CREATE and DROP DATABASE and
// TABLESPACE; ALTER SYSTEM. Not every CONCURRENTLY is one: REFRESH
// MATERIALIZED VIEW CONCURRENTLY runs inside a transaction and keeps its
// EXCLUSIVE lock until COMMIT.
var noTransactionRE = regexp.MustCompile(`^(CREATE (UNIQUE )?INDEX CONCURRENTLY\b|DROP INDEX CONCURRENTLY\b|` +
	`REINDEX\b.*\bCONCURRENTLY\b|REINDEX (\([^)]*\) )?(SCHEMA|DATABASE|SYSTEM)\b|` +
	`ALTER TABLE\b.*\bDETACH PARTITION\b.*\bCONCURRENTLY\b|VACUUM\b|CLUSTER( VERBOSE| \([^)]*\))?$|` +
	`(CREATE|DROP) (DATABASE|TABLESPACE)\b|ALTER SYSTEM\b|DISCARD ALL$|ALTER DATABASE\b.*\bSET TABLESPACE\b)`)

// reindexTableRE is REINDEX of a table or index, with options.
var reindexTableRE = regexp.MustCompile(`^REINDEX \([^)]*\) (TABLE|INDEX)\b`)

// concurrentlyOffRE is CONCURRENTLY switched off in an option list, read
// with literals kept: PostgreSQL takes false or off, quoted or not, or a
// bare 0 (it refuses a quoted '0' and abbreviations).
var concurrentlyOffRE = regexp.MustCompile(`\bCONCURRENTLY\s+(?:'(?:FALSE|OFF)'|(?:FALSE|OFF|0)\b)`)

// concurrentlyOff reports whether a statement switches CONCURRENTLY off in
// its options, so it runs in a transaction like a plain REINDEX.
func concurrentlyOff(sql string) bool {
	return concurrentlyOffRE.MatchString(strings.ToUpper(WithoutComments(sql)))
}

// NoTransaction reports whether PostgreSQL refuses to run a statement
// inside a transaction block (see noTransactionRE). Such a statement always
// runs as one plain step. Comments and string literals are ignored.
func NoTransaction(sql string) bool {
	s := strings.TrimSpace(strings.TrimRight(Normalize(sql), "; "))
	return noTransactionRE.MatchString(s) && !(reindexTableRE.MatchString(s) && concurrentlyOff(sql))
}

var (
	vacuumFullRE   = regexp.MustCompile(`^VACUUM\b.*\bFULL\b`)
	fullOffRE      = regexp.MustCompile(`\bFULL (FALSE|OFF|0)\b`)
	concurrentlyRE = regexp.MustCompile(`\bCONCURRENTLY\b`)
)

// LocksThroughout reports whether a statement holds a lock that blocks the
// app for as long as it works, and yet runs only outside a transaction:
// VACUUM FULL, CLUSTER with no table, and REINDEX of a schema, database or
// system without CONCURRENTLY. The engine can pause a migration between
// two statements but not inside one, so it cannot play an app statement
// against that lock, and no search over such a workload means anything.
func LocksThroughout(sql string) bool {
	if !NoTransaction(sql) {
		return false
	}
	s := Normalize(sql)
	switch {
	case strings.HasPrefix(s, "VACUUM"):
		return vacuumFullRE.MatchString(s) && !fullOffRE.MatchString(s)
	case strings.HasPrefix(s, "CLUSTER"):
		return true
	case strings.HasPrefix(s, "REINDEX"):
		return !concurrentlyRE.MatchString(s) || concurrentlyOff(sql)
	}
	return false
}

var (
	setRE = regexp.MustCompile(`^(SET( SESSION| LOCAL)? ([A-Z_][A-Z0-9_.$]*)|RESET ([A-Z_][A-Z0-9_.$]*))`)
	// SET or RESET at the start of the statement, the name quoted (with or
	// without a space before it: SET"x" is valid) or a U& identifier, which
	// Normalize blanks. Inside a DO body or a function it is not read; the
	// run catches what such a timer cancels (explore.AppFailure).
	quotedSetRE = regexp.MustCompile(`^(?:SET(?:\s+SESSION|\s+LOCAL)?|RESET)(\s+U&|U&|\s+)?("?)([A-Z0-9_.$]*)`)
	// set_config( anywhere, its name quoted or not; its first argument
	// must be a plain literal.
	setConfigRE    = regexp.MustCompile(`"?SET_CONFIG"?\s*\(`)
	setConfigArgRE = regexp.MustCompile(`^\s*'([^']*)'\s*,`)
	pgSettingsRE   = regexp.MustCompile(`^UPDATE\s+(?:"?PG_CATALOG"?\s*\.\s*)?"?PG_SETTINGS\b`)
	// Settings and objects that outlive the run's database: the server's,
	// a role's, a database's.
	outlivesRunRE = regexp.MustCompile(`^(?:ALTER\s+(?:SYSTEM|DATABASE)|(?:CREATE|ALTER|DROP)\s+(?:ROLE|USER|GROUP)|(?:CREATE|DROP)\s+(?:DATABASE|TABLESPACE))\b`)
	userMappingRE = regexp.MustCompile(`^(?:CREATE|ALTER|DROP)\s+USER\s+MAPPING\b`)
)

// OutlivesRun reports whether a statement changes something outside the
// run's own database copy: ALTER SYSTEM or DATABASE; CREATE, ALTER or DROP
// of a ROLE, USER or GROUP (a USER MAPPING belongs to the database and is
// fine); CREATE or DROP of a DATABASE or TABLESPACE. These would carry over
// to later runs and to other users of the server. It reads the statement's
// start only; a DO block can still do them.
func OutlivesRun(sql string) bool {
	s := strings.ToUpper(strings.TrimSpace(WithoutComments(sql)))
	return outlivesRunRE.MatchString(s) && !userMappingRE.MatchString(s)
}

// setConfigName reads set_config's first argument from the text after its
// opening parenthesis: a plain '...' or $tag$...$tag$ literal followed by a
// comma. Anything else (an expression, a U& string) is not read.
func setConfigName(rest string) (string, bool) {
	if m := setConfigArgRE.FindStringSubmatch(rest); m != nil {
		return m[1], true
	}
	rest = strings.TrimLeft(rest, sqlSpace)
	if m := dollarTagRE.FindString(rest); m != "" {
		body, after, ok := strings.Cut(rest[len(m):], m)
		if ok && strings.HasPrefix(strings.TrimLeft(after, sqlSpace), ",") {
			return body, true
		}
	}
	return "", false
}

// notPlain names a setting written so that its name cannot be read from the
// text (a U& identifier, or a set_config name built by an expression), so it
// may be a timer.
const notPlain = "a setting not named in plain text"

// setsTimer reports whether a statement sets or resets a timer setting
// (any name ending in _timeout) with SET, SET LOCAL, RESET, RESET ALL,
// set_config or an UPDATE of pg_settings, or resets every setting with
// DISCARD ALL, or names a setting in a way that cannot be read from the
// text. It returns the setting's name in lower case. This is an early,
// clear refusal, not the guarantee: a timer set inside a DO block or a
// function is not read here, and the run stops on any app statement a
// timer cancels (see explore.AppFailure).
func setsTimer(sql string) (string, bool) {
	if strings.HasPrefix(Normalize(sql), "DISCARD ALL") {
		return "all", true
	}
	if m := setRE.FindStringSubmatch(Normalize(sql)); m != nil {
		name := m[3] + m[4]
		if name == "ALL" || strings.HasSuffix(name, "_TIMEOUT") {
			return strings.ToLower(name), true
		}
	}
	upper := strings.ToUpper(strings.TrimSpace(WithoutComments(sql)))
	if m := quotedSetRE.FindStringSubmatch(upper); m != nil && (m[1] != "" || m[2] != "") {
		switch name := m[3]; {
		case strings.Contains(m[1], "U&"):
			return notPlain, true
		case name == "ALL" && m[2] == "" || strings.HasSuffix(name, "_TIMEOUT"):
			return strings.ToLower(name), true
		}
	}
	for _, loc := range setConfigRE.FindAllStringIndex(upper, -1) {
		name, ok := setConfigName(upper[loc[1]:])
		switch {
		case !ok:
			return notPlain, true
		case strings.HasSuffix(name, "_TIMEOUT"):
			return strings.ToLower(name), true
		}
	}
	if pgSettingsRE.MatchString(upper) {
		return "pg_settings", true
	}
	return "", false
}

// checkAssert accepts one query whose parentheses balance. The executor
// wraps an assert as SELECT (<assert>)::bool, so unbalanced text could
// otherwise change what is asked: "SELECT false) OR (true" would pass.
func checkAssert(sql string) error {
	if err := checkSingle("the assert", sql); err != nil {
		return err
	}
	code, _ := scanSQL(sql)
	depth := 0
	for _, r := range code {
		switch r {
		case '(':
			depth++
		case ')':
			depth--
		}
		if depth < 0 {
			break
		}
	}
	if depth != 0 {
		return fmt.Errorf("the assert's parentheses do not balance")
	}
	return nil
}

// AssertQuery is an assert ready to wrap in SELECT (...)::bool: comments
// removed (a trailing line comment would swallow the closing parenthesis)
// and final semicolons dropped.
func AssertQuery(sql string) string {
	s := strings.TrimSpace(WithoutComments(sql))
	for strings.HasSuffix(s, ";") {
		s = strings.TrimSpace(strings.TrimSuffix(s, ";"))
	}
	return s
}

// Transactions maps the index of each BEGIN in stmts to the index of the
// COMMIT or ROLLBACK that closes it. A transaction ended or opened by AND
// CHAIN is left out: its boundary statement belongs to two transactions.
func Transactions(stmts []string) map[int]int {
	out := map[int]int{}
	open, chained := -1, false
	for i, s := range stmts {
		switch transactionEffect(s) {
		case txnBegin:
			open, chained = i, false
		case txnChain:
			open, chained = i, true
		case txnEnd:
			if open >= 0 && !chained {
				out[open] = i
			}
			open = -1
		}
	}
	return out
}
