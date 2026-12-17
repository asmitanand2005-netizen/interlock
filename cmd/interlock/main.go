// Command interlock runs a PostgreSQL schema migration against concurrent
// application transactions and reports the interleavings where the
// migration stalls live traffic.
//
// M0 only prints a placeholder. The subcommands (run, explore, eval,
// reduce, replay) arrive with their milestones.
package main

import (
	"fmt"
	"os"
)

func main() {
	fmt.Fprintln(os.Stderr, "interlock: no commands yet (milestone M0 is setup only)")
	os.Exit(2)
}
