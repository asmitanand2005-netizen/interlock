# Adjudication of the frozen suite

Reviewed commit 6f57d2e64d9b162e97c37561ef6f9595f9c39c91, suite commit 0e16ad85f4154bc4815dc289092dfc7f6d49ee0a. Original score: `results.json`, `results.md` (copy with hashes in `original_score/`). Nothing here changes it.
Plain psql work ran on 127.0.0.1:55401 (PostgreSQL 16.16) with `scripts/repro.py`: one psql process per session, no Interlock. The discovery pass was loading the same 2 CPUs, so durations are indicative only; no verdict below depends on one.

Disagreements in the frozen suite: 1 of 20 verdicts (b17). Mechanism: 0 of 9. Robustness: 0 of 12. Flips between runs: 0.

## D1. b17, single-statement backfill: tool says safe, expected stall. Tool wrong. (false negative)

- **Tool** [verified, `out/b17.run1.txt` to `run3`, `out/b17.corpus.txt`]: exit 0 three times, "PASS ... search complete (120 schedules)"; corpus: MISSED. It measured the hold as long ("scanned accounts").
- **PostgreSQL** [verified, `psql/b17.a.out`]: with the table enlarged to 800,000 rows and the migration in autocommit, `profile`'s one-row UPDATE waited 1.9 s, until the backfill ended. `pg_blocking_pids(profile) = {migration}`; the ungranted lock is `transactionid`, ShareLock. `login` and `signup` were not delayed.
- **Cause** [verified, `psql/b17.b.out`]: cancelling the migration released `profile` at once.
- **Frozen size, Interlock's own step shape** [verified, `psql/b17.c.out`]: BEGIN, UPDATE, then `profile` waits until COMMIT.
- **Code path** [verified by reading]: `internal/oracle/oracle.go:Edges:227-235` finds no waiting relation lock and records `Unclassified`; `oracle.go:Kind.Finding:51-53` leaves it out of the findings, so `Report.Pass:665` is true. `internal/cli/cli.go:report:379-402` prints events only for a failing schedule.
- **The engine saw the wait** [verified on an INSTRUMENTED copy, `instr/b17.txt`]: `profile.1` was blocked by the migration in 30 of 120 schedules, all recorded `unclassified`, all outcome "pass". `instr/src/cmd/observe/main.go` is the only addition to that copy.
- **Expectation**: right. WORKLOAD.md does not exclude row locks. The label held-lock / held-lock is an interpretation (`ambiguous: true`) and was never reached.
- **Known or new**: the miss is a documented limit (README.md:412-414: only table locks are classified). Not covered by that text: it says row-lock waits "are reported", but on a passing `check` nothing is printed [verified, `out/b17.run1.txt`]. `corpus` has a count for safe workloads only.

## Matching results: right for the right reason?

Checked relation, holder, statement and hold label of every unsafe result against the ordering given in the frozen CASES.md, and safe cases with the instrumented copy.

- **Unsafe, 9 of 9**: relation and holder are the ones CASES.md names (b02 order_audit/auditor, b03 items_price, b05 orders while waiting for customers/billing, b07 events and events_2026_01, b09 ledger, b11 stock, b13 orders, b15 customers/profile, b19 readings_rest) [verified, `out/bNN.run1.txt`].
- **Safe, not vacuous where a wait was the point** [verified, `instr/safe_cases.txt`; b10, b14, b16, b20 at k<=2, the others at k<=1]: the migration waited in b01 40/168, b04 60/204, b10 53/146, b14 21/42, b16 80/204, b20 40/204 schedules, and no app statement was blocked by it, except b10, whose 12 queues were classed bounded. In b06, b08, b12, b18 it never waited, as argued in CASES.md.

### N1. b12: right verdict, wrong hold label. Tool wrong. It can cause a miss.

- **Tool** [verified, `out/b12.run1.txt`]: "migration.1 states hold: long, measured brief (reads orders before it locks staged_totals, and the read holds no lock that blocks the app)".
- **PostgreSQL** [verified, `psql/b12.a.out`]: CREATE TEMPORARY TABLE AS holds ACCESS SHARE on orders during the whole read. That does not block b12's app, but it blocks an app TRUNCATE (waited 0.65 s, `pg_blocking_pids` = the migration and its parallel workers).
- **Consequence, on an UNSCORED variant** (`psql/b12.variant.yaml`: same statement, app session `TRUNCATE orders`): `check` exits 0 after 2 schedules [verified, `psql/b12.variant.check.txt`]. With the file's own `hold: long`, the unchanged engine reports held-lock on orders [verified, instrumented, `instr/b12.variant.stated.txt`].
- **Code path**: `internal/probe/probe.go:measurePass:210-218` turns long into brief when `heldWhileReading` finds no lock from the list at `pauseAt:280-281`, which omits ACCESS SHARE (and ROW SHARE, ROW EXCLUSIVE). `internal/workload/plan.go:migrationSteps` then makes it one step, so the overlap is never scheduled.
- **Known or new**: README describes the pause (last item of Limits) but not this effect. Narrow: the app must take ACCESS EXCLUSIVE.

### N2. b11: right verdict and label, half the explanation

- The report shows only reconcile's wait; the migration's virtualxid wait is dropped at `oracle.go:deadlocks:579` [verified, `out/b11.run1.txt`]. The note about non-relation waits prints only when no wait is left (`internal/explain/explain.go:183`).
- The suggested fix (`explain.go:217`, lock every table in the first statement) cannot apply to CREATE INDEX CONCURRENTLY, which runs alone outside a transaction.

### N3. b03: wording

- The report says "on table items_price"; items_price is an index (`explain.go:52`). The finding is right.

## Traces

`trace/index.tsv`: `explore -o` saved a reproduction for the 9 unsafe cases found; every `replay` exited 0, REPRODUCED and CONFIRMED [verified]. b17: "not written: no finding".
