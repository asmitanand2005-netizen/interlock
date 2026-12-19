# Evaluation

Written by `make eval` from `results/eval.json`. Commit `f38998d565f5770d1036d898b8a548bcf993322b`, PostgreSQL 16.16 (Debian 16.16-1.pgdg13+1), run 2026-12-19 19:15 UTC, 2437 s in all.

Fixed in `eval.yaml` before the run: k <= 2, a budget of 1000 schedules per search for every scheduler, 300 random schedules per workload (seed 20261220), 20 session orders for bounded search (seed 20261220).

## Summary

| Measure | Result |
| --- | --- |
| Stall workloads found, with the labelled finding and mechanism | 23 of 23 |
| False alarms on safe controls | 0 of 17 |
| Safe controls where an app statement waited for the migration (a false alarm was possible) | 5 of 17 |
| Safe controls failing without a finding | 0 of 17 |
| Cruder oracle "any app statement waits": false alarms on safe controls | 6 of 17 |
| Cruder oracle "an app statement waits for the migration": false alarms on safe controls | 5 of 17 |
| Findings confirmed by taking the migration out | 38 of 38 |
| Measured hold agreeing with the workload | 63 of 63 statements |
| Prefix replays, all matching (steps compared) | 7145 (41153) |
| Safe-control schedules that gave up safely | 133 |
| Safe-control schedules with a brief held-lock | 0 |
| Runs that broke | 0 |

| Group | As expected |
| --- | --- |
| safe/forms | 10 of 10 |
| safe/negatives | 7 of 7 |
| stall/catalog | 10 of 10 |
| stall/incident | 3 of 3 |
| stall/noisy | 10 of 10 |

| Mechanism | Found |
| --- | --- |
| queue-behind-read | 6 of 6 |
| held-lock | 10 of 10 |
| queue-behind-write | 2 of 2 |
| held-while-waiting | 2 of 2 |
| held-across-group | 2 of 2 |
| deadlock | 1 of 1 |

The cruder oracles on the stall workloads, over the schedules the search ran: "any app statement waits" fired on 23 of 23, "waits for the migration" on 23 of 23.

## Safe controls

Counts are schedules.

| Workload | Verdict | Schedules | App waited for the migration | Brief held-lock | Bounded stall | Gave up safely | Crude: any wait | Crude: waits for migration |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| corpus/safe/forms/01_add_column.yaml | passed | 80 | 20 | 0 | 20 | 12 | yes | yes |
| corpus/safe/forms/02_add_column_volatile_default.yaml | passed | 27 | 0 | 0 | 0 | 2 | no | no |
| corpus/safe/forms/03_create_index.yaml | passed | 4 | 0 | 0 | 0 | 0 | no | no |
| corpus/safe/forms/04_drop_index.yaml | passed | 20 | 0 | 0 | 0 | 0 | no | no |
| corpus/safe/forms/05_change_column_type.yaml | passed | 51 | 0 | 0 | 0 | 6 | no | no |
| corpus/safe/forms/06_set_not_null.yaml | passed | 51 | 0 | 0 | 0 | 6 | no | no |
| corpus/safe/forms/07_add_check.yaml | passed | 23 | 0 | 0 | 0 | 1 | no | no |
| corpus/safe/forms/08_add_foreign_key.yaml | passed | 170 | 20 | 0 | 20 | 12 | yes | yes |
| corpus/safe/forms/09_hold_one_wait_on_another.yaml | passed | 144 | 0 | 0 | 0 | 22 | no | no |
| corpus/safe/forms/10_two_ddls_one_transaction.yaml | passed | 19 | 0 | 0 | 0 | 2 | no | no |
| corpus/safe/negatives/01_app_waits_on_app.yaml | passed | 259 | 0 | 0 | 0 | 0 | yes | no |
| corpus/safe/negatives/02_concurrent_index_waits.yaml | passed | 20 | 0 | 0 | 0 | 0 | no | no |
| corpus/safe/negatives/03_queued_with_no_victim.yaml | passed | 4 | 0 | 0 | 0 | 0 | no | no |
| corpus/safe/negatives/04_for_update_and_create_index.yaml | passed | 192 | 0 | 0 | 0 | 0 | no | no |
| corpus/safe/negatives/05_blocked_by_app_and_migration.yaml | passed | 20 | 1 | 0 | 0 | 0 | yes | yes |
| corpus/safe/negatives/06_row_lock_wait.yaml | passed | 20 | 1 | 0 | 0 | 0 | yes | yes |
| corpus/safe/negatives/07_bounded_queue.yaml | passed | 286 | 78 | 0 | 78 | 70 | yes | yes |

## Bounded search against random scheduling

A hit is a schedule whose report holds the labelled finding (kind and mechanism), by the same rule for both. Random runs 300 schedules per workload without stopping; p is its share of hits, with a Wilson 95% interval. Bounded search stops at its first hit; it ran in the executor's order and under 20 seeded session orders, each with the same budget of 1000.

| Workload | Random hits | p (95% CI) | 1/p | Distinct schedules | Random first hit | Bounded, executor's order | Bounded over orders: median (min to max) | Orders without a hit | Wall time random / bounded (s) |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| corpus/stall/noisy/01_add_column.yaml | 1 of 300 | 0.003 (0.001 to 0.019) | 300.0 | 294 | 190 | 90 | 90.5 (26 to 155) | 0 | 70 / 397 |
| corpus/stall/noisy/02_add_column_volatile_default.yaml | 83 of 300 | 0.277 (0.229 to 0.330) | 3.6 | 296 | 7 | 16 | 17.0 (8 to 19) | 0 | 68 / 76 |
| corpus/stall/noisy/03_create_index.yaml | 59 of 300 | 0.197 (0.156 to 0.245) | 5.1 | 290 | 4 | 14 | 15.0 (10 to 33) | 0 | 65 / 90 |
| corpus/stall/noisy/04_drop_index.yaml | 13 of 300 | 0.043 (0.025 to 0.073) | 23.1 | 252 | 48 | 64 | 64.5 (26 to 103) | 0 | 66 / 275 |
| corpus/stall/noisy/05_change_column_type.yaml | 34 of 300 | 0.113 (0.082 to 0.154) | 8.8 | 298 | 1 | 16 | 17.0 (13 to 47) | 0 | 68 / 127 |
| corpus/stall/noisy/06_set_not_null.yaml | 56 of 300 | 0.187 (0.147 to 0.235) | 5.4 | 73 | 10 | 3 | 4.0 (3 to 4) | 0 | 62 / 16 |
| corpus/stall/noisy/07_add_check.yaml | 85 of 300 | 0.283 (0.235 to 0.337) | 3.5 | 60 | 5 | 3 | 7.0 (3 to 7) | 0 | 64 / 22 |
| corpus/stall/noisy/08_add_foreign_key.yaml | 0 of 300 | 0.000 (0.000 to 0.013) | - | 231 | none | 34 | 27.0 (12 to 47) | 0 | 68 / 132 |
| corpus/stall/noisy/09_hold_one_wait_on_another.yaml | 47 of 300 | 0.157 (0.120 to 0.202) | 6.4 | 297 | 2 | 43 | 43.0 (17 to 68) | 0 | 68 / 183 |
| corpus/stall/noisy/10_two_ddls_one_transaction.yaml | 168 of 300 | 0.560 (0.503 to 0.615) | 1.8 | 97 | 3 | 3 | 12.0 (3 to 12) | 0 | 64 / 35 |

## Reset time

| Strategy | Runs | Median ms |
| --- | --- | --- |
| WAL_LOG | 50 | 16.1 |
| FILE_COPY | 50 | 13.1 |

## squawk on the same migrations

squawk 2.75.0. A lock warning is one of the rules listed in `eval.yaml`; every rule raised is shown. squawk gave a lock warning on 23 of 23 stall workloads and on 7 of 17 safe controls.

| Workload | Expected | Interlock | squawk lock warnings | Other squawk rules |
| --- | --- | --- | --- | --- |
| corpus/safe/forms/01_add_column.yaml | safe | nothing | - | prefer-robust-stmts, require-statement-timeout |
| corpus/safe/forms/02_add_column_volatile_default.yaml | safe | nothing | - | prefer-robust-stmts, require-statement-timeout |
| corpus/safe/forms/03_create_index.yaml | safe | nothing | require-lock-timeout | prefer-robust-stmts, require-statement-timeout |
| corpus/safe/forms/04_drop_index.yaml | safe | nothing | require-lock-timeout | prefer-robust-stmts, require-statement-timeout |
| corpus/safe/forms/05_change_column_type.yaml | safe | nothing | - | prefer-robust-stmts, require-statement-timeout |
| corpus/safe/forms/06_set_not_null.yaml | safe | nothing | - | ban-drop-constraint, prefer-robust-stmts, require-statement-timeout |
| corpus/safe/forms/07_add_check.yaml | safe | nothing | - | prefer-robust-stmts, require-statement-timeout |
| corpus/safe/forms/08_add_foreign_key.yaml | safe | nothing | - | prefer-robust-stmts, require-statement-timeout |
| corpus/safe/forms/09_hold_one_wait_on_another.yaml | safe | nothing | - | prefer-robust-stmts, require-statement-timeout |
| corpus/safe/forms/10_two_ddls_one_transaction.yaml | safe | nothing | - | prefer-robust-stmts, require-statement-timeout |
| corpus/safe/negatives/01_app_waits_on_app.yaml | safe | nothing | require-concurrent-index-creation, require-lock-timeout | prefer-robust-stmts, require-statement-timeout |
| corpus/safe/negatives/02_concurrent_index_waits.yaml | safe | nothing | require-lock-timeout | prefer-robust-stmts, require-statement-timeout |
| corpus/safe/negatives/03_queued_with_no_victim.yaml | safe | nothing | require-lock-timeout | prefer-robust-stmts, require-statement-timeout |
| corpus/safe/negatives/04_for_update_and_create_index.yaml | safe | nothing | require-concurrent-index-creation, require-lock-timeout | prefer-robust-stmts, require-statement-timeout |
| corpus/safe/negatives/05_blocked_by_app_and_migration.yaml | safe | nothing | require-lock-timeout | prefer-robust-stmts, require-statement-timeout |
| corpus/safe/negatives/06_row_lock_wait.yaml | safe | nothing | - | - |
| corpus/safe/negatives/07_bounded_queue.yaml | safe | nothing | - | ban-drop-column, prefer-robust-stmts, require-statement-timeout |
| corpus/stall/catalog/01_add_column.yaml | stall | queue-stall (queue-behind-read) | require-lock-timeout | prefer-robust-stmts, require-statement-timeout |
| corpus/stall/catalog/02_add_column_volatile_default.yaml | stall | held-lock | adding-field-with-default, require-lock-timeout | prefer-robust-stmts, require-statement-timeout |
| corpus/stall/catalog/03_create_index.yaml | stall | held-lock | require-concurrent-index-creation, require-lock-timeout | prefer-robust-stmts, require-statement-timeout |
| corpus/stall/catalog/04_drop_index.yaml | stall | queue-stall (queue-behind-read) | require-concurrent-index-deletion, require-lock-timeout | prefer-robust-stmts, require-statement-timeout |
| corpus/stall/catalog/05_change_column_type.yaml | stall | held-lock | changing-column-type, require-lock-timeout | prefer-robust-stmts, require-statement-timeout |
| corpus/stall/catalog/06_set_not_null.yaml | stall | held-lock | adding-not-nullable-field, require-lock-timeout | prefer-robust-stmts, require-statement-timeout |
| corpus/stall/catalog/07_add_check.yaml | stall | held-lock | constraint-missing-not-valid, require-lock-timeout | prefer-robust-stmts, require-statement-timeout |
| corpus/stall/catalog/08_add_foreign_key.yaml | stall | queue-stall (queue-behind-write) | adding-foreign-key-constraint, constraint-missing-not-valid, require-lock-timeout | prefer-robust-stmts, require-statement-timeout |
| corpus/stall/catalog/09_hold_one_wait_on_another.yaml | stall | held-lock (held-while-waiting) | require-lock-timeout | require-statement-timeout |
| corpus/stall/catalog/10_two_ddls_one_transaction.yaml | stall | held-lock (held-across-group) | require-lock-timeout | require-statement-timeout |
| corpus/stall/incident/01_gocardless_foreign_keys.yaml | stall | queue-stall (queue-behind-read) | adding-foreign-key-constraint, constraint-missing-not-valid, require-lock-timeout | ban-drop-constraint, prefer-robust-stmts, require-statement-timeout |
| corpus/stall/incident/02_safedep_add_column.yaml | stall | queue-stall (queue-behind-read) | require-concurrent-index-creation, require-lock-timeout | prefer-robust-stmts, require-statement-timeout |
| corpus/stall/incident/03_autumn_collation_rollback.yaml | stall | deadlock | changing-column-type, require-lock-timeout | prefer-robust-stmts, require-statement-timeout |
| corpus/stall/noisy/01_add_column.yaml | stall | queue-stall (queue-behind-read) | require-lock-timeout | prefer-robust-stmts, require-statement-timeout |
| corpus/stall/noisy/02_add_column_volatile_default.yaml | stall | held-lock | adding-field-with-default, require-lock-timeout | prefer-robust-stmts, require-statement-timeout |
| corpus/stall/noisy/03_create_index.yaml | stall | held-lock | require-concurrent-index-creation, require-lock-timeout | prefer-robust-stmts, require-statement-timeout |
| corpus/stall/noisy/04_drop_index.yaml | stall | queue-stall (queue-behind-read) | require-concurrent-index-deletion, require-lock-timeout | prefer-robust-stmts, require-statement-timeout |
| corpus/stall/noisy/05_change_column_type.yaml | stall | held-lock | changing-column-type, require-lock-timeout | prefer-robust-stmts, require-statement-timeout |
| corpus/stall/noisy/06_set_not_null.yaml | stall | held-lock | adding-not-nullable-field, require-lock-timeout | prefer-robust-stmts, require-statement-timeout |
| corpus/stall/noisy/07_add_check.yaml | stall | held-lock | constraint-missing-not-valid, require-lock-timeout | prefer-robust-stmts, require-statement-timeout |
| corpus/stall/noisy/08_add_foreign_key.yaml | stall | queue-stall (queue-behind-write) | adding-foreign-key-constraint, constraint-missing-not-valid, require-lock-timeout | prefer-robust-stmts, require-statement-timeout |
| corpus/stall/noisy/09_hold_one_wait_on_another.yaml | stall | held-lock (held-while-waiting) | require-lock-timeout | require-statement-timeout |
| corpus/stall/noisy/10_two_ddls_one_transaction.yaml | stall | held-lock (held-across-group) | require-lock-timeout | require-statement-timeout |

Workloads where the right answer depends on the traffic (`eval/traffic`, written for this comparison, not part of the corpus numbers above):

| Workload | Expected | Interlock | As expected | squawk lock warnings | Other squawk rules |
| --- | --- | --- | --- | --- | --- |
| eval/traffic/01_create_index_with_readers_only.yaml | safe | nothing | yes | require-concurrent-index-creation, require-lock-timeout | prefer-robust-stmts, require-statement-timeout |
| eval/traffic/02_grouped_columns_with_lock_timeout.yaml | stall | held-lock (held-across-group) | yes | - | require-statement-timeout |
| eval/traffic/03_foreign_key_victim_on_parent.yaml | stall | queue-stall (queue-behind-write) | yes | adding-foreign-key-constraint, constraint-missing-not-valid, require-lock-timeout | prefer-robust-stmts, require-statement-timeout |

## Every workload

| Workload | Expected | Saw | Verdict | k | Schedules (per k) | Complete | Confirmed |
| --- | --- | --- | --- | --- | --- | --- | --- |
| corpus/safe/forms/01_add_column.yaml | nothing | nothing | passed | - | 80 [6 38 36] | yes | - |
| corpus/safe/forms/02_add_column_volatile_default.yaml | nothing | nothing | passed | - | 27 [2 9 16] | yes | - |
| corpus/safe/forms/03_create_index.yaml | nothing | nothing | passed | - | 4 [2 2 0] | yes | - |
| corpus/safe/forms/04_drop_index.yaml | nothing | nothing | passed | - | 20 [6 12 2] | yes | - |
| corpus/safe/forms/05_change_column_type.yaml | nothing | nothing | passed | - | 51 [2 11 38] | yes | - |
| corpus/safe/forms/06_set_not_null.yaml | nothing | nothing | passed | - | 51 [2 11 38] | yes | - |
| corpus/safe/forms/07_add_check.yaml | nothing | nothing | passed | - | 23 [2 9 12] | yes | - |
| corpus/safe/forms/08_add_foreign_key.yaml | nothing | nothing | passed | - | 170 [6 60 104] | yes | - |
| corpus/safe/forms/09_hold_one_wait_on_another.yaml | nothing | nothing | passed | - | 144 [6 44 94] | yes | - |
| corpus/safe/forms/10_two_ddls_one_transaction.yaml | nothing | nothing | passed | - | 19 [2 7 10] | yes | - |
| corpus/safe/negatives/01_app_waits_on_app.yaml | nothing | nothing | passed | - | 259 [6 44 209] | yes | - |
| corpus/safe/negatives/02_concurrent_index_waits.yaml | nothing | nothing | passed | - | 20 [6 12 2] | yes | - |
| corpus/safe/negatives/03_queued_with_no_victim.yaml | nothing | nothing | passed | - | 4 [2 2 0] | yes | - |
| corpus/safe/negatives/04_for_update_and_create_index.yaml | nothing | nothing | passed | - | 192 [6 36 150] | yes | - |
| corpus/safe/negatives/05_blocked_by_app_and_migration.yaml | nothing | nothing | passed | - | 20 [6 12 2] | yes | - |
| corpus/safe/negatives/06_row_lock_wait.yaml | nothing | nothing | passed | - | 20 [6 12 2] | yes | - |
| corpus/safe/negatives/07_bounded_queue.yaml | nothing | nothing | passed | - | 286 [24 144 118] | yes | - |
| corpus/stall/catalog/01_add_column.yaml | queue-stall (queue-behind-read) | queue-stall (queue-behind-read) | found | 1 | 10 [6 4] | no | 1 of 1 |
| corpus/stall/catalog/02_add_column_volatile_default.yaml | held-lock | held-lock | found | 1 | 3 [2 1] | no | 1 of 1 |
| corpus/stall/catalog/03_create_index.yaml | held-lock | held-lock | found | 1 | 3 [2 1] | no | 1 of 1 |
| corpus/stall/catalog/04_drop_index.yaml | queue-stall (queue-behind-read) | queue-stall (queue-behind-read) | found | 1 | 10 [6 4] | no | 1 of 1 |
| corpus/stall/catalog/05_change_column_type.yaml | held-lock | held-lock | found | 1 | 3 [2 1] | no | 1 of 1 |
| corpus/stall/catalog/06_set_not_null.yaml | held-lock | held-lock | found | 1 | 3 [2 1] | no | 1 of 1 |
| corpus/stall/catalog/07_add_check.yaml | held-lock | held-lock | found | 1 | 3 [2 1] | no | 1 of 1 |
| corpus/stall/catalog/08_add_foreign_key.yaml | queue-stall (queue-behind-write) | queue-stall (queue-behind-write) | found | 1 | 22 [6 16] | no | 3 of 3 |
| corpus/stall/catalog/09_hold_one_wait_on_another.yaml | held-lock (held-while-waiting) | held-lock (held-while-waiting) | found | 1 | 27 [6 21] | no | 3 of 3 |
| corpus/stall/catalog/10_two_ddls_one_transaction.yaml | held-lock (held-across-group) | held-lock (held-across-group) | found | 1 | 3 [2 1] | no | 1 of 1 |
| corpus/stall/incident/01_gocardless_foreign_keys.yaml | queue-stall (queue-behind-read) | queue-stall (queue-behind-read) | found | 1 | 29 [6 23] | no | 1 of 1 |
| corpus/stall/incident/02_safedep_add_column.yaml | queue-stall (queue-behind-read) | queue-stall (queue-behind-read) | found | 1 | 63 [6 57] | no | 7 of 7 |
| corpus/stall/incident/03_autumn_collation_rollback.yaml | deadlock | deadlock | found | 1 | 6 [2 4] | no | 2 of 2 |
| corpus/stall/noisy/01_add_column.yaml | queue-stall (queue-behind-read) | queue-stall (queue-behind-read) | found | 1 | 90 [24 66] | no | 1 of 1 |
| corpus/stall/noisy/02_add_column_volatile_default.yaml | held-lock | held-lock | found | 1 | 16 [6 10] | no | 1 of 1 |
| corpus/stall/noisy/03_create_index.yaml | held-lock | held-lock | found | 1 | 14 [6 8] | no | 1 of 1 |
| corpus/stall/noisy/04_drop_index.yaml | queue-stall (queue-behind-read) | queue-stall (queue-behind-read) | found | 1 | 64 [24 40] | no | 1 of 1 |
| corpus/stall/noisy/05_change_column_type.yaml | held-lock | held-lock | found | 1 | 16 [6 10] | no | 1 of 1 |
| corpus/stall/noisy/06_set_not_null.yaml | held-lock | held-lock | found | 1 | 3 [2 1] | no | 1 of 1 |
| corpus/stall/noisy/07_add_check.yaml | held-lock | held-lock | found | 1 | 3 [2 1] | no | 1 of 1 |
| corpus/stall/noisy/08_add_foreign_key.yaml | queue-stall (queue-behind-write) | queue-stall (queue-behind-write) | found | 1 | 34 [6 28] | no | 3 of 3 |
| corpus/stall/noisy/09_hold_one_wait_on_another.yaml | held-lock (held-while-waiting) | held-lock (held-while-waiting) | found | 1 | 43 [6 37] | no | 3 of 3 |
| corpus/stall/noisy/10_two_ddls_one_transaction.yaml | held-lock (held-across-group) | held-lock (held-across-group) | found | 1 | 3 [2 1] | no | 1 of 1 |
