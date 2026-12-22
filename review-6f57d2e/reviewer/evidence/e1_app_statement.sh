. ./lib.sh; OUT=/tmp/e1
SETUP="CREATE TABLE orders (id bigserial PRIMARY KEY, user_id int, total numeric); INSERT INTO orders (user_id,total) SELECT g%100,g FROM generate_series(1,1000) g;"
newdb rv_e1 "$SETUP"
echo "== autocommit SELECT that takes ~4s (4 ms per row, 1000 rows); no BEGIN anywhere"
S report -c "SELECT count(pg_sleep(0.004)) FROM orders"; sleep .5
S migration -c "ALTER TABLE orders ADD COLUMN status text"; sleep .5
S writer -c "INSERT INTO orders (user_id,total) VALUES (1,10)"; sleep .5
locks "'report','migration','writer'"; wait
for s in report migration writer; do echo "-- $s"; grep -v Timing $OUT.$s; done
echo "== same report run by two connections, no writer: the second report queues behind the ALTER"
newdb rv_e1 "$SETUP"
S report -c BEGIN -c "SELECT count(*) FROM orders" -c "SELECT pg_sleep(3)" -c COMMIT; sleep .5
S migration -c "ALTER TABLE orders ADD COLUMN status text"; sleep .5
S report2 -c BEGIN -c "SELECT count(*) FROM orders" -c COMMIT; sleep .5
locks "'report','migration','report2'"; wait; echo "-- report2"; grep -v Timing $OUT.report2
dropdb_
