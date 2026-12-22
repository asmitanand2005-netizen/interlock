# Architecture review

Commit `6f57d2e`. Read line by line; nothing here comes from running Interlock. PostgreSQL facts marked "psql" are in `/srv/review/evidence`. Finding numbers (F) refer to `findings.md`, known items (K) to `known-issues.md`.

## Can CI pass when it should not?

**On an error: no, not that I could find.** By code, each of these exits non-zero and fails the workflow step (`interlock check "$CHECKS"`, `.github/workflows/interlock-check.yml`:64-67):

| Event | Exit | Where |
| --- | --- | --- |
| Engine error, divergence, lost server, step over 5 s | 2 | `explore.go`:266-274, `cli.go`:289-298 |
| Budget exhausted | 3 | `explore.go`:258-265, `cli.go`:339-340 |
| Unsupported or invalid input, missing `check`, `.yml` file, empty or missing folder | 2 | `cli.go`:163-205, 234-241 |
| App statement fails for a non-concurrency reason, no finding in that schedule | 2 | `explore.go`:71-82 |
| Cleanup fails after a clean search | 2 | `cli.go`:252-257, 184-187 |
| Interrupt | 2 | `cli.go`:130-136 |

The step has no `continue-on-error`, and the setup step uses `ON_ERROR_STOP`.

**On a check that tests less than it appears to: yes.** These exit 0 (predicted, not run):

1. Workloads in a subfolder of `CHECKS` are skipped with no message (F4).
2. A statement the probe cannot run turns every later measured hold into a guess; one "not probed" line is printed (F2).
3. A workload with no migration, or with `k: 0`, passes (F10).
4. Any `lock_timeout`, up to 24 days, makes a queue stall pass (F6).
5. The model gaps in F1, F3, F5 and F9.
6. A new migration file that no workload names is not noticed. Nothing links the migrations folder to the checks. This is a design limit, not a defect.

## Component walk

### CLI (`cmd/interlock`, `internal/cli`)

- **Does:** parses flags, opens the server, builds the template, probes, searches, prints, picks the exit code.
- **Invariant:** a broken or unfinished run never exits 0. Holds, see above.
- **Assumes:** one failing schedule either counts or was refuted (`cli.go`:276-288). It also checks for other failure reasons in the same schedule; `corpus` does not (`internal/corpus/corpus.go`:172-175), so the two can judge one schedule differently.
- **Lost at the boundary:** on a pass, everything observed. Row-lock waits, app statements that failed with 40001 or 55P03, bounded stalls and the number of schedules where the app waited are not printed (F8). A search whose only findings were refuted prints "FAIL: found at k=1" and exits 0 (F14).
- **Cancellation:** Ctrl-C is handled and cleanup runs on an uncancelled context. SIGTERM is not handled (`cmd/interlock/main.go`:17), and no command sweeps old `interlock_tpl_*` databases; only the tests do.

### Loader and migration parsing (`internal/workload`)

- **Does:** strict YAML, a small SQL scanner, transaction-shape checks, timer refusal, the migration file reader, compilation to steps.
- **Invariants:** one statement per step; every app transaction closed; no engine-visible real timer. Enforced from the text, with K5 and K14 as stated gaps.
- **Assumes, not enforced:** that a file's statements reach PostgreSQL one at a time. Many tools do not do that (F3). It also accepts a workload with no migration (K26, F10).
- **Lost at the boundary:** for app steps, any notion of duration. `Step.Hold` is empty for them (`plan.go`:83-93), and nothing asks (F1).
- **Compilation and transactions:** a brief statement stays a single autocommit step and a long one becomes `BEGIN`, statement, `COMMIT`, which PostgreSQL treats the same way. A group is one transaction, which is right. What is not preserved is time: a one-statement block, equal to the bare statement, gains two points where the app can be scheduled against its lock (F7).

### Probe (`internal/probe`)

- **Does:** runs each migration statement alone, commits it, and labels it long if a table was scanned or a file rewritten.
- **Invariant intended:** the engine always runs with a measured hold. Not kept: after one failure it falls back to the stated hold and then to a guess (F2).
- **What the label describes:** the statement, not a lock. Every lock the transaction holds inherits it, including one taken at the end of a long scan of the same table, and one taken for an instant after an `EXISTS` guard (F11).
- **What one statement at a time changes:** grouped statements are probed in separate transactions, so a temp table with `ON COMMIT DROP`, or a `SET LOCAL`, is gone for the next statement. The hold of a grouped statement is not used, but the failure poisons later statements outside the group (F2).
- **What it cannot see:** the second read of a table after a lock, and which schema a table is in when it pauses (F9); app data changes; `ANALYSE`, a spelling PostgreSQL accepts (psql, `e5.log`) and the `ANALYZE` special case misses (`probe.go`:426).
- **Determinism:** good. The counters are flushed before each read.

### Executor (`internal/exec`)

- **Does:** one connection per session, sends a step, polls `pg_locks` until everything has returned or waits, records a snapshot.
- **Invariant:** a schedule always meets the same state. Checked on every replay by outcome only, not by locks (`explore/dfs.go`:254-256). K13 is the known exception and fails closed.
- **What one step hides:** the inside of any statement. For the migration this is partly repaired by the long hold. For the app it is not (F1). It also hides the build phases of `CONCURRENTLY` (K15; `REINDEX CONCURRENTLY` and `DETACH PARTITION CONCURRENTLY` share this but the README names only the index forms).
- **Timers:** `lock_timeout` is a step that can fire whenever the migration waits, whatever its value. `deadlock_timeout` is a real 200 ms, and a cycle is always left for PostgreSQL to break, so the played timeout can never win against a deadlock. With the default 1 s and a short `lock_timeout` the real order is the opposite (F12).
- **Queue order, upgrades, indirect blocking:** left to PostgreSQL, which is the right choice. Upgrades by a session that already holds the table and soft reordering behave as in production.
- **Retry:** adds a `DROP INDEX CONCURRENTLY` that the deployed migration does not contain (F15).
- **Cleanup:** run databases are force-dropped, also after an engine error. A drop failure is reported.

### Lock snapshots (`internal/pg`)

- **Does:** maps `pg_locks` rows to sessions and names.
- **Keeps:** every waiting lock, and granted relation locks outside the system schemas.
- **Lost:** granted advisory, transaction and virtual transaction locks; schema names in `public` and in temporary schemas. A session's temp table named like a real one therefore shares its name in the oracle. I judge this very unlikely to matter and did not build a case.

### Oracle (`internal/oracle`)

- **Does:** for each app statement blocked by the migration, picks queue stall, held lock, or a recorded non-finding; adds deadlocks.
- **Invariant:** only locks on the victim's own relation count. Holds, and is well tested, including a check of the conflict table against the server.
- **Assumes:** the hold label is right; `lock_timeout` set means bounded (`oracle.go`:409, 283-285). Neither can be checked at this level.
- **Lock types:** relation locks are classified. A wait on a row, transaction, virtual transaction or advisory lock becomes "unclassified" and passes (K3).
- **Views, rules, partitions, foreign keys:** need no special handling, because the locks PostgreSQL takes are read rather than predicted.
- **Deadlocks:** a polled cycle is kept if any of its sessions was a victim, even when the victim belonged to a different cycle (`oracle.go`:565-571). A soft cycle through the queued migration is then blamed for the app's own deadlock (F13).

### Confirmation (`internal/confirm`)

- **Does:** replays to the finding, removes the migration, checks that the victim moves and nobody else changed.
- **Is it independent evidence?** Only for one question: would the app statement still wait, right now, without the migration? It answers that well, and it removes the row-lock false alarms. It does not test anything else:
  - It uses the same compiled plan, so a wrong hold label is confirmed. F7, F11 and F12 should all be reported as CONFIRMED.
  - It tests the moment, not the duration. A wait of a millisecond and one of an hour look the same.
  - It never runs on a pass, a bounded stall or an unclassified wait, so it says nothing about misses.
- So "38 of 38 confirmed" is close to what the design guarantees for relation-lock edges. It is weak evidence about real stalls.
- **Refutation:** a finding is refuted if the victim still waits for an app session. An earlier refutation is reused for a later schedule whose own experiment failed another way (F17).

### Exploration and pass policy (`internal/explore`)

- **Does:** depth-first search by preemption bound, with replay checks, budget and per-bound completeness.
- **Accounting:** correct as read. Completeness is set only when the search has no schedule left, and the budget test comes after that, so a budget equal to the number of schedules still counts as complete.
- **Assumes:** app errors 40xxx, 55P03 and 25P02 are ordinary outcomes. They are dropped without being counted or shown (F8).
- **Pass policy:** "gave up safely" is right about stalls. It does not mention what a stopped migration leaves behind, such as an invalid index.

### Reporting, replay and reduction (`explain`, `repro`, `reduce`)

- **Replay** trusts the hold written in the file and never measures it (`internal/cli/replay.go`:27), so an edited or old file can confirm a stall the migration no longer has.
- **Reduction** keeps the holds measured on the full workload. Removing a statement that made a later one brief (a validated `CHECK` before `SET NOT NULL`) leaves a label that no longer fits. The result is searched again only in the evaluation, not by `interlock reduce`.
- **Reduction of a deadlock** matches the set of sessions only (K27), so it can drift to a different deadlock between the same sessions.

### Corpus and evaluation (`corpus`, `eval`)

- A stall counts as found even when its only matching finding was refuted, and `corpus` then exits 0 (F14). Every published row shows full confirmation, so the published 23 of 23 does not depend on this.
- The ground truth shares the tool's assumptions. `eval/traffic/02` labels two instant DDLs in a group as a stall, while `corpus/safe/forms/05` labels three instant DDLs in one `DO` block as safe. `corpus/safe/negatives/03` labels a queue as safe because no second session kind is listed (F5).

## Tests and checking tools

- **Unit and integration tests** are thorough on the parts they cover: exit codes, cleanup after a dead server, the conflict table, replay divergence, the loader's refusals.
- **They mirror the model.** No test has a slow app statement without `BEGIN`, a one-statement group, a second read after a lock, two schemas with the same table name in the probe, a subfolder in `check`, or a workload with no migration. `TestNotProbed` checks the fallback only for a statement whose guess is already long.
- **`scripts/difftest`** is a real second judge for the queue, but it shares the assumption that matters most: one statement at a time, and every app statement instant. It also treats any `lock_timeout` as safe, compares only the verdict, and does not say how many of its 60 workloads were stalls. It cannot see F1, F5, F6 or any hold.
- **`scripts/plantbugs`** never runs the chosen test before planting, so a test that fails for another reason counts as "caught" (F16).
