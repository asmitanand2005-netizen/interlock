// Package explore enumerates schedules of a workload and applies the pass
// policy over them.
//
// A Scheduler decides which steps each schedule takes. DFS is bounded
// depth-first search with an iterative preemption bound (k = 0, then 1,
// then 2), as in Microsoft's CHESS. M5 adds a seeded random scheduler
// behind the same interface.
//
// Exploration is stateless: a database cannot be rewound, so every
// schedule starts on a fresh copy of the template and replays its prefix.
// DFS stores what each prefix step observed and what was enabled after it,
// and checks every replay against that record; a difference is an engine
// error (ErrDiverged), never a silently different tree.
package explore
