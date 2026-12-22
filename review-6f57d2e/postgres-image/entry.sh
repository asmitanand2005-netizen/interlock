#!/bin/sh
set -e
B=/usr/lib/postgresql/16/bin; D=/var/lib/pgdata/data
if [ ! -s $D/PG_VERSION ]; then
  $B/initdb -D $D -U postgres -A trust --locale=C.UTF-8 -E UTF8
  echo "host all all all trust" >> $D/pg_hba.conf
fi
exec $B/postgres -D $D -k /tmp -c listen_addresses='*' "$@"
