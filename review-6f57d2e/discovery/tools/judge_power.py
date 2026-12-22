import sys,json,random; sys.path.insert(0,'/srv/disc/tools'); import diff2,psycopg,yaml,os
adm=psycopg.connect(os.environ['DDSN'],autocommit=True); n=int(sys.argv[1]); out=[]
for l in open('/srv/disc/out/diff2.log'):
    try:r=json.loads(l)
    except: continue
    if r['exit']!=1: continue
    w=yaml.safe_load(open(f"/srv/disc/out/diff2/s7_{r['i']:02d}.yaml")); j=diff2.judge(adm,w,random.Random(r['i']),n); out.append((r['i'],r['kind'],r['found'][0][:22] if r['found'] else '',j[0])); print(out[-1],j[2] if j[0]=='judge-error' else '',flush=True)
print(sum(x[3]=='stall' for x in out),'of',len(out),'flagged workloads also found by the judge with',n,'random schedules')
