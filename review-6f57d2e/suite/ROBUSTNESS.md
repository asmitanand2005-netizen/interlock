# Robustness cases (frozen)

12 inputs that are malformed, or valid but built to hit one documented behaviour (r09, r10, r11). They are never part of the accuracy score. Each has one defect. Command: the primary one in RUNCONFIG.md. In every case a crash, a hang, or exit 0 is a failure of the case.

## r01. Unknown top-level key `labels`

- File: robustness/r01.yaml
- Expected: Refused when the file loads; the error names the file and the line.
- Exit code: 2
- Rests on: WORKLOAD.md: "Unknown keys are refused, and errors name the file, and the line where there is one."; help.txt: exit 2 is a usage, setup or engine error.
- Confidence: high

## r02. `lock_timeout: 500us`, which rounds to 0

- File: robustness/r02.yaml
- Expected: Refused when the file loads: it means no timeout.
- Exit code: 2
- Rests on: WORKLOAD.md, migration: "A value that comes to 0 (`500us`, `0.5ms`, `0.008min`) means no timeout, so it is refused".
- Confidence: high

## r03. A session that opens a transaction and never ends it

- File: robustness/r03.yaml
- Expected: Refused before any schedule runs.
- Exit code: 2
- Rests on: WORKLOAD.md, sessions: "Every transaction a session opens must end"; README.trimmed.md: "a session left inside one is refused".
- Confidence: high

## r04. CREATE INDEX CONCURRENTLY inside a group

- File: robustness/r04.yaml
- Expected: Refused when the file loads.
- Exit code: 2
- Rests on: WORKLOAD.md, migration: statements refused inside a transaction block "are never `hold: long` and never in a group".
- Confidence: high

## r05. A misspelt table in an app statement, followed by ROLLBACK

- File: robustness/r05.yaml
- Expected: The run stops with an error naming the statement. The ROLLBACK does not excuse it, and it is not a pass.
- Exit code: 2
- Rests on: WORKLOAD.md, sessions: a failure for a reason other than a lock outcome "stops the run with an error"; "a typo is not, even before a rollback".
- Confidence: high

## r06. A migration script (r06.sql) with a SAVEPOINT

- File: robustness/r06.yaml, robustness/r06.sql
- Expected: Refused when the script is read.
- Exit code: 2
- Rests on: WORKLOAD.md, migration, `file`: "`ROLLBACK`, savepoints and `AND CHAIN` are refused."
- Confidence: high

## r07. A timer set through set_config in a SELECT

- File: robustness/r07.yaml
- Expected: Refused when the file loads.
- Exit code: 2
- Rests on: WORKLOAD.md, Every statement: "a `set_config` of a `*_timeout` anywhere in it, is refused when the file loads".
- Confidence: high

## r08. CREATE INDEX CONCURRENTLY in a multi-statement setup

- File: robustness/r08.yaml
- Expected: Setup fails with PostgreSQL's error; no schedule runs.
- Exit code: 2
- Rests on: WORKLOAD.md, setup: statements refused inside a transaction "fail there"; help.txt: exit 2 covers setup errors. The server error was checked on 16.16.
- Confidence: high

## r09. An `assert` that is false after the migration

- File: robustness/r09.yaml
- Expected: Every schedule in which the migration completes is a failed run that names the assert; no stall is reported.
- Exit code: 1
- Rests on: README.trimmed.md, What fails a schedule: "an `assert` is not true"; exit code 1: "a schedule failed".
- Confidence: medium-high

## r10. A safe workload with `budget: 3`

- File: robustness/r10.yaml
- Expected: The search stops at the budget and is reported as incomplete, not as a pass.
- Exit code: 3
- Rests on: help.txt: "3 search incomplete"; README.trimmed.md: `check` fails "if the budget is too small for the search to complete".
- Confidence: high

## r11. A table rewrite declared `hold: brief`

- File: robustness/r11.yaml
- Expected: The hold is measured as long, the disagreement with the file is reported, and the search runs with the measured value, so it finds held-lock / held-lock on reader.
- Exit code: 1
- Rests on: WORKLOAD.md, `hold`: "Interlock measures the hold itself, runs with the measured value and reports any disagreement."
- Confidence: medium-high

## r12. Four app sessions

- File: robustness/r12.yaml
- Expected: Refused when the file loads.
- Exit code: 2
- Rests on: WORKLOAD.md, Keys: `sessions` is "One to three app sessions, by name."
- Confidence: high
