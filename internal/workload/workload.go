package workload

import (
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// MaxAppSessions is the most application sessions a workload may have. The
// number of schedules grows very fast with each one.
const MaxAppSessions = 3

// MigrationSession is the reserved name of the migration's session. Step IDs
// for the migration start with it ("migration.1").
const MigrationSession = "migration"

// Hold values for a migration statement.
const (
	HoldBrief = "brief" // BEGIN, DDL and COMMIT run as one step
	HoldLong  = "long"  // BEGIN, DDL and COMMIT are three separate steps
	// HoldGroup is not written in YAML: it marks steps inside a group, whose
	// one transaction holds every lock until the group's COMMIT.
	HoldGroup = "group"
)

// Version is the workload file format's version. Every file states it, so a
// later format can change meaning without old files being misread.
const Version = 1

// Workload is one test case, exactly as written in the YAML file.
type Workload struct {
	Version       int                `yaml:"version"`
	Name          string             `yaml:"name"`
	Pattern       string             `yaml:"pattern,omitempty"`
	Setup         string             `yaml:"setup,omitempty"`
	Migration     Migration          `yaml:"migration"`
	Sessions      map[string]Session `yaml:"sessions"`
	Expect        string             `yaml:"expect,omitempty"`         // ground truth, never read by the engine
	ExpectFinding string             `yaml:"expect_finding,omitempty"` // ground truth for evaluation, never read by the engine; uses the oracle's finding kinds
	// Mechanism is how the expected stall comes about, for evaluation only
	// (see Mechanisms).
	Mechanism string `yaml:"mechanism,omitempty"`
	// Source links the public write-up an incident-derived case is modelled
	// on.
	Source string   `yaml:"source,omitempty"`
	Assert []string `yaml:"assert,omitempty"`
	Check  *Check   `yaml:"check,omitempty"`
}

// Check pins the search that interlock check runs, so a regression check
// covers the same schedules every time.
type Check struct {
	K      *int `yaml:"k"`      // largest preemption bound
	Budget int  `yaml:"budget"` // most schedules to run
}

// Mechanisms are the ways a migration stalls the app that the corpus tells
// apart. The oracle names the same ones from what it saw.
var Mechanisms = []string{"queue-behind-read", "queue-behind-write", "held-lock", "held-while-waiting", "held-across-group", "deadlock"}

// Migration is the migration session: DDL statements the engine wraps in
// transactions itself.
type Migration struct {
	// File, when set, is the SQL file the migration is read from, relative
	// to the workload file: the file that gets deployed, so a check cannot
	// drift from it. Its statements, lock_timeout and transaction replace
	// statements, settings and group, which must then be left out. Loading
	// reads it and clears File.
	File       string            `yaml:"file,omitempty"`
	Settings   map[string]string `yaml:"settings,omitempty"`
	Retry      int               `yaml:"retry,omitempty"`
	Statements []MigrationStmt   `yaml:"statements"`
	Group      []int             `yaml:"group,omitempty"` // 1-based statement numbers run in one transaction
}

// MigrationStmt is one migration statement and how long it holds its lock.
type MigrationStmt struct {
	SQL  string `yaml:"sql"`
	Hold string `yaml:"hold,omitempty"` // brief or long: what the author expects, checked against the measured hold
}

// Session is one application session: a straight list of SQL statements.
type Session struct {
	Statements []string `yaml:"statements"`
}

// Load reads and validates a workload file. Errors read "path:line: ...".
func Load(path string) (*Workload, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	w, err := parse(data, filepath.Dir(path))
	if err != nil {
		var le *LineError
		if errors.As(err, &le) {
			return nil, fmt.Errorf("%s:%d: %s", path, le.Line, le.Msg)
		}
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return w, nil
}

// LineError is a workload error with the line it is about.
type LineError struct {
	Line int
	Msg  string
}

func (e *LineError) Error() string { return fmt.Sprintf("line %d: %s", e.Line, e.Msg) }

// yamlLineRE finds the line in a YAML decoding error, the first of several.
var yamlLineRE = regexp.MustCompile(`^yaml: (?:unmarshal errors:\n\s*)?line (\d+): ([^\n]*)`)

// Parse decodes YAML and validates it. Unknown keys are an error, so a typo
// such as "statments" fails loudly instead of being ignored. Errors carry
// the line they are about (a *LineError) whenever it can be found.
func Parse(data []byte) (*Workload, error) { return parse(data, "") }

// parse is Parse with the folder a migration file is read from; "" refuses
// one, since there is nowhere to read it from.
func parse(data []byte, dir string) (*Workload, error) {
	var w Workload
	dec := yaml.NewDecoder(strings.NewReader(string(data)))
	dec.KnownFields(true)
	if err := dec.Decode(&w); err != nil {
		if m := yamlLineRE.FindStringSubmatch(err.Error()); m != nil {
			line, _ := strconv.Atoi(m[1])
			return nil, &LineError{Line: line, Msg: m[2]}
		}
		return nil, fmt.Errorf("parse: %w", err)
	}
	// One workload per file: a second document after "---" would
	// otherwise be dropped without a word.
	var more yaml.Node
	if err := dec.Decode(&more); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("the file holds more than one YAML document; give each workload its own file")
	}
	if err := w.readMigrationFile(dir); err != nil {
		return nil, err
	}
	if err := w.Validate(); err != nil {
		var root yaml.Node
		if yaml.Unmarshal(data, &root) == nil {
			if line := locate(&root, err.Error()); line > 0 {
				return nil, &LineError{Line: line, Msg: err.Error()}
			}
		}
		return nil, err
	}
	return &w, nil
}

var sessionNameRE = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

// Validate checks the loader's rules and returns the first one broken.
func (w *Workload) Validate() error {
	switch w.Version {
	case Version:
	case 0:
		return fmt.Errorf("version is required: add \"version: %d\" (the workload format's version)", Version)
	default:
		return fmt.Errorf("version %d: this interlock reads version %d", w.Version, Version)
	}
	if strings.TrimSpace(w.Name) == "" {
		return fmt.Errorf("name is required")
	}
	for _, s := range SplitStatements(w.Setup) {
		if OutlivesRun(s) {
			return fmt.Errorf("setup: %s changes the server, a role or a database, which outlives the run; keep setup to this database's objects", strings.TrimSpace(s))
		}
	}
	if len(w.Sessions) == 0 {
		return fmt.Errorf("at least one app session is required")
	}
	if len(w.Sessions) > MaxAppSessions {
		return fmt.Errorf("%d app sessions; the limit is %d", len(w.Sessions), MaxAppSessions)
	}
	for _, name := range w.SessionNames() {
		if name == MigrationSession {
			return fmt.Errorf("session name %q is reserved", name)
		}
		if !sessionNameRE.MatchString(name) {
			return fmt.Errorf("session name %q: use lower-case letters, digits and _", name)
		}
		if err := checkTransactions(name, w.Sessions[name].Statements); err != nil {
			return err
		}
	}
	if err := w.Migration.validate(); err != nil {
		return err
	}
	for i, a := range w.Assert {
		if err := checkAssert(a); err != nil {
			return fmt.Errorf("assert %d: %w", i+1, err)
		}
	}
	switch w.Expect {
	case "", "stall", "safe":
	default:
		return fmt.Errorf("expect %q: want stall or safe", w.Expect)
	}
	switch w.ExpectFinding {
	case "", "queue-stall", "held-lock", "deadlock":
	default:
		return fmt.Errorf("expect_finding %q: want queue-stall, held-lock or deadlock", w.ExpectFinding)
	}
	if w.Mechanism != "" && !slices.Contains(Mechanisms, w.Mechanism) {
		return fmt.Errorf("mechanism %q: want one of %s", w.Mechanism, strings.Join(Mechanisms, ", "))
	}
	if w.Expect == "safe" && (w.ExpectFinding != "" || w.Mechanism != "") {
		return fmt.Errorf("expect safe: a safe workload has no expect_finding or mechanism")
	}
	if c := w.Check; c != nil && (c.K == nil || *c.K < 0 || c.Budget < 1) {
		return fmt.Errorf("check needs k (0 or more) and budget (1 or more)")
	}
	if w.Source != "" && !strings.HasPrefix(w.Source, "https://") {
		return fmt.Errorf("source %q: want an https link", w.Source)
	}
	return nil
}

// SessionNames returns the app session names in sorted order. YAML maps have
// no order, so sorting is what makes every run see the sessions the same way.
func (w *Workload) SessionNames() []string {
	names := make([]string, 0, len(w.Sessions))
	for n := range w.Sessions {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

var settingNameRE = regexp.MustCompile(`^[a-z_][a-z0-9_.]*$`)

// durationRE is a PostgreSQL duration: a decimal number with an optional
// unit (milliseconds when none). An integer with a leading zero is left
// out: PostgreSQL reads 010 as octal, and 08 not at all.
var durationRE = regexp.MustCompile(`^(0|[1-9][0-9]*|[0-9]*\.[0-9]*)([eE][-+]?[0-9]+)?\s*(us|ms|s|min|h|d)?$`)

// timeUnits are PostgreSQL's time units in milliseconds, each with the next
// smaller one, to which a fractional value is rounded first.
var timeUnits = map[string]struct{ ms, smaller float64 }{
	"d": {86400000, 3600000}, "h": {3600000, 60000}, "min": {60000, 1000},
	"s": {1000, 1}, "ms": {1, 0.001}, "us": {0.001, 0}, "": {1, 0},
}

// lockTimeoutMS reads a lock_timeout the way PostgreSQL 16 does: a
// fractional value is rounded to a whole number of the next smaller unit
// (0.008min to 0s), then to whole milliseconds, both half to even. It must
// come to at least 1ms, since 0 means "no timeout" (so 500us, 0.5ms or
// 0.008min is not the safe form it looks like), and fit in an int, or the
// server refuses it.
func lockTimeoutMS(v string) (int64, bool) {
	m := durationRE.FindStringSubmatch(strings.TrimSpace(v))
	if m == nil || m[1] == "." {
		return 0, false
	}
	f, err := strconv.ParseFloat(m[1]+m[2], 64)
	if err != nil {
		return 0, false
	}
	u := timeUnits[m[3]]
	ms := f * u.ms
	if u.smaller > 0 {
		ms = math.RoundToEven(ms/u.smaller) * u.smaller
	}
	ms = math.RoundToEven(ms)
	if ms < 1 || ms > math.MaxInt32 {
		return 0, false
	}
	return int64(ms), true
}

func (m *Migration) validate() error {
	// Loading reads a migration file and clears the name, so both left
	// here means a hand-written file (a reproduction, say) that has both.
	if m.File != "" {
		return fmt.Errorf("migration.file %s: give the file or the statements, not both", m.File)
	}
	if m.Retry < 0 {
		return fmt.Errorf("migration.retry must be 0 or more")
	}
	if m.Retry > 0 && strings.TrimSpace(m.Settings["lock_timeout"]) == "" {
		return fmt.Errorf("migration.retry retries after a lock_timeout, so it needs settings.lock_timeout")
	}
	for k, v := range m.Settings {
		if !settingNameRE.MatchString(k) {
			return fmt.Errorf("migration setting %q is not a valid name", k)
		}
		if k == "deadlock_timeout" {
			return fmt.Errorf("migration setting deadlock_timeout is set by the engine (200ms on every session)")
		}
		if strings.HasSuffix(k, "_timeout") && k != "lock_timeout" {
			return fmt.Errorf("migration setting %s is a real timer, and the engine pauses between steps for as long as a schedule needs, so it would fire at random; only lock_timeout is supported (the engine plays it as the migration.timeout step)", k)
		}
		if _, ok := lockTimeoutMS(v); k == "lock_timeout" && !ok {
			return fmt.Errorf("migration lock_timeout %q: want a positive duration such as 2s or 500ms, that PostgreSQL does not round to 0 (no timeout), at most 2147483647ms, with no leading zero", v)
		}
	}
	for i, s := range m.Statements {
		n := i + 1
		if err := checkSingle(fmt.Sprintf("migration statement %d", n), s.SQL); err != nil {
			return err
		}
		switch s.Hold {
		case "", HoldBrief, HoldLong:
		default:
			return fmt.Errorf("migration statement %d: hold %q, want brief or long", n, s.Hold)
		}
		if NoTransaction(s.SQL) && s.Hold == HoldLong {
			return fmt.Errorf("migration statement %d: PostgreSQL runs this statement only outside a transaction block, so hold: long is impossible", n)
		}
		if name, ok := setsTimer(s.SQL); ok {
			return fmt.Errorf("migration statement %d: SET or RESET of %s is a real timer, which would fire during the engine's pauses between steps; put lock_timeout in migration.settings instead (the engine plays it as the migration.timeout step)", n, name)
		}
		if _, named := ConcurrentIndex(s.SQL); m.Retry > 0 && isCreateIndexConcurrently(s.SQL) && !named {
			return fmt.Errorf("migration statement %d: name the index, so a failed CREATE INDEX CONCURRENTLY can be dropped before a retry", n)
		}
		if m.Retry > 0 && noRetryConcurrentlyRE.MatchString(Normalize(s.SQL)) {
			return fmt.Errorf("migration statement %d: a cancelled REINDEX CONCURRENTLY or DETACH PARTITION CONCURRENTLY leaves state behind that the engine does not clean up, so it cannot be retried; set retry: 0", n)
		}
		if transactionEffect(s.SQL) != txnNone {
			return fmt.Errorf("migration statement %d: the engine writes BEGIN and COMMIT itself; use hold or group instead", n)
		}
	}
	if len(m.Group) == 0 {
		return nil
	}
	for i, g := range m.Group {
		if g < 1 || g > len(m.Statements) {
			return fmt.Errorf("migration.group: statement %d does not exist", g)
		}
		if i > 0 && g != m.Group[i-1]+1 {
			return fmt.Errorf("migration.group must list consecutive statements in order, got %v", m.Group)
		}
		if NoTransaction(m.Statements[g-1].SQL) {
			return fmt.Errorf("migration.group: statement %d runs only outside a transaction block, so it cannot be in a group", g)
		}
	}
	return nil
}

// checkTransactions enforces that every BEGIN is closed by COMMIT or
// ROLLBACK, with no nesting. A session left inside a transaction would hold
// its locks forever and no schedule could finish. Savepoints stay inside the
// transaction: SAVEPOINT, RELEASE and ROLLBACK TO need an open one and do not
// close it. COMMIT AND CHAIN opens the next transaction at once, so it too
// leaves the session in one.
func checkTransactions(session string, stmts []string) error {
	if len(stmts) == 0 {
		return fmt.Errorf("session %s has no statements", session)
	}
	open := false
	for i, s := range stmts {
		if err := checkSingle(fmt.Sprintf("session %s statement %d", session, i+1), s); err != nil {
			return err
		}
		if name, ok := setsTimer(s); ok {
			return fmt.Errorf("session %s statement %d: SET or RESET of %s is a real timer, which would fire during the engine's pauses between steps; app sessions run without timers", session, i+1, name)
		}
		switch transactionEffect(s) {
		case txnBegin:
			if open {
				return fmt.Errorf("session %s statement %d: BEGIN inside an open transaction", session, i+1)
			}
			open = true
		case txnEnd, txnChain:
			if !open {
				return fmt.Errorf("session %s statement %d: COMMIT or ROLLBACK without BEGIN", session, i+1)
			}
			open = transactionEffect(s) == txnChain
		case txnSavepoint:
			if !open {
				return fmt.Errorf("session %s statement %d: SAVEPOINT, RELEASE and ROLLBACK TO need an open transaction", session, i+1)
			}
		}
	}
	if open {
		return fmt.Errorf("session %s ends inside an open transaction; add COMMIT", session)
	}
	return nil
}
