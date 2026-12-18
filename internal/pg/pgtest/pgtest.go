// Package pgtest holds what every test package that talks to PostgreSQL
// shares.
package pgtest

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"go.uber.org/goleak"

	"github.com/asmitanand2005-netizen/interlock/internal/pg"
)

// Main is a test package's TestMain: it drops the databases a killed test
// run left behind (see pg.DropLeftovers), runs the tests, then checks they
// leaked nothing (see leaks). When the
// server is down it runs them anyway, so each test reports the connection
// error itself.
func Main(m *testing.M) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	dropped, _, err := pg.DropLeftovers(ctx, pg.DSN())
	cancel()
	if err != nil {
		fmt.Fprintf(os.Stderr, "pgtest: dropping leftover databases: %v\n", err)
	}
	if len(dropped) > 0 {
		fmt.Fprintf(os.Stderr, "pgtest: dropped %d leftover database(s): %v\n", len(dropped), dropped)
	}
	code := m.Run()
	if code == 0 {
		code = leaks()
	}
	os.Exit(code)
}

// leaks fails the package when its tests left something behind: a
// goroutine (goleak), an interlock database, or an interlock connection.
// The database and connection checks run only when no other process has a
// Server open, since those would be its own.
func leaks() int {
	code := 0
	if err := goleak.Find(); err != nil {
		fmt.Fprintf(os.Stderr, "pgtest: goroutines left running: %v\n", err)
		code = 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	// A backend exits a moment after its client closes the connection, so
	// look again for up to 2s before calling anything a leak.
	dbs, conns, checked, err := pg.Leaks(ctx, pg.DSN())
	for i := 0; err == nil && checked && (len(dbs) > 0 || len(conns) > 0) && i < 20; i++ {
		time.Sleep(100 * time.Millisecond)
		dbs, conns, checked, err = pg.Leaks(ctx, pg.DSN())
	}
	switch {
	case err != nil:
		fmt.Fprintf(os.Stderr, "pgtest: leak check: %v\n", err)
		code = 1
	case !checked:
		fmt.Fprintln(os.Stderr, "pgtest: another process has a server open; database and connection leak checks skipped")
	case len(dbs) > 0 || len(conns) > 0:
		fmt.Fprintf(os.Stderr, "pgtest: left behind: databases %v, connections %v\n", dbs, conns)
		code = 1
	}
	return code
}
