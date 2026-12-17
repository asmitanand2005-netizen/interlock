// Package oracle reads a schedule's trace and classifies what it saw: queue
// stalls behind a waiting migration (unbounded, or bounded by lock_timeout),
// app statements blocked by a lock the migration holds (long holds and brief
// ones), deadlocks, lock_timeout aborts with their retries, and whether the
// schedule passes. It works on snapshots only and never touches a database.
package oracle
