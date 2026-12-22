. ./lib.sh; OUT=/tmp/e2
newdb rv_e2 "CREATE TABLE orders (id bigserial PRIMARY KEY, user_id int, total numeric); INSERT INTO orders (user_id,total) SELECT g%100,g FROM generate_series(1,1000) g; CREATE TABLE schema_migrations(version text);"
echo "== BEGIN; ALTER; COMMIT sent as a file: time from lock taken to released"
psql -X -d $DB <<'SQL' | grep -v Timing
\timing on
BEGIN;
ALTER TABLE orders ADD COLUMN a text;
COMMIT;
\echo -- same DDL alone
ALTER TABLE orders ADD COLUMN b text;
\echo -- DDL plus the bookkeeping row every migration tool writes
BEGIN;
ALTER TABLE orders ADD COLUMN c text;
INSERT INTO schema_migrations VALUES ('1');
COMMIT;
SQL
echo "== locks before COMMIT are the same with and without the explicit block (autocommit shown through a DO block)"
Q -c "BEGIN" -c "ALTER TABLE orders ADD COLUMN d text" -c "SELECT mode FROM pg_locks WHERE pid=pg_backend_pid() AND relation='orders'::regclass" -c "ROLLBACK"
dropdb_
