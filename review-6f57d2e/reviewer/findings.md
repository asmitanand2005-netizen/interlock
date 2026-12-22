# Candidate findings, ranked

Reviewer's findings at commit `6f57d2e`, before any Interlock run. Known items are in `known-issues.md`.

- **Verified:** the PostgreSQL behaviour, in plain psql on 16.16 (logs in `evidence/`), and every file, function and line.
- **PREDICTED, not verified:** everything said about what Interlock prints or returns, worked out from the code.
- Slow statements in the psql runs use `pg_sleep` per row to stand in for a large table. Interlock's repro files use the plain statement.
- Severity uses the brief's scale. Order: wrong passes in realistic use (F1 to F6), then the most likely false alarm (F7), then the rest. Within a group I weighed severity and likelihood together, so F3 (High, likely) stands above F4 (Critical, possible).
- Repro files are in `repro/`. Run each with `interlock check <file>` unless it says otherwise. None has been through the loader yet.

| # | Finding | Type | Severity | Likelihood | Repro |
| --- | --- | --- | --- | --- | --- |
| F1 | A slow app statement without BEGIN is treated as instant | miss | Critical | likely | `r01_autocommit_report.yaml` |
| F2 | One statement the probe cannot run turns every later measured hold into a guess | miss | Critical | possible | `r03_probe_gives_up.yaml` |
| F3 | A migration file without BEGIN is modelled as separate transactions, but many deploys run it as one | model gap (miss) | High | likely | `r04_file_without_begin.yaml` |
| F4 | check skips workloads in subfolders without a word | miss (silent pass) | Critical | possible | `r06_nested/` |
| F5 | A session kind is never run against itself | model gap (miss) | High | likely | `r02_one_kind_of_session.yaml` |
| F6 | Any lock_timeout makes a queue stall pass, up to 24 days | miss | High | possible | `r05_lock_timeout_1h.yaml` |
| F7 | One instant statement inside BEGIN and COMMIT is reported, and confirmed, as a held-lock stall | false alarm | High | very likely | `r10_one_statement_block.yaml` |
| F8 | App failures and row-lock waits caused by the migration are never shown on a pass | miss, misleading output | Medium | likely for row waits | `r08_nowait_fails.yaml` |
| F9 | The paused read checks only the first read, and pauses tables by bare name | miss | Medium | unlikely | `r09_second_read.yaml` |
| F10 | check passes a workload that cannot fail | miss (silent pass) | Medium | unlikely | `r07_no_migration.yaml` |
| F11 | Reading one row counts as a long hold | false alarm | Medium | possible | `r14_exists_guard.yaml` |
| F12 | A deadlock is reported that a short lock_timeout rules out | false alarm | Medium | possible | `r11_short_lock_timeout.yaml` |
| F13 | The app's own deadlock is blamed on a migration waiting in the queue | false alarm, wrong mechanism | Medium | unlikely | `r12_app_deadlock_blamed.yaml` |
| F14 | corpus scores a refuted stall as found, and a refuted search prints FAIL while exiting 0 | misleading output | Medium | possible | `r13_refuted_scored_found.yaml` |
| F15 | Interlock's retry drops the invalid index; the deployed migration does not | model gap | Medium | possible | `r15_cic_if_not_exists.yaml` |
| F16 | plantbugs reports "caught" when the test fails for any other reason | misleading output | Low | possible | `r16_plantbugs_no_db.sh` |
| F17 | An earlier refutation excuses a later schedule whose own experiment failed another way | miss | Low | very unlikely | `r17_stale_refutation_test.go` |
| F18 | Small robustness gaps | broken run or minor | Low | varies | One command each |

## F1. A slow app statement without BEGIN is treated as instant

- **Kind:** concrete defect in the model. **Type:** miss. **Severity:** Critical. **Likelihood:** likely: the long autocommit report is the textbook cause of this stall.
- **Where:** `Compile`, `internal/workload/plan.go`:83-93 (app steps carry no hold); `Measure`, `internal/probe/probe.go`:87-118 (only migration statements are measured); `settle`, `internal/exec/executor.go`:437-470 (a step ends when the statement returns).
- **Repro:** `r01_autocommit_report.yaml`, control `r01_control_begin_commit.yaml`.
- **PostgreSQL:** A `SELECT` over 1000 rows made to take 4.2 s, with no `BEGIN`: the `ALTER TABLE` waited for it and an `INSERT` queued behind the `ALTER` for 3192 ms (`e1.log`).
- **Interlock (PREDICTED):** r01 exits 0. The control, which only adds `BEGIN` and `COMMIT` around the same `SELECT`, exits 1 with a queue stall.
- **New or known:** New. K22 says how to model a transaction that stays open; nothing says a slow single statement needs it.
- **Notes:** The statement returns before the migration can be sent, so no schedule has the migration waiting behind it. The same applies to batch jobs and `INSERT ... SELECT`. Workaround today: wrap every slow app statement in a transaction.

## F2. One statement the probe cannot run turns every later measured hold into a guess

- **Kind:** concrete defect. **Type:** miss. **Severity:** Critical. **Likelihood:** possible: needs a procedure that commits, or a grouped temp table, before a slow change.
- **Where:** `measurePass`, `internal/probe/probe.go`:181-198; `Hold.Used`, 57-65; `apply`, 359 and 382 (always in its own transaction, always committed); `GuessHold`, `internal/workload/hold.go`:14-48.
- **Repro:** `r03_probe_gives_up.yaml`, `r03b_temp_table_in_group.yaml`, control `r03_control_no_call.yaml`.
- **PostgreSQL:** `CALL` of a procedure with an inner `COMMIT` fails inside a transaction and works on its own. A temp table with `ON COMMIT DROP` is gone for the next statement if each is committed. `ADD COLUMN ... DEFAULT new_ref()` changes the table's filenode, so it rewrites under ACCESS EXCLUSIVE (`e5.log`).
- **Interlock (PREDICTED):** r03 and r03b print one "not probed" line and exit 0. The control, the same rewrite alone, exits 1 with a held lock.
- **New or known:** New. K16 lists limits of the measurement, not this fallback.
- **Notes:** The guess knows seven volatile functions by name, so a default from the project's own function reads as brief. A stated `hold: brief` is also trusted here. Failing closed when a hold cannot be measured would fix it.

## F3. A migration file without BEGIN is modelled as separate transactions, but many deploys run it as one

- **Kind:** design tradeoff; the README claim is overstated. **Type:** model gap (miss). **Severity:** High. **Likelihood:** likely: tools that send a file as one string, or wrap each file in a transaction.
- **Where:** `MigrationFromSQL`, `internal/workload/migrationfile.go`:117-120; `migrationSteps`, `plan.go`:127-129.
- **Repro:** `r04_file_without_begin.yaml` with `r04_two_statements.sql`, control `r04_control_group.yaml`.
- **PostgreSQL:** The same two `ALTER TABLE`s: sent as one string (`psql -c`), `orders` stayed locked while the second waited, and a writer waited 2193 ms. Sent one by one (`psql -f`), the writer took 1 ms (`e4.log`).
- **Interlock (PREDICTED):** r04 exits 0. The control, the same statements in a `group`, exits 1.
- **New or known:** Materially worse than K25: the rule is documented, but as "read as a deploy runs it", and the result is a pass on a real stall.
- **Notes:** Verified for `psql -c`. That particular migration tools behave this way is general knowledge I did not check here. `regressions/09`, the project's own safe example, has this shape.

## F4. check skips workloads in subfolders without a word

- **Kind:** concrete defect. **Type:** miss (silent pass). **Severity:** Critical. **Likelihood:** possible: any project that sorts its checks into folders.
- **Where:** `workloadFiles`, `internal/cli/cli.go`:215-218.
- **Repro:** `r06_nested/` (run `interlock check r06_nested`).
- **PostgreSQL:** Not a PostgreSQL question.
- **Interlock (PREDICTED):** "1 checks", exit 0; `2026/20_unsafe.yaml`, which exits 1 on its own, is not mentioned.
- **New or known:** New. A `.yml` file is refused so that "a check cannot be skipped by its file name"; a folder is not. `corpus` walks subfolders.
- **Notes:** A folder that holds only subfolders does fail, with "no .yaml workloads". `TestWorkloadFiles` includes a directory named `e.yaml` and expects it to be left out.

## F5. A session kind is never run against itself

- **Kind:** design tradeoff. **Type:** model gap (miss). **Severity:** High. **Likelihood:** likely: listing each kind of transaction once is what the README suggests.
- **Where:** `Compile`, `plan.go`:83-93 (one connection per listed session).
- **Repro:** `r02_one_kind_of_session.yaml`, control `r02_control_two_copies.yaml`.
- **PostgreSQL:** Two connections running the same report transaction: the second waited 2005 ms behind the queued `ALTER` (`e1.log`).
- **Interlock (PREDICTED):** r02 exits 0. The control, the same session listed twice, exits 1.
- **New or known:** Materially worse than K23, which says a session is a kind of transaction and not every connection, but not that this can hide a stall. `corpus/safe/negatives/03` labels the case safe.
- **Notes:** A warning when no app session could ever be a victim would catch most of it.

## F6. Any lock_timeout makes a queue stall pass, up to 24 days

- **Kind:** design tradeoff. **Type:** miss. **Severity:** High. **Likelihood:** possible: timeouts of minutes are set in practice.
- **Where:** `Analyze`, `internal/oracle/oracle.go`:409; `Edges`, 283-285; `lockTimeoutMS`, `internal/workload/workload.go`:264-283.
- **Repro:** `r05_lock_timeout_1h.yaml`.
- **PostgreSQL:** With `lock_timeout = '1h'` the writer waited 3410 ms, until the report ended (`e8.log`).
- **Interlock (PREDICTED):** Exit 0, "PASS: no failure in any schedule", with no mention of the hour.
- **New or known:** Materially worse than K19: documented that the value is not used for timing, not that a one-hour stall is a pass.
- **Notes:** A limit in the workload (`max_lock_timeout`), or printing the longest bounded stall on a pass, would be enough.

## F7. One instant statement inside BEGIN and COMMIT is reported, and confirmed, as a held-lock stall

- **Kind:** concrete defect. **Type:** false alarm. **Severity:** High. **Likelihood:** very likely: migration tools wrap single statements, often with a row in a version table.
- **Where:** `migrationSteps`, `plan.go`:113-121 (each group statement is a step, whatever its own hold); `Edges`, `oracle.go`:263.
- **Repro:** `r10_one_statement_block.yaml`; `r10b_two_ddls_group.yaml` against `r10b_two_ddls_do.yaml`.
- **PostgreSQL:** `BEGIN; ALTER TABLE ... ADD COLUMN; COMMIT` holds its lock for about 1 ms; the bare statement is the same transaction (`e2.log`).
- **Interlock (PREDICTED):** r10 exits 1, held-across-group, CONFIRMED. `regressions/01`, the same change without `BEGIN`, passes. Two DDLs in a group exit 1; the same two in one `DO` block exit 0.
- **New or known:** New for one statement: K18 is about a lock held across several. For two statements it is documented, but the `DO` pair shows the verdict follows the syntax.
- **Notes:** With F3 this leaves no good way to model a transactional tool: leave `BEGIN` out and stalls are missed, put it in and every change fails.

## F8. App failures and row-lock waits caused by the migration are never shown on a pass

- **Kind:** concrete defect (README claim false). **Type:** miss, misleading output. **Severity:** Medium. **Likelihood:** likely for row waits, possible for NOWAIT and serialization errors.
- **Where:** `appFailures`, `internal/explore/explore.go`:137-138; `report`, `internal/cli/cli.go`:399-400.
- **Repro:** `r08_nowait_fails.yaml`, `r08b_serialization.yaml`, `r08c_row_wait_unreported.yaml`.
- **PostgreSQL:** `LOCK ... NOWAIT` fails while the index build is open, and also while an `ALTER` is only queued. A REPEATABLE READ transaction fails with "could not serialize access" after an instant migration `UPDATE`. A row update waited 1214 ms for a grouped backfill (`e8.log`).
- **Interlock (PREDICTED):** All three exit 0 with only the PASS line.
- **New or known:** Materially worse than K3 and K24: both say these do not fail a run; README:412 also says row waits are reported, and on a pass they are not.
- **Notes:** The counts already exist (`Result.AppWaited`, `Report.Count`); `corpus` prints one of them.

## F9. The paused read checks only the first read, and pauses tables by bare name

- **Kind:** concrete defect. **Type:** miss. **Severity:** Medium. **Likelihood:** unlikely: needs a DO block or function that locks one table and reads another.
- **Where:** `pauseAt`, `internal/probe/probe.go`:286-289 (stops at the first pause), 260 (name without schema), 291-298 (no pause means not held).
- **Repro:** `r09_second_read.yaml`, `r09b_same_name_in_public.yaml`, and a control for each.
- **PostgreSQL:** Read `orders`, alter `customers`, read `orders` again: the app waited 3550 ms on `customers`. `LOCK TABLE "orders"` locks `public.orders`, not `app.orders` (`e6.log`).
- **Interlock (PREDICTED):** r09 and r09b are measured brief and exit 0. The controls exit 1.
- **New or known:** New. K16 describes the pause as deciding whether the lock is held during the read.
- **Notes:** Schema-per-tenant databases are where the second trigger could appear.

## F10. check passes a workload that cannot fail

- **Kind:** concrete defect. **Type:** miss (silent pass). **Severity:** Medium. **Likelihood:** unlikely, but nothing would reveal it.
- **Where:** `Validate`, `workload.go`:224-226 (k of 0 accepted); `checkPath`, `cli.go`:234-243; `Compile`, `plan.go`:80.
- **Repro:** `r07_no_migration.yaml`, `r07b_k0.yaml`.
- **PostgreSQL:** Not a PostgreSQL question.
- **Interlock (PREDICTED):** Both exit 0 with PASS.
- **New or known:** Materially worse than K26: optional in the format, but in `check` it means a pass that tested nothing. The README says every corpus stall needs k = 1, so k = 0 cannot find one.
- **Notes:** The general form is a check in which no app statement ever waited or touched a migrated table. Printing that count would show it.

## F11. Reading one row counts as a long hold

- **Kind:** concrete defect. **Type:** false alarm. **Severity:** Medium. **Likelihood:** possible: guarded DDL in DO blocks.
- **Where:** `judge`, `internal/probe/probe.go`:450 (any rise in `seq_scan` or `idx_scan`).
- **Repro:** `r14_exists_guard.yaml`.
- **PostgreSQL:** `IF EXISTS (SELECT 1 FROM orders)` raised `seq_scan` by 1 and `seq_tup_read` by 1 (`e6.log`).
- **Interlock (PREDICTED):** Exit 1, held lock, CONFIRMED, for an instant `ADD COLUMN`.
- **New or known:** New. K16 mentions false alarms only for orders the app never runs.
- **Notes:** `seq_tup_read` cannot decide alone on small tables, but one tuple out of many is a usable sign.

## F12. A deadlock is reported that a short lock_timeout rules out

- **Kind:** design tradeoff. **Type:** false alarm. **Severity:** Medium. **Likelihood:** possible: lock_timeout under 500 ms with the default deadlock_timeout.
- **Where:** `deadlockTimeout`, `internal/exec/executor.go`:33 and 191-194; `timeoutEnabled`, 253-256 with `settle`, 485-533 (a cycle is always left to PostgreSQL).
- **Repro:** `r11_short_lock_timeout.yaml`.
- **PostgreSQL:** Same order, three settings (`e3.log`): `deadlock_timeout` 1s with `lock_timeout` 400ms, the migration times out and `ANALYZE` succeeds; 200ms with 400ms, `ANALYZE` is aborted; 1s with 2s, aborted.
- **Interlock (PREDICTED):** Exit 1, deadlock, CONFIRMED.
- **New or known:** New. K28 is about 1s and 2s timeouts, where the deadlock is real.
- **Notes:** For this pattern the deadlock needs `deadlock_timeout` to be at most twice `lock_timeout`: `ANALYZE` starts waiting after the build does, and each of the two waits the build makes in this workload is capped by `lock_timeout`.

## F13. The app's own deadlock is blamed on a migration waiting in the queue

- **Kind:** concrete defect. **Type:** false alarm, wrong mechanism. **Severity:** Medium. **Likelihood:** unlikely: the app sessions must be able to deadlock by themselves.
- **Where:** `deadlocks`, `internal/oracle/oracle.go`:565-571; counted by `Collector.Excused`, `internal/confirm/confirm.go`:425-434.
- **Repro:** `r12_app_deadlock_blamed.yaml`, control `r12_control_unrelated_table.yaml`.
- **PostgreSQL:** The two sessions deadlock with and without the migration. With it, PostgreSQL first reorders the queue; the error then names only the two app sessions, and the `ALTER` completes (`e7.log`).
- **Interlock (PREDICTED):** Exit 1: deadlock between holder, migration and worker, NOT CONFIRMED. Exit 2 is possible if a replay picks another victim. The control exits 0.
- **New or known:** New mechanism. K17 explains why an unconfirmed finding counts, not why this one is raised.
- **Notes:** The polled cycle is kept because one of its sessions was the victim of the other cycle.

## F14. corpus scores a refuted stall as found, and a refuted search prints FAIL while exiting 0

- **Kind:** concrete defect. **Type:** misleading output. **Severity:** Medium. **Likelihood:** possible: affects anyone measuring recall with corpus.
- **Where:** `Result.run` and `judge`, `internal/corpus/corpus.go`:193-195 and 232-233; `corpusExit`, `internal/cli/corpus.go`:74; `report`, `internal/cli/cli.go`:390-396 against 336-342.
- **Repro:** `r13_refuted_scored_found.yaml` (run `corpus` and `check` on it).
- **PostgreSQL:** The app statement would wait for another session's row lock without the migration (`blind2/CHECK.md`, case 06, shows the same situation).
- **Interlock (PREDICTED):** `corpus`: "found", 0 of 1 confirmed, exit 0. `check`: "FAIL: found at k=1" in the text, exit 0.
- **New or known:** New. The runner should require confirmation before scoring a stall as found.
- **Notes:** The published 23 of 23 is not affected: every row there is confirmed.

## F15. Interlock's retry drops the invalid index; the deployed migration does not

- **Kind:** design tradeoff. **Type:** model gap. **Severity:** Medium. **Likelihood:** possible: CREATE INDEX CONCURRENTLY IF NOT EXISTS with a retrying tool.
- **Where:** `handle`, `internal/exec/executor.go`:601-606; `CleanupStep`, `internal/workload/retry.go`:106.
- **Repro:** `r15_cic_if_not_exists.yaml`.
- **PostgreSQL:** After a timeout, the second attempt says "already exists, skipping", exits 0 and leaves `indisvalid = false`; without `IF NOT EXISTS` it fails (`e8.log`).
- **Interlock (PREDICTED):** Exit 0, with the assert that the index is valid passing in every completed schedule.
- **New or known:** New. K8 implies that a cleanup happens; no document says a step is added that the file does not have.

## F16. plantbugs reports "caught" when the test fails for any other reason

- **Kind:** concrete defect in the test tooling. **Type:** misleading output. **Severity:** Low. **Likelihood:** possible.
- **Where:** `plant`, `scripts/plantbugs/main.go`:396-423.
- **Repro:** `r16_plantbugs_no_db.sh`.
- **PostgreSQL:** Not a PostgreSQL question.
- **Interlock (PREDICTED):** With no database reachable, both bugs print "caught" and the command exits 0.
- **New or known:** New. It matters for the mutation calibration in the discovery pass: run each named test unplanted first.

## F17. An earlier refutation excuses a later schedule whose own experiment failed another way

- **Kind:** concrete defect in the logic; no real workload found that reaches it. **Type:** miss. **Severity:** Low. **Likelihood:** very unlikely.
- **Where:** `Collector.Add`, `internal/confirm/confirm.go`:413; `Excused`, 425-434.
- **Repro:** `r17_stale_refutation_test.go`.
- **PostgreSQL:** Not shown in PostgreSQL.
- **Interlock (PREDICTED):** The unit test fails: the second schedule is excused.
- **New or known:** New. It contradicts README:221, "any other unconfirmed finding still counts".
- **Notes:** Related: an app statement's error is ignored when the schedule has a finding (`explore.go`:78), and stays ignored if that finding is then refuted. I expect the same error to appear in another schedule.

## F18. Small robustness gaps

- **Kind:** concrete defects. **Type:** broken run or minor. **Severity:** Low. **Likelihood:** varies.
- **Where:** (a) `connect`, `executor.go`:191-216: needs the right to set `deadlock_timeout`. (b) `Open`, `internal/pg/server.go`:46-80: no server version check. (c) `cmd/interlock/main.go`:17: SIGTERM leaves databases behind. (d) `probe.go`:426: `ANALYSE` is not recognised. (e) `replayPath`, `internal/cli/replay.go`:27: the hold in the file is trusted.
- **Repro:** One command each; see C5, C32 and C35 in `claims.md`.
- **PostgreSQL:** (a) "permission denied to set parameter" (`e8.log`). (d) `ANALYSE` is accepted and moves no counter (`e5.log`).
- **Interlock (PREDICTED):** (a) exit 2 for every command. (b) runs without a warning. (c) databases remain. (d) measured brief. (e) a file edited to `hold: long` replays as confirmed.
- **New or known:** New; (a) contradicts README:59.

## Looked at and not reported

- **Wrong refutation hiding a real stall.** I looked for a schedule where the victim waits for a row only because another session was itself held up by the migration. That other session is then a victim too, and its own finding counts. No case found.
- **A lock taken in the middle of a statement.** Taking table B before or after the migration takes table A gives the same lock state, so splitting the statement adds nothing for plain table locks. Argued, not tested.
- **Same table name in a temporary schema.** The oracle uses bare names for temp tables, so a collision is possible. It affects single schedules only, as far as I can see.
- **Search completeness and budget accounting.** Read closely; no fault found.

## Not settled in this phase

- Every PREDICTED line above.
- Whether F13 gives exit 1 or a divergence error.
- Whether the loader accepts all repro files as written.
- Which migration tools send a file as one string (F3). Only `psql -c` was tested.
- How often stalls that need more than two preemptions occur in practice (K4).
