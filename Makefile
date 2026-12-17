# Interlock make targets. Later milestones add eval, demo and regress.

.PHONY: up down test vet bench-reset lint fuzz

# Start PostgreSQL 16 and wait until it accepts connections.
up:
	docker compose up -d --wait

# Stop PostgreSQL and delete its data.
down:
	docker compose down -v

# Run every Go test. Needs the database from `make up`.
test:
	go test ./...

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

# Fuzz the YAML loader and the SQL scanner, 2 minutes each.
fuzz:
	go test ./internal/workload -run '^$$' -fuzz=FuzzParse -fuzztime=2m
	go test ./internal/workload -run '^$$' -fuzz=FuzzScanSQL -fuzztime=2m
