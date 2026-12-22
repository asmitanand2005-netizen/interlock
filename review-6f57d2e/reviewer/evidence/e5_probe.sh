. ./lib.sh; OUT=/tmp/e5
SETUP="CREATE TABLE orders (id bigserial PRIMARY KEY, total numeric, note text); INSERT INTO orders(total) SELECT g FROM generate_series(1,1000) g;
CREATE FUNCTION new_ref() RETURNS text LANGUAGE plpgsql AS \$\$ BEGIN RETURN 'ref-'||floor(random()*1e9)::text; END \$\$;
CREATE PROCEDURE backfill_notes() LANGUAGE plpgsql AS \$\$ BEGIN FOR i IN 0..9 LOOP UPDATE orders SET note='x' WHERE id BETWEEN i*100+1 AND (i+1)*100; COMMIT; END LOOP; END \$\$;"
newdb rv_e5 "$SETUP"
echo "== the probe's way: CALL inside a transaction"; Q -c "BEGIN" -c "CALL backfill_notes()" -c "ROLLBACK"
echo "== the run's way: CALL on its own"; Q -c "CALL backfill_notes()" && echo ok
echo "== ADD COLUMN DEFAULT <volatile function of ours> rewrites under ACCESS EXCLUSIVE"
Q -c "SELECT pg_relation_filenode('orders') AS before"; Q -c "ALTER TABLE orders ADD COLUMN ref text DEFAULT new_ref()"; Q -c "SELECT pg_relation_filenode('orders') AS after"
echo "== group with a temp table ON COMMIT DROP, probed statement by statement with a COMMIT after each"
Q -c "BEGIN" -c "CREATE TEMP TABLE staging ON COMMIT DROP AS SELECT id FROM orders LIMIT 10" -c "COMMIT" -c "BEGIN" -c "INSERT INTO orders(total) SELECT id FROM staging" -c "ROLLBACK"
echo "== in one transaction, as deployed"
Q -c "BEGIN" -c "CREATE TEMP TABLE staging ON COMMIT DROP AS SELECT id FROM orders LIMIT 10" -c "INSERT INTO orders(total) SELECT id FROM staging" -c "COMMIT" && echo ok
echo "== other statements GuessHold calls brief: scan counter or filenode changes"
Q -c "CREATE TABLE p(id int primary key)"
for s in "ALTER TABLE orders ADD COLUMN pid int REFERENCES p(id)" "ALTER TABLE orders ADD COLUMN q int CHECK (q>0)" "ANALYSE orders" "ANALYZE orders"; do
 b=$(Q -c "SELECT pg_stat_force_next_flush()" -c "SELECT seq_scan||'/'||pg_relation_filenode(relid) FROM pg_stat_user_tables WHERE relname='orders'"|tail -1); Q -c "$s"; sleep .1
 a=$(Q -c "SELECT pg_stat_force_next_flush()" -c "SELECT seq_scan||'/'||pg_relation_filenode(relid) FROM pg_stat_user_tables WHERE relname='orders'"|tail -1); echo "$s: seq_scan/filenode $b -> $a"; done
dropdb_
