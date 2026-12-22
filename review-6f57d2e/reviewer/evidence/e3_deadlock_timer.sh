. ./lib.sh; OUT=/tmp/e3
go(){ # $1 deadlock_timeout, $2 lock_timeout of the migration
 newdb rv_e3 "CREATE TABLE tickets(id int primary key, status text); INSERT INTO tickets SELECT g,'open' FROM generate_series(1,1000) g;"
 echo "== deadlock_timeout=$1, migration lock_timeout=$2"
 S writer -c "SET deadlock_timeout='$1'" -c BEGIN -c "UPDATE tickets SET status='x' WHERE id=5" -c "SELECT pg_sleep(0.35)" -c COMMIT; sleep .15
 S migration -c "SET deadlock_timeout='$1'" -c "SET lock_timeout='$2'" -c "CREATE INDEX CONCURRENTLY tickets_status_idx ON tickets(status)"; sleep .1
 S stats -c "SET deadlock_timeout='$1'" -c "ANALYZE tickets"; wait
 for s in migration stats; do echo "-- $s"; grep -v 'Timing\|SET\|^Time: 0' $OUT.$s; done; }
go 1s 400ms; go 200ms 400ms; go 1s 2s; dropdb_
