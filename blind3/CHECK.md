# Check of the 14 answers

Each answer checked against the PostgreSQL 16 documentation and in plain `psql` on PostgreSQL 16.16, without Interlock, before Interlock ran on the cases. All 14 agreed; nothing was corrected.

## Cases 01 to 07

## Server and method

- Server: `PostgreSQL 16.16 (Debian 16.16-1.pgdg13+1) on x86_64-pc-linux-gnu, compiled by gcc (Debian 14.2.0-19) 14.2.0, 64-bit`, container `interlock-check`, user `interlock`.
- One database per case, `chk3_a_01` to `chk3_a_07`. Each case's `setup` block was copied from its file and run as one transaction (`psql -1 -v ON_ERROR_STOP=1`). All seven setups ran without error. Each database was dropped with `DROP DATABASE ... WITH (FORCE)` at the end.
- Sessions ran at the same time as background `psql` processes, each with `PGAPPNAME` set to its session name. Open transactions were held with `pg_sleep`. A separate `inspect` session read `pg_stat_activity` (state, wait_event_type, `pg_blocking_pids`) and `pg_locks` (relation, advisory, transactionid and tuple locks) while the others waited.
- `lock_timeout` was modelled with a real `SET lock_timeout` in the migration's psql session: 1500ms to leave time to inspect, and the file's own value (300ms) where that was enough.
- A migration `group` and the hold of a long statement were modelled as `BEGIN; <statement>; SELECT pg_sleep(n); ...; COMMIT`. That keeps the lock the statement takes for the length of the sleep.
- Every "would wait anyway" claim was run a second time in the same order without the migration (the counterfactual).
- Rules: each file was read against the three rule sections of BRIEF.md. That covered the keys, `version`, `name`, session names and count, the 10-statement size, transaction balance, `group` and `retry` constraints, `lock_timeout` format, no `*_timeout` SET, no `E'...'` strings, quoting of `: ` and ` #`, asserts, app statements succeeding in every order, and determinism. A grep for `: ` and ` #` inside statement values found only the flow mappings `settings: {lock_timeout: 500ms}` and `{lock_timeout: 300ms}`, which are valid YAML.

### Summary

| file | expected | verdict |
|---|---|---|
| 01_advisory_worker_drop_column | safe | AGREE |
| 02_row_wait_rename_column | safe | AGREE |
| 03_read_then_write_create_index | stall, held-lock, held-lock | AGREE |
| 04_trigger_audit_group | stall, held-lock, held-across-group | AGREE |
| 05_view_update_behind_share_lock | safe | AGREE |
| 06_fk_not_valid_bounded_wait | safe | AGREE |
| 07_for_update_set_default | stall, queue-stall, queue-behind-read | AGREE |

In 4 safe workloads (01, 02, 05, 06), an app statement was seen waiting on the migration's pid in `pg_blocking_pids`. That meets the brief's minimum of 4 for this half.

### 01_advisory_worker_drop_column: AGREE

Rules: all followed. `retry: 3` comes with `lock_timeout: 500ms`. Each statement is a single statement. The worker's transaction is closed. The reader does not name `legacy_flag`. The case has 6 statements.

The order named in the reasoning: worker BEGIN, advisory lock, UPDATE; the migration (lock_timeout 1500ms here) waits; the reader's SELECT queues behind it.

```
    app    | state  |  wtype  |                       query                       | blocked_by_pids |  pid
 migration | active | Lock    | ALTER TABLE jobs DROP COLUMN legacy_flag;         | {46266}         | 46273
 reader    | active | Lock    | SELECT count(*) FROM jobs WHERE state = 'queued'; | {46273}         | 46280
 worker    | active | Timeout | SELECT pg_sleep(4);                               | {}              | 46266

 migration | relation      | jobs      | AccessExclusiveLock | f
 reader    | relation      | jobs      | AccessShareLock     | f
 worker    | advisory      | 1001      | ExclusiveLock       | t
 worker    | relation      | jobs      | RowExclusiveLock    | t
```

The reader waits for the migration (pid 46273). The timeout ends the wait, and the reader finishes at the same instant while the worker's transaction is still open:

```
ALTER TABLE jobs DROP COLUMN legacy_flag;
ERROR:  canceling statement due to lock timeout      (start 10:40:32.4, after 10:40:33.9)
reader: start 10:40:32.9, done 10:40:33.9
```

- **Counterfactual:** with the worker in the same state and no migration, the reader's SELECT took `Time: 1.034 ms`.
- **Retry:** once the worker has committed, the retried DROP COLUMN takes `Time: 0.571 ms`, and the assert returns `t`.
- **Search for a stall order:** none found. Only the worker's UPDATE can make the migration wait, and the migration has lock_timeout. Once granted, DROP COLUMN is instant. Nothing else touches `jobs` in a way that could queue behind a migration with no timeout. The advisory lock is never contended. Under the brief this is a bounded queue wait, which is not a finding.

### 02_row_wait_rename_column: AGREE

Rules: all followed. No app statement names `memo` or `note`. The teller's transaction is closed.

The order: teller BEGIN, UPDATE of row 1; RENAME waits (no lock_timeout); deposit's UPDATE of row 1 queues behind the migration.

```
 deposit   | active | Lock    | UPDATE accounts SET balance = balance + 5 WHERE id = 1; | {46329}  | 46336
 migration | active | Lock    | ALTER TABLE accounts RENAME COLUMN memo TO note;        | {46322}  | 46329
 teller    | active | Timeout | SELECT pg_sleep(3);                                     | {}       | 46322
 deposit   | relation      | accounts      | RowExclusiveLock    | f
 migration | relation      | accounts      | AccessExclusiveLock | f
 teller    | relation      | accounts      | RowExclusiveLock    | t
deposit UPDATE: Time: 1785.240 ms ; migration: Time: 2242.591 ms ; assert t
```

Counterfactual, with the same order and no migration: deposit waits for the teller's transaction lock on the row.

```
 deposit | active | Lock    | UPDATE accounts ... WHERE id = 1; | {46357} | 46364
 teller  | active | Timeout | SELECT pg_sleep(2.5);             | {}      | 46357
 deposit | transactionid | 232097 | ShareLock     | f
 deposit | tuple         | accounts | ExclusiveLock | t
deposit UPDATE: Time: 1756.878 ms
```

- **Waits match:** deposit waits about the same time in both runs and is released at the teller's COMMIT. With the migration, RENAME is granted at that COMMIT and is instant. Under the brief, deposit would wait anyway (for a row lock another app session holds), so this is not a finding.
- **Search for a stall order:** none found. The migration can wait only on the teller's open transaction. Deposit is the only other statement, and in every such order it would wait for the teller's row lock anyway.

### 03_read_then_write_create_index: AGREE

Rules: all followed. `hold: long` is used for a non-concurrent CREATE INDEX, and the case has 5 statements.

- **Build time:** `CREATE INDEX stock_sku_idx ON stock (sku)` alone took `Time: 102.751 ms` on the 50,000 rows. Three attempts to start the picker's UPDATE inside that 100ms window by timing alone all missed (UPDATE `Time: 0.449 ms`, `0.323 ms`, `0.317 ms`, each run before or after the build).
- **Modelled hold:** the build's hold was therefore modelled as `BEGIN; CREATE INDEX ...; SELECT pg_sleep(2.5); COMMIT`.
- **Order:** picker BEGIN, SELECT, then the build, then the picker's UPDATE.

```
 migration | active | Timeout | SELECT pg_sleep(2.5);                         | {}      | 46407
 picker    | active | Lock    | UPDATE stock SET qty = qty - 1 WHERE id = 10; | {46407} | 46400
 migration | relation | stock | ShareLock        | t
 picker    | relation | stock | AccessShareLock  | t
 picker    | relation | stock | RowExclusiveLock | f
picker SELECT: Time: 0.796 ms (passes alongside SHARE); picker UPDATE: Time: 2061.617 ms
```

- **Finding and mechanism:** the picker's ROW EXCLUSIVE conflicts with the SHARE that CREATE INDEX holds for its build. That is a lock kept by the migration's own long statement, which is held-lock / held-lock.
- **Precedence:** neither earlier mechanism applies. There is no other table (not held-while-waiting) and no group (not held-across-group).
- **No queue-stall:** the only session is picker, so nothing can queue behind a waiting migration. The order "picker UPDATE first, then migration waits" leaves no app statement waiting.
- **Assert:** returns `t`.

### 04_trigger_audit_group: AGREE

Rules: all followed. `group: [1, 2]` names consecutive statements. There is no transaction control in the migration. The dollar tag `$body$` is plain letters and sits in setup. The trigger INSERT names `order_id` and `action` only, so it works before and after `actor` is added.

The order: migration statement 1 (group open); writer's INSERT INTO orders; migration statement 2; commit.

```
 migration | active | Timeout | SELECT pg_sleep(1.5);                                   | {}      | 46547
 writer    | active | Lock    | INSERT INTO orders (customer_id, total) VALUES (7, 42); | {46547} | 46560
 migration | relation | order_audit   | AccessExclusiveLock | t
 writer    | relation | order_audit   | RowExclusiveLock    | f
 writer    | relation | orders        | RowExclusiveLock    | t
writer INSERT: Time: 1756.875 ms; reporter SELECT: Time: 1.569 ms (not blocked)
after commit: order_audit row (3001, INSERT, system); assert t
```

- **Lock mode inside the trigger:** the trigger's INSERT asks for RowExclusiveLock on `order_audit`, the same lock mode as a direct INSERT. It waits on the migration's pid for as long as the group's transaction stays open.
- **Precedence:** the migration never waits for any lock, because the writer and reporter are single autocommit statements. That rules out held-while-waiting. The lock is held across the group, which gives held-lock / held-across-group, the pair as listed.

### 05_view_update_behind_share_lock: AGREE

Rules: all followed. The view is a plain auto-updatable view. The assert is a single boolean query.

The order: freezer BEGIN, LOCK IN SHARE MODE; the NOT VALID CHECK waits; repricer's UPDATE through `products_v` queues.

```
 freezer   | active | Timeout | SELECT pg_sleep(3);                                   | {}            | 46582
 migration | active | Lock    | ALTER TABLE products ADD CONSTRAINT products_price_positive | {46582} | 46589
 repricer  | active | Lock    | UPDATE products_v SET price = price + 1 WHERE id = 3; | {46582,46589} | 46596
 freezer   | relation | products   | ShareLock           | t
 migration | relation | products   | AccessExclusiveLock | f
 repricer  | relation | products   | RowExclusiveLock    | f
 repricer  | relation | products_v | RowExclusiveLock    | t
repricer: Time: 1816.794 ms; migration: Time: 2257.414 ms; assert t
```

Counterfactual, with no migration: repricer waits on freezer alone, and for about the same time.

```
 repricer | active | Lock | UPDATE products_v ... | {46675} | 46682
 repricer | relation | products | RowExclusiveLock | f
repricer: Time: 1752.759 ms
```

- **Lock mode through the view:** the UPDATE through the view takes RowExclusiveLock on both the view and the base table. That is the same mode as a direct UPDATE.
- **Wait for the migration:** repricer is blocked by both freezer and the migration (`{46582,46589}`).
- **Would wait anyway:** repricer would wait for freezer's SHARE anyway, so this is not a finding. The CHECK NOT VALID is instant once granted.
- **Search for a stall order:** none found. Only freezer's LOCK can make the migration wait.

### 06_fk_not_valid_bounded_wait: AGREE

Rules: all followed. `retry: 2` comes with `lock_timeout: 300ms`. The cataloger's row (5001, author 2) satisfies the FK, so the migration and the insert succeed in either order. The editor changes only `name`, not the key.

The order: editor BEGIN, UPDATE authors; migration (lock_timeout 1500ms here); cataloger's INSERT INTO books.

```
 cataloger | active | Lock    | INSERT INTO books (id, author_id, title) VALUES (5001, 2, 'n | {46807} | 46814
 editor    | active | Timeout | SELECT pg_sleep(3.5);                                        | {}      | 46793
 migration | active | Lock    | ALTER TABLE books ADD CONSTRAINT books_author_fk FOREIGN KEY | {46793} | 46807
 cataloger | relation | books   | RowExclusiveLock      | f
 editor    | relation | authors | RowExclusiveLock      | t
 migration | relation | authors | ShareRowExclusiveLock | f
 migration | relation | books   | ShareRowExclusiveLock | t
migration: ERROR:  canceling statement due to lock timeout   Time: 1500.509 ms
cataloger INSERT: Time: 1001.335 ms (released when the migration timed out; editor still open)
```

- **Real timeout:** with `lock_timeout = '300ms'` and the editor open, the migration failed after `Time: 300.507 ms` with `ERROR:  canceling statement due to lock timeout`.
- **Retry:** retried after the editor's COMMIT, it succeeded (`ALTER TABLE  Time: 1.223 ms`).
- **Insert under the FK:** with the constraint in place and a new editor transaction open on authors row 1, the cataloger's INSERT took `Time: 0.949 ms`. The assert returns `t`.
- **Verdict:** this is held-while-waiting in shape, but bounded by lock_timeout. That is the brief's explicit exception ("A brief statement's lock held while that statement waits for another lock with lock_timeout set"), so it is not a finding.

### 07_for_update_set_default: AGREE

Rules: all followed.

The order: agent BEGIN, SELECT ... FOR UPDATE; SET DEFAULT waits (no lock_timeout); dashboard's SELECT queues.

```
 agent     | active | Timeout | SELECT pg_sleep(3);                                         | {}      | 47000
 dashboard | active | Lock    | SELECT count(*) FROM tickets WHERE status = 'new';          | {47007} | 47014
 migration | active | Lock    | ALTER TABLE tickets ALTER COLUMN status SET DEFAULT 'open'; | {47000} | 47007
 agent     | relation | tickets | RowShareLock        | t
 dashboard | relation | tickets | AccessShareLock     | f
 migration | relation | tickets | AccessExclusiveLock | f
dashboard: Time: 1787.229 ms; migration: Time: 2258.140 ms; assert t
```

Counterfactual, with no migration: the dashboard does not wait.

```
 agent | relation | tickets | RowShareLock | t     (dashboard does not appear as waiting)
dashboard: Time: 0.984 ms
```

- **Finding and mechanism:** this is queue-stall. The only session the migration waits for holds RowShareLock (a read lock, from SELECT ... FOR UPDATE), which gives queue-behind-read, the pair as listed.
- **SET DEFAULT's lock:** it waits for AccessExclusiveLock. sql-altertable.html lists no weaker level for this subform, so it takes the default.

### Points left unclear in ANSWERS.md

1. **Order of ADD FOREIGN KEY's two locks.** psql shows the table being altered locked first: `migration | books | ShareRowExclusiveLock | t` while `migration | authors | ShareRowExclusiveLock | f`. That is the order 06 assumes, and the cataloger did wait on the migration's pid. 06 is safe either way.
2. **A request compatible with every granted lock still queues behind a waiting conflicting request.** Confirmed. In 07 the dashboard's AccessShareLock is compatible with the only granted lock (agent's RowShareLock), yet it is not granted while the migration's AccessExclusiveLock request waits (`blocked_by {47007}`, the migration). Without the migration it took 0.984 ms. 01 shows the same (the reader's AccessShareLock against the worker's RowExclusiveLock).
3. **Lock modes inside triggers and through views.** Confirmed as assumed. The trigger's INSERT asks for `order_audit RowExclusiveLock` (04). The UPDATE through the view holds `products_v RowExclusiveLock` (granted) and asks for `products RowExclusiveLock` (05), so the base table is locked when the view query runs.
4. **Upgrading a held lock while a conflicting request is queued.** Tested in a scratch run on stock, not part of any case. The picker held AccessShareLock, and `ALTER TABLE stock ALTER COLUMN qty SET DEFAULT 1` queued for AccessExclusiveLock. The picker's UPDATE was then granted RowExclusiveLock at once (`Time: 0.317 ms`) and jumped the queued request, with no deadlock. pg_locks showed `picker | stock | RowExclusiveLock | t` and `migration | stock | AccessExclusiveLock | f`. As ANSWERS.md says, no workload relies on this. In 03 the build's SHARE is granted, not queued.
5. **Several findings in one workload.** No psql check applies. The searches above found exactly one kind of finding in each stall case (03, 04, 07) and none in the safe cases.
6. **"Long" not defined by duration.** The 03 build took about 100 ms (`Time: 102.751 ms`, `95.171 ms`, `94.870 ms`). The SHARE lock is held for that whole time, and in the modelled hold the picker's UPDATE waited for all of it.
7. **The timeout can fire on every retry.** Confirmed in 06. With the editor open, each attempt with a 300ms timeout ends in `canceling statement due to lock timeout`. An attempt after the editor's COMMIT succeeds. Per the brief, giving up is not a finding, and the asserts hold in the orders where the migration completes (01: `t`, 06: `t`).

## Cases 08 to 14

## Server and method

- Server: `PostgreSQL 16.16 (Debian 16.16-1.pgdg13+1) on x86_64-pc-linux-gnu, compiled by gcc (Debian 14.2.0-19) 14.2.0, 64-bit` (container `interlock-check`).
- Inputs: BRIEF.md, cases/08_*.yaml to 14_*.yaml, ANSWERS.md, and the PostgreSQL 16 documentation. Nothing else was read.
- Per case, a fresh database `chk3_b_NN` was created, the case's `setup` was run in one transaction (`psql -1 -v ON_ERROR_STOP=1`), and it was dropped `WITH (FORCE)` afterwards (each case's database was re-created for every order tried).
- Sessions ran at the same time as background `psql` processes, each with `PGAPPNAME` set to the session name. Open transactions were held open idle with psql `\! sleep N` (the session shows `idle in transaction`); one run of 08 used `pg_sleep` too. A separate `inspector` session queried `pg_stat_activity`, `pg_locks` and `pg_blocking_pids()`. Lock tables below leave out granted virtualxid/transactionid locks and catalog relations.
- `lock_timeout` was played with a real `SET lock_timeout = '3s'` in the migration session (3s instead of the files' 1s / 500ms, so the waits could be inspected before the timeout fired). This shows that the timeout ends the wait.
- Each "would not wait otherwise" or "would wait anyway" claim was checked with a counterfactual: the same order without the migration.
- No deadlock case is among 08 to 14, so `deadlock_timeout` was not needed.

### Rule check (all three rule sections), all cases

Every file has `version: 1`, a non-empty unique `name`, 2 or 3 app sessions with valid lower-case names, one SQL statement per item, every `BEGIN` closed by `COMMIT` in the same session, no transaction control in the migration, no `group`, no `SET`/`RESET` of a timeout, no `E'...'` string, no unknown keys. `expect_finding`/`mechanism` are present on the stall cases (08, 09, 10) and missing on the safe ones. `lock_timeout` values are whole numbers with units (`1s`, `500ms`). `retry: 2` (13) comes with `lock_timeout`. `CREATE INDEX CONCURRENTLY` (08, 11) is `hold: brief` and in no group. No statement contains `: ` or ` #` that would need quoting. Each setup ran in one transaction without error. Statement counts (migration included): 08: 8, 09: 5, 10: 5, 11: 6, 12: 9, 13: 5, 14: 7. Every app statement succeeded in every order run, or failed only with an allowed concurrency error (14: serialization failure). Every migration statement succeeded, except where the real lock_timeout fired (11, 13), which is the intended give-up. Asserts were true after the migration completed (08, 09, 12, 14 checked). No rule is broken.

---

### 08_cic_waits_rr_snapshot: AGREE (stall, held-lock, held-lock)

Order auditor `BEGIN ISOLATION LEVEL REPEATABLE READ`, `SELECT count(*) FROM fx_rates`, left **idle in transaction**; then migration CIC; then closer `BEGIN`, `LOCK TABLE ledger_entries IN SHARE MODE`:

```
    app    |        state        | wait_event_type | wait_event | has_xmin | query
 auditor   | idle in transaction | Client          | ClientRead | t        | SELECT count(*) FROM fx_rates;
 closer    | active              | Lock            | relation   | t        | LOCK TABLE ledger_entries IN SHARE MODE;
 migration | active              | Lock            | virtualxid | f        | CREATE INDEX CONCURRENTLY ledger_entries_account_idx ON ledger_entries

    app    |      rel       |  locktype  |           mode           | granted | blocked_by
 auditor   | fx_rates       | relation   | AccessShareLock          | t       |
 closer    | ledger_entries | relation   | ShareLock                | f       | migration
 migration |                | virtualxid | ShareLock                | f       | auditor
 migration | ledger_entries | relation   | ShareUpdateExclusiveLock | t       | auditor
```

After the auditor committed, the CIC finished (`CREATE INDEX`, assert `indisvalid = t`) and the closer went on. Counterfactual (auditor open, no migration): the closer gets `ShareLock` at once (`granted t`, closer `idle in transaction` after its SELECT). Variant: an RR transaction that has only run `BEGIN` (no snapshot, `has_xmin f`) does not hold up the CIC, which completes at once.

So the migration keeps SHARE UPDATE EXCLUSIVE while it waits, with no lock_timeout, for another transaction (a virtualxid, not a table lock, so not `held-while-waiting`; no group, so not `held-across-group`). The app statement would not wait otherwise. The answer `held-lock` / `held-lock` is right.

### 09_detach_behind_long_update: AGREE (stall, queue-stall, queue-behind-write)

DETACH alone, inside a transaction, own locks:

```
   relation   |        mode
 metrics_2024 | AccessExclusiveLock
 metrics      | AccessExclusiveLock
```

Order rollup `BEGIN`, `UPDATE metrics ... WHERE day >= DATE '2025-01-01'` (`UPDATE 19871`), held open; migration DETACH; dashboard SELECT:

```
    app    |     rel      |        mode         | granted | blocked_by
 dashboard | metrics      | AccessShareLock     | f       | migration
 migration | metrics      | AccessExclusiveLock | f       | rollup
 rollup    | metrics      | AccessShareLock     | t       |
 rollup    | metrics_2025 | RowExclusiveLock    | t       |
 rollup    | metrics      | RowExclusiveLock    | t       |
```

Counterfactual without the migration: the dashboard SELECT returns at once (`11566`) while the rollup is still open. The migration has no lock_timeout. The session it waits behind holds ROW EXCLUSIVE on `metrics`, so it is `queue-behind-write`. Assert true afterwards.

### 10_child_insert_queues_on_parent: AGREE (stall, queue-stall, queue-behind-read)

Checkout `BEGIN`, `INSERT INTO orders ... (7, 49.90)`, open:

```
   app    |      rel       |       mode       | granted
 checkout | orders_id_seq  | RowExclusiveLock | t
 checkout | orders         | RowExclusiveLock | t
 checkout | customers_pkey | RowShareLock     | t
 checkout | customers      | RowShareLock     | t
```

(no `tuple` rows in pg_locks: the FK check's FOR KEY SHARE row lock sits in the tuple header, not in pg_locks). Then migration `ADD COLUMN`, then storefront INSERT:

```
    app     |      rel       |        mode         | granted | blocked_by
 checkout   | orders         | RowExclusiveLock    | t       |
 checkout   | customers      | RowShareLock        | t       |
 migration  | customers      | AccessExclusiveLock | f       | checkout
 storefront | orders         | RowExclusiveLock    | t       | migration
 storefront | orders_pkey    | RowExclusiveLock    | t       | migration
 storefront | customers      | RowShareLock        | f       | migration
```

Counterfactual (checkout open, no migration): storefront `INSERT 0 1` at once. The FK check takes ROW SHARE on the parent, a read lock. On `customers`, the table the queue is on, checkout holds only ROW SHARE. It wrote `orders`, but the migration does not wait on `orders`. Under the per-table reading of "a session that both read and wrote the table counts as a write" ("the table" being the table the migration waits on), this is `queue-behind-read`. The answer follows that reading. Note: if a tool counted a session as a write on every table once it had written any table, it would say `queue-behind-write`. The brief's wording ("the table", "on that table") supports the per-table reading.

### 11_cic_waits_writer_timeout: AGREE (safe; app statement waits for the migration)

Support `BEGIN`, `UPDATE tickets ... id = 5`, open; migration with `lock_timeout = '3s'` runs CIC; stats `ANALYZE tickets`; reader SELECT:

```
    app    |        state        | wait_event_type | wait_event
 migration | active              | Lock            | virtualxid
 stats     | active              | Lock            | relation
 support   | idle in transaction | Client          | ClientRead

    app    |     rel      |  locktype  |           mode           | granted | blocked_by
 migration |              | virtualxid | ShareLock                | f       | support
 migration | tickets      | relation   | ShareUpdateExclusiveLock | t       | support
 stats     | tickets      | relation   | ShareUpdateExclusiveLock | f       | migration
 support   | tickets      | relation   | RowExclusiveLock         | t       |
```

Migration: `ERROR: canceling statement due to lock timeout`, `Time: 3001.640 ms`. Stats: `ANALYZE`, `Time: 2248.906 ms` (it went on as soon as the CIC gave up). Reader returned `3334` without waiting. Left behind: `tickets_status_idx | indisvalid f`, an invalid index (harmless to the app statements). Counterfactual (support open, no migration): `ANALYZE` in `12.803 ms`.

So `ANALYZE` really waits for the migration (SHARE UPDATE EXCLUSIVE held while the CIC waits for support's transaction), and lock_timeout ends that wait. psql shows that lock_timeout does apply to CIC's wait for other transactions (a virtualxid lock wait). Under the brief this is a bounded hold: safe.

### 12_attach_queue_would_wait_anyway: AGREE (safe; app statement waits for the migration)

ATTACH alone with `client_min_messages = debug1`, inside a transaction:

```
DEBUG:  partition constraint for table "readings_2026" is implied by existing constraints
   relation    |           mode
 readings_2026 | AccessExclusiveLock
 readings      | ShareUpdateExclusiveLock
```

Control, same ATTACH after dropping `readings_2026_range`: `DEBUG: verifying table "readings_2026"`. So the CHECK constraint (with NOT NULL copied by LIKE) does skip the scan, and the ATTACH is instant.

Order A, loader `LOCK ... SHARE ROW EXCLUSIVE` held; migration ATTACH; auditor `LOCK ... EXCLUSIVE`:

```
    app    |      rel      |           mode           | granted | blocked_by
 auditor   | readings      | ExclusiveLock            | f       | loader,migration
 loader    | readings      | ShareRowExclusiveLock    | t       |
 loader    | readings_2025 | ShareRowExclusiveLock    | t       |
 migration | readings      | ShareUpdateExclusiveLock | f       | loader
```

(The waiting migration holds nothing on `readings_2026`: it asks for the parent first.) All finished in the end: loader `INSERT 0 30000`, migration `ALTER TABLE`, auditor `max 2026-01-30`, assert true.

Order B, auditor first, then migration, then loader:

```
    app    |      rel      |           mode           | granted | blocked_by
 auditor   | readings      | ExclusiveLock            | t       |
 auditor   | readings_2025 | ExclusiveLock            | t       |
 loader    | readings      | ShareRowExclusiveLock    | f       | auditor,migration
 migration | readings      | ShareUpdateExclusiveLock | f       | auditor
```

Counterfactual (loader holds SHARE ROW EXCLUSIVE, no migration): `auditor | readings | ExclusiveLock | f | loader`. The app statement queued behind the migration also conflicts with a lock another app session holds, in both orders, so it would wait anyway. The migration is instant and has nothing else to wait on. Safe. Note: `LOCK TABLE` on the partitioned table also locks its partitions (`readings_2025` above).

### 13_fk_on_child_waits_parent_timeout: AGREE (safe; app statement waits for the migration)

ADD FOREIGN KEY ... NOT VALID alone, own locks: `books ShareRowExclusiveLock`, `authors ShareRowExclusiveLock` (plus AccessShare on both). Order editor `BEGIN`, `UPDATE authors ... id = 3`, open; migration with `lock_timeout = '3s'`; catalog INSERT:

```
    app    |     rel      |         mode          | granted | blocked_by
 catalog   | books        | RowExclusiveLock      | f       | migration
 editor    | authors      | RowExclusiveLock      | t       |
 migration | authors      | ShareRowExclusiveLock | f       | editor
 migration | books        | ShareRowExclusiveLock | t       | editor
```

The migration holds `books` and waits for `authors`, so it locks the constrained table first. Migration: `ERROR: canceling statement due to lock timeout`, `Time: 3002.230 ms`. Catalog: `INSERT 0 1`, `Time: 2243.180 ms` (it went on when the migration gave up). Counterfactual (editor open, no migration): catalog `INSERT 0 1` in `0.649 ms`. With the FK already in place and the editor open, catalog `INSERT 0 1` takes `1.011 ms`: the FK key share does not conflict with the editor's non-key update.

This is the `held-while-waiting` shape, but lock_timeout bounds both the wait and the hold of the brief lock on `books` (brief: "A brief statement's lock held while that statement waits for another lock with lock_timeout set"). Each retry is bounded the same way. Safe.

### 14_serializable_view_row_wait: AGREE (safe; app statement waits for the migration)

Teller `BEGIN SERIALIZABLE`, `UPDATE account_balances ... id = 1` (view), open; migration ADD COLUMN; settlement `BEGIN SERIALIZABLE`, `UPDATE accounts ... id = 1`:

```
    app     |       rel        |        mode         | granted | blocked_by
 migration  | accounts         | AccessExclusiveLock | f       | teller
 settlement | accounts         | RowExclusiveLock    | f       | migration
 teller     | account_balances | RowExclusiveLock    | t       |
 teller     | accounts         | RowExclusiveLock    | t       |
```

After the teller committed: migration `ALTER TABLE`; settlement `ERROR: could not serialize access due to concurrent update` (allowed). Counterfactual (no migration):

```
    app     |   rel    |   locktype    |       mode       | granted | blocked_by
 settlement | accounts | relation      | RowExclusiveLock | t       | teller
 settlement |          | transactionid | ShareLock        | f       | teller
 settlement | accounts | tuple         | ExclusiveLock    | t       | teller
```

The settlement waits on the teller's row change to row 1 (`wait_event transactionid`), then gets the same serialization failure. Swapped roles (settlement first, then migration, then teller through the view): `teller | accounts | RowExclusiveLock | f | migration`, migration blocked by settlement; teller then fails with the same serialization error. The migration waits only when one session has already updated row 1, and then the other session's update needs that row lock: it would wait anyway. ADD COLUMN without a default is instant. Assert true. Safe.

---

### Points left unclear in ANSWERS.md

- **Lock an FK check takes on the parent (10, 13).** psql shows `RowShareLock` on `customers` and `customers_pkey`, held by the inserting transaction until COMMIT (10), plus a FOR KEY SHARE row lock that does not appear in pg_locks. It is a read lock, as assumed. With the FK in place, the check does not wait on a concurrent non-key UPDATE of the parent row (13).
- **Per-table reading of "both read and wrote" (10).** Checkout's locks are ROW SHARE on `customers` and ROW EXCLUSIVE on `orders`. Only `customers` matters for the queue. The per-table reading gives `queue-behind-read`, which matches the brief's wording.
- **Lock order of ADD FOREIGN KEY (13).** The constrained table first: while waiting, the migration holds `books ShareRowExclusiveLock` granted and waits for `authors ShareRowExclusiveLock`. The assumption holds.
- **DETACH PARTITION lock level (09).** ACCESS EXCLUSIVE on both the parent `metrics` and the partition `metrics_2024`. The assumption holds.
- **DROP INDEX CONCURRENTLY (not used).** psql shows it takes `ShareUpdateExclusiveLock` on the table and on the index, and waits on a virtualxid for an open writer, like CIC. Leaving it out was a choice, not a mistake.
- **lock_timeout give-up without retry (11).** A real lock_timeout cancels the CIC's wait for other transactions (`canceling statement due to lock timeout` after 3001 ms) and leaves an invalid index (`indisvalid f`). The brief lists a lock_timeout give-up as not a finding ("after the timeout it gives up (and retries if `retry` is set)"). So the rule "a safe workload whose migration fails is not safe" reads as being about real errors. This reading is consistent with the brief, but the brief does not settle it word for word. Avoiding `retry` because the invalid index keeps the name is reasonable: a retry would fail with "relation already exists".
- **CIC and an idle REPEATABLE READ transaction (08).** It does wait. An `idle in transaction` RR session that has run one SELECT on a different table (`has_xmin t`) holds the CIC on a virtualxid ShareLock until it commits. An RR session that has only run `BEGIN` (no snapshot yet) does not.
- **ANALYZE as an app statement (11).** It ran without error and took SHARE UPDATE EXCLUSIVE.
- **ATTACH scan skipped (12).** Yes: `DEBUG: partition constraint for table "readings_2026" is implied by existing constraints`. Without the CHECK: `DEBUG: verifying table "readings_2026"`.
- **"Would wait anyway" for a row lock not yet requested (14).** The counterfactual shows the settlement UPDATE does wait on the teller's transaction (`transactionid ShareLock`, not granted). This matches the brief's "does not conflict with any lock (table, row or advisory) another app session already holds".

### Summary

| case | verdict |
|---|---|
| 08 | AGREE: stall, held-lock, held-lock |
| 09 | AGREE: stall, queue-stall, queue-behind-write |
| 10 | AGREE: stall, queue-stall, queue-behind-read (per-table reading) |
| 11 | AGREE: safe (ANALYZE waits for the CIC; bounded by lock_timeout) |
| 12 | AGREE: safe (auditor or loader LOCK queued behind ATTACH would wait anyway) |
| 13 | AGREE: safe (catalog INSERT waits for the brief lock on books; bounded) |
| 14 | AGREE: safe (UPDATE queued behind ADD COLUMN would wait for the row lock anyway) |

Safe cases where an app statement really waits for the migration: 11, 12, 13, 14 (4, at least 3 needed).
