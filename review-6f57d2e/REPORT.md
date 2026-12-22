# Interlock review: what can and cannot be trusted

Reviewed commit `6f57d2e64d9b162e97c37561ef6f9595f9c39c91` (`main` on 2026-12-22). Blind suite frozen in commit `0e16ad85f4154bc4815dc289092dfc7f6d49ee0a`, pushed before Interlock was run on any case. Nothing under review was changed; every file added is in `review-6f57d2e/`.

"Verified" means run in this review, with the file named. Anything else is marked unverified.

## A. Executive assessment

**A finding from Interlock is usually worth acting on. A PASS is not enough on its own to ship a migration.**

Within its own model, Interlock is accurate and repeatable. The weakness is what the model leaves out: several ordinary situations produce a wrong PASS with exit 0, which CI would act on.

| Guarantee | Verdict | Evidence |
| --- | --- | --- |
| Finds the stalls its model covers | **Justified** | Blind suite: 9 of 10 unsafe cases found, each with the right mechanism and confirmed. Repo corpus 40 of 40 on rerun. |
| Few false alarms | **Justified, with one common exception** | 0 of 10 blind safe cases. But one instant statement inside `BEGIN`/`COMMIT` is reported whenever the app touches that table (F7). |
| Same input, same answer | **Justified** | 20 cases, 3 runs each: same verdict, finding and schedule count. 60 altered versions of 12 cases: no verdict changed. |
| Errors never pass CI | **Justified** | Engine errors, unsupported input and an exhausted budget gave exit 2 or 3 in every case tried. No path to exit 0 found in the code. |
| "No schedule within k preemptions stalls" | **Overstated** | Holds only inside the model. A slow statement without `BEGIN` stalls the app and passes (F1). |
| Holds are measured | **Overstated** | One statement the probe cannot run turns every later hold into a guess (F2). |
| "Confirmed by experiment" | **Overstated** | It shows the app waits for the migration at that moment. It does not test how long, so it also confirms F7, F11 and F12. |
| "The file is read as a deploy runs it" | **Overstated** | False for a deploy that sends the file as one string (F3). |

**Recommendation:** use it to find problems, and treat a PASS as "no stall found in the orders I described". Before relying on it as a CI gate, fix F1, F2, F4 and F7.

## B. Architecture map

| Component | Responsibility | Key invariant | Where it breaks |
| --- | --- | --- | --- |
| CLI `internal/cli` | Run, print, choose the exit code | A broken or unfinished run never exits 0 (holds) | Skips subfolders (F4); hides what a pass observed (F8) |
| Loader `internal/workload` | Strict YAML, SQL scanning, compile to steps | One statement per step; every transaction closes (holds) | App steps carry no duration (F1); file statements assumed separate (F3) |
| Probe `internal/probe` | Label each migration statement brief or long | Always a measured hold | Falls back to a guess (F2); one label for all of a statement's locks (F9, F11) |
| Executor `internal/exec` | One step at a time; wait until settled | Same schedule, same state (checked on replay) | Hides the inside of a statement; real 200 ms deadlock timer against a played `lock_timeout` (F12) |
| Snapshots `internal/pg` | Read `pg_locks` and blockers | Every waiting lock kept | Granted row, advisory and transaction locks dropped |
| Oracle `internal/oracle` | Classify each wait | Only locks on the victim's relation count (holds) | Trusts the hold label; any `lock_timeout` means bounded (F6); row waits never count (known) |
| Confirmation `internal/confirm` | Remove the migration, see if the app moves | Nobody else is disturbed (holds) | Not independent of the hold label; never runs on a pass |
| Exploration `internal/explore` | Bounded search, pass policy | Completeness and budget are honest (holds) | Drops app errors silently (F8) |
| Replay, reduction | Reproduce and shrink | Replays must match | Replay trusts the hold saved in the file |

The full walk, with assumptions and lost information at each boundary, is in `reviewer/architecture.md`.

**Can CI fail open?** On errors, no path was found. On checks that test less than they appear to, yes: F1 to F6, F9 and F10 all exit 0 (verified).

## C. Ranked findings

All line numbers are at the reviewed commit. Reproductions are in `reviewer/repro/`; Interlock's output is in `discovery/out/repro/`; PostgreSQL evidence is in `reviewer/evidence/` and `discovery/psql/real.txt`. Every finding below was predicted from the code first and then **verified by running Interlock**, except where noted. Longer notes: `reviewer/findings.md`.

By the brief's scale any wrong PASS could be Critical. I use Critical for defects reachable with ordinary input, and High where the behaviour is partly documented or is a modelling choice.

| # | Finding | Type | Severity | Likelihood | New? |
| --- | --- | --- | --- | --- | --- |
| F1 | A slow app statement without `BEGIN` counts as instant | miss | Critical | likely | new |
| F2 | One unmeasurable statement turns later holds into guesses | miss | Critical | possible | new |
| F4 | `check` silently skips subfolders | silent pass | Critical | possible | new |
| F7 | One instant statement in `BEGIN`/`COMMIT` is a "confirmed" stall | false alarm | High | very likely | new |
| F3 | A file without `BEGIN` is modelled as separate transactions | model gap (miss) | High | likely | worse than K25 |
| F5 | A session is never run against a copy of itself | model gap (miss) | High | likely | worse than K23 |
| F6 | Any `lock_timeout`, even 1 hour, makes a queue stall pass | miss | High | possible | worse than K19 |
| F9 | The probe's paused read can wrongly turn long into brief | miss | Medium | unlikely | new |
| F8 | Row waits and app errors the migration causes are not shown on a pass | misleading output | Medium | likely | worse than K3, K24 |
| F10 | `check` passes with no migration, or with `k: 0` | silent pass | Medium | unlikely | worse than K26 |
| F11 | Reading one row counts as a long hold | false alarm | Medium | possible | new |
| F12 | Reports a deadlock that a short `lock_timeout` prevents | false alarm | Medium | possible | new |
| F13 | The app's own deadlock is blamed on a queued migration | false alarm | Medium | unlikely | new |
| F14 | `corpus` scores a refuted stall as found; `check` prints FAIL and exits 0 | misleading output | Medium | possible | new |
| F15 | Interlock's retry drops an invalid index; the real migration does not | model gap | Medium | possible | new |
| F16 | `plantbugs` says "caught" when tests fail for lack of a database | test tooling | Low | possible | new |
| F17 | An earlier refutation excuses a later, different failure | miss | Low | very unlikely | new |
| F18 | Smaller gaps, listed below | mixed | Low | varies | new |

"K" numbers refer to `reviewer/known-issues.md`.

### F1. A slow app statement without `BEGIN` counts as instant

- **Where:** `internal/workload/plan.go:83-93` (`Compile`: app steps have no hold); `internal/probe/probe.go:87-118` (`Measure`: only migration statements).
- **Reproduce:** `r01_autocommit_report.yaml`; control `r01_control_begin_commit.yaml`.
- **PostgreSQL:** on 3 million rows, with no sleeps, a 7.7 s `SELECT` held up the `ALTER TABLE`, and an `INSERT` waited **6.9 s** behind it. `pg_blocking_pids` named the migration.
- **Interlock:** PASS, search complete, exit 0. Adding `BEGIN`/`COMMIT` around the same `SELECT` gives exit 1.
- **Limits:** `docs/WORKLOAD.md` says how to model a transaction that stays open. Nothing says a slow single statement needs the same. **Workaround today:** wrap every slow app statement in `BEGIN`/`COMMIT`.

### F2. One unmeasurable statement turns later holds into guesses

- **Where:** `internal/probe/probe.go:181-198` (`measurePass`), `57-65` (`Hold.Used`); `internal/workload/hold.go:14-48` (`GuessHold`).
- **Reproduce:** `r03_probe_gives_up.yaml` (a `CALL` that commits) and `r03b_temp_table_in_group.yaml` (`ON COMMIT DROP` temp table in a group); control `r03_control_no_call.yaml`.
- **PostgreSQL:** the later `ADD COLUMN ... DEFAULT new_ref()` rewrites the table. On 3 million rows an `INSERT` waited **4.2 s**.
- **Interlock:** prints one "not probed" line, guesses brief, exit 0. The control, the same rewrite alone, exits 1.

### F4. `check` silently skips subfolders

- **Where:** `internal/cli/cli.go:215-218` (`workloadFiles`).
- **Reproduce:** `interlock check r06_nested`.
- **Interlock:** "1 checks", exit 0. The skipped `2026/20_unsafe.yaml` exits 1 on its own. `corpus` does walk subfolders.

### F7. One instant statement in `BEGIN`/`COMMIT` is a "confirmed" stall

- **Where:** `internal/workload/plan.go:113-121` (`migrationSteps`); `internal/oracle/oracle.go:263` (`Edges`).
- **Reproduce:** `r10_one_statement_block.yaml`. Also `r10b_two_ddls_group.yaml` (exit 1) against `r10b_two_ddls_do.yaml` (the same two statements in a `DO` block, exit 0).
- **PostgreSQL:** `BEGIN; ALTER TABLE ... ADD COLUMN; COMMIT` took 5 ms, and the longest `INSERT` running beside it took 6 ms.
- **Interlock:** its own probe says "brief", then it reports HELD LOCK, CONFIRMED, exit 1. The suggested fix, "split the group", is impossible with one statement. Without `BEGIN`/`COMMIT` the same change passes.
- **Limits:** holding a lock across several statements is a documented finding (K18). One statement is not. With F3 there is no good way to model a tool that wraps migrations: with `BEGIN` every change fails, without it real stalls are missed.

### F3. A file without `BEGIN` is modelled as separate transactions

- **Where:** `internal/workload/migrationfile.go:117-120` (`MigrationFromSQL`).
- **Reproduce:** `r04_file_without_begin.yaml` (exit 0); control `r04_control_group.yaml` (exit 1).
- **PostgreSQL:** the same file sent as one string (`psql -c`) held a writer for 2193 ms; sent statement by statement (`psql -f`), 1 ms. **Unverified:** which migration tools send a file as one string.

### F5. A session is never run against a copy of itself

- **Where:** `internal/workload/plan.go:83-93`.
- **Reproduce:** `r02_one_kind_of_session.yaml` (exit 0); control with the session listed twice (exit 1).
- **PostgreSQL:** a second connection running the same report waited 2.0 s behind the queued `ALTER TABLE`.

### F6. Any `lock_timeout` makes a queue stall pass

- **Where:** `internal/oracle/oracle.go:409`, `283-285`.
- **Reproduce:** `r05_lock_timeout_1h.yaml` (exit 0, no mention of the hour).
- **PostgreSQL:** the writer waited until the report ended. With one hour, that can be an hour. The design document says the value is never used for timing; it does not say this becomes a PASS.

### F9. The probe's paused read can wrongly turn long into brief

- **Where:** `internal/probe/probe.go:210-218` (`measurePass`), `255-300` (`pauseAt`).
- **Three triggers, all verified:**
  - A block that reads a table, locks another, then reads the first again: only the first read is checked (`r09_second_read.yaml`). An app read waited **5.1 s** in PostgreSQL.
  - A table of the same name in `public`: the wrong table is paused (`r09b_same_name_in_public.yaml`).
  - A weak lock held during the read is ignored, and the probe overrides a correct `hold: long` in the file (`runner/psql/b12.variant.yaml`, found while adjudicating blind case b12). A `TRUNCATE` waited **6.0 s** in PostgreSQL.
- **Interlock:** exit 0 for all three.

### F8, F10 to F18

- **F8** `internal/explore/explore.go:137-138`, `internal/cli/cli.go:399-400`. A failed `NOWAIT` lock, a serialization failure and a row-lock wait, each caused by the migration, all give a bare PASS. README lines 412-413 say row waits "are reported"; on a pass they are not. `r08*.yaml`.
- **F10** `internal/workload/workload.go:224-226`. `r07_no_migration.yaml` and `r07b_k0.yaml` print PASS.
- **F11** `internal/probe/probe.go:450`. A guard such as `IF EXISTS (SELECT 1 FROM orders)` before an instant `ADD COLUMN` is reported as a confirmed held lock. `r14_exists_guard.yaml`.
- **F12** `internal/exec/executor.go:33`. Interlock forces `deadlock_timeout` to 200 ms. With PostgreSQL's default 1 s and `lock_timeout` 400 ms, the migration times out and the app's `ANALYZE` succeeds; at 200 ms the `ANALYZE` is killed. `r11_short_lock_timeout.yaml`.
- **F13** `internal/oracle/oracle.go:565-571`. Exit 1, NOT CONFIRMED, for a deadlock the app has without the migration too. `r12_app_deadlock_blamed.yaml`.
- **F14** `internal/corpus/corpus.go:193-195`, `internal/cli/cli.go:390-396`. The published 23 of 23 is not affected: every row there was confirmed, here too. `r13_refuted_scored_found.yaml`.
- **F15** `internal/exec/executor.go:601-606`. After a timeout, a deployed `CREATE INDEX CONCURRENTLY IF NOT EXISTS` retry skips the index and leaves it invalid. Interlock passes. `r15_cic_if_not_exists.yaml`.
- **F16** `scripts/plantbugs/main.go:396-423`. With no database, 2 of 2 bugs were reported "caught".
- **F17** `internal/confirm/confirm.go:413`, `425-434`. Shown with a unit test only; no real workload found that reaches it.
- **F18:**
  - A role that can only create databases is refused (exit 2), although README line 59 says it is enough.
  - The server version is never checked (from the code; not run on another version).
  - Stopping with SIGTERM left one database behind.
  - A migration statement over 5 s, or an app read in `SERIALIZABLE READ ONLY DEFERRABLE`, ends the run with exit 2. Both fail closed. Neither limit is in the README or `docs/`.
  - For a `CREATE INDEX CONCURRENTLY` deadlock the report shows one of the two waits and suggests a fix that cannot apply (`internal/oracle/oracle.go:579`, `internal/explain/explain.go:217`).

## D. The suites

- **Blind suite:** `suite/valid/`, 20 cases, with expectations, evidence and rationale in `suite/CASES.md`. Freeze commit `0e16ad8`.
- **Robustness suite:** `suite/robustness/`, 12 malformed or boundary inputs, `suite/ROBUSTNESS.md`.
- **Unchanged since the freeze:** `suite/SHA256SUMS`.
- **Isolation, and its limits:** `FREEZE.md`. The designer was a separate agent without access to the code, but the harness keeps no transcript, so its commands could not be audited one by one. Indirect checks found no breach.

## E. Results

### Blind suite, 20 valid cases, 3 runs each

| Outcome | Count | Cases |
| --- | --- | --- |
| Correct verdict and mechanism | 9 | b02, b03, b05, b07, b09, b11, b13, b15, b19 |
| Correct verdict, safe | 10 | b01, b04, b06, b08, b10, b12, b14, b16, b18, b20 |
| Correct verdict, wrong mechanism | 0 | |
| False positive | 0 | |
| **False negative** | **1** | **b17** |
| Unconfirmed, engine or setup error, incomplete, flaky | 0 | |
| Wrong expectation | 0 | b17's mechanism label is ambiguous; its verdict is not |

**Score: 19 of 20.** b14 counts as weaker evidence by the designer's own marking.

**b17:** a single-statement backfill holds row locks, and an app `UPDATE` waited 1.9 s for it in PostgreSQL. Interlock passes it, because row-lock waits are never findings (`internal/oracle/oracle.go:227-235`). README lists this limit; the designer was not given that section. The tool is wrong about PostgreSQL and consistent with its own documentation. The score stands.

**Reading the score:**
- An app statement waited for the migration in only one of the 10 safe cases (b10), so the other nine could hardly have raised a false alarm.
- The suite is a weak bug detector. A quick subset (11 valid and 12 robustness cases) caught 22 of the 123 planted bugs that `check` can reach, and 6 of 10 mutations written for this review.

### Robustness suite

12 of 12 gave the expected exit code in all three runs, with a message about the intended defect.

### Discovery pass (code-informed, not an accuracy score)

| Test | Result |
| --- | --- |
| Repo baseline: `go vet`, `go test ./...` | pass; the tests behind `INTERLOCK_LONG=1` were not run |
| Reviewer's predictions for F1 to F15, with controls | all as predicted |
| Repo's differential tester, 60 workloads | 60 agree, but only 10 were stalls, all queue stalls. It cannot see F1, F5, F6 or any hold. |
| Wider differential test, 60 workloads with groups, long statements, triggers, partitions, savepoints | 21 flagged: every reported schedule blocked the same app statement in plain PostgreSQL (21 of 21). 39 passed: no stall found in 25 random schedules each. The judge finds 20 of the 21 flagged ones, so it can see stalls. It shares Interlock's idea of a hold, and none of its brief-statement workloads stalled. |
| Altered workloads: renames, reordering, no-ops, extra tables; 12 cases | 60 altered runs against 12 unaltered ones: no verdict or mechanism changed |
| Table size: 1,000, 200,000 and 6 million rows | same verdict; a statement over 5 s gives exit 2 |
| Planted bugs against the repo's tests | 158 of 158 caught; all 102 test selections pass without a bug |
| 10 new mutations of the oracle, confirmation and executor | all caught by the repo's tests |
| Repo's own claims rerun | corpus 40 of 40, regressions 10 of 10, Mattermost 7 of 7, README examples match |

**README claims:** 6 are false or overstated as worded; see `reviewer/claims.md`. The rerun results for claims it lists as untested are in `discovery/out/claims/`. Still untested: behaviour on other PostgreSQL versions (C32), with autovacuum on (C26), and the row-race claim (C33).

## F. Reproduction and artifacts

```
git checkout 6f57d2e64d9b162e97c37561ef6f9595f9c39c91 && go build -o interlock ./cmd/interlock
export INTERLOCK_DSN=...            # throwaway PostgreSQL 16, autovacuum off, superuser
interlock check <file>              # any case in suite/ or reviewer/repro/
python3 discovery/tools/real.py     # the PostgreSQL waits quoted above; needs a server on port 55401
```

| Folder | Contents |
| --- | --- |
| `suite/`, `designer-inputs/`, `FREEZE.md` | frozen suite, what the designer saw, how isolation worked |
| `runner/` | baseline, raw scored output, exit codes and times, adjudication, traces |
| `reviewer/` | architecture, findings, known issues, claims, reproductions, psql evidence |
| `discovery/` | tools and raw output of the discovery pass |
| `MANIFEST.sha256` | hashes at the freeze, unchanged since |
| `MANIFEST-final.sha256` | hash of every file in the finished review |

**Environment:** Go 1.27.5, Ubuntu 24.04.5, 2 CPUs. PostgreSQL 16.16 in disposable containers on ports 55401 to 55405, with autovacuum, fsync and synchronous_commit off except on 55401. **Deviation:** Docker Hub is blocked here, so the repo's pinned image could not be pulled. A local image with Ubuntu's 16.16 package was used instead (`postgres-image/`, digest `sha256:809e829fe45a6c294b0f3d338d9debe8df29f9938e8a203eb623f326a10d6a7f`). It cannot be pulled by others.

**Process notes:**
- The orchestrator had read an older commit under an earlier brief before the designer started; nothing from it was passed on.
- The runner was interrupted once by a restart. The scoring script kept running, and no scored run was repeated.
- After the scored runs, the orchestrator ran the discovery pass itself, with jobs in parallel. The planted bugs against the repo's tests ran alone.

## G. Improvement plan

Suggestions, not defects.

**Local fixes, in order**
1. **F4:** walk subfolders in `check`, or refuse a folder that has them.
2. **F2:** when a hold cannot be measured, exit 2 unless the file states the hold, and say so on the verdict line.
3. **F7:** treat a group's last statement as brief when it is measured brief, because only `COMMIT` follows it. That fixes the single-statement case.
4. **F8, F6, F10:** print on every PASS how many schedules made the app wait, the row waits and app errors seen, and the `lock_timeout` value. Refuse a `check` with no migration, and warn on `k: 0`. Add an optional `max_lock_timeout`.
5. **F9, F11:** pause at every read, use schema-qualified names, include weak locks, and do not count a one-row read as a scan.
6. **F14, F16:** require confirmation before scoring a stall as found; run each planted-bug test once without the bug.
7. **README:** correct the six claims, and add F1, F3 and F5 to Limits now. This is the cheapest protection for users.

**Changes to the execution model**
1. **App duration (F1).** Give app statements a hold, measured or stated, and split slow ones into begin, statement and commit, as is already done for the migration. This closes the most serious gap.
2. **Hold per lock, not per statement (F9, F11).** Record when each lock is taken relative to the slow work.
3. **How the migration is deployed (F3, F7).** Let the workload say: one string, one transaction per file, or statement by statement.
4. **Copies of a session (F5).** Add a `copies: 2` option, or warn when no other session could be a victim.
5. **Timers (F12).** Compare `lock_timeout` with the production `deadlock_timeout` before reporting a deadlock.
6. **Row locks (known limit, b17).** At least report them on a pass; ideally classify a row wait on a long migration statement as a finding.
