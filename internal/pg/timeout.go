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

// SetupTimeout bounds running a workload's setup SQL into its template,
// which may insert many rows.
const SetupTimeout = 2 * time.Minute

// Bounded returns ctx limited to CallTimeout. A caller's own, shorter
// deadline still wins: WithTimeout keeps the earlier of the two.
func Bounded(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, CallTimeout)
}
