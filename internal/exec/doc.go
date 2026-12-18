// Package exec is the step executor. It sends one statement at a time on its
// session and polls until the statement has returned or waits for a lock, so
// a schedule always meets the same state. Every step is recorded with a
// snapshot of the locks after it.
package exec
