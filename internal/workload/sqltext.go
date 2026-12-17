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
	return scan(sql, false)
}

// WithoutComments returns sql with comments replaced by a space and every
// literal kept as written.
func WithoutComments(sql string) string {
	code, _ := scan(sql, true)
	return code
}

func scan(sql string, keepLiterals bool) (code string, statements int) {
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
			j := strings.IndexByte(sql[i:], '\n')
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
			if tag := dollarTagRE.FindString(sql[i:]); tag != "" {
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
			b.WriteByte(c)
			i++
		default:
			if c != ' ' && c != '\t' && c != '\n' && c != '\r' {
				nonEmpty = true
			}
			b.WriteByte(c)
			i++
		}
	}
	end()
	return b.String(), statements
}

var dollarTagRE = regexp.MustCompile(`^\$([A-Za-z_][A-Za-z0-9_]*)?\$`)

// checkSingle rejects a workload statement that is empty or that holds more
// than one SQL statement. One step must be one statement: "INSERT ...;
// COMMIT" would end a transaction behind the loader's back.
func checkSingle(where, sql string) error {
	_, n := scanSQL(sql)
	switch {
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
		return r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == ';' || r == '('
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

// noTransactionRE matches the statements PostgreSQL refuses to run inside a
// transaction block because of CONCURRENTLY. Not every CONCURRENTLY is one:
// REFRESH MATERIALIZED VIEW CONCURRENTLY runs inside a transaction and keeps
// its EXCLUSIVE lock until COMMIT.
var noTransactionRE = regexp.MustCompile(`^(CREATE (UNIQUE )?INDEX CONCURRENTLY\b|DROP INDEX CONCURRENTLY\b|REINDEX\b.*\bCONCURRENTLY\b|ALTER TABLE\b.*\bDETACH PARTITION\b.*\bCONCURRENTLY\b)`)

// NoTransaction reports whether a statement cannot run inside a transaction
// block: CREATE or DROP INDEX CONCURRENTLY, REINDEX ... CONCURRENTLY and
// ALTER TABLE ... DETACH PARTITION ... CONCURRENTLY. Comments and string
// literals are ignored.
func NoTransaction(sql string) bool {
	return noTransactionRE.MatchString(Normalize(sql))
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
