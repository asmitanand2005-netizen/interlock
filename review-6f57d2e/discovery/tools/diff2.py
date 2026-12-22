"""Wider differential test (code-informed). Random workloads with groups, long statements, FKs, triggers, partitions,
savepoints and REPEATABLE READ.
A. If Interlock reports a finding, its saved schedule is replayed on plain psycopg connections and the victim must be seen
   waiting with the migration's backend in pg_blocking_pids (or a 40P01 raised for a deadlock).
B. If Interlock passes, a black-box judge plays random schedules and looks for an app statement that waits for the migration
   on a relation lock, not bounded by lock_timeout, and that goes through once the migration backend is terminated.
Neither reads Interlock's lock snapshots, oracle or probe."""
import sys,os,random,json,time,threading,itertools,re; sys.path.insert(0,'/srv/disc/tools')
from ilrun import *; import yaml,psycopg
ADM=os.environ['DDSN']; OUT='/srv/disc/out/diff2'; os.makedirs(OUT,exist_ok=True)
SETUP="""CREATE TABLE customers (id int PRIMARY KEY, name text NOT NULL, credit int);
CREATE TABLE orders (id int PRIMARY KEY, customer_id int REFERENCES customers (id), total int, note text);
CREATE INDEX orders_customer ON orders (customer_id);
CREATE TABLE audit (id bigserial PRIMARY KEY, order_id int);
CREATE FUNCTION log_order() RETURNS trigger LANGUAGE plpgsql AS $f$ BEGIN INSERT INTO audit (order_id) VALUES (NEW.id); RETURN NEW; END $f$;
CREATE TRIGGER orders_log AFTER INSERT ON orders FOR EACH ROW EXECUTE FUNCTION log_order();
CREATE TABLE events (id int, day int NOT NULL) PARTITION BY RANGE (day);
CREATE TABLE events_1 PARTITION OF events FOR VALUES FROM (0) TO (100);
CREATE TABLE events_2 PARTITION OF events FOR VALUES FROM (100) TO (200);
CREATE TABLE events_3 (id int, day int NOT NULL);
CREATE VIEW big_orders AS SELECT * FROM orders WHERE total > 10;
INSERT INTO customers SELECT g, 'c' || g, 5 FROM generate_series(1, 200) g;
INSERT INTO orders SELECT g, 1 + g % 200, g FROM generate_series(1, 500) g;
INSERT INTO events SELECT g, g % 200 FROM generate_series(1, 400) g;
"""
BRIEF=["ALTER TABLE orders ADD COLUMN x{n} text","ALTER TABLE customers ADD COLUMN x{n} int DEFAULT 3","ALTER TABLE audit ADD COLUMN x{n} int",
"ALTER TABLE orders ADD CONSTRAINT c{n} CHECK (total >= 0) NOT VALID","ALTER TABLE orders ADD CONSTRAINT f{n} FOREIGN KEY (customer_id) REFERENCES customers (id) NOT VALID",
"DROP INDEX IF EXISTS orders_customer","ALTER TABLE events ADD COLUMN x{n} int","ALTER TABLE customers ALTER COLUMN credit SET DEFAULT 1","CREATE OR REPLACE VIEW big_orders AS SELECT * FROM orders WHERE total > 20",
"ALTER TABLE customers ALTER COLUMN credit SET STATISTICS 200","CREATE INDEX CONCURRENTLY i{n} ON orders (total)"]
LONG=["CREATE INDEX i{n} ON orders (total)","ALTER TABLE customers ALTER COLUMN credit TYPE bigint","ALTER TABLE orders ADD CONSTRAINT c{n} CHECK (total >= 0)",
"ALTER TABLE events ATTACH PARTITION events_3 FOR VALUES FROM (200) TO (300)","ALTER TABLE orders ADD CONSTRAINT f{n} FOREIGN KEY (customer_id) REFERENCES customers (id)"]
APP=["SELECT count(*) FROM orders","SELECT name FROM customers WHERE id = {k}","SELECT id FROM orders WHERE id = {k} FOR UPDATE","UPDATE orders SET total = total + 1 WHERE id = {k}",
"INSERT INTO orders (id, customer_id, total) VALUES ({u}, {k}, 5)","UPDATE customers SET name = 'n' WHERE id = {k}","SELECT count(*) FROM audit","INSERT INTO events (id, day) VALUES ({u}, {d})",
"SELECT count(*) FROM events WHERE day < 50","SELECT count(*) FROM big_orders","DELETE FROM audit WHERE id = {k}","LOCK TABLE customers IN SHARE MODE"]
def gen(r):
    u=itertools.count(1000); kind=r.choice(['brief','brief','long','group','group'])
    if kind=='brief': m=[r.choice(BRIEF).format(n=1)]
    elif kind=='long': m=[r.choice(LONG).format(n=1)]
    else:
        pool=[s for s in BRIEF if 'CONCURRENTLY' not in s]+LONG; a,b=r.sample(pool,2); m=[a.format(n=1),b.format(n=2)]
    mig={'statements':[{'sql':s} for s in m]}
    if kind=='group': mig['group']=[1,2]
    if r.random()<.35: mig['settings']={'lock_timeout':'3s'}
    ses={}
    for i in range(r.choice([1,2,2])):
        L=[r.choice(APP).format(k=r.randint(1,3),u=next(u),d=r.randint(0,199)) for _ in range(r.choice([1,2]))]
        tx=r.random()<.7 or any(x.startswith('LOCK') or x.endswith('UPDATE') for x in L)
        if tx:
            if len(L)==2 and r.random()<.2: L=[L[0],'SAVEPOINT s',L[1],'ROLLBACK TO s']
            L=[r.choice(['BEGIN','BEGIN','BEGIN ISOLATION LEVEL REPEATABLE READ'])]+L+['COMMIT']
        ses[f'app{i+1}']={'statements':L}
    return dict(version=1,name='d',setup=SETUP,migration=mig,sessions=ses,check={'k':2,'budget':3000}),kind
def dsn(db): return ADM.replace('/interlock?','/'+db+'?')
class S:
    def __init__(s,db,name,extra=()):
        s.c=psycopg.connect(dsn(db),autocommit=True,application_name=name,prepare_threshold=None); s.pid=s.c.info.backend_pid; s.t=None; s.err=None; s.name=name
        for e in extra: s.c.execute(e)
    def send(s,q):
        s.err=None
        def go():
            try: s.c.execute(q)
            except Exception as e: s.err=e
        s.t=threading.Thread(target=go,daemon=True); s.t.start()
    def busy(s): return s.t is not None and s.t.is_alive()
class Run:
    def __init__(r,adm,w,steps,timeout):
        r.adm=adm; r.n=f'diff_{random.randrange(10**9)}'; adm.execute(f'CREATE DATABASE {r.n} TEMPLATE diff_tpl STRATEGY FILE_COPY')
        r.s={k:S(r.n,k,["SET deadlock_timeout='200ms'"]) for k in ['migration',*w['sessions']]}
    def blockers(r,s): return r.adm.execute('SELECT pg_blocking_pids(%s)',(s.pid,)).fetchone()[0]
    def settle(r,lim=6):
        end=time.time()+lim; calm=0
        while time.time()<end:
            b=[x for x in r.s.values() if x.busy()]
            if not b: return
            w={x.name:r.blockers(x) for x in b}
            # stable: all wait, seen on several polls across more than the deadlock timeout when two or more wait
            if all(w.values()): calm+=1
            else: calm=0
            if calm>=(18 if len(b)>1 else 3): return
            time.sleep(.015)
        raise RuntimeError('unsettled')
    def close(r):
        r.adm.execute(f'DROP DATABASE {r.n} WITH (FORCE)')
def steps(w):
    m=w['migration']; g=m.get('group'); out={}
    st=[s['sql'] for s in m['statements']]
    if g: mig=[('group.begin','BEGIN')]+[(str(i+1),q) for i,q in enumerate(st)]+[('group.commit','COMMIT')]
    else:
        mig=[]
        for i,q in enumerate(st):
            if q in [x.format(n=1) for x in LONG]: mig+=[(f'{i+1}.begin','BEGIN'),(str(i+1),q),(f'{i+1}.commit','COMMIT')]
            else: mig.append((str(i+1),q))
    out['migration']=[('migration.'+a,q) for a,q in mig]
    for k,v in w['sessions'].items(): out[k]=[(f'{k}.{i+1}',q) for i,q in enumerate(v['statements'])]
    return out
def wtype(adm,db,pid): return [x[0] for x in adm.execute("SELECT locktype FROM pg_locks WHERE pid=%s AND NOT granted",(pid,)).fetchall()]
def replay(adm,w,sched,sig):
    """play Interlock's schedule; returns (agrees, detail)"""
    ids={a:q for L in steps(w).values() for a,q in L}; r=Run(adm,w,None,None); dl=[]
    try:
        for id in sched:
            if id=='migration.timeout':
                adm.execute('SELECT pg_cancel_backend(%s)',(r.s['migration'].pid,)); r.s['migration'].t.join(5); r.s['migration'].c.execute('ROLLBACK') if r.s['migration'].c.info.transaction_status!=0 else None; r.settle(); continue
            s=r.s[id.split('.')[0]]
            if s.busy(): return False,f'{id}: session still busy in plain replay'
            s.send(ids[id]); r.settle()
            for x in r.s.values():
                if x.err is not None and '40P01' in str(getattr(x.err,'sqlstate','')): dl.append(x.name)
        if sig.startswith('deadlock'): return bool(dl),f'40P01 in {dl}'
        v=re.search(r'victim=([^/]+)/([^/]+)/([^/]*)/',sig); s=r.s[v.group(1)]
        b=s.busy() and r.s['migration'].pid in r.blockers(s)
        return bool(b),f'victim {v.group(2)} busy={s.busy()} blocked by migration={b} on {wtype(adm,r.n,s.pid)}'
    finally: r.close()
def judge(adm,w,rnd,n):
    """random schedules; returns first unbounded relation wait of an app statement on the migration that ends when it is killed"""
    bounded='settings' in w['migration']; rows=0
    for _ in range(n):
        todo={k:list(v) for k,v in steps(w).items()}; r=Run(adm,w,None,None); played=[]; cur=None
        try:
            while True:
                en=[k for k in todo if todo[k] and not r.s[k].busy()]
                if not en: break
                k=cur if cur in en and rnd.random()<.55 else rnd.choice(en); cur=k
                id,q=todo[k].pop(0); played.append(id); s=r.s[k]; s.send(q); r.settle()
                if k=='migration' and not s.busy() and s.err is not None:
                    todo[k]=[]
                    if s.c.info.transaction_status!=0: s.c.execute('ROLLBACK')
                    r.settle()
                m=r.s['migration']; held=m.c.info.transaction_status!=0 if not m.busy() else None
                for a in w['sessions']:
                    x=r.s[a]
                    if not x.busy() or m.pid not in r.blockers(x): continue
                    lt=wtype(adm,r.n,x.pid)
                    if 'relation' not in lt: rows+=1; continue
                    intx=len([p for p in played if p.startswith('migration.')])>1 or 'begin' in ' '.join(played)
                    if bounded and m.busy() and not intx: continue
                    adm.execute('SELECT pg_terminate_backend(%s)',(m.pid,)); time.sleep(.1)
                    for _ in range(20):
                        if not x.busy(): break
                        time.sleep(.02)
                    if not x.busy(): return ('stall',played,a,rows)
                    todo={k:[] for k in todo}; break
        except Exception as e: return ('judge-error',played,repr(e)[:200],rows)
        finally: r.close()
    return ('none',None,None,rows)
if __name__=='__main__':
    seed,n,js=int(sys.argv[1]),int(sys.argv[2]),int(sys.argv[3]); adm=psycopg.connect(ADM,autocommit=True)
    adm.execute('DROP DATABASE IF EXISTS diff_tpl WITH (FORCE)'); adm.execute('CREATE DATABASE diff_tpl'); c=psycopg.connect(dsn('diff_tpl'),autocommit=True); c.execute(SETUP); c.close(); rows=[]
    for i in range(n):
        rnd=random.Random(seed*1000+i); w,kind=gen(rnd); f=f'{OUT}/s{seed}_{i:02d}.yaml'; yaml.safe_dump(w,open(f,'w'),sort_keys=False,width=1000); rp=f.replace('.yaml','.repro.yaml')
        if os.path.exists(rp): os.rename(rp,rp+'.old')
        code,s,sec=run(['explore','-k','2','-budget','3000','-o',rp,f],f.replace('.yaml','.txt')); b=brief(s); row=dict(i=i,kind=kind,exit=code,sec=round(sec,1),mig=[x['sql'] for x in w['migration']['statements']],timeout='settings' in w['migration'],found=b['found'][:2],err=b['err'][:1])
        try:
            if code==1 and os.path.exists(rp):
                y=yaml.safe_load(open(rp)); ok,d=replay(adm,w,y['schedule'],y['finding']['signature']); row['agree']=ok; row['detail']=d
            elif code==0: j=judge(adm,w,rnd,js); row['agree']=j[0]=='none'; row['detail']=j
            else: row['agree']=None
        except Exception as e: row['agree']=None; row['detail']='tool: '+repr(e)[:200]
        rows.append(row); print(json.dumps(row),flush=True)
    json.dump(rows,open(f'{OUT}/seed{seed}.json','w'),indent=1)
