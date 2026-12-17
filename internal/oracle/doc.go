// Package oracle classifies a finished or blocked schedule: migration-induced stall, writes blocked by a granted migration lock, deadlock (40P01) or lock_timeout abort (55P03).
//
// Empty in M0. Built in M2.
package oracle
