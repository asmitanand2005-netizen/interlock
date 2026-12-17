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
	code, _ := scanSQL(sql)
	f := strings.FieldsFunc(code, func(r rune) bool {
		return r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == ';' || r == '('
	})
	if len(f) == 0 {
		return ""
	}
	return strings.ToUpper(f[0])
}

var concurrentlyRE = regexp.MustCompile(`(?i)\bCONCURRENTLY\b`)

// IsConcurrently reports whether a statement uses CONCURRENTLY, which
// PostgreSQL refuses to run inside a transaction block. Comments and string
// literals are ignored.
func IsConcurrently(sql string) bool {
	code, _ := scanSQL(sql)
	return concurrentlyRE.MatchString(code)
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
