"""Run Interlock and summarise. Usage as a module."""
import subprocess,time,re,os,json
IL=os.environ.get('IL','/home/claude/bin/interlock'); DSN=os.environ['DDSN']
def run(args,out,il=None,timeout=3600):
    t=time.time(); p=subprocess.run([il or IL,args[0],'-dsn',DSN,*args[1:]],capture_output=True,text=True,timeout=timeout)
    s=p.stdout+p.stderr; open(out,'w').write(f'$ interlock {" ".join(args)}\n{s}\n[exit {p.returncode}] [{time.time()-t:.1f}s]\n')
    return p.returncode,s,time.time()-t
def brief(s):
    r={}
    r['holds']=re.findall(r'^hold: (.*)$',s,re.M)
    m=re.search(r'^(\d+) schedules run.*$',s,re.M); r['runs']=m.group(0) if m else ''
    r['verdict']=(re.findall(r'^(PASS|FAIL|INCOMPLETE)\b.*$',s,re.M) or [''])[0]
    r['found']=re.findall(r'^((?:queue-stall|held-lock|deadlock): (?:CONFIRMED|NOT CONFIRMED|NOT TESTED).{0,110})',s,re.M)
    r['err']=re.findall(r'^(?:interlock|error): (.*)$',s,re.M)
    return r
def corpus_row(s):
    """columns are padded: workload expected found verdict k schedules confirmed search"""
    L=[l for l in s.splitlines()]
    for i,l in enumerate(L):
        if l.startswith('workload '): 
            row=L[i+1]; return re.split(r'\s{2,}',row.strip()),[x.strip() for x in L[i+2:i+4] if x.startswith('    ')]
    return [],[]
