# Interlock make targets. Later milestones add eval, demo and regress.

.PHONY: up down test vet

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
