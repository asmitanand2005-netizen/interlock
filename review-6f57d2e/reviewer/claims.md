# README claims ledger

Commit `6f57d2e`. README line numbers. Three statuses: **true**, **false**, **untested**.

How to read the evidence. "psql" means I ran it on PostgreSQL 16.16 (port 55401); logs are in `/srv/review/evidence`. "Code" means I read the path; no Interlock run was allowed in this phase, so a claim about Interlock's behaviour that rests on code alone is marked "by code" and should be confirmed by the runner. "Committed results" means the numbers in `results/eval.json` agree with the README; I recomputed them from the file, which checks the arithmetic and not the run.

## Shown false, or false as worded

| # | Claim | Where | Evidence |
| --- | --- | --- | --- |
| C1 | "a search that completes with no failure means no schedule within k preemptions stalls" | 313-314 | False as worded: it holds only inside the model. psql: an app `SELECT` without `BEGIN` stalled a writer for 3192 ms (`e1.log`), a case the model cannot produce (F1). By code: `internal/workload/plan.go`:83-93. |
| C2 | Row-lock waits "are reported but never fail a schedule" | 412-413 | False for a passing `explore` or `check`, by code: a pass prints one line and no events (`internal/cli/cli.go`:399-400), and the count of schedules where the app waited is printed only by `corpus` (`internal/cli/corpus.go`:192). Repro `r08c`. |
| C3 | "Interlock finds out which one a statement is by running it alone on a copy" | 207-208 | False after any statement the probe cannot run: that one and all later ones use the stated hold or a guess from the text (`internal/probe/probe.go`:181-198, 57-65). psql: `CALL` with an inner `COMMIT` fails in the probe's transaction and works on its own (`e5.log`). F2. |
| C4 | "The file is read as a deploy runs it" | 101-103 | False for any deploy that sends the file as one string or wraps it in a transaction. psql: a two-statement file sent with `psql -c` held `orders` for 2193 ms; with `psql -f`, 1 ms (`e4.log`). F3. |
| C5 | "It needs ... a role that can create databases" | 59 | False: a role with only `CREATEDB` gets "permission denied to set parameter deadlock_timeout" (`e8.log`), and every session sets it (`internal/exec/executor.go`:191-216). The role needs superuser or a grant on that parameter. Fails closed. |
| C6 | `check regressions` checks "every .yaml file in the folder" | 98 | True for the top level only. Subfolders are skipped with no message (`internal/cli/cli.go`:216-218), while `corpus` walks them. By code; repro `r06_nested`. F4. |

## Shown true

| # | Claim | Where | Evidence |
| --- | --- | --- | --- |
| C7 | An `ALTER TABLE` behind an open transaction makes later statements on the table wait | 6-8 | psql, `e1.log`, second part. |
| C8 | PostgreSQL queues a request behind an earlier conflicting request that is still waiting | 26 | psql, `e1.log`: the writer's only blocker is the waiting migration. |
| C9 | A sub-millisecond `lock_timeout` that rounds to 0 is refused | 148-151 | By code, `internal/workload/workload.go`:264-283, and a unit test over 40 values. Not rerun. |
| C10 | Unknown keys and a second YAML document are refused | 156 | By code, `workload.go`:134-148. |
| C11 | A `check` that runs out of budget, breaks or meets unsupported input does not exit 0 | 103-106, 239-246 | By code, `cli.go`:285-291, 333-342; ranks at 178. See `architecture.md`. |
| C12 | All evaluation totals: 23 of 23, 0 of 17, 5 of 17, 6 of 17, 38 of 38, 63 of 63, 7145 replays with 41153 steps, 16.2 and 19.5 ms | 278-288 | Committed results: recomputed from `eval.json`, all match. |
| C13 | The random against bounded table, "found 9 of the 10", and the seven variants where 1/p is below the median | 296-315 | Committed results: all ten rows match; the seven are 02, 03, 04, 05, 07, 09, 10. |
| C14 | A complete k = 2 search of the safe controls ran 4 to 286 schedules | 170-171 | Committed results: minimum 4, maximum 286. |
| C15 | Reduction: median 12 to 2, found again 10 of 10, catalog case matched 3 of 10 | 317-327 | Committed results. |
| C16 | squawk warned on 23 of 23 stalls and 7 of 17 safe controls | 330-331 | Committed results. |
| C17 | The evaluation ran on commit `2953c13` and its code is the code under review | 271-272 | `git diff 2953c13 HEAD` changes only the README, `results/` and one line of the workflow. |
| C18 | The blind tables: no score, 10 of 14, 11 of 14; later 12 and 13 | 344-385 | Agree with the three `RESULT.md` files. |
| C19 | The `CREATE INDEX CONCURRENTLY` deadlock in the blind sets is real | 361-363, 382-383 | psql, `e3.log`: it forms with `lock_timeout` 2s. It cannot form with a timeout below half of `deadlock_timeout` (F12). |
| C20 | The copyable workflow installs the code under review outside this repository | 109-111 | `v0.2.0` and HEAD differ only in that workflow line. |

## Untested here, with the cheapest decisive test

| # | Claim | Where | Cheapest test |
| --- | --- | --- | --- |
| C21 | The first example finds the stall at schedule 10, k = 1, confirmed | 15-31 | `explore examples/add_column_unsafe.yaml`; expect exit 1. |
| C22 | The safe example passes in 80 schedules, 12 gave up safely | 65-71 | `explore -all examples/add_column_safe.yaml`; expect exit 0. |
| C23 | A saved stall replays and an existing file is never overwritten | 73-84 | `explore -o x.yaml` twice; the second must exit 2. Then `replay x.yaml`. |
| C24 | The ten regression checks pass | 97-98, 108-110 | `check regressions`; expect exit 0. |
| C25 | The corpus gives 40 of 40 | 250-251 | `corpus corpus`, 7 to 10 minutes. |
| C26 | Autovacuum: "Interlock stops with an error if it sees one" | 59-61 | By code it stops only when a worker blocks a waiting session (`executor.go`:508-510); nothing reads the setting. Run any example on a server with autovacuum on: expect no message. |
| C27 | "Small test tables are enough" for the hold | 208 | Rerun `r03_control` and `corpus/stall/catalog/02` with 0, 1000 and 1 million rows. The verdict should not move; a build over 5 s should exit 2 (`StepTimeout`). |
| C28 | A confirmed finding leaves every session that was not waiting unchanged | 210-214 | Read `confirm.go`:279-297, then plant a remover that also commits another session. A test exists (`TestTakingOutTheHolderConfirmsNothing`). |
| C29 | Every app statement must succeed in every order, or the run stops | 152-155 | True by code only for a schedule with no finding (`explore.go`:78). `docs/WORKLOAD.md`:118-120 says so; the README does not. Add a duplicate-key insert to the unsafe example. |
| C30 | difftest agrees on 60 of 60 | 387-398 | `go run ./scripts/difftest -n 60 -seed 1`. Also print how many of the 60 are stalls: without that rate the agreement cannot be judged. Then rerun with one slow app statement without `BEGIN`. |
| C31 | The Mattermost set gives 7 of 7 | 400-405 | `corpus realworld/mattermost`, about 2.5 minutes. |
| C32 | Only PostgreSQL 16 is supported | 409 | No code checks the version. Run on 17: expect no message. |
| C33 | A schedule with a race for one row is "never passed" | 443-447 | Run `blind2/cases/12` ten times; every exit code should be 2 or a pass that never hid a stall. |
| C34 | `make plant` catches every planted bug | 474 | Run it, then run `r16_plantbugs_no_db.sh`: "caught" also appears when tests fail for lack of a database (F16). |
| C35 | Interlock drops every database it made | 57-58 | Send SIGTERM instead of Ctrl-C mid-run and list `interlock_tpl_*`. By code only SIGINT is handled (`cmd/interlock/main.go`:17). |
