#!/bin/bash
# After scoring: one saved reproduction and one replay per unsafe case.
. /srv/runner/env.sh; T=/srv/runner/trace; cd /srv/runner/work
echo -e "case\texplore_exit\tsaved\treplay_exit\treplay_result" > $T/index.tsv
for c in b02 b03 b05 b07 b09 b11 b13 b15 b17 b19; do
  $IL explore -dsn "$DSN" -k 2 -budget 6000 -o $T/$c.repro.yaml valid/$c.yaml > $T/$c.explore.txt 2>&1; e=$?
  if [ -f $T/$c.repro.yaml ]; then $IL replay -dsn "$DSN" $T/$c.repro.yaml > $T/$c.replay.txt 2>&1; r=$?; s=yes; m=$(grep -E '^(REPRODUCED|NOT REPRODUCED)' $T/$c.replay.txt | cut -d: -f1)/$(grep -oE ': (CONFIRMED|NOT CONFIRMED)' $T/$c.replay.txt | tr -d ': '); else r=-; s=no; m=-; fi
  echo -e "$c\t$e\t$s\t$r\t$m" >> $T/index.tsv
done
