"""Metamorphic checks on frozen blind cases: verdict and mechanism must not change."""
import sys,os,re,copy,json,shutil; sys.path.insert(0,'/srv/disc/tools'); from ilrun import *; import yaml
SRC='/srv/runner/suite/valid'; ids=sys.argv[1:]; OUT='/srv/disc/out/meta'; os.makedirs(OUT,exist_ok=True)
def allsql(w,f):
    w['setup']=f(w['setup'])
    m=w.get('migration') or {}
    for s in m.get('statements',[]): s['sql']=f(s['sql'])
    for s in w['sessions'].values(): s['statements']=[f(x) for x in s['statements']]
    if 'assert' in w: w['assert']=[f(x) for x in w['assert']]
def rename(w,sql):
    names=sorted(set(re.findall(r'(?i)CREATE TABLE (?:IF NOT EXISTS )?([a-z_0-9]+)',w['setup'])),key=len,reverse=True)
    f=lambda s:re.sub(r'\b('+'|'.join(names)+r')(?=(?:_pkey|_[a-z_]*key|_[a-z_]*idx)?\b)',r'zz_\1',s)
    allsql(w,f); return f(sql) if sql else sql
def swap(w,sql):
    n=sorted(w['sessions']); w['sessions']={f's{len(n)-i}_{k}':w['sessions'][k] for i,k in enumerate(n)}; return sql
def noop(w,sql):
    for s in w['sessions'].values(): s['statements'].insert(0,'SELECT 1')
    return sql
def extra(w,sql):
    w['setup']+="\nCREATE TABLE zz_extra (id int PRIMARY KEY, v int);\nCREATE INDEX zz_extra_v ON zz_extra (v);\nINSERT INTO zz_extra SELECT g, g FROM generate_series(1, 500) g;\n"; return sql
def mignoop(w,sql):
    m=w['migration']
    if sql: return re.sub(r'\Z','\nCREATE TABLE zz_after (id int);\n',sql)
    m['statements'].append({'sql':'CREATE TABLE zz_after (id int)'}); return sql
T=dict(same=lambda w,s:s,rename=rename,swap=swap,noop=noop,extra=extra,mignoop=mignoop); rows=[]
for i in ids:
    base=yaml.safe_load(open(f'{SRC}/{i}.yaml')); f=(base['migration'] or {}).get('file'); sql0=open(f'{SRC}/{f}').read() if f else None
    for t,fn in T.items():
        w=copy.deepcopy(base); d=f'{OUT}/{i}_{t}'; os.makedirs(d,exist_ok=True); sql=fn(w,sql0)
        if f: open(f'{d}/{f}','w').write(sql)
        yaml.safe_dump(w,open(f'{d}/{i}.yaml','w'),sort_keys=False,width=1000)
        c,s,sec=run(['corpus','-k','2','-budget','6000',f'{d}/{i}.yaml'],f'{d}/out.txt'); row,notes=corpus_row(s)
        rows.append(dict(id=i,t=t,exit=c,row=row,notes=notes,sec=round(sec,1))); print(i,t,'exit',c,row[1:7],notes[:1] or s.strip().splitlines()[-1][:160] if not row else '',f'{sec:.0f}s',flush=True)
json.dump(rows,open(f'/srv/disc/out/meta.json','w'),indent=1)
