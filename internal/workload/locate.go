package workload

import (
	"regexp"
	"strconv"

	"gopkg.in/yaml.v3"
)

// Validation messages name what they are about in a few fixed forms; each
// form maps to a path in the YAML document.
var (
	migrationStmtRE = regexp.MustCompile(`^migration statement (\d+)`)
	sessionStmtRE   = regexp.MustCompile(`^session (\S+) statement (\d+)`)
	sessionRE       = regexp.MustCompile(`^session (?:name "([^"]+)"|(\S+))`)
	settingRE       = regexp.MustCompile(`^migration (?:setting )?([a-z_]+)\b`)
	assertRE        = regexp.MustCompile(`^assert (\d+)`)
	keyRE           = regexp.MustCompile(`^(version|name|expect_finding|expect|mechanism|source|check)\b`)
)

// locate returns the line of the YAML node a validation message is about,
// or 0 when it cannot tell.
func locate(doc *yaml.Node, msg string) int {
	if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 {
		return 0
	}
	root := doc.Content[0]
	n := func(i string) int { v, _ := strconv.Atoi(i); return v - 1 }
	var path []any
	switch {
	case migrationStmtRE.MatchString(msg):
		path = []any{"migration", "statements", n(migrationStmtRE.FindStringSubmatch(msg)[1])}
	case sessionStmtRE.MatchString(msg):
		m := sessionStmtRE.FindStringSubmatch(msg)
		path = []any{"sessions", m[1], "statements", n(m[2])}
	case len(msg) > 15 && msg[:15] == "migration.group":
		path = []any{"migration", "group"}
	case len(msg) > 15 && msg[:15] == "migration.retry":
		path = []any{"migration", "retry"}
	case settingRE.MatchString(msg):
		path = []any{"migration", "settings", settingRE.FindStringSubmatch(msg)[1]}
	case sessionRE.MatchString(msg):
		m := sessionRE.FindStringSubmatch(msg)
		path = []any{"sessions", m[1] + m[2]}
	case assertRE.MatchString(msg):
		path = []any{"assert", n(assertRE.FindStringSubmatch(msg)[1])}
	case keyRE.MatchString(msg):
		path = []any{keyRE.FindStringSubmatch(msg)[1]}
	default:
		return 0
	}
	// Follow the path as far as it goes: a missing key points at its
	// parent, which is still the right place to look.
	line, cur := 0, root
	for _, p := range path {
		var next *yaml.Node
		switch p := p.(type) {
		case string:
			if cur.Kind == yaml.MappingNode {
				for i := 0; i+1 < len(cur.Content); i += 2 {
					if cur.Content[i].Value == p {
						line = cur.Content[i].Line
						next = cur.Content[i+1]
					}
				}
			}
		case int:
			if cur.Kind == yaml.SequenceNode && p >= 0 && p < len(cur.Content) {
				next = cur.Content[p]
				line = next.Line
			}
		}
		if next == nil {
			break
		}
		cur = next
	}
	if line == 0 {
		line = 1 // a required key is missing: the document itself
	}
	return line
}
