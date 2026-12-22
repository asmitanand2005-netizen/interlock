export PGPASSWORD=postgres PGHOST=127.0.0.1 PGPORT=55401 PGUSER=postgres
Q(){ psql -X -q -At -d "$DB" "$@"; }
newdb(){ DB=$1; psql -X -q -d postgres -c "DROP DATABASE IF EXISTS $DB WITH (FORCE)" -c "CREATE DATABASE $DB" 2>/dev/null; Q -c "$2"; }
dropdb_(){ psql -X -q -d postgres -c "DROP DATABASE IF EXISTS $DB WITH (FORCE)"; }
S(){ local app=$1; shift; PGAPPNAME=$app psql -X -d "$DB" -c '\timing on' "$@" > "$OUT.$app" 2>&1 & }
locks(){ Q -F ' | ' -c "SELECT a.application_name, l.locktype, coalesce(l.relation::regclass::text,l.transactionid::text,l.virtualxid), l.mode, l.granted, (SELECT string_agg(b.application_name,',') FROM pg_stat_activity b WHERE b.pid=ANY(pg_blocking_pids(a.pid))) FROM pg_locks l JOIN pg_stat_activity a USING(pid) WHERE a.datname=current_database() AND a.application_name IN ($1) AND (l.locktype='relation' AND l.relation>=16384 AND l.relation::regclass::text !~ 'pkey|idx' OR NOT l.granted) ORDER BY 1,3,4"; }
