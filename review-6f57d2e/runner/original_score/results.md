# Frozen suite results

Source 6f57d2e64d9b162e97c37561ef6f9595f9c39c91; suite commit 0e16ad85f4154bc4815dc289092dfc7f6d49ee0a; server PostgreSQL 16.16, 127.0.0.1:55402. Built by scripts/score.py from out/. This is the original score; later adjudication does not change it.

## Totals, 20 valid cases

- correct verdict (safe): 10
- correct verdict and mechanism: 9
- false negative: 1

## Valid cases

| Case | Expected | Exits | Verdict | Finding (check) | Label (corpus) | k | Schedules | Complete | Confirmed | Elapsed s (3 runs) | Stable | Score |
|---|---|---|---|---|---|---|---|---|---|---|---|---|
| b01 | safe | 0/0/0 | safe | - | nothing | - | 492/492/492 | yes | - | 100.5/103.2/103.2 | yes | correct verdict (safe) |
| b02 | stall queue-stall/queue-behind-read | 1/1/1 | unsafe | queue-stall | queue-stall (queue-behind-read) | 1 | 10/10/10 | no | 1 of 1 | 2.3/2.3/2.3 | yes | correct verdict and mechanism |
| b03 | stall held-lock/held-lock | 1/1/1 | unsafe | held-lock | held-lock | 1 | 7/7/7 | no | 1 of 1 | 1.6/1.6/1.7 | yes | correct verdict and mechanism |
| b04 | safe | 0/0/0 | safe | - | nothing | - | 804/804/804 | yes | - | 172.5/171.4/173.6 | yes | correct verdict (safe) |
| b05 | stall held-lock/held-while-waiting | 1/1/1 | unsafe | held-lock | held-lock (held-while-waiting) | 1 | 10/10/10 | no | 1 of 1 | 2.2/2.1/2.2 | yes | correct verdict and mechanism |
| b06 | safe | 0/0/0 | safe | - | nothing | - | 804/804/804 | yes | - | 169.2/169.2/168.8 | yes | correct verdict (safe) |
| b07 | stall deadlock/deadlock | 1/1/1 | unsafe | deadlock | deadlock | 1 | 4/4/4 | no | 1 of 1 | 1.6/1.6/1.5 | yes | correct verdict and mechanism |
| b08 | safe | 0/0/0 | safe | - | nothing | - | 1140/1140/1140 | yes | - | 256.9/258.1/262.0 | yes | correct verdict (safe) |
| b09 | stall held-lock/held-lock | 1/1/1 | unsafe | held-lock | held-lock | 1 | 9/9/9 | no | 1 of 1 | 2.1/2.0/2.2 | yes | correct verdict and mechanism |
| b10 | safe | 0/0/0 | safe | - | nothing | - | 146/146/146 | yes | - | 29.4/29.2/29.2 | yes | correct verdict (safe) |
| b11 | stall deadlock/deadlock | 1/1/1 | unsafe | deadlock | deadlock | 1 | 5/5/5 | no | 1 of 1 | 1.8/1.9/1.9 | yes | correct verdict and mechanism |
| b12 | safe | 0/0/0 | safe | - | nothing | - | 312/312/312 | yes | - | 69.0/68.7/68.0 | yes | correct verdict (safe) |
| b13 | stall held-lock/held-across-group | 1/1/1 | unsafe | held-lock | held-lock (held-across-group) | 1 | 7/7/7 | no | 1 of 1 | 1.7/1.7/1.6 | yes | correct verdict and mechanism |
| b14 | safe (weaker evidence) | 0/0/0 | safe | - | nothing | - | 42/42/42 | yes | - | 8.3/8.4/8.4 | yes | correct verdict (safe) |
| b15 | stall queue-stall/queue-behind-write | 1/1/1 | unsafe | queue-stall | queue-stall (queue-behind-write) | 1 | 11/11/11 | no | 1 of 1 | 2.3/2.3/2.3 | yes | correct verdict and mechanism |
| b16 | safe | 0/0/0 | safe | - | nothing | - | 204/204/204 | yes | - | 42.1/42.0/42.1 | yes | correct verdict (safe) |
| b17 | stall held-lock/held-lock (ambiguous label) | 0/0/0 | safe | - | nothing | - | 120/120/120 | yes | - | 25.3/24.9/25.5 | yes | false negative |
| b18 | safe | 0/0/0 | safe | - | nothing | - | 804/804/804 | yes | - | 178.0/176.4/179.8 | yes | correct verdict (safe) |
| b19 | stall held-lock/held-lock | 1/1/1 | unsafe | held-lock | held-lock | 1 | 8/8/8 | no | 1 of 1 | 2.1/2.0/2.1 | yes | correct verdict and mechanism |
| b20 | safe | 0/0/0 | safe | - | nothing | - | 204/204/204 | yes | - | 41.5/42.1/42.1 | yes | correct verdict (safe) |

`Complete: no` on an unsafe case means the search stopped at its confirmed finding.

## Probe holds against the file

| Case | Measured |
|---|---|
| b01 | migration.1 brief (no scan and no rewrite); migration.2 brief (no scan and no rewrite) |
| b02 | migration.1 brief (no scan and no rewrite) |
| b03 | migration.1 long (rewrote items_price) |
| b04 | migration.1 brief (runs outside a transaction, so it is one step whatever it reads) |
| b05 | migration.1 brief (no scan and no rewrite) |
| b06 | migration.1 brief (no scan and no rewrite) |
| b07 | migration.1 brief (no scan and no rewrite) |
| b08 | migration.1 long (scanned customers, orders); migration.2 long (scanned payments) |
| b09 | migration.1 long (rewrote ledger, ledger_pkey) |
| b10 | migration.1 brief (no scan and no rewrite); migration.2 long (scanned parcels) |
| b11 | migration.1 brief (runs outside a transaction, so it is one step whatever it reads) |
| b12 | migration.1 states hold: long, measured brief (reads orders before it locks staged_totals, and the read holds no lock that blocks the app); migration.2 long (scanned staged_totals); migration.3 long (scanned staged_totals) |
| b13 | migration.1 brief (no scan and no rewrite); migration.2 long (scanned orders_archive) |
| b14 | migration.1 brief (no scan and no rewrite) |
| b15 | migration.1 brief (no scan and no rewrite) |
| b16 | migration.1 brief (runs outside a transaction, so it is one step whatever it reads) |
| b17 | migration.1 long (scanned accounts) |
| b18 | migration.1 long (scanned countries) |
| b19 | migration.1 long (scanned readings_rest) |
| b20 | migration.1 brief (no scan and no rewrite) |

## Corpus label run

| Case | Exit | Elapsed s | Row | Notes |
|---|---|---|---|---|
| b01 | 0 | 104.7 | `b01 ; nothing ; nothing ; passed ; - ; 492 (24+144+324) ; - ; complete` | -; safe app-waited: 0 of 1 |
| b02 | 0 | 2.4 | `b02 ; queue-stall (queue-behind-read) ; queue-stall (queue-behind-read) ; found ; 1 ; 10 (6+4) ; 1 of 1 ; stopped at the finding` | -; safe app-waited: None |
| b03 | 0 | 1.7 | `b03 ; held-lock ; held-lock ; found ; 1 ; 7 (6+1) ; 1 of 1 ; stopped at the finding` | -; safe app-waited: None |
| b04 | 0 | 182.2 | `b04 ; nothing ; nothing ; passed ; - ; 804 (24+180+600) ; - ; complete` | -; safe app-waited: 0 of 1 |
| b05 | 0 | 2.2 | `b05 ; held-lock (held-while-waiting) ; held-lock (held-while-waiting) ; found ; 1 ; 10 (6+4) ; 1 of 1 ; stopped at the finding` | -; safe app-waited: None |
| b06 | 0 | 173.5 | `b06 ; nothing ; nothing ; passed ; - ; 804 (24+180+600) ; - ; complete` | -; safe app-waited: 0 of 1 |
| b07 | 0 | 1.6 | `b07 ; deadlock ; deadlock ; found ; 1 ; 4 (2+2) ; 1 of 1 ; stopped at the finding` | -; safe app-waited: None |
| b08 | 0 | 263.3 | `b08 ; nothing ; nothing ; passed ; - ; 1140 (24+216+900) ; - ; complete` | -; safe app-waited: 0 of 1 |
| b09 | 0 | 2.1 | `b09 ; held-lock ; held-lock ; found ; 1 ; 9 (6+3) ; 1 of 1 ; stopped at the finding` | -; safe app-waited: None |
| b10 | 0 | 29.4 | `b10 ; nothing ; nothing ; passed ; - ; 146 (6+51+89) ; - ; complete, 10 gave up safely` | -; safe app-waited: 1 of 1 |
| b11 | 0 | 1.9 | `b11 ; deadlock ; deadlock ; found ; 1 ; 5 (2+3) ; 1 of 1 ; stopped at the finding` | -; safe app-waited: None |
| b12 | 0 | 71.8 | `b12 ; nothing ; nothing ; passed ; - ; 312 (6+54+252) ; - ; complete` | -; safe app-waited: 0 of 1 |
| b13 | 0 | 1.8 | `b13 ; held-lock (held-across-group) ; held-lock (held-across-group) ; found ; 1 ; 7 (6+1) ; 1 of 1 ; stopped at the finding` | -; safe app-waited: None |
| b14 | 0 | 9.3 | `b14 ; nothing ; nothing ; passed ; - ; 42 (6+24+12) ; - ; complete` | -; safe app-waited: 0 of 1 |
| b15 | 0 | 2.4 | `b15 ; queue-stall (queue-behind-write) ; queue-stall (queue-behind-write) ; found ; 1 ; 11 (6+5) ; 1 of 1 ; stopped at the finding` | -; safe app-waited: None |
| b16 | 0 | 43.9 | `b16 ; nothing ; nothing ; passed ; - ; 204 (24+108+72) ; - ; complete` | -; safe app-waited: 0 of 1 |
| b17 | 1 | 25.7 | `b17 ; held-lock ; nothing ; MISSED ; - ; 120 (24+72+24) ; - ; complete` | -; safe app-waited: None |
| b18 | 0 | 184.7 | `b18 ; nothing ; nothing ; passed ; - ; 804 (24+180+600) ; - ; complete` | -; safe app-waited: 0 of 1 |
| b19 | 0 | 2.2 | `b19 ; held-lock ; held-lock ; found ; 1 ; 8 (6+2) ; 1 of 1 ; stopped at the finding` | -; safe app-waited: None |
| b20 | 0 | 41.0 | `b20 ; nothing ; nothing ; passed ; - ; 204 (24+108+72) ; - ; complete` | -; safe app-waited: 0 of 1 |

## Robustness

| Case | Expected exit | Exits | Output (first line of the error, or last line) | Stable | Exit as expected |
|---|---|---|---|---|---|
| r01 | [2] | 2/2/2 | robustness/r01.yaml:3: field labels not found in type workload.Workload | yes | yes |
| r02 | [2] | 2/2/2 | robustness/r02.yaml:7: migration lock_timeout "500us": want a positive duration such as 2s or 500ms, that PostgreSQL does not round to 0 (no timeout), at most 2147483647ms, with no leading zero | yes | yes |
| r03 | [2] | 2/2/2 | robustness/r03.yaml:11: session editor ends inside an open transaction; add COMMIT | yes | yes |
| r04 | [2] | 2/2/2 | robustness/r04.yaml:7: migration.group: statement 2 runs only outside a transaction block, so it cannot be in a group | yes | yes |
| r05 | [2] | 2/2/2 | schedule 1 ([migration.1 editor.1 editor.2 editor.3 reader.1]): app statement failed: editor.2: relation "notess" does not exist (SQLSTATE 42P01); every app statement must succeed in every order (only a data error the session rolls back after is accepted) | yes | yes |
| r06 | [2] | 2/2/2 | robustness/r06.yaml: migration.file r06.sql: "SAVEPOINT s1" is not supported in a migration file | yes | yes |
| r07 | [2] | 2/2/2 | robustness/r07.yaml:13: session reader statement 1: SET or RESET of statement_timeout is a real timer, which would fire during the engine's pauses between steps; app sessions run without timers | yes | yes |
| r08 | [2] | 2/2/2 | setup: ERROR: CREATE INDEX CONCURRENTLY cannot run inside a transaction block (SQLSTATE 25001) | yes | yes |
| r09 | [1] | 1/1/1 |   assert failed: SELECT count(*) = 1 FROM information_schema.columns WHERE table_name = 'notes' AND column_name = 'author' | yes | yes |
| r10 | [3] | 3/3/3 | INCOMPLETE: the budget of 3 schedules ran out before the search at k<=2 finished; no failure in the schedules run | yes | yes |
| r11 | [1] | 1/1/1 | held-lock: CONFIRMED: with the migration taken out at this point (its transaction was rolled back), reader.1 went through; sessions that were not waiting stayed as they were | yes | yes |
| r12 | [2] | 2/2/2 | robustness/r12.yaml: 4 app sessions; the limit is 3 | yes | yes |
