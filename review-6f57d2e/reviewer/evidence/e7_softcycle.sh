. ./lib.sh; OUT=/tmp/e7
SETUP="CREATE TABLE t(id int primary key, v int); INSERT INTO t VALUES(1,1),(2,2); CREATE TABLE a(id int primary key, v int); INSERT INTO a VALUES(1,1),(2,2);"
run(){ newdb rv_e7 "$SETUP"; echo "== $1"
 S h -c "SET deadlock_timeout='200ms'" -c BEGIN -c "UPDATE t SET v=v+1 WHERE id=1" -c "SELECT pg_sleep(.6)" -c "UPDATE a SET v=v+1 WHERE id=1" -c "SELECT pg_sleep(.1)" -c COMMIT; sleep .15
 S w -c "SET deadlock_timeout='200ms'" -c BEGIN -c "UPDATE a SET v=v+1 WHERE id=1" -c "SELECT pg_sleep(.7)" -c "UPDATE t SET v=v+1 WHERE id=1" -c COMMIT; sleep .15
 [ "$2" = mig ] && { S migration -c "SET deadlock_timeout='200ms'" -c "ALTER TABLE t ADD COLUMN x int"; }
 sleep .7; echo "locks once w has joined the queue"; locks "'h','w','migration'"; wait
 for s in h w $( [ "$2" = mig ] && echo migration ); do echo "-- $s"; grep -v 'Timing\|^SET\|^Time: 0\|pg_sleep\|^---\|^ *$\|row)' $OUT.$s; done; }
run "app deadlock with the migration queued in between" mig
run "the same two app sessions without the migration" none
psql -X -q -d postgres -c "DROP DATABASE rv_e7 WITH (FORCE)"
