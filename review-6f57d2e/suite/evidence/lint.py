#!/usr/bin/env python3
"""Checks every valid case against the rules of WORKLOAD.md, one by one."""
import yaml, glob, re, os
PAIRS = {'queue-stall': {'queue-behind-write','queue-behind-read'}, 'held-lock': {'held-while-waiting','held-across-group','held-lock'}, 'deadlock': {'deadlock'}}
TOP = {'version','name','setup','migration','sessions','assert','check','expect','expect_finding','mechanism','pattern','source'}
def one(sql):  # one statement: no ; outside quotes / dollar quotes
    t = re.sub(r"\$(\w*)\$.*?\$\1\$|'[^']*'", '', sql, flags=re.S); return ';' not in t
bad = 0
for f in sorted(glob.glob(os.path.dirname(os.path.abspath(__file__)) + '/../valid/*.yaml')):
    E = []; raw = open(f).read(); docs = list(yaml.safe_load_all(raw)); w = docs[0]
    def need(c, m):
        if not c: E.append(m)
    need(len(docs) == 1, 'one document'); need(set(w) <= TOP, 'unknown key'); need(w['version'] == 1, 'version')
    need(w['name'] == os.path.basename(f)[:-5], 'neutral name'); m = w['migration']; S = w['sessions']
    need(1 <= len(S) <= 3, 'sessions'); need(all(re.fullmatch('[a-z][a-z0-9_]*', n) and n != 'migration' for n in S), 'session name')
    need(set(m) <= {'settings','retry','group','statements','file'}, 'migration key')
    ms = [s['sql'] for s in m.get('statements', [])]
    need(all(set(s) <= {'sql','hold'} and s.get('hold') in (None,'brief','long') for s in m.get('statements', [])), 'hold')
    lt = (m.get('settings') or {}).get('lock_timeout'); need(set(m.get('settings') or {}) <= {'lock_timeout'}, 'settings')
    if lt: need(re.fullmatch(r'(0|[1-9]\d*)(\.\d+)?(ms|s|min)', lt), 'duration')
    if 'file' in m:
        need(not set(m) & {'statements','settings','group'}, 'file excludes the rest')
        ms = [x.strip() for x in re.sub('--.*', '', open(os.path.join(os.path.dirname(f), m['file'])).read()).split(';') if x.strip()]
        need(ms[0].startswith('SET lock_timeout ='), 'file timeout first'); lt = ms.pop(0)
    if 'retry' in m: need(lt, 'retry needs lock_timeout')
    g = m.get('group')
    if g: need(g == list(range(g[0], g[-1]+1)) and g[-1] <= len(ms), 'group')
    steps = 0
    for i, q in enumerate(ms, 1):
        need(one(q), f'one statement: {q[:40]}'); need(not re.match(r'\s*(BEGIN|COMMIT|ROLLBACK|END|ABORT|START|SAVEPOINT|RELEASE|VACUUM|CLUSTER\s*$)', q, re.I), 'transaction control in migration')
        if 'CONCURRENTLY' in q: need(not (g and i in g), 'CONCURRENTLY grouped'); need('file' in m or m['statements'][i-1].get('hold') != 'long', 'CONCURRENTLY long')
    for n, s in S.items():
        open_ = False; need(set(s) == {'statements'}, 'session keys')
        for q in s['statements']:
            steps += 1; need(isinstance(q, str) and one(q), f'one statement: {q}')
            if re.match('BEGIN', q): need(not open_, 'nested BEGIN'); open_ = True
            elif re.match('COMMIT|ROLLBACK$', q): need(open_, 'COMMIT without BEGIN'); open_ = False
        need(not open_, f'{n} left open')
    allsql = '\n'.join(ms + [q for s in S.values() for q in s['statements']] + [w['setup']])
    for p in (r'random\(', r'\bnow\(', '_timeout', r'\bRESET\b', r'\bDISCARD\b', 'set_config', r'\b[Ee]\'', 'PREPARE TRANSACTION', r'ALTER (SYSTEM|DATABASE|ROLE|USER|GROUP)', r'(CREATE|DROP) (DATABASE|TABLESPACE|ROLE|USER|GROUP)', 'pg_sleep', r'^\s*\\'):
        need(not re.search(p, allsql, re.M), 'forbidden ' + p)
    need(not re.search(r'VACUUM|CONCURRENTLY', w['setup']), 'setup'); need(set(w['check']) == {'k','budget'}, 'check')
    need(w['expect'] in ('safe','stall'), 'expect')
    if w['expect'] == 'stall': need(w['mechanism'] in PAIRS[w['expect_finding']], 'pair')
    else: need('mechanism' not in w and 'expect_finding' not in w, 'no finding on safe')
    bad += bool(E); print(os.path.basename(f), w['expect'], f'{steps} app + {len(ms)} migration statements', 'OK' if not E else E)
print('files with problems:', bad)
