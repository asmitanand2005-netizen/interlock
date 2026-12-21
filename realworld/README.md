# Migrations from a real project

Seven workloads modelled on PostgreSQL migrations that [Mattermost](https://github.com/mattermost/mattermost) ships as plain SQL files, at commit `6cd22bd`. Each file links its source. The migration statement is the project's own, apart from 07, which shortens a `DO` block to the branch an existing installation takes. The tables are simplified to the columns the statements touch, and the app sessions are a model of the traffic on those tables (a long read transaction, a user posting a message, a member's unread count being updated), not captured traffic. Each expected answer was written from the PostgreSQL 16 documentation before Interlock ran.

The migration files set no `lock_timeout`, so none is set here; if the project's migration runner sets one, the three stalls below are bounded in practice.

## Run

`interlock corpus -k 2 -budget 1000 realworld/mattermost`, on commit `2b49faa`:

```
7 workloads, k <= 2, at most 1000 schedules each

workload                                     expected                               found                                  verdict     k   schedules (per k)        confirmed  search
01_add_disable_join_leave_messages           queue-stall (queue-behind-read)        queue-stall (queue-behind-read)        found       1   16 (6+10)                1 of 1     stopped at the finding
02_add_channel_hidden_from_list              queue-stall (queue-behind-read)        queue-stall (queue-behind-read)        found       1   16 (6+10)                1 of 1     stopped at the finding
03_drop_channelmembers_autotranslation       queue-stall (queue-behind-read)        queue-stall (queue-behind-read)        found       1   10 (6+4)                 1 of 1     stopped at the finding
04_channels_createat_index                   nothing                                nothing                                passed      -   116 (6+30+80)            -          complete
05_channelmembers_scheme_admin_index         nothing                                nothing                                passed      -   20 (6+12+2)              -          complete
06_posts_message_txt_index                   nothing                                nothing                                passed      -   82 (6+24+52)             -          complete
07_resize_message_columns_existing_install   nothing                                nothing                                passed      -   192 (6+36+150)           -          complete

7 workloads in 2m25s
  stall/mattermost       3 of 3 as expected
  safe/mattermost        4 of 4 as expected
  queue-behind-read      3 of 3 found
findings confirmed by taking the migration out: 3 of 3
  stall/mattermost       3 of 3
safe workloads where an app statement did wait for the migration: 0 of 4
hold: measured, agreeing with the workloads in 0 of 0 statements
```

- The three schema changes on `channels` and `channelmembers` stall the app when a transaction has the table open: an `ADD COLUMN ... NOT NULL DEFAULT false` and a `DROP COLUMN` take ACCESS EXCLUSIVE, and a later write queues behind them. All three were confirmed.
- The three concurrent index builds and the `DO` block on an installation with data are safe. In none of the four did an app statement wait for the migration, so these are easy safe cases, not hard ones.
