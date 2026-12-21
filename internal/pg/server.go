package pg

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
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
// drops the template and run databases. A Server is used by one goroutine
// at a time.
type Server struct {
	cfg   *pgx.ConnConfig
	admin *pgx.Conn
	// inUse holds the shared in-use lock for the Server's whole life. It
	// is its own connection and never runs anything else, so no deadline
	// can close it: the admin connection may be closed and reopened, and
	// the lock must not lapse while that happens.
	inUse *pgx.Conn
}

// inUseLock is the advisory lock key that marks an open Server. Every
// Server holds it shared (see Server.inUse); DropLeftovers takes it
// exclusively, so it only runs when no Server is open anywhere. PostgreSQL
// releases it when the connection ends, so a killed process leaves nothing.
const inUseLock int64 = 0x696e746c6b // "intlk"

// Open connects to the server named by dsn.
func Open(ctx context.Context, dsn string) (*Server, error) {
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, err
	}
	// Real timers are switched off on every connection as startup
	// parameters, which win over server, database and role defaults and
	// apply before the first query, so a default of 1ms cannot even cancel
	// the setup. (transaction_timeout, new in PostgreSQL 17, is switched off
	// by the executor after connecting, since PostgreSQL 16 refuses it as an
	// unknown parameter at startup.)
	if cfg.RuntimeParams == nil {
		cfg.RuntimeParams = map[string]string{}
	}
	for _, k := range []string{"statement_timeout", "idle_in_transaction_session_timeout", "idle_session_timeout"} {
		cfg.RuntimeParams[k] = "0"
	}
	s := &Server{cfg: cfg}
	if s.inUse, err = s.connectAdmin(ctx); err != nil {
		return nil, err
	}
	// A cleanup that is dropping leftovers holds the lock exclusively, and
	// dropping many databases takes a while, so wait up to SetupTimeout.
	lctx, cancel := context.WithTimeout(ctx, SetupTimeout)
	defer cancel()
	if _, err := s.inUse.Exec(lctx, "SELECT pg_advisory_lock_shared($1)", inUseLock); err != nil {
		_ = s.inUse.Close(context.WithoutCancel(ctx))
		return nil, fmt.Errorf("mark the server in use: %w", err)
	}
	if s.admin, err = s.connectAdmin(ctx); err != nil {
		_ = s.inUse.Close(context.WithoutCancel(ctx))
		return nil, err
	}
	return s, nil
}

func (s *Server) connectAdmin(ctx context.Context) (*pgx.Conn, error) {
	ctx, cancel := Bounded(ctx)
	defer cancel()
	admin, err := pgx.ConnectConfig(ctx, s.cfg)
	if err != nil {
		return nil, fmt.Errorf("connect %s: %w (is the database up? run `make up`)", s.cfg.Database, err)
	}
	return admin, nil
}

// conn returns the admin connection, reconnecting once if it was closed.
// pgx closes a connection when a call's deadline expires mid-query, and the
// admin connection is shared by every later run, so without this one slow
// CREATE DATABASE would fail every run after it.
func (s *Server) conn(ctx context.Context) (*pgx.Conn, error) {
	if !s.admin.IsClosed() {
		return s.admin, nil
	}
	admin, err := s.connectAdmin(ctx)
	if err != nil {
		return nil, fmt.Errorf("reconnect: %w", err)
	}
	s.admin = admin
	return admin, nil
}

// Close closes the admin connection, then the one that holds the in-use
// lock.
func (s *Server) Close(ctx context.Context) error {
	ctx, cancel := Bounded(ctx)
	defer cancel()
	return errors.Join(s.admin.Close(ctx), s.inUse.Close(ctx))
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
	name := templateName()
	if err := s.adminExec(ctx, "CREATE DATABASE "+pgx.Identifier{name}.Sanitize()); err != nil {
		return nil, fmt.Errorf("create template: %w", err)
	}
	t := &Template{s: s, Name: name}
	conn, err := s.Connect(ctx, name, "interlock:setup")
	if err != nil {
		return nil, t.dropAfter(ctx, err)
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
		return nil, t.dropAfter(ctx, fmt.Errorf("setup: %w", err))
	}
	return t, nil
}

// ErrDropFailed marks a template, or one of its copies, that could not be
// dropped, so it is left on the server.
var ErrDropFailed = errors.New("drop failed")

// templateName names a new template; tests replace it.
var templateName = func() string { return LeftoverPrefix + randomSuffix() }

// dropAfter drops a template that failed to build and returns err, joined
// with the drop's own error if that failed too. The drop runs even when ctx
// was cancelled (an interrupt during setup), or the database would be left
// behind while the caller reports it dropped.
func (t *Template) dropAfter(ctx context.Context, err error) error {
	if derr := t.Drop(context.WithoutCancel(ctx)); derr != nil {
		return errors.Join(err, fmt.Errorf("template %s: %w", t.Name, derr))
	}
	return err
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

// adminExec runs one CREATE or DROP DATABASE, bounded by DatabaseTimeout.
func (s *Server) adminExec(ctx context.Context, sql string) error {
	ctx, cancel := context.WithTimeout(ctx, DatabaseTimeout)
	defer cancel()
	admin, err := s.conn(ctx)
	if err != nil {
		return err
	}
	_, err = admin.Exec(ctx, sql)
	return err
}

// databases lists the databases whose names start with prefix, longest
// first, so a template's run copies come before the template.
func (s *Server) databases(ctx context.Context, prefix string) ([]string, error) {
	ctx, cancel := Bounded(ctx)
	defer cancel()
	admin, err := s.conn(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := admin.Query(ctx,
		`SELECT datname FROM pg_database WHERE starts_with(datname, $1) ORDER BY length(datname) DESC, datname`, prefix)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// Drop drops the template. Every run database should already be gone (each
// Executor drops its own in Close); any that is left is a leak, so Drop
// drops it too and reports it as an error.
func (t *Template) Drop(ctx context.Context) error {
	runs, err := t.s.databases(ctx, t.Name+"_run_")
	if err != nil {
		return fmt.Errorf("%w: list run databases: %w", ErrDropFailed, err)
	}
	for _, r := range runs {
		if err := t.DropRun(ctx, r); err != nil {
			return fmt.Errorf("%w: %w", ErrDropFailed, err)
		}
	}
	if err := t.DropRun(ctx, t.Name); err != nil {
		return fmt.Errorf("%w: %w", ErrDropFailed, err)
	}
	if len(runs) > 0 {
		return fmt.Errorf("run databases outlived their run: %v", runs)
	}
	return nil
}

// LeftoverPrefix starts the name of every database Interlock creates.
const LeftoverPrefix = "interlock_tpl_"

// DropLeftovers drops every Interlock database (templates and their run
// copies) left behind by a process that died before its cleanup. It runs
// only when no Server is open anywhere: it takes the in-use advisory lock
// exclusively without waiting, and if any Server holds it shared, it drops
// nothing and reports ran = false. Test packages call it before their tests.
func DropLeftovers(ctx context.Context, dsn string) (dropped []string, ran bool, err error) {
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, false, err
	}
	s := &Server{cfg: cfg}
	cctx, cancel := Bounded(ctx)
	defer cancel()
	if s.admin, err = pgx.ConnectConfig(cctx, cfg); err != nil {
		return nil, false, fmt.Errorf("connect %s: %w (is the database up? run `make up`)", cfg.Database, err)
	}
	// Closing the connection also releases the lock.
	defer func() { _ = s.admin.Close(context.WithoutCancel(ctx)) }()
	if err := s.admin.QueryRow(cctx, "SELECT pg_try_advisory_lock($1)", inUseLock).Scan(&ran); err != nil || !ran {
		return nil, false, err
	}
	names, err := s.databases(ctx, LeftoverPrefix)
	if err != nil {
		return nil, true, err
	}
	t := &Template{s: s}
	for _, n := range names {
		if err := t.DropRun(ctx, n); err != nil {
			return dropped, true, fmt.Errorf("drop %s: %w", n, err)
		}
		dropped = append(dropped, n)
	}
	return dropped, true, nil
}

// Leaks reports what Interlock left behind on the server: interlock_tpl_*
// databases and connections named "interlock:...". It checks only when no
// Server is open anywhere (the in-use lock is free), since an open one owns
// such databases and connections; checked is false otherwise.
func Leaks(ctx context.Context, dsn string) (databases []string, conns []string, checked bool, err error) {
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, nil, false, err
	}
	s := &Server{cfg: cfg}
	cctx, cancel := Bounded(ctx)
	defer cancel()
	if s.admin, err = pgx.ConnectConfig(cctx, cfg); err != nil {
		return nil, nil, false, err
	}
	defer func() { _ = s.admin.Close(context.WithoutCancel(ctx)) }()
	if err := s.admin.QueryRow(cctx, "SELECT pg_try_advisory_lock($1)", inUseLock).Scan(&checked); err != nil || !checked {
		return nil, nil, false, err
	}
	if databases, err = s.databases(ctx, LeftoverPrefix); err != nil {
		return nil, nil, true, err
	}
	conns, err = queryStrings(ctx, s.admin, `
		SELECT coalesce(datname, '') || ' ' || application_name FROM pg_stat_activity
		WHERE application_name LIKE 'interlock:%' AND pid <> pg_backend_pid() ORDER BY 1`)
	return databases, conns, true, err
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
