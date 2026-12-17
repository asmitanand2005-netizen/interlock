package oracle

import "strings"

// The eight table lock modes, weakest first, as pg_locks names them.
const (
	AccessShare          = "AccessShareLock"
	RowShare             = "RowShareLock"
	RowExclusive         = "RowExclusiveLock"
	ShareUpdateExclusive = "ShareUpdateExclusiveLock"
	Share                = "ShareLock"
	ShareRowExclusive    = "ShareRowExclusiveLock"
	Exclusive            = "ExclusiveLock"
	AccessExclusive      = "AccessExclusiveLock"
)

// Modes lists the table lock modes, weakest first.
var Modes = []string{
	AccessShare, RowShare, RowExclusive, ShareUpdateExclusive,
	Share, ShareRowExclusive, Exclusive, AccessExclusive,
}

// conflicts is the table in "Conflicting Lock Modes" of the PostgreSQL 16
// docs (13.3.1): for each mode, the modes it cannot be granted alongside.
// The table is symmetric; TestConflictsMatchPostgres checks every pair
// against a real server.
var conflicts = map[string][]string{
	AccessShare:          {AccessExclusive},
	RowShare:             {Exclusive, AccessExclusive},
	RowExclusive:         {Share, ShareRowExclusive, Exclusive, AccessExclusive},
	ShareUpdateExclusive: {ShareUpdateExclusive, Share, ShareRowExclusive, Exclusive, AccessExclusive},
	Share:                {RowExclusive, ShareUpdateExclusive, ShareRowExclusive, Exclusive, AccessExclusive},
	ShareRowExclusive:    {RowExclusive, ShareUpdateExclusive, Share, ShareRowExclusive, Exclusive, AccessExclusive},
	Exclusive:            {RowShare, RowExclusive, ShareUpdateExclusive, Share, ShareRowExclusive, Exclusive, AccessExclusive},
	AccessExclusive:      Modes,
}

// Conflicts reports whether two table lock modes conflict. Unknown modes
// (row-level or advisory lock modes, say) conflict with nothing here.
func Conflicts(a, b string) bool {
	for _, m := range conflicts[a] {
		if m == b {
			return true
		}
	}
	return false
}

// ModeName turns a pg_locks mode into the words the docs use:
// "AccessExclusiveLock" becomes "ACCESS EXCLUSIVE".
func ModeName(mode string) string {
	m := strings.TrimSuffix(mode, "Lock")
	var b strings.Builder
	for i, r := range m {
		if i > 0 && r >= 'A' && r <= 'Z' {
			b.WriteByte(' ')
		}
		b.WriteRune(r)
	}
	return strings.ToUpper(b.String())
}
