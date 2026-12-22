#!/usr/bin/env python3
"""Designer's own check of a case, independent of the tool under test.

Plays every order of steps (optionally at most K preemptions) of a workload on
PostgreSQL 16.16, one step at a time, each order on a fresh copy of the
database, and records from pg_locks / pg_blocking_pids who waits for whom.

  orders.py CASE.yaml [--k N] [--max N]

Model (from WORKLOAD.md): a `long` statement or a group keeps its transaction
open for further steps before COMMIT; a `brief` one commits at once; a
lock_timeout is a step that may fire whenever the migration waits.
"""
import sys, os, re, time, argparse, collections, json
import yaml, psycopg
from psycopg import pq
ADMIN = "host=127.0.0.1 port=55401 user=postgres dbname=postgres"
CONFLICT = {  # mvcc.sgml table-lock-compatibility
 'AccessShareLock': {'AccessExclusiveLock'},
 'RowShareLock': {'ExclusiveLock','AccessExclusiveLock'},
 'RowExclusiveLock': {'ShareLock','ShareRowExclusiveLock','ExclusiveLock','AccessExclusiveLock'},
 'ShareUpdateExclusiveLock': {'ShareUpdateExclusiveLock','ShareLock','ShareRowExclusiveLock','ExclusiveLock','AccessExclusiveLock'},
 'ShareLock': {'RowExclusiveLock','ShareUpdateExclusiveLock','ShareRowExclusiveLock','ExclusiveLock','AccessExclusiveLock'},
 'ShareRowExclusiveLock': {'RowExclusiveLock','ShareUpdateExclusiveLock','ShareLock','ShareRowExclusiveLock','ExclusiveLock','AccessExclusiveLock'},
 'ExclusiveLock': {'RowShareLock','RowExclusiveLock','ShareUpdateExclusiveLock','ShareLock','ShareRowExclusiveLock','ExclusiveLock','AccessExclusiveLock'},
 'AccessExclusiveLock': {'AccessShareLock','RowShareLock','RowExclusiveLock','ShareUpdateExclusiveLock','ShareLock','ShareRowExclusiveLock','ExclusiveLock','AccessExclusiveLock'},
}
READ = {'AccessShareLock','RowShareLock'}

def load(path):
    w = yaml.safe_load(open(path))
    m = w.get('migration') or {}
    timeout = (m.get('settings') or {}).get('lock_timeout'); group = m.get('group') or []
    stmts = [(s['sql'], s.get('hold')) for s in m.get('statements', [])]
    if m.get('file'):
        txt = open(os.path.join(os.path.dirname(path), m['file'])).read()
        txt = re.sub(r'--[^\n]*', '', txt)
        for s in filter(None, (x.strip() for x in txt.split(';'))):
            mm = re.match(r"SET lock_timeout = '(.*)'", s)
            if mm: timeout = mm.group(1)
            else: stmts.append((s, 'long' if 'VALIDATE' in s else 'brief'))
    txns, i = [], 1
    while i <= len(stmts):
        if group and i == group[0]:
            txns.append(dict(stmts=[stmts[j-1][0] for j in group], open=True, group=True)); i = group[-1]+1
        else:
            txns.append(dict(stmts=[stmts[i-1][0]], open=stmts[i-1][1]=='long', group=False)); i += 1
    return w, txns, timeout, m.get('retry', 0)

class S:
    def __init__(s, db, name):
        s.name, s.c = name, psycopg.connect(f"{ADMIN.replace('dbname=postgres','dbname='+db)} application_name={name}", autocommit=True)
        s.c.execute("SET deadlock_timeout='1h'"); s.pid = s.c.info.backend_pid
        s.busy = False; s.err = None; s.blocked = []
    def send(s, sql):
        s.busy = True; s.err = None; s.c.pgconn.send_query(sql.encode())
    def pump(s):
        g = s.c.pgconn; g.consume_input()
        while s.busy and not g.is_busy():
            r = g.get_result()
            if r is None: s.busy = False; break
            if r.status == pq.ExecStatus.FATAL_ERROR:
                s.err = (r.error_field(pq.DiagnosticField.SQLSTATE) or b'').decode(), (r.error_message or b'').decode().strip()

class Run:
    def __init__(s, tpl, db, w, txns, timeout, retry, ob):
        s.ob = ob; s.db = db; s.w = w
        ob.execute(f"CREATE DATABASE {db} TEMPLATE {tpl} STRATEGY file_copy")
        s.o = psycopg.connect(ADMIN.replace('dbname=postgres','dbname='+db), autocommit=True)
        s.s = {n: S(db, n) for n in list(w['sessions']) + ['migration']}
        s.pos = {n: 0 for n in s.s}; s.txns = txns; s.timeout = timeout; s.retry = retry
        s.tx = 0; s.st = 0; s.tries = 0; s.gave_up = False
        s.find = {}; s.events = set(); s.errors = []; s.dead = False
        s.trace = []
    def close(s):
        for x in s.s.values(): x.c.close()
        s.o.close(); s.ob.execute(f"DROP DATABASE {s.db} WITH (FORCE)")
    def settle(s):
        stable = 0
        while True:
            for x in s.s.values():
                if x.busy: x.pump()
            busy = [x for x in s.s.values() if x.busy]
            for x in s.s.values():
                if not x.busy: x.blocked = []
            if not busy: return
            allb = True
            for x in busy:
                b = s.o.execute("SELECT pg_blocking_pids(%s)", (x.pid,)).fetchone()[0]
                x.blocked = [y.name for y in s.s.values() if y.pid in b]
                allb &= bool(x.blocked)
            stable = stable + 1 if allb else 0
            if stable >= 3: return
            time.sleep(0.002)
    def next_mig(s):
        """next migration step or None"""
        if s.gave_up or s.tx >= len(s.txns): return None
        t = s.txns[s.tx]
        return t['stmts'][s.st] if s.st < len(t['stmts']) else 'COMMIT'
    def choices(s):
        if s.dead: return []
        out = []
        for n, x in s.s.items():
            if n == 'migration':
                if x.busy:
                    if s.timeout: out.append('timeout')
                elif s.next_mig(): out.append('migration')
            elif not x.busy and s.pos[n] < len(s.w['sessions'][n]['statements']): out.append(n)
        return out
    def step(s, ch):
        s.trace.append(ch); m = s.s['migration']
        if ch == 'timeout':
            s.events.add('lock_timeout fired')
            s.ob.execute("SELECT pg_cancel_backend(%s)", (m.pid,))
            while m.busy: m.pump(); time.sleep(0.001)
            assert m.err and m.err[0] == '57014', m.err
            m.c.execute('ROLLBACK') if m.c.info.transaction_status else None
            m.err = None; s.st = 0; s.tries += 1; s.infl = None
            if s.tries > s.retry: s.gave_up = True; s.events.add('gave up')
        elif ch == 'migration':
            t = s.txns[s.tx]; sql = s.next_mig()
            if t['open'] and s.st == 0: m.c.pgconn.exec_(b'BEGIN')
            m.send(sql); s.infl = sql
        else:
            x = s.s[ch]; x.send(s.w['sessions'][ch]['statements'][s.pos[ch]]); s.pos[ch] += 1; x.pend = True
        s.settle(); s.advance(); s.judge()
    def advance(s):
        m = s.s['migration']
        if getattr(s, 'infl', None) and not m.busy:
            if m.err: s.errors.append(('migration', s.infl, *m.err)); s.gave_up = True
            s.infl = None; t = s.txns[s.tx]; s.st += 1
            if s.st > len(t['stmts']) or (not t['open'] and s.st == len(t['stmts'])):
                s.tx += 1; s.st = 0; s.tries = 0
        for n, x in s.s.items():
            if n != 'migration' and getattr(x, 'pend', False) and not x.busy:
                x.pend = False
                if x.err: s.errors.append((n, s.w['sessions'][n]['statements'][s.pos[n]-1], *x.err))
    def judge(s):
        m = s.s['migration']
        if m.busy: s.events.add('migration waits for ' + '+'.join(sorted(set(m.blocked))))
        g = {n: x.blocked for n, x in s.s.items() if x.busy}
        def reach(a, b, seen=()):
            return any(y == b or (y not in seen and y in g and reach(y, b, (*seen, y))) for y in g.get(a, []))
        for n, x in s.s.items():
            if n == 'migration' or not x.busy: continue
            if 'migration' not in x.blocked:
                s.events.add(f"{n} waits for app {'+'.join(x.blocked)}"); continue
            q = """SELECT locktype, relation::regclass::text, transactionid::text, virtualxid, tuple::text, page::text, mode, granted, pid FROM pg_locks"""
            L = s.o.execute(q).fetchall()
            want = [l for l in L if l[8] == x.pid and not l[7]][0]
            hard = [l for l in L if l[8] == m.pid and l[7] and l[:6] == want[:6] and l[6] in CONFLICT[want[6]]]
            ours = {y.pid for y in s.s.values()} - {m.pid}
            others = [l for l in L if l[8] != m.pid and l[7] and l[:6] == want[:6]]
            hold = [l for l in others if l[8] in ours]
            for l in others:
                if l[8] not in ours: s.events.add('a process that is not a session of the workload (autovacuum is on on this server) also holds ' + l[6])
            obj = want[1] or want[0]
            if m.busy and reach('migration', n) and reach(n, 'migration'): k = ('deadlock', 'deadlock'); s.dead = True
            elif m.busy and hard: k = ('held-lock', 'held-while-waiting')
            elif m.busy:
                k = ('queue-stall', 'queue-behind-read' if all(l[6] in READ for l in hold) else 'queue-behind-write')
                if s.timeout: k = ('bounded queue (lock_timeout)', k[1])
            elif s.txns[min(s.tx, len(s.txns)-1)]['group']: k = ('held-lock', 'held-across-group')
            else: k = ('held-lock', 'held-lock')
            s.find.setdefault((*k, f"{n} wants {want[6]} on {obj}; migration {'waits, holds '+hard[0][6] if m.busy and hard else 'waits' if m.busy else 'holds '+(hard[0][6] if hard else '?')}"), ' '.join(s.trace))
    def finish(s):
        if s.dead: return
        left = [n for n, x in s.s.items() if x.busy or (n != 'migration' and s.pos[n] < len(s.w['sessions'][n]['statements']))]
        if left: s.errors.append(('run', 'unfinished', '', str(left)))
        for n, x in s.s.items():
            if n != 'migration' and x.c.info.transaction_status: s.errors.append((n, 'left in transaction', '', ''))
        if not s.gave_up:
            for a in s.w.get('assert', []):
                if s.o.execute(a).fetchone()[0] is not True: s.errors.append(('assert', a, '', 'not true'))

def main():
    p = argparse.ArgumentParser(); p.add_argument('case'); p.add_argument('--k', type=int, default=None); p.add_argument('--max', type=int, default=20000)
    a = p.parse_args(); w, txns, timeout, retry = load(a.case); name = w['name']
    ob = psycopg.connect(ADMIN, autocommit=True); tpl, db = f"d_{name}_tpl", f"d_{name}_run"
    for d in (tpl, db): ob.execute(f"DROP DATABASE IF EXISTS {d} WITH (FORCE)")
    ob.execute(f"CREATE DATABASE {tpl}")
    with psycopg.connect(ADMIN.replace('dbname=postgres','dbname='+tpl), autocommit=True) as c:
        r = c.pgconn.exec_(w['setup'].encode()); assert r.status in (1, 2), r.error_message.decode()
        size = c.execute("select pg_database_size(current_database())").fetchone()[0]
    t0 = time.time(); stack = [([], 0)]; n = 0; F = {}; FC = collections.Counter(); EV = collections.Counter(); ER = collections.Counter(); term = collections.Counter(); byk = collections.Counter()
    while stack and n < a.max:
        prefix, pre = stack.pop(); r = Run(tpl, db, w, txns, timeout, retry, ob)
        try:
            for ch in prefix: r.step(ch)
            while True:
                cs = r.choices()
                if not cs: break
                last = r.trace[-1] if r.trace else None; last = 'migration' if last == 'timeout' else last
                cont = last if last in cs else None
                pick = cont or cs[0]
                for c in cs:
                    if c == pick: continue
                    # switching away from a session that could go on is a preemption; a timeout is not counted
                    np = pre + (1 if cont and c not in (cont, 'timeout') else 0)
                    if a.k is None or np <= a.k: stack.append((r.trace + [c], np))
                r.step(pick)
            r.finish(); n += 1; byk[pre] += 1
            term['deadlock' if r.dead else 'gave up safely' if r.gave_up and not r.errors else 'migration completed'] += 1
            for k, tr in r.find.items(): F.setdefault(k, tr); FC[k] += 1
            EV.update(r.events); ER.update(r.errors)
        finally: r.close()
    print(f"case {name}: {n} schedules, {'all orders' if a.k is None else 'k<='+str(a.k)}, {'COMPLETE' if not stack else 'STOPPED AT --max'}; by preemptions {dict(sorted(byk.items()))}; {time.time()-t0:.0f}s; template database {size/1e6:.1f} MB")
    print("ends:", dict(term))
    print("app statements waiting for the migration (finding, mechanism, detail) x schedules, first order seen:")
    for k, c in sorted(FC.items()): print(f"  {k[0]} / {k[1]} | {k[2]}  x{c}\n      e.g. {F[k]}")
    if not FC: print("  none")
    print("other waits and events:"); [print(f"  {e}  x{c}") for e, c in sorted(EV.items())]
    print("statement errors:"); [print(f"  {e}  x{c}") for e, c in sorted(ER.items(), key=str)]
    if not ER: print("  none")
    for d in (tpl, db): ob.execute(f"DROP DATABASE IF EXISTS {d} WITH (FORCE)")
main()
