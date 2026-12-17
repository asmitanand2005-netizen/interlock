package pg

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// defaultDSN matches docker-compose.yml and the CI service container.
const defaultDSN = "postgres://interlock:interlock@localhost:5432/interlock?sslmode=disable"

// testDSN lets you point the tests at another server with INTERLOCK_DSN.
func testDSN() string {
	if dsn := os.Getenv("INTERLOCK_DSN"); dsn != "" {
		return dsn
	}
	return defaultDSN
}

// TestConnect is the M0 smoke test: it proves Go can reach PostgreSQL 16
// and run one query. If it fails, start the database with `make up`.
func TestConnect(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	conn, err := pgx.Connect(ctx, testDSN())
	if err != nil {
		t.Fatalf("connect: %v (is the database up? run `make up`)", err)
	}
	defer conn.Close(ctx)

	var version int
	if err := conn.QueryRow(ctx, "SELECT current_setting('server_version_num')::int").Scan(&version); err != nil {
		t.Fatalf("query: %v", err)
	}
	// server_version_num is e.g. 160004 for 16.4; the plan pins version 16.
	if version/10000 != 16 {
		t.Fatalf("server_version_num = %d, want PostgreSQL 16", version)
	}
}
