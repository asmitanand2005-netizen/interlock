package pg

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"
)

// TestMain drops the databases a killed test run left behind, as
// pgtest.Main does for the other packages (pgtest imports this package, so
// it cannot be used here).
func TestMain(m *testing.M) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	dropped, _, err := DropLeftovers(ctx, DSN())
	cancel()
	if err != nil {
		fmt.Fprintf(os.Stderr, "pg: dropping leftover databases: %v\n", err)
	}
	if len(dropped) > 0 {
		fmt.Fprintf(os.Stderr, "pg: dropped %d leftover database(s): %v\n", len(dropped), dropped)
	}
	os.Exit(m.Run())
}
