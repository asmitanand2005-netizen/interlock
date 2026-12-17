// Command interlock runs a PostgreSQL schema migration against concurrent
// application transactions and reports the interleavings where the
// migration stalls live traffic.
package main

import (
	"context"
	"os"
	"os/signal"

	"github.com/asmitanand2005-netizen/interlock/internal/cli"
)

func main() {
	// Ctrl-C cancels the context: the run in progress stops, its session
	// backends are cancelled and its database is dropped before exit.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	code := cli.Main(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}
