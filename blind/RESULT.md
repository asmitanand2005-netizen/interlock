# Blind test result

## The single run (the blind score)

Commit `a15886a`, PostgreSQL 16.16, 20 Dec 2026. Command, from the repository root:

```
interlock corpus -k 2 -budget 1000 blind/cases
```

Output, exactly as printed (stderr), exit code 2, in under a second:

```
interlock: blind\cases\12_rename_column_timeout_gives_up.yaml:20: session picker ends inside an open transaction; add COMMIT
```

**Score: none. No workload was evaluated.** `corpus` loads every file before it runs any, and stops at the first it refuses. Case 12 ends the `picker` session inside an open transaction, which Interlock's loader refuses. The brief told the author this was allowed ("A transaction left open at the end of a session's list is fine"), so the fault is in the brief, not in the case or in its answer. This result stands as the blind score and is not changed.
