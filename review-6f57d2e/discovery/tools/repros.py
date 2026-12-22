import sys,os,glob,json; sys.path.insert(0,'/srv/disc/tools'); from ilrun import *
os.makedirs('/srv/disc/out/repro',exist_ok=True); res=[]
items=[(f,['check',f]) for f in sorted(glob.glob('/srv/review/repro/*.yaml')+glob.glob('/srv/disc/cases/*.yaml'))]
items+=[('r06_nested',['check','/srv/review/repro/r06_nested']),('r13_corpus',['corpus','/srv/review/repro/r13_refuted_scored_found.yaml'])]
for f,a in items:
    n=os.path.basename(f).replace('.yaml',''); c,s,t=run(a,f'/srv/disc/out/repro/{n}.txt'); b=brief(s); res.append(dict(id=n,exit=c,sec=round(t,1),**b))
    print(n,'exit',c,f'{t:.0f}s',b['verdict'],'|',b['runs'][:60],'|',b['holds'],'|',b['found'],'|',b['err'],flush=True)
json.dump(res,open('/srv/disc/out/repro.json','w'),indent=1)
