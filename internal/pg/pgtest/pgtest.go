// Package pgtest holds what every test package that talks to PostgreSQL
// shares.
package pgtest

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/asmitanand2005-netizen/interlock/internal/pg"
)

// Main is a test package's TestMain: it drops the databases a killed test
// run left behind (see pg.DropLeftovers), then runs the tests. When the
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
	os.Exit(m.Run())
}
