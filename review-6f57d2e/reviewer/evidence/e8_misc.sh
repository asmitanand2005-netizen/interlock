. ./lib.sh; OUT=/tmp/e8
echo "== a role that can only create databases"
psql -X -q -d postgres -c "DROP ROLE IF EXISTS rv_creator" -c "CREATE ROLE rv_creator LOGIN CREATEDB PASSWORD 'rv'"
PGUSER=rv_creator PGPASSWORD=rv psql -X -q -At -d postgres -c "SELECT set_config('deadlock_timeout','200ms',false)"
psql -X -q -d postgres -c "DROP ROLE rv_creator"
newdb rv_e8 "CREATE TABLE orders (id int PRIMARY KEY, total numeric, status text); INSERT INTO orders SELECT g,g FROM generate_series(1,1000) g;"
echo "== CREATE INDEX CONCURRENTLY IF NOT EXISTS retried by hand after a lock_timeout"
S writer -c BEGIN -c "UPDATE orders SET total=0 WHERE id=1" -c "SELECT pg_sleep(1.2)" -c COMMIT; sleep .3
Q -c "SET lock_timeout='300ms'" -c "CREATE INDEX CONCURRENTLY IF NOT EXISTS orders_total_idx ON orders(total)"; wait
echo "-- second attempt"; Q -c "SET lock_timeout='300ms'" -c "CREATE INDEX CONCURRENTLY IF NOT EXISTS orders_total_idx ON orders(total)"; echo "exit $?"
Q -c "SELECT 'indisvalid = '||indisvalid FROM pg_index WHERE indexrelid='orders_total_idx'::regclass"
echo "-- second attempt without IF NOT EXISTS"; Q -c "CREATE INDEX CONCURRENTLY orders_total_idx ON orders(total)"
echo "== REPEATABLE READ app transaction against an instant migration UPDATE"
S app -c "BEGIN ISOLATION LEVEL REPEATABLE READ" -c "SELECT count(*) FROM orders" -c "SELECT pg_sleep(.8)" -c "UPDATE orders SET total=total+1 WHERE id=7" -c COMMIT; sleep .3
Q -c "UPDATE orders SET status='new' WHERE id BETWEEN 1 AND 100"; wait; echo "-- app"; grep 'ERROR\|ROLLBACK\|UPDATE' $OUT.app
echo "== NOWAIT app statement while a CREATE INDEX transaction is open, then while an ALTER is only queued"
S migration -c BEGIN -c "CREATE INDEX i2 ON orders(status)" -c "SELECT pg_sleep(1)" -c COMMIT; sleep .4
Q -c "BEGIN" -c "LOCK TABLE orders IN ROW EXCLUSIVE MODE NOWAIT" -c "ROLLBACK"; wait
S report -c BEGIN -c "SELECT count(*) FROM orders" -c "SELECT pg_sleep(1)" -c COMMIT; sleep .3
S migration -c "ALTER TABLE orders ADD COLUMN z int"; sleep .3
Q -c "BEGIN" -c "LOCK TABLE orders IN ROW EXCLUSIVE MODE NOWAIT" -c "ROLLBACK"; wait
echo "== lock_timeout of an hour queues like none"
S report -c BEGIN -c "SELECT count(*) FROM orders" -c "SELECT pg_sleep(4)" -c COMMIT; sleep .3
S migration -c "SET lock_timeout='1h'" -c "ALTER TABLE orders ADD COLUMN zz int"; sleep .3
S writer -c "INSERT INTO orders(id) VALUES (5000)"; sleep .4; locks "'report','migration','writer'"; wait; grep '^INSERT\|^Time' $OUT.writer
echo "== grouped UPDATE: app waits on the migration's row lock"
S migration -c BEGIN -c "UPDATE orders SET status='b' WHERE id<=100" -c "SELECT pg_sleep(1.5)" -c COMMIT; sleep .3
S app -c "UPDATE orders SET total=1 WHERE id=7"; sleep .3; locks "'migration','app'"; wait; grep '^UPDATE\|^Time' $OUT.app
dropdb_
