. /srv/runner/env.sh; export INTERLOCK_DSN='postgres://interlock:interlock@127.0.0.1:55403/interlock?sslmode=disable'; cd /srv/disc/tree
python3 - <<'P' > /srv/disc/out/unplanted.txt
import json,subprocess
b=json.load(open('/srv/disc/bugs.json')); bad=0
for p,r in sorted({(x['Pkg'],x['Run']) for x in b}):
    q=subprocess.run(['go','test','-count=1','-v','-run',r,p],capture_output=True,text=True); n=q.stdout.count('=== RUN'); sk=q.stdout.count('--- SKIP')
    print('ok' if q.returncode==0 else 'FAIL',p,r,'tests',n,'skipped',sk,flush=True)
P
go run ./scripts/plantbugs > /srv/disc/out/plantbugs.txt 2>&1; echo "exit $?" >> /srv/disc/out/plantbugs.txt
