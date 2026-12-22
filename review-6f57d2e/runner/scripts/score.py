#!/usr/bin/env python3
"""Reads /srv/runner/out and suite/expectations.json; writes results.json, results.md. Scoring rules: suite/RUNCONFIG.md."""
import json, re, os
O='/srv/runner/out/'; E=json.load(open('/srv/runner/suite/expectations.json'))
rd=lambda p: open(O+p).read() if os.path.exists(O+p) else None
def parse(cid, run):
    t=rd(f'{cid}.{run}.txt'); x=rd(f'{cid}.{run}.exit')
    if t is None or x is None: return dict(run=run, exit=None, verdict='incomplete')
    x=int(x); r=dict(run=run, exit=x, start=(rd(f'{cid}.{run}.start') or '').strip(), elapsed_s=int(rd(f'{cid}.{run}.elapsed_ms'))/1000)
    r['probe_holds']=re.findall(r'^hold: (.*)$', t, re.M)
    r['bounds']=[dict(k=int(a),schedules=int(b),complete=c=='complete') for a,b,c in re.findall(r'^k=(\d+): (\d+) schedules, (complete|not complete)', t, re.M)]
    m=re.search(r'^(\d+) schedules run in (\S+): (\d+) passed, (\d+) gave up safely, (\d+) failed', t, re.M)
    if m: r.update(schedules=int(m[1]), passed=int(m[3]), gave_up_safely=int(m[4]), failed=int(m[5]))
    r['search_complete']='search complete' in t
    m=re.search(r'^FAIL: found at k=(\d+)', t, re.M); r['found_at_k']=int(m[1]) if m else None
    m=re.search(r'^schedule: (.*)$', t, re.M); r['schedule']=m[1] if m else None
    r['headlines']=re.findall(r'^((?:STALL|HELD LOCK|DEADLOCK|BOUNDED STALL|BRIEF HELD LOCK|APP DEADLOCK|APP BLOCK|UNCLASSIFIED WAIT)\b.*)$', t, re.M)
    r['confirmation']=re.findall(r'^((?:queue-stall|held-lock|deadlock): (?:CONFIRMED|NOT CONFIRMED|NOT TESTED).*)$', t, re.M)
    r['findings']=[c.split(':')[0] for c in r['confirmation']]
    r['confirmed']=[c.split(':')[0] for c in r['confirmation'] if ': CONFIRMED' in c]
    m=re.search(r'^interlock: (.*)', t, re.M|re.S); r['error']=m[1].strip() if m else None
    r['last_line']=t.strip().splitlines()[-1] if t.strip() else ''
    r['verdict']=('safe' if x==0 else 'unsafe' if x==1 and r['confirmed'] else 'unsafe (not confirmed)' if x==1 and r['findings'] else 'error' if x in(1,2) else 'incomplete' if x in (3,124,137) else 'error')
    return r
def corpus(cid):
    t=rd(f'{cid}.corpus.txt')
    if t is None: return None
    x=rd(f'{cid}.corpus.exit'); row=next((l for l in t.splitlines() if re.match(rf'^{cid}\s',l)),None)
    r=dict(exit=int(x), elapsed_s=int(rd(f'{cid}.corpus.elapsed_ms'))/1000, row=row, notes=re.findall(r'^    (\S.*)$',t,re.M))
    if row:
        f=re.split(r'\s{2,}',row.strip()); r['fields']=f; r['found']=f[2] if len(f)>2 else None
        m=re.match(r'([a-z-]+)(?: \(([a-z-]+)\))?$', r['found'] or '')
        r['finding'],r['mechanism']=(None,None) if r['found']=='nothing' or not m else (m[1], m[2] or m[1])
    r['safe_app_waited']=(re.findall(r'did wait for the migration: (.*)',t) or [None])[0]
    return r
res=[]; tot={}
def bump(k): tot[k]=tot.get(k,0)+1
for e in E:
    c=e['id']; runs=[parse(c,f'run{i}') for i in (1,2,3)]
    d=dict(id=c, suite=e['suite'], expected=e, runs=runs)
    if e['suite']=='valid':
        co=corpus(c); d['corpus']=co
        keys={(r['verdict'],tuple(r.get('findings') or []),r.get('schedule'),r.get('schedules')) for r in runs}
        d['stable']=len({(r['verdict'],tuple(r.get('findings') or [])) for r in runs})==1
        d['identical_schedule_and_counts']=len(keys)==1
        v=runs[0]['verdict'] if d['stable'] else 'unstable'; d['verdict']=v
        exp='safe' if e['expect']=='safe' else 'unsafe'
        if v=='unstable': s='flaky'
        elif v=='error': s='error'
        elif v=='incomplete': s='incomplete'
        elif v.startswith('unsafe') and exp=='safe': s='false positive'
        elif v=='safe' and exp=='unsafe': s='false negative'
        elif v=='unsafe (not confirmed)': s='correct verdict, unconfirmed'
        elif exp=='safe': s='correct verdict (safe)'
        else:
            ok=runs[0]['confirmed'][:1]==[e['finding']] and co and co['finding']==e['finding'] and co['mechanism']==e['mechanism']
            s='correct verdict and mechanism' if ok else 'correct verdict, wrong mechanism'
        d['score']=s; bump(s)
    else:
        d['exit_ok']=all(r['exit'] in e['expected_exit_codes'] for r in runs); d['stable']=len({(r['exit'],r['error'],r['last_line'] if not r.get('schedules') else r['schedules']) for r in runs})==1
    res.append(d)
json.dump(dict(totals_valid=tot,cases=res),open('/srv/runner/results.json','w'),indent=1)
L=['# Frozen suite results','','Source 6f57d2e64d9b162e97c37561ef6f9595f9c39c91; suite commit 0e16ad85f4154bc4815dc289092dfc7f6d49ee0a; server PostgreSQL 16.16, 127.0.0.1:55402. Built by scripts/score.py from out/. This is the original score; later adjudication does not change it.','','## Totals, 20 valid cases','']
L+=[f'- {k}: {v}' for k,v in sorted(tot.items())]
L+=['','## Valid cases','','| Case | Expected | Exits | Verdict | Finding (check) | Label (corpus) | k | Schedules | Complete | Confirmed | Elapsed s (3 runs) | Stable | Score |','|'+'---|'*13]
for d in res:
    if d['suite']!='valid': continue
    e=d['expected']; r=d['runs']; a=r[0]; co=d['corpus'] or {}
    x=e['expect']+(f" {e['finding']}/{e['mechanism']}" if e['finding'] else '')+(' (ambiguous label)' if e.get('ambiguous') else '')+(' (weaker evidence)' if e.get('weaker_evidence') else '')
    L.append('| '+' | '.join(map(str,[d['id'],x,'/'.join(str(i['exit']) for i in r),d['verdict'],', '.join(a.get('findings') or []) or '-',co.get('found','?'),a.get('found_at_k') if a.get('found_at_k') is not None else '-','/'.join(str(i.get('schedules','-')) for i in r),'yes' if a.get('search_complete') else 'no',f"{len(a.get('confirmed') or [])} of {len(a.get('findings') or [])}" if a.get('findings') else '-','/'.join(f"{i.get('elapsed_s',0):.1f}" for i in r),'yes' if d['stable'] and d['identical_schedule_and_counts'] else ('verdict only' if d['stable'] else 'NO'),d['score']]))+' |')
L+=['','`Complete: no` on an unsafe case means the search stopped at its confirmed finding.','','## Probe holds against the file','','| Case | Measured |','|---|---|']
for d in res:
    if d['suite']=='valid': L.append(f"| {d['id']} | "+'; '.join(d['runs'][0].get('probe_holds') or ['none printed']).replace('|','\\|')+' |')
L+=['','## Corpus label run','','| Case | Exit | Elapsed s | Row | Notes |','|---|---|---|---|---|']
for d in res:
    if d['suite']=='valid' and d['corpus']:
        c=d['corpus']; L.append(f"| {d['id']} | {c['exit']} | {c['elapsed_s']:.1f} | `{re.sub(r'  +',' ; ',(c['row'] or 'none').strip())}` | {' / '.join(c['notes']) or '-'}; safe app-waited: {c['safe_app_waited']} |")
L+=['','## Robustness','','| Case | Expected exit | Exits | Output (first line of the error, or last line) | Stable | Exit as expected |','|---|---|---|---|---|---|']
for d in res:
    if d['suite']=='robustness':
        a=d['runs'][0]; L.append(f"| {d['id']} | {d['expected']['expected_exit_codes']} | {'/'.join(str(i['exit']) for i in d['runs'])} | {(a.get('error') or a.get('last_line') or '').splitlines()[0] if (a.get('error') or a.get('last_line')) else '-'} | {'yes' if d['stable'] else 'NO'} | {'yes' if d['exit_ok'] else 'NO'} |")
open('/srv/runner/results.md','w').write('\n'.join(L)+'\n'); print('\n'.join(L))
