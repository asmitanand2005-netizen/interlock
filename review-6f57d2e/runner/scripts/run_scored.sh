#!/bin/bash
# Frozen run configuration, suite/RUNCONFIG.md. One command at a time.
. /srv/runner/env.sh
export PATH=/home/claude/bin:$PATH
OUT=/srv/runner/out; W=/srv/runner/work
[ -e "$W" ] && { echo "work copy exists"; exit 9; }
cp -r /srv/runner/suite "$W"; cd "$W" || exit 9
echo -e "id\trun\tstart_utc\telapsed_ms\texit\tleftover_dbs" > $OUT/index.tsv
one() { # tag, command...
  local tag=$1; shift
  local s=$(date -u +%FT%T.%3NZ) a=$(date +%s%N)
  timeout -k 60 3600 "$@" > $OUT/$tag.txt 2>&1; local c=$?
  local ms=$(( ($(date +%s%N)-a)/1000000 ))
  echo $c > $OUT/$tag.exit; echo "$s" > $OUT/$tag.start; echo $ms > $OUT/$tag.elapsed_ms
  local n=$(psql "$DSN" -Atc "select count(*) from pg_database where datname like 'interlock%' and datname<>'interlock'")
  echo -e "${tag%%.*}\t${tag#*.}\t$s\t$ms\t$c\t$n" >> $OUT/index.tsv
}
for i in $(seq -w 1 20); do for r in 1 2 3; do one b$i.run$r interlock check -dsn "$DSN" valid/b$i.yaml; done; done
for i in $(seq -w 1 20); do mkdir -p one/b$i && cp valid/b$i.* one/b$i/; one b$i.corpus interlock corpus -dsn "$DSN" -k 2 -budget 6000 one/b$i; done
for i in $(seq -w 1 12); do for r in 1 2 3; do one r$i.run$r interlock check -dsn "$DSN" robustness/r$i.yaml; done; done
echo DONE > $OUT/DONE
