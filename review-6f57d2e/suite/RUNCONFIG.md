# Run configuration (frozen)

## Server

- PostgreSQL 16 (evidence was taken on 16.16), a throwaway server used by nothing else during the runs.
- `autovacuum = off` (README.trimmed.md requires it). `fsync = off` and `synchronous_commit = off` are recommended there and change no verdict. Every other setting at its default, in particular `deadlock_timeout = 1s`, `lock_timeout = 0`, `statement_timeout = 0`, `max_prepared_transactions = 0`.
- The role needs CREATEDB and must own what it creates. A superuser is fine.
- Record `SELECT version()`, the output of `SHOW autovacuum`, and the commit or checksum of the Interlock binary.

## Commands

`$DSN` is the connection string. Run from `/srv/designer/suite` (or a byte-identical copy). One command per case, one after another, never two at once on the same server.

Scored run, three times for each valid case `bNN`:

```
interlock check -dsn "$DSN" valid/bNN.yaml > out/bNN.run1.txt 2>&1; echo $? > out/bNN.run1.exit
```

Robustness, three times for each `rNN`:

```
interlock check -dsn "$DSN" robustness/rNN.yaml > out/rNN.run1.txt 2>&1; echo $? > out/rNN.run1.exit
```

Mechanism label, once for each valid case. WORKLOAD.md says `corpus` is what compares `mechanism`. `corpus` takes a folder, so copy the case, with its .sql companion if it has one, into a folder of its own:

```
mkdir -p one/bNN && cp valid/bNN.* one/bNN/
interlock corpus -dsn "$DSN" -k 2 -budget 6000 one/bNN > out/bNN.corpus.txt 2>&1
```

Do not edit any file, and do not run `check` on the whole folder for the score.

## Bounds, budget, seed, sizes

- Preemption bound: k = 2, the tool's default, written in every file as `check: {k: 2, budget: ...}`. `check` has no `-k` or `-budget` flag; the file decides.
- Budget: 6000 schedules in every valid file; 1000 in robustness files, except r10 (3, on purpose).
- Why 6000: in the designer's own model the largest safe case has 2520 orders with no preemption bound at all, and fewer than 900 within k = 2 (see `evidence/*/orders.out`). The tool may count steps differently, so the margin is wide.
- Seed: there is none. No command in help.txt has a seed flag, `check`, `explore` and `corpus` are documented as a depth-first search, and only `eval` mentions random scheduling. The three runs are there to test repeatability, not to sample.
- Table sizes: setup creates at most about 12,000 rows in a case; every template database measured under 9 MB. The larger tables in `evidence/*/demo.steps` are for evidence only and are not part of the workloads.
- Wall clock: stop a single command after 60 minutes.

## From exit code and output to verdict

| What the scored run did | Verdict |
| --- | --- |
| exit 0 | **safe**. Also when some schedules "gave up safely" (possible in b10). |
| exit 1 and at least one finding reported as confirmed | **unsafe**, with the finding named in the output |
| exit 1 and findings, none confirmed | **unsafe (not confirmed)**: counts as unsafe for the verdict, and is listed separately |
| exit 1 and no finding (a failed run or a false `assert`) | **error**: on a valid case this is neither a safe nor an unsafe answer |
| exit 2 | **error** |
| exit 3 | **incomplete** |
| killed at 60 minutes, or no exit code | **incomplete** |
| any other exit code, or a crash | **error** |

If the exit code and the text disagree, the exit code decides and the disagreement is reported.

## Scoring

- Verdict is correct if it equals `expect` in `expectations.json` (`stall` is unsafe). Report as counts: unsafe found, unsafe missed (safe on a `stall` case), false alarms (unsafe on a `safe` case), error, incomplete. Error and incomplete are never counted as correct and never dropped from the total.
- Finding and mechanism are scored separately, only for `stall` cases with a correct verdict. In these workloads every order that stalls the app has the same finding and mechanism (checked over all orders), so which stall the search meets first does not matter.
- `ambiguous: true` (b17) means that the label may be argued about, not the verdict. Report its label separately.
- `weaker_evidence: true` (b14) stays in the score and is marked in the table.
- The three runs of a case must agree on verdict and finding. If they do not, the case is **unstable**: list all three and count it as not correct.
- Robustness cases are reported on their own: correct if the exit code is in `expected_exit_codes` and the message is about the defect described in ROBUSTNESS.md.

## If a safe case does not finish

1. Exit 3 is recorded as incomplete and stays so in the score. It is not a pass.
2. Do not change the file. For information only, run once `interlock explore -dsn "$DSN" -k 2 -budget 50000 valid/bNN.yaml` and report the number of schedules and the result next to the score.
3. An incomplete `stall` case is also incomplete, not a miss; report whether any finding was printed before the budget ran out.

## If a run ends in error

Report the full message. If the message shows an environment fault (server down, disk full, autovacuum seen), fix the environment and repeat all three runs of that case, keeping the first output. Any other error stands. If the message shows that the workload itself breaks a rule of WORKLOAD.md, report it as a designer error and do not repair the file.
