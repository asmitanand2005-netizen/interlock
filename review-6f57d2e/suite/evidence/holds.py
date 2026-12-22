#!/usr/bin/env python3
"""Runs each migration statement alone, in order, and reports what it really does:
table locks it takes on user relations, rows read by sequential scans, relations
given a new file. Compares with the workload's `hold`.   holds.py CASE.yaml"""
import sys, psycopg, os
sys.argv, path = [sys.argv[0], 'x'], sys.argv[1]
import importlib.util, yaml, re
A = "host=127.0.0.1 port=55401 user=postgres dbname="
w = yaml.safe_load(open(path)); m = w['migration']; db = 'hold_' + w['name']
st = [(s['sql'], s.get('hold')) for s in m.get('statements', [])]
if m.get('file'):
    t = re.sub(r'--[^\n]*', '', open(os.path.join(os.path.dirname(path), m['file'])).read())
    st = [(x.strip(), None) for x in t.split(';') if x.strip() and not x.strip().startswith('SET ')]
o = psycopg.connect(A + 'postgres', autocommit=True); o.execute(f'DROP DATABASE IF EXISTS {db} WITH (FORCE)'); o.execute(f'CREATE DATABASE {db}')
c = psycopg.connect(A + db, autocommit=True); r = c.pgconn.exec_(w['setup'].encode()); assert r.status in (1, 2), r.error_message
FILES = "SELECT relname, relfilenode FROM pg_class c JOIN pg_namespace n ON n.oid = relnamespace WHERE nspname NOT LIKE 'pg_cat%' AND nspname NOT IN ('information_schema','pg_toast') AND relkind IN ('r','i','m') AND relfilenode <> 0"
SCAN = "SELECT coalesce(sum(seq_tup_read),0) FROM pg_stat_xact_user_tables"
for i, (sql, hold) in enumerate(st, 1):
    print(f"{w['name']} statement {i}: {' '.join(sql.split())[:110]}\n  declared hold: {hold}")
    if 'CONCURRENTLY' in sql:
        c.execute(sql); print('  runs outside a transaction block only; not measurable here (see demo.out)'); continue
    before = dict(c.execute(FILES).fetchall()); n0 = c.execute(SCAN).fetchone()[0]; c.execute('BEGIN'); c.execute(sql)
    n = c.execute(SCAN).fetchone()[0] - n0
    L = c.execute("SELECT DISTINCT relation::regclass::text, mode FROM pg_locks l JOIN pg_class k ON k.oid=relation JOIN pg_namespace s ON s.oid=relnamespace WHERE pid=pg_backend_pid() AND locktype='relation' AND nspname NOT IN ('pg_catalog','pg_toast','information_schema') ORDER BY 1,2").fetchall()
    after = dict(c.execute(FILES).fetchall()); c.execute('COMMIT')
    new = [k for k in after if after[k] != before.get(k)]
    real = 'long' if n or new else 'brief'
    print(f"  measured: {real} (rows read by scans: {n}; new files: {new or 'none'}){'' if hold in (None, real) else '   <-- DISAGREES'}")
    print('  locks at end of statement: ' + ('; '.join(f'{a} {b}' for a, b in L) or 'none on user relations'))
c.close(); o.execute(f'DROP DATABASE {db} WITH (FORCE)')
