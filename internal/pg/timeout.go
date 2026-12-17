package pg

import (
	"context"
	"time"
)

// CallTimeout bounds every single database call made by this package and the
// executor: a query on the monitor connection, a CREATE or DROP DATABASE, a
// set_config. If the server hangs, the call fails after this long instead of
// hanging the run. Workload statements are the one exception: waiting for a
// lock is their job, so they are bounded by the executor's step and run
// limits instead.
const CallTimeout = 10 * time.Second

// DatabaseTimeout bounds CREATE DATABASE and DROP DATABASE, which copy or
// delete files and can be slow on a loaded machine. It is generous on
// purpose: when a deadline expires, pgx closes the connection, and the admin
// connection is shared by every later run.
const DatabaseTimeout = time.Minute

// SetupTimeout bounds running a workload's setup SQL into its template,
// which may insert many rows, and reading every row back for a fingerprint.
const SetupTimeout = 2 * time.Minute

// Bounded returns ctx limited to CallTimeout. A caller's own, shorter
// deadline still wins: WithTimeout keeps the earlier of the two.
func Bounded(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, CallTimeout)
}
