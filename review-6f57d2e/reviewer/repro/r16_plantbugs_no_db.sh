#!/bin/sh
# F16. plantbugs never runs the tests before planting, so a test that fails for another reason counts as "caught".
# Run from a copy of the module (never the reviewed tree). PREDICTED: "caught" and exit 0 with no database reachable.
export INTERLOCK_DSN='postgres://nobody:nobody@127.0.0.1:1/none?sslmode=disable&connect_timeout=2'
go run ./scripts/plantbugs "scans not seen" "the migration is never taken out"
