.PHONY: up down demo test vet bench-reset lint fuzz plant corpus noise test-long eval regress

# Start PostgreSQL 16 and wait until it accepts connections.
up:
	docker compose up -d --wait

# Start PostgreSQL and show one stall found, explained and confirmed. The
# search exits 1 because it finds the stall, so make goes on past it; the
# replay of the saved stall then exits 0 only if it shows up again and is
# confirmed, so a broken run (a database that is not there, say) fails.
demo: up
	-go run ./cmd/interlock explore examples/add_column_unsafe.yaml
	go run ./cmd/interlock replay examples/add_column_reproduction.yaml

# Stop PostgreSQL and delete its data. The compose project is named
# "interlock" for every checkout, so this stops the database that other
# checkouts (worktrees) of the repo are using too.
down:
	docker compose down -v

# Run every Go test. Needs the database from `make up`. Go's default limit
# of 10 minutes per package is near for the CLI tests run three times over,
# so the limit is set here, and in CI, to 20.
test:
	go test -timeout 20m ./...

# The same, plus the tests that take several minutes each.
test-long:
	INTERLOCK_LONG=1 go test -timeout 60m ./...

vet:
	go vet ./...

# Time one reset (CREATE DATABASE ... TEMPLATE, then DROP) with each
# strategy, 50 times each, and print the median.
bench-reset:
	go test ./internal/pg -run '^$$' -bench BenchmarkReset -benchtime 50x

# golangci-lint, the same version as CI (install: go install
# github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.16.0).
lint:
	golangci-lint run ./...

# Fuzz the YAML loader, the SQL scanner and splitter, and the oracle, 2 minutes
# per target.
fuzz:
	go test ./internal/workload -run '^$$' -fuzz=FuzzParse -fuzztime=2m
	go test ./internal/workload -run '^$$' -fuzz=FuzzScanSQL -fuzztime=2m
	go test ./internal/workload -run '^$$' -fuzz=FuzzSplitStatements -fuzztime=2m
	go test ./internal/oracle -run '^$$' -fuzz=FuzzEdges -fuzztime=2m
	go test ./internal/oracle -run '^$$' -fuzz=FuzzAnalyze -fuzztime=2m

# Plant deliberate bugs one at a time in a copy of the module and check that
# a test catches each. Needs the database from `make up`.
plant:
	go run ./scripts/plantbugs

# Every regression check in regressions/, each with the k and budget it pins
# and its migration read from migrations/. A finding, a broken run or an
# unfinished search fails it (2 to 3 minutes).
regress:
	go run ./cmd/interlock check regressions

# Run all 40 corpus workloads against their labels (about 8 minutes).
corpus:
	go run ./cmd/interlock corpus corpus

# Write the noisy corpus variants again from their seeds.
noise:
	go run ./scripts/gennoise

# The whole evaluation fixed in eval.yaml: writes results/eval.json and
# results/eval.md (about an hour). Built first so the report names the commit.
# SQUAWK is the path of a squawk binary; leave it empty to skip that part.
SQUAWK ?=
eval:
	go build -o bin/ ./cmd/interlock
	bin/interlock eval -squawk "$(SQUAWK)" -o results eval.yaml
