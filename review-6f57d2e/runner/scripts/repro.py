#!/usr/bin/env python3
"""Plain psql reproduction on 55401: one psql process per session, no Interlock.
usage: repro.py DB SETUP.sql SCRIPT  ; script lines: 'sess> sql' | 'show TEXT' | 'sleep S' | 'cancel SESS' | '# comment'
Each session prints server time around every statement (\\timing plus clock_timestamp)."""
import subprocess,sys,time,os,tempfile
B=['psql','-h','127.0.0.1','-p','55401','-U','postgres','-X']; db=sys.argv[1]
env={**os.environ,'PGPASSWORD':'postgres'}
def q(d,s,*f): return subprocess.run(B+['-d',d,*f,'-c',s],capture_output=True,text=True,env=env)
q('postgres',f'DROP DATABASE IF EXISTS {db} WITH (FORCE)'); r=q('postgres',f'CREATE DATABASE {db}'); assert r.returncode==0,r.stderr
r=subprocess.run(B+['-d',db,'-q','-v','ON_ERROR_STOP=1','-f',sys.argv[2]],capture_output=True,text=True,env=env); assert r.returncode==0,r.stderr
S={}; t0=time.time()
def out(s): print(s,flush=True)
def ts(): return f'[{time.time()-t0:6.2f}s]'
def drain():
    for n,v in S.items():
        t=open(v[1]).read(); new=t[v[2]:]; v[2]=len(t)
        for l in new.splitlines():
            if l.strip(): out(f'{ts()}      {n}: {l}')
def sess(n):
    if n not in S:
        f=tempfile.mktemp(); p=subprocess.Popen(['stdbuf','-oL']+B+['-d',db,'-q'],stdin=subprocess.PIPE,stdout=open(f,'w'),stderr=subprocess.STDOUT,text=True,env={**env,'PGAPPNAME':n}); S[n]=[p,f,0]
        p.stdin.write('\\timing on\n'); p.stdin.flush(); time.sleep(.2); drain()
    return S[n][0]
LK="""SELECT a.application_name AS session,l.locktype,coalesce(l.relation::regclass::text,'xid '||l.transactionid::text,'vxid '||l.virtualxid) AS object,l.mode,l.granted
FROM pg_locks l JOIN pg_stat_activity a USING(pid) LEFT JOIN pg_class c ON c.oid=l.relation
WHERE a.datname=current_database() AND a.application_name<>'psql' AND (NOT l.granted OR l.locktype='transactionid' OR c.relnamespace NOT IN (SELECT oid FROM pg_namespace WHERE nspname IN ('pg_catalog','pg_toast'))) ORDER BY 5 DESC,1,3,4"""
BL="""SELECT a.application_name AS session,a.state,a.wait_event_type AS wtype,a.wait_event,ARRAY(SELECT b.application_name FROM unnest(pg_blocking_pids(a.pid)) p JOIN pg_stat_activity b ON b.pid=p) AS pg_blocking_pids,round(extract(epoch FROM clock_timestamp()-a.query_start)::numeric,2) AS stmt_age_s,left(regexp_replace(a.query,'\\s+',' ','g'),60) AS query
FROM pg_stat_activity a WHERE a.datname=current_database() AND a.application_name<>'psql' AND a.backend_type='client backend' ORDER BY 1"""
out(q('postgres','SELECT version()','-At').stdout.strip()); out(q('postgres',"SELECT name||'='||setting FROM pg_settings WHERE name IN ('autovacuum','lock_timeout','deadlock_timeout','fsync')",'-At').stdout.replace('\n',' '))
for l in open(sys.argv[3]):
    l=l.rstrip('\n')
    if not l.strip(): continue
    if l[0]=='#': out(l)
    elif l.startswith('show'): drain(); out(f'{ts()} ---- {l[5:]} ----'); out(q(db,LK).stdout); out(q(db,BL).stdout)
    elif l.startswith('sleep '): time.sleep(float(l[6:])); drain()
    elif l.startswith('cancel '): out(f'{ts()} observer: pg_cancel_backend({l[7:]})'); q(db,f"SELECT pg_cancel_backend(pid) FROM pg_stat_activity WHERE application_name='{l[7:]}' AND datname=current_database()"); time.sleep(.3); drain()
    elif l.startswith('wait '):  # until session idle
        n=l[5:]
        while q(db,f"SELECT 1 FROM pg_stat_activity WHERE application_name='{n}' AND datname=current_database() AND state='active'",'-At').stdout.strip(): time.sleep(.05)
        time.sleep(.1); out(f'{ts()} {n} returned'); drain()
    else:
        n,s=l.split('> ',1); p=sess(n); out(f'{ts()} {n}> {s}'); p.stdin.write(s+';\n'); p.stdin.flush(); time.sleep(.15); drain()
for v in S.values(): v[0].stdin.close()
time.sleep(.5); drain()
for v in S.values(): v[0].terminate(); os.unlink(v[1])
q('postgres',f'DROP DATABASE IF EXISTS {db} WITH (FORCE)')
