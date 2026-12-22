. ./lib.sh; OUT=/tmp/e6
newdb rv_e6 "CREATE TABLE customers(id int primary key, name text); INSERT INTO customers SELECT g,'c' FROM generate_series(1,10) g; CREATE TABLE orders (id bigserial PRIMARY KEY, total numeric); INSERT INTO orders(total) SELECT g FROM generate_series(1,1000) g; CREATE SCHEMA app; CREATE TABLE app.orders (LIKE orders); INSERT INTO app.orders SELECT * FROM orders; CREATE TABLE app.customers (LIKE customers);"
echo "== read orders, lock customers, read orders again: is ACCESS EXCLUSIVE on customers held during the second read? (4 ms per row to make it visible)"
S migration -c "DO \$\$ BEGIN PERFORM count(*) FROM orders; ALTER TABLE customers ADD COLUMN note text; PERFORM count(pg_sleep(0.003)) FROM orders; END \$\$"; sleep .6
S app -c "SELECT name FROM customers WHERE id=1"; sleep .5; locks "'migration','app'"; wait; echo "-- app"; grep -v Timing $OUT.app
echo "== the gate locks the bare name"
Q -c "BEGIN" -c 'LOCK TABLE "orders" IN ACCESS EXCLUSIVE MODE' -c "SELECT n.nspname||'.'||c.relname FROM pg_locks l JOIN pg_class c ON c.oid=l.relation JOIN pg_namespace n ON n.oid=c.relnamespace WHERE l.pid=pg_backend_pid() AND l.mode='AccessExclusiveLock'" -c "ROLLBACK"
echo "== lock app.customers, then read app.orders: held throughout"
S migration -c "DO \$\$ BEGIN LOCK TABLE app.customers IN ACCESS EXCLUSIVE MODE; PERFORM count(pg_sleep(0.003)) FROM app.orders; END \$\$"; sleep .5
S app -c "SELECT count(*) FROM app.customers"; sleep .5; locks "'migration','app'"; wait; echo "-- app"; grep -v Timing $OUT.app
echo "== EXISTS guard moves seq_scan although it reads one row"
Q -c "SELECT pg_stat_force_next_flush()" >/dev/null; Q -c "SELECT seq_scan, seq_tup_read FROM pg_stat_user_tables WHERE schemaname='public' AND relname='orders'"
Q -c "DO \$\$ BEGIN IF EXISTS (SELECT 1 FROM orders) THEN ALTER TABLE orders ADD COLUMN flag bool; END IF; END \$\$"; sleep .2
Q -c "SELECT seq_scan, seq_tup_read FROM pg_stat_user_tables WHERE schemaname='public' AND relname='orders'"
dropdb_
