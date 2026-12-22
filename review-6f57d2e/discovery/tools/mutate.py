"""Blind-suite calibration: build each mutant, run the quick frozen cases, compare exit code and finding with the unmutated binary."""
import json,os,sys,subprocess,shutil,re,time
sys.path.insert(0,'/srv/disc/tools'); from ilrun import *
part,parts=int(sys.argv[1]),int(sys.argv[2]); TREE='/srv/disc/tree'; W=f'/srv/disc/mut{part}'; B='/srv/runner/suite'
HAND=[
 dict(Name='HAND app-held check looks at nothing',File='internal/oracle/oracle.go',Old='if !l.Granted || l.LockType != "relation" || l.Relation != wait.Relation ||\n\t\t\tl.Session == victim',New='if true || !l.Granted || l.LockType != "relation" || l.Relation != wait.Relation ||\n\t\t\tl.Session == victim'),
 dict(Name='HAND brief statement holding one lock while waiting is never a finding',File='internal/oracle/oracle.go',Old='case mig.Pending != "" && !bounded:',New='case false && mig.Pending != "" && !bounded:'),
 dict(Name='HAND group hold treated as brief',File='internal/oracle/oracle.go',Old='case mig.Hold == workload.HoldLong || mig.Hold == workload.HoldGroup:',New='case mig.Hold == workload.HoldLong:'),
 dict(Name='HAND long hold treated as brief',File='internal/oracle/oracle.go',Old='case mig.Hold == workload.HoldLong || mig.Hold == workload.HoldGroup:',New='case mig.Hold == workload.HoldGroup:'),
 dict(Name='HAND lock_timeout ignored by the oracle',File='internal/oracle/oracle.go',Old='bounded := plan.LockTimeout != ""',New='bounded := false'),
 dict(Name='HAND every wait bounded',File='internal/oracle/oracle.go',Old='bounded := plan.LockTimeout != ""',New='bounded := true'),
 dict(Name='HAND victim always counts as released',File='internal/confirm/confirm.go',Old='\t\tif why != "" {\n\t\t\treturn false, why, nil',New='\t\tif why != "" {\n\t\t\treturn true, why, nil'),
 dict(Name='HAND nothing is ever confirmed',File='internal/confirm/confirm.go',Old='\treturn true, fmt.Sprintf("with the migration taken out at this point',New='\treturn false, fmt.Sprintf("with the migration taken out at this point'),
 dict(Name='HAND RowShare does not conflict with AccessExclusive',File='internal/oracle/modes.go',Old='RowShare:             {Exclusive, AccessExclusive},',New='RowShare:             {Exclusive},'),
 dict(Name='HAND timeout step never offered',File='internal/exec/executor.go',Old='return e.mig != nil && e.mig.inflight != nil && e.mig.blocked &&',New='return false && e.mig != nil && e.mig.inflight != nil && e.mig.blocked &&'),
]
bugs=json.load(open('/srv/disc/bugs.json'))+HAND
SAFE=['b10','b14']; UNS=['b02','b03','b05','b07','b09','b11','b13','b15','b19']; ROB=[f'r{i:02d}' for i in range(1,13)]
def sig(il,c):
    d='valid' if c[0]=='b' else 'robustness'; out=f'{W}/out.txt'
    try: code,s,_=run(['check',f'{B}/{d}/{c}.yaml'],out,il=il,timeout=240)
    except subprocess.TimeoutExpired: return 'timeout'
    f=sorted({x.split(' (')[0][:26] for x in re.findall(r'^((?:queue-stall|held-lock|deadlock): (?:CONFIRMED|NOT CONFIRMED|NOT TESTED))',s,re.M)})
    return f'exit {code} {f}'
os.makedirs(W,exist_ok=True); base={c:sig(None,c) for c in SAFE+UNS+ROB}; rows=[]
for i,b in enumerate(bugs):
    if i%parts!=part: continue
    t=f'{W}/tree'; shutil.rmtree(t,ignore_errors=True); shutil.copytree(TREE,t,ignore=lambda d,n:[x for x in n if d==TREE and (x in('.git','results','corpus') or x.startswith('blind'))])
    p=f'{t}/{b["File"]}'; s=open(p).read(); r=dict(name=b['Name'],file=b['File'])
    if re.match(r'internal/(eval|corpus|reduce|repro)/|internal/cli/(corpus|replay)\.go',b['File']): r['status']='outside check'
    elif s.count(b['Old'])!=1: r['status']=f'edit matches {s.count(b["Old"])}'
    else:
        open(p,'w').write(s.replace(b['Old'],b['New'])); il=f'{W}/interlock'; q=subprocess.run(['go','build','-o',il,'./cmd/interlock'],cwd=t,capture_output=True,text=True)
        if q.returncode: r['status']='does not build: '+q.stderr[:200]
        else:
            engine=not b['File'].startswith('internal/workload') or 'VACUUM' in b['Name']
            cases=(UNS+['b14']+(['b10'] if 'imeout' in b['Name'] or 'lock_timeout' in b['Name'] or 'preempt' in b['Name'] or 'bounded' in b['Name'] else [])+ROB) if engine else ROB+['b10']
            diff={}
            for c in cases:
                g=sig(il,c)
                if g!=base[c]:
                    g2=sig(il,c); diff[c]=g if g==g2 else f'unstable {g} / {g2}'
            r['status']='caught' if diff else 'not caught'; r['by']=diff; r['ran']=len(cases)
    rows.append(r); print(json.dumps(r),flush=True)
json.dump(dict(base=base,rows=rows),open(f'/srv/disc/out/mutate{part}.json','w'),indent=1); print('done')
