#!/usr/bin/env python3
"""Plays one statement order in plain psql: one psql process per session, server
defaults (deadlock_timeout 1s), pg_locks and pg_blocking_pids read by a fourth psql.

  psqldemo.py ../valid/bNN.yaml bNN/demo.steps > bNN/demo.out

Steps: `session> SQL` sends SQL to that session's psql; `show` prints the locks;
`sleep S`; `before> SQL` runs once after setup (used to enlarge tables);
`cancel migration` runs pg_cancel_backend on it; `#` comments are echoed.
"""
import sys, subprocess, tempfile, time, yaml, os
P = ['stdbuf','-oL','psql','-h','127.0.0.1','-p','55401','-U','postgres','-X']
LOCKS = r"""
SELECT a.application_name AS session, l.locktype,
       coalesce(l.relation::regclass::text, 'xid ' || l.transactionid::text, 'vxid ' || l.virtualxid) AS object,
       l.mode, l.granted
FROM pg_locks l JOIN pg_stat_activity a USING (pid)
LEFT JOIN pg_class c ON c.oid = l.relation AND l.locktype IN ('relation','tuple')
LEFT JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE a.datname = current_database() AND a.pid <> pg_backend_pid() AND a.application_name <> 'psql'
  AND ((c.oid IS NOT NULL AND n.nspname NOT IN ('pg_catalog','pg_toast')) OR NOT l.granted)
ORDER BY l.granted DESC, 1, 3, 4;
SELECT a.application_name AS session, a.pid, a.state, a.wait_event_type, a.wait_event,
       ARRAY(SELECT b.application_name FROM unnest(pg_blocking_pids(a.pid)) p JOIN pg_stat_activity b ON b.pid = p) AS pg_blocking_pids,
       left(regexp_replace(a.query, '\s+', ' ', 'g'), 70) AS query
FROM pg_stat_activity a
WHERE a.datname = current_database() AND a.pid <> pg_backend_pid() AND a.application_name <> 'psql' AND a.backend_type = 'client backend'
ORDER BY 1;
"""
w = yaml.safe_load(open(sys.argv[1])); db = 'demo_' + w['name']
def psql(d, sql, *f): return subprocess.run(P + ['-d', d, *f, '-c', sql], capture_output=True, text=True)
psql('postgres', f'DROP DATABASE IF EXISTS {db} WITH (FORCE)'); psql('postgres', f'CREATE DATABASE {db}')
r = psql(db, w['setup'], '-q', '-v', 'ON_ERROR_STOP=1'); assert r.returncode == 0, r.stderr
t0 = time.time(); S = {}
def out(s): print(s, flush=True)
def drain():
    for n, (p, f, pos) in S.items():
        t = open(f).read(); new = t[pos:]; S[n] = (p, f, len(t))
        for line in new.splitlines():
            if line.strip(): out(f"          {n}: {line}")
def sess(n):
    if n not in S:
        f = tempfile.mktemp(); p = subprocess.Popen(P + ['-d', db, '-q'], stdin=subprocess.PIPE, stdout=open(f, 'w'), stderr=subprocess.STDOUT, text=True, env={**os.environ, 'PGAPPNAME': n})
        S[n] = (p, f, 0); p.stdin.write('\\set VERBOSITY verbose\n\\timing on\n'); p.stdin.flush(); time.sleep(0.15); drain()
    return S[n][0]
out(psql('postgres', 'SELECT version()', '-At').stdout.strip()); out(f"case {w['name']}, database {db}")
for line in open(sys.argv[2]):
    line = line.rstrip('\n')
    if not line.strip(): continue
    if line.startswith('#'): out(line); continue
    ts = f"[{time.time()-t0:6.2f}s]"
    if line == 'show':
        drain(); out(f"{ts} ---- locks ----"); out(psql(db, LOCKS).stdout)
    elif line.startswith('sleep '): time.sleep(float(line[6:])); drain()
    elif line.startswith('before> '):
        r = psql(db, line[8:], '-q', '-v', 'ON_ERROR_STOP=1'); out(f"{ts} (preparation) {line[8:]}"); assert r.returncode == 0, r.stderr
        t0 = time.time()
    elif line == 'cancel migration':
        out(f"{ts} observer: pg_cancel_backend(migration)")
        psql(db, "SELECT pg_cancel_backend(pid) FROM pg_stat_activity WHERE application_name = 'migration' AND datname = current_database()"); time.sleep(0.3); drain()
    else:
        n, sql = line.split('> ', 1); p = sess(n)
        out(f"[{time.time()-t0:6.2f}s] {n}> {sql}"); p.stdin.write(sql + ';\n'); p.stdin.flush(); time.sleep(0.25); drain()
time.sleep(0.5); drain()
for n, (p, f, _) in S.items(): p.stdin.close()
time.sleep(0.3); drain()
for n, (p, f, _) in S.items(): p.terminate(); os.unlink(f)
psql('postgres', f'DROP DATABASE IF EXISTS {db} WITH (FORCE)')
