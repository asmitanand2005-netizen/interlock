. ./lib.sh; OUT=/tmp/e4
newdb rv_e4 "CREATE TABLE customers(id int primary key, name text); CREATE TABLE orders (id bigserial PRIMARY KEY, total numeric);"
echo "== two statements sent as ONE simple-query string (what psql -c, golang-migrate, morph, lib/pq do): one implicit transaction"
S report -c BEGIN -c "SELECT count(*) FROM customers" -c "SELECT pg_sleep(3)" -c COMMIT; sleep .4
S migration -c "ALTER TABLE orders ADD COLUMN region text; ALTER TABLE customers ADD COLUMN region text"; sleep .4
S writer -c "INSERT INTO orders(total) VALUES (1)"; sleep .4
locks "'report','migration','writer'"; wait; echo "-- writer"; grep -v Timing $OUT.writer
echo "== the same file with psql -f: each statement commits on its own"
newdb rv_e4 "CREATE TABLE customers(id int primary key, name text); CREATE TABLE orders (id bigserial PRIMARY KEY, total numeric);"
printf 'ALTER TABLE orders ADD COLUMN region text;\nALTER TABLE customers ADD COLUMN region text;\n' > /tmp/e4.sql
S report -c BEGIN -c "SELECT count(*) FROM customers" -c "SELECT pg_sleep(3)" -c COMMIT; sleep .4
S migration -f /tmp/e4.sql; sleep .4
S writer -c "INSERT INTO orders(total) VALUES (1)"; sleep .4
locks "'report','migration','writer'"; wait; echo "-- writer"; grep -v Timing $OUT.writer
dropdb_
