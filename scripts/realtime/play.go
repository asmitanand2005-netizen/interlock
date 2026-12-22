package main

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/asmitanand2005-netizen/interlock/internal/pg"
	"github.com/asmitanand2005-netizen/interlock/internal/workload"
)

// How a migration reaches the server.
const (
	deployStatements = "statements"
	deployString     = "string"
)

// sampleEvery is how often the waits are read.
const sampleEvery = 4 * time.Millisecond

// playLimit ends a play that hangs, which only a mistake in the judge or a
// very long statement can cause.
const playLimit = 3 * time.Minute

// wait is how long one app statement waited for locks.
type wait struct {
	// Queue is the time it waited for a table lock while the migration was
	// itself waiting for a lock: what a lock_timeout ends.
	Queue time.Duration
	// Work is the time it waited for a table lock while the migration was
	// running, or between two statements of its transaction.
	Work time.Duration
	// Other is the time it waited for a table lock with the migration idle.
	Other time.Duration
	// Row is the time it waited for a row lock.
	Row time.Duration
}

func (w wait) table() time.Duration { return w.Queue + w.Work + w.Other }
func (w wait) total() time.Duration { return w.table() + w.Row }

// outcome is what one play showed.
type outcome struct {
	waits     map[string]wait // by step: "writer.2"
	deadlocks []string        // sessions PostgreSQL broke a deadlock in
	appErrs   map[string]string
	migErr    error
	starts    []time.Duration // when each migration statement was sent, from its start
	length    time.Duration   // the migration's
}

// script is a workload as the judge runs it.
type script struct {
	names    []string // app sessions
	sessions [][]string
	settings []string   // SET statements of the migration's session
	units    [][]string // the migration's transactions, retried as a whole
	retry    int
}

// migrationUnits turns a migration into what a deploy sends: one entry per
// transaction, each a list of queries sent one after the other.
func migrationUnits(m workload.Migration, deploy string) [][]string {
	var units [][]string
	var group []string
	for i, s := range m.Statements {
		n := i + 1
		in := len(m.Group) > 0 && n >= m.Group[0] && n <= m.Group[len(m.Group)-1]
		switch {
		case !in:
			units = append(units, []string{s.SQL})
		case n == m.Group[0]:
			group = []string{"BEGIN", s.SQL}
		default:
			group = append(group, s.SQL)
		}
		if in && n == m.Group[len(m.Group)-1] {
			units = append(units, append(group, "COMMIT"))
		}
	}
	if deploy == deployString && len(units) > 0 {
		var all []string
		for _, u := range units {
			for _, q := range u {
				// On its own line, so a trailing comment cannot swallow the
				// semicolon.
				all = append(all, strings.TrimRight(strings.TrimSpace(q), ";")+"\n;")
			}
		}
		units = [][]string{{strings.Join(all, "\n")}}
	}
	return units
}

// sqlState is the error's SQLSTATE, or "".
func sqlState(err error) string {
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		return pe.Code
	}
	return ""
}

const (
	deadlockDetected = "40P01"
	lockNotAvailable = "55P03"
)

// player runs plays on copies of one template.
type player struct {
	srv *pg.Server
	tpl *pg.Template
	s   *script
}

func execSQL(ctx context.Context, c *pgx.Conn, sql string) error {
	_, err := c.PgConn().Exec(ctx, sql).ReadAll()
	return err
}

// open connects a session. Parallel plans are off, so a few busy cores do not
// change how long a scan takes.
func (p *player) open(ctx context.Context, db, name string) (*pgx.Conn, error) {
	c, err := p.srv.Connect(ctx, db, "realtime:"+name)
	if err != nil {
		return nil, err
	}
	if err := execSQL(ctx, c, "SET max_parallel_workers_per_gather = 0; SET max_parallel_maintenance_workers = 0; SET jit = off"); err != nil {
		_ = c.Close(ctx)
		return nil, err
	}
	return c, nil
}

// play runs one timing on a fresh copy. Without the migration, or with only
// some app sessions, the others keep their moments.
func (p *player) play(ctx context.Context, t timing, withMigration bool, apps ...int) (out outcome, err error) {
	bg := context.WithoutCancel(ctx)
	ctx, cancel := context.WithTimeout(ctx, playLimit)
	defer cancel()
	db, err := p.tpl.NewRun(ctx, pg.FileCopy)
	if err != nil {
		return out, err
	}
	var conns []*pgx.Conn
	defer func() {
		for _, c := range conns {
			_ = c.Close(bg)
		}
		if derr := p.tpl.DropRun(bg, db); err == nil {
			err = derr
		}
	}()
	open := func(name string) (*pgx.Conn, error) {
		c, err := p.open(ctx, db, name)
		if err == nil {
			conns = append(conns, c)
		}
		return c, err
	}
	watch, err := open("watch")
	if err != nil {
		return out, err
	}
	var mig *pgx.Conn
	if withMigration {
		if mig, err = open("migration"); err != nil {
			return out, err
		}
		for _, q := range p.s.settings {
			if err := execSQL(ctx, mig, q); err != nil {
				return out, fmt.Errorf("migration settings: %w", err)
			}
		}
	}
	out.waits, out.appErrs = map[string]wait{}, map[string]string{}
	var (
		mu  sync.Mutex // guards out
		wg  sync.WaitGroup
		cur = make([]atomic.Int32, len(p.s.sessions)) // running statement, from 1
	)
	byPID := map[uint32]int{}
	for _, i := range apps {
		c, err := open(p.s.names[i])
		if err != nil {
			return out, err
		}
		byPID[c.PgConn().PID()] = i
	}
	zero := time.Now().Add(gap)
	for _, c := range conns {
		i, ok := byPID[c.PgConn().PID()]
		if !ok {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			sleepUntil(ctx, zero.Add(t.apps[i].start))
			for k, q := range p.s.sessions[i] {
				sleepUntil(ctx, time.Now().Add(t.apps[i].pause[k]))
				cur[i].Store(int32(k + 1))
				err := execSQL(ctx, c, q)
				cur[i].Store(0)
				if err == nil {
					continue
				}
				mu.Lock()
				out.appErrs[step(p.s.names[i], k+1)] = firstLine(err.Error())
				if sqlState(err) == deadlockDetected {
					out.deadlocks = append(out.deadlocks, p.s.names[i])
				}
				mu.Unlock()
			}
		}()
	}
	if withMigration {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sleepUntil(ctx, zero.Add(t.migration))
			starts, deadlocks, length, err := p.migrate(ctx, mig)
			mu.Lock()
			defer mu.Unlock()
			out.starts, out.length, out.migErr = starts, length, err
			for range deadlocks {
				out.deadlocks = append(out.deadlocks, workload.MigrationSession)
			}
		}()
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	waits, werr := p.watch(ctx, watch, mig, byPID, cur, done)
	<-done
	out.waits = waits
	if err := ctx.Err(); err != nil {
		return out, fmt.Errorf("the play did not end within %s: %w", playLimit, err)
	}
	return out, werr
}

func step(name string, n int) string { return name + "." + strconv.Itoa(n) }

func sleepUntil(ctx context.Context, t time.Time) {
	select {
	case <-ctx.Done():
	case <-time.After(time.Until(t)):
	}
}

// migrate runs the migration as a deploy does: the next statement as soon as
// the last one is done, and a transaction that hit its lock_timeout or a
// deadlock again after a moment.
func (p *player) migrate(ctx context.Context, c *pgx.Conn) (starts []time.Duration, deadlocks int, length time.Duration, err error) {
	begin := time.Now()
	for _, u := range p.s.units {
		for try := 0; ; try++ {
			for _, q := range u {
				if try == 0 {
					starts = append(starts, time.Since(begin))
				}
				if err = execSQL(ctx, c, q); err != nil {
					break
				}
			}
			if err == nil {
				break
			}
			code := sqlState(err)
			if code == deadlockDetected {
				deadlocks++
			}
			if c.PgConn().TxStatus() != 'I' {
				if rerr := execSQL(ctx, c, "ROLLBACK"); rerr != nil {
					return starts, deadlocks, time.Since(begin), errors.Join(err, rerr)
				}
			}
			if code != lockNotAvailable || try >= p.s.retry {
				return starts, deadlocks, time.Since(begin), err
			}
			sleepUntil(ctx, time.Now().Add(200*time.Millisecond))
		}
	}
	return starts, deadlocks, time.Since(begin), nil
}

// watch samples what each session waits for until done closes, and adds the
// time between two samples to the state the second one shows.
func (p *player) watch(ctx context.Context, c, mig *pgx.Conn, byPID map[uint32]int, cur []atomic.Int32, done <-chan struct{}) (map[string]wait, error) {
	waits := map[string]wait{}
	last := time.Now()
	for {
		select {
		case <-done:
			return waits, nil
		case <-time.After(sampleEvery):
		}
		// Which statement runs is read first: a statement sent after that
		// cannot be charged with the last one's wait.
		var now [workload.MaxAppSessions * maxCopies]int32
		for i := range cur {
			now[i] = cur[i].Load()
		}
		rows, err := c.Query(ctx, `SELECT pid, state, coalesce(wait_event_type, ''), coalesce(wait_event, '')
			FROM pg_stat_activity WHERE datname = current_database() AND backend_type = 'client backend'`)
		if err != nil {
			return waits, fmt.Errorf("read the waits: %w", err)
		}
		type state struct {
			PID               uint32
			State, Type, Wait string
		}
		states, err := pgx.CollectRows(rows, pgx.RowToStructByPos[state])
		if err != nil {
			return waits, fmt.Errorf("read the waits: %w", err)
		}
		dt := time.Since(last)
		last = last.Add(dt)
		var migState state
		for _, s := range states {
			if mig != nil && s.PID == mig.PgConn().PID() {
				migState = s
			}
		}
		for _, s := range states {
			i, ok := byPID[s.PID]
			if !ok || s.Type != "Lock" || s.State != "active" || now[i] == 0 {
				continue
			}
			id := step(p.s.names[i], int(now[i]))
			w := waits[id]
			switch s.Wait {
			case "relation":
				switch {
				case migState.State == "active" && migState.Type == "Lock":
					w.Queue += dt
				case migState.State == "active" || strings.HasPrefix(migState.State, "idle in transaction"):
					w.Work += dt
				default:
					w.Other += dt
				}
			case "transactionid", "tuple":
				w.Row += dt
			}
			waits[id] = w
		}
	}
}
