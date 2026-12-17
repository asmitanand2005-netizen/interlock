package pg

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// TestConnect is the M0 smoke test: it proves Go can reach PostgreSQL 16
// and run one query. If it fails, start the database with `make up`.
func TestConnect(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	conn, err := pgx.Connect(ctx, DSN())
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

// TestServerSettings checks the settings that docker-compose.yml and CI
// apply. autovacuum must be off: an autovacuum worker takes table locks on
// its own schedule, which would make lock waits depend on timing.
func TestServerSettings(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, DSN())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	want := map[string]string{"fsync": "off", "synchronous_commit": "off", "autovacuum": "off"}
	for name, value := range want {
		var got string
		if err := conn.QueryRow(ctx, "SELECT current_setting($1)", name).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != value {
			t.Errorf("%s = %s, want %s (recreate the container: make down && make up)", name, got, value)
		}
	}
}
