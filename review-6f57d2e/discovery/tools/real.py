"""Uninstrumented checks in plain PostgreSQL (port 55401, default settings, no pg_sleep, nothing held open artificially)."""
import psycopg,threading,time
A='host=127.0.0.1 port=55401 user=postgres'; adm=psycopg.connect(A+' dbname=postgres',autocommit=True)
def db(setup):
    adm.execute('DROP DATABASE IF EXISTS rl WITH (FORCE)'); adm.execute('CREATE DATABASE rl'); c=psycopg.connect(A+' dbname=rl',autocommit=True); c.execute(setup); c.close()
def scen(title,setup,script,extra=()):
    """script: (delay, name, sql). Each name is one connection; statements of a connection run in order."""
    print('==',title); db(setup); t0=time.time(); res=[]; con={}
    for _,n,_s in script: con.setdefault(n,psycopg.connect(A+' dbname=rl',autocommit=True,prepare_threshold=None))
    for n,q in extra: con[n].execute(q)
    pid={v.info.backend_pid:k for k,v in con.items()}; th=[]; t0=time.time()
    def go(d,n,q):
        time.sleep(max(0,d-(time.time()-t0))); a=time.time()
        try: con[n].execute(q); e='ok'
        except Exception as x: e=type(x).__name__
        res.append((round(a-t0,2),n,round((time.time()-a)*1000),e,q[:70]))
    for d,n,q in script: th.append(threading.Thread(target=go,args=(d,n,q))); th[-1].start()
    seen=set()
    while any(x.is_alive() for x in th):
        for p,l,rel,m,b in adm.execute("SELECT a.pid,l.locktype,coalesce(l.relation::text,''),l.mode,pg_blocking_pids(a.pid) FROM pg_stat_activity a JOIN pg_locks l ON l.pid=a.pid AND NOT l.granted WHERE a.datname='rl'").fetchall():
            k=(pid.get(p,p),l,m,tuple(sorted({pid.get(x,'worker') for x in b})))
            if k not in seen: seen.add(k); print('  waits:',k)
        time.sleep(.02)
    for r in sorted(res): print('  t=%5.2fs %-10s took %6d ms %-18s %s'%r)
    [c.close() for c in con.values()]
BIG="CREATE TABLE orders (id bigserial PRIMARY KEY, user_id int, total numeric, note text); INSERT INTO orders (user_id,total) SELECT g%100,g FROM generate_series(1,3000000) g; ANALYZE orders;"
scen('F1: slow autocommit report, no BEGIN',BIG,[(0,'report',"SELECT count(DISTINCT md5(total::text)) FROM orders"),(.5,'migration','ALTER TABLE orders ADD COLUMN status text'),(.8,'writer','INSERT INTO orders (user_id,total) VALUES (1,10)')])
FN="CREATE FUNCTION new_ref() RETURNS text LANGUAGE plpgsql AS $$ BEGIN RETURN 'ref-' || floor(random()*1e9)::text; END $$;"
scen('F2: rewrite whose default is a project function',BIG+FN,[(0,'migration','ALTER TABLE orders ADD COLUMN ref text DEFAULT new_ref()'),(.3,'writer','INSERT INTO orders (user_id,total) VALUES (1,10)')])
scen('F7: one instant DDL in BEGIN/COMMIT, writer hitting it continuously',BIG,[(0,'migration','BEGIN; ALTER TABLE orders ADD COLUMN status text; COMMIT')]+[(i*.002,'writer%d'%(i%5),'INSERT INTO orders (user_id,total) VALUES (1,10)') for i in range(5)])
scen('F9: DO block reads, locks customers, reads again',BIG+"CREATE TABLE customers (id int PRIMARY KEY, name text); INSERT INTO customers VALUES (1,'a');",[(0,'migration',"DO $$ BEGIN PERFORM count(*) FROM orders; ALTER TABLE customers ADD COLUMN note text; PERFORM count(DISTINCT md5(total::text)) FROM orders; END $$"),(1.5,'reader','SELECT name FROM customers WHERE id = 1')])
scen('F9 weak lock (runner N1): temp staging read against TRUNCATE',BIG,[(0,'migration','CREATE TEMP TABLE staged AS SELECT md5(total::text) h, count(*) FROM orders GROUP BY 1'),(.3,'purge','TRUNCATE orders')])
for dl,lt in (('1s','400ms'),('200ms','400ms'),('1s','2s')):
    scen(f'F12: CIC with lock_timeout {lt}, server deadlock_timeout {dl}',"CREATE TABLE tickets (id int PRIMARY KEY, status text); INSERT INTO tickets SELECT g,'open' FROM generate_series(1,1000) g;",
     [(0,'support',"BEGIN; UPDATE tickets SET status='closed' WHERE id=5"),(.2,'migration','CREATE INDEX CONCURRENTLY tickets_status ON tickets (status)'),(.35,'stats','ANALYZE tickets'),(.5,'support','COMMIT')],
     [(n,f"SET deadlock_timeout='{dl}'") for n in('support','migration','stats')]+[('migration',f"SET lock_timeout='{lt}'")])
adm.execute('DROP DATABASE IF EXISTS rl WITH (FORCE)')
