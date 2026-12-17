package pg

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"time"

	"github.com/jackc/pgx/v5"
)

// DefaultDSN matches docker-compose.yml and the CI service container.
const DefaultDSN = "postgres://interlock:interlock@localhost:5432/interlock?sslmode=disable"

// DSN returns INTERLOCK_DSN when it is set, else DefaultDSN.
func DSN() string {
	if dsn := os.Getenv("INTERLOCK_DSN"); dsn != "" {
		return dsn
	}
	return DefaultDSN
}

// Server is an admin connection to the maintenance database. It creates and
// drops the template and run databases.
type Server struct {
	cfg   *pgx.ConnConfig
	admin *pgx.Conn
}

// Open connects to the server named by dsn.
func Open(ctx context.Context, dsn string) (*Server, error) {
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, err
	}
	cctx, cancel := Bounded(ctx)
	defer cancel()
	admin, err := pgx.ConnectConfig(cctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("connect %s: %w (is the database up? run `make up`)", cfg.Database, err)
	}
	return &Server{cfg: cfg, admin: admin}, nil
}

// Close closes the admin connection.
func (s *Server) Close(ctx context.Context) error {
	ctx, cancel := Bounded(ctx)
	defer cancel()
	return s.admin.Close(ctx)
}

// Connect opens a new connection to database db with the given
// application_name, which shows up in pg_stat_activity and makes a stuck run
// easy to read by hand.
func (s *Server) Connect(ctx context.Context, db, appName string) (*pgx.Conn, error) {
	cfg := s.cfg.Copy()
	cfg.Database = db
	if cfg.RuntimeParams == nil {
		cfg.RuntimeParams = map[string]string{}
	}
	cfg.RuntimeParams["application_name"] = appName
	ctx, cancel := Bounded(ctx)
	defer cancel()
	return pgx.ConnectConfig(ctx, cfg)
}

// Strategy is how CREATE DATABASE copies the template (PostgreSQL 15+).
type Strategy string

const (
	// WALLog copies block by block through the write-ahead log. It is the
	// default since PostgreSQL 15 and avoids a checkpoint.
	WALLog Strategy = "WAL_LOG"
	// FileCopy copies the files directly, but forces a checkpoint first. With
	// fsync=off and a tiny database the checkpoint is cheap.
	FileCopy Strategy = "FILE_COPY"
)

// Template is a database built once from a workload's setup SQL. Every
// schedule then starts from a byte-for-byte copy of it.
type Template struct {
	s    *Server
	Name string
	runs int
}

// NewTemplate creates a template database and runs setup in it.
//
// The name gets a random suffix so that two test packages (which go test runs
// in parallel) never fight over one template.
func (s *Server) NewTemplate(ctx context.Context, setup string) (*Template, error) {
	name := "interlock_tpl_" + randomSuffix()
	if err := s.adminExec(ctx, "CREATE DATABASE "+pgx.Identifier{name}.Sanitize()); err != nil {
		return nil, fmt.Errorf("create template: %w", err)
	}
	t := &Template{s: s, Name: name}
	conn, err := s.Connect(ctx, name, "interlock:setup")
	if err != nil {
		_ = t.Drop(ctx)
		return nil, err
	}
	// Simple protocol, so setup may hold many statements separated by ';'.
	sctx, cancel := context.WithTimeout(ctx, SetupTimeout)
	_, err = conn.PgConn().Exec(sctx, setup).ReadAll()
	cancel()
	// The template must have no open connections, or CREATE DATABASE ...
	// TEMPLATE refuses to copy it.
	cctx, cancel := Bounded(context.WithoutCancel(ctx))
	closeErr := conn.Close(cctx)
	cancel()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		_ = t.Drop(ctx)
		return nil, fmt.Errorf("setup: %w", err)
	}
	return t, nil
}

// NewRun creates a fresh copy of the template and returns its name.
func (t *Template) NewRun(ctx context.Context, strategy Strategy) (string, error) {
	t.runs++
	name := fmt.Sprintf("%s_run_%d", t.Name, t.runs)
	sql := fmt.Sprintf("CREATE DATABASE %s TEMPLATE %s STRATEGY %s",
		pgx.Identifier{name}.Sanitize(), pgx.Identifier{t.Name}.Sanitize(), strategy)
	if err := t.s.adminExec(ctx, sql); err != nil {
		return "", fmt.Errorf("create run database: %w", err)
	}
	return name, nil
}

// DropRun drops a run database. WITH (FORCE) terminates any session still
// connected, so a run that ended stuck cannot leak a database.
func (t *Template) DropRun(ctx context.Context, name string) error {
	return t.s.adminExec(ctx, "DROP DATABASE IF EXISTS "+pgx.Identifier{name}.Sanitize()+" WITH (FORCE)")
}

// adminExec runs one CREATE or DROP DATABASE on the admin connection,
// bounded by DatabaseTimeout.
func (s *Server) adminExec(ctx context.Context, sql string) error {
	ctx, cancel := context.WithTimeout(ctx, DatabaseTimeout)
	defer cancel()
	_, err := s.admin.Exec(ctx, sql)
	return err
}

// Drop drops the template itself.
func (t *Template) Drop(ctx context.Context) error {
	return t.DropRun(ctx, t.Name)
}

// TimeReset measures one reset: create a run database from the template and
// drop it again. This is the cost paid once per explored schedule.
func (t *Template) TimeReset(ctx context.Context, strategy Strategy) (time.Duration, error) {
	start := time.Now()
	name, err := t.NewRun(ctx, strategy)
	if err != nil {
		return 0, err
	}
	if err := t.DropRun(ctx, name); err != nil {
		return 0, err
	}
	return time.Since(start), nil
}

func randomSuffix() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
