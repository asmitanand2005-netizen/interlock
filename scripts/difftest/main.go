// Difftest checks Interlock against a second, independent judge on random
// small workloads, and prints every case where the two disagree.
//
// The second judge never reads pg_locks. It runs every schedule of a
// workload on real connections, calls a statement blocked when it has not
// returned within a short wait, and runs the same schedule again with the
// migration taken out. A workload is a stall when, in some schedule, an app
// statement is blocked with the migration and not without it while the
// migration has no lock_timeout, or a deadlock happens with the migration
// and not without it. Otherwise it is safe. Interlock's answer is the exit
// code of `interlock explore` on the same file.
//
// Scope: the migration is one brief statement (no rewrites, scans or
// groups: a long hold needs big tables before timing can see it), and there
// are one or two app sessions on two small tables. It finds disagreements
// about the lock queue, row locks and deadlocks, not about holds.
//
//	go run ./scripts/difftest -n 40 -seed 1 -interlock bin/interlock
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/asmitanand2005-netizen/interlock/internal/pg"
)

const setup = `CREATE TABLE t (id int PRIMARY KEY, v int);
INSERT INTO t SELECT g, g FROM generate_series(1, 200) g;
CREATE TABLE u (id int PRIMARY KEY, t_id int REFERENCES t (id));
INSERT INTO u SELECT g, g FROM generate_series(1, 50) g;`

// wait is how long a sent statement may take before it counts as blocked.
const wait = 150 * time.Millisecond

var migrations = []string{
	"ALTER TABLE t ADD COLUMN note text",
	"ALTER TABLE t ADD CONSTRAINT v_pos CHECK (v > 0) NOT VALID",
	"ALTER TABLE t ALTER COLUMN v SET DEFAULT 0",
	"ALTER TABLE t RENAME COLUMN v TO w",
	"ALTER TABLE u ADD CONSTRAINT u_t FOREIGN KEY (t_id) REFERENCES t (id) NOT VALID",
	"DROP INDEX IF EXISTS nothing_here",
}

// appStatement returns a random app statement; n makes inserted keys unique.
func appStatement(r *rand.Rand, n int) string {
	k := 1 + r.IntN(3)
	switch r.IntN(7) {
	case 0:
		return "SELECT count(*) FROM t"
	case 1:
		return fmt.Sprintf("SELECT * FROM t WHERE id = %d FOR UPDATE", k)
	case 2:
		return fmt.Sprintf("SELECT * FROM t WHERE id = %d FOR SHARE", k)
	case 3:
		return fmt.Sprintf("UPDATE t SET id = id WHERE id = %d", k)
	case 4:
		return fmt.Sprintf("INSERT INTO t (id) VALUES (%d)", 1000+n)
	case 5:
		return fmt.Sprintf("INSERT INTO u (id, t_id) VALUES (%d, %d)", 1000+n, k)
	}
	return "SELECT count(*) FROM u"
}

type workload struct {
	migration string
	timeout   bool
	sessions  [][]string
}

func generate(r *rand.Rand) workload {
	w := workload{migration: migrations[r.IntN(len(migrations))], timeout: r.IntN(4) == 0}
	n := 0
	for range 1 + r.IntN(2) {
		var s []string
		tx := r.IntN(3) > 0
		if tx {
			s = append(s, "BEGIN")
		}
		for range 1 + r.IntN(2) {
			s = append(s, appStatement(r, n))
			n++
		}
		if tx {
			s = append(s, "COMMIT")
		}
		w.sessions = append(w.sessions, s)
	}
	return w
}

func (w workload) yaml(name string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "version: 1\nname: %s\nsetup: |\n", name)
	for _, l := range strings.Split(setup, "\n") {
		fmt.Fprintf(&b, "  %s\n", l)
	}
	b.WriteString("migration:\n")
	if w.timeout {
		b.WriteString("  settings: {lock_timeout: 2s}\n  retry: 1\n")
	}
	fmt.Fprintf(&b, "  statements:\n    - sql: %s\n      hold: brief\nsessions:\n", w.migration)
	for i, s := range w.sessions {
		fmt.Fprintf(&b, "  app%d:\n    statements:\n", i+1)
		for _, st := range s {
			fmt.Fprintf(&b, "      - %s\n", st)
		}
	}
	return b.String()
}

// session runs one connection's statements, one at a time, in order.
type session struct {
	name string
	conn *pgx.Conn
	todo []string
	busy chan error // the running statement's result, or nil when idle
}

func (s *session) send(ctx context.Context) {
	sql := s.todo[0]
	s.todo = s.todo[1:]
	done := make(chan error, 1)
	go func() { _, err := s.conn.Exec(ctx, sql); done <- err }()
	s.busy = done
}

// settle waits up to d for the running statement; it reports whether it
// returned, and its error.
func (s *session) settle(d time.Duration) (bool, error) {
	if s.busy == nil {
		return true, nil
	}
	select {
	case err := <-s.busy:
		s.busy = nil
		return true, err
	case <-time.After(d):
		return false, nil
	}
}

type outcome struct {
	blocked  map[string]bool // "app1.2": the step had not returned within wait
	deadlock bool
	// broken is an error from the migration other than a deadlock or a
	// lock timeout: the workload itself is wrong, and is not judged.
	broken error
}

// run plays one schedule (session indexes, -1 for the migration) on a fresh
// copy of the template. withMigration false leaves the migration's step out.
func run(ctx context.Context, srv *pg.Server, tpl *pg.Template, w workload, schedule []int, withMigration bool) (outcome, error) {
	out := outcome{blocked: map[string]bool{}}
	db, err := tpl.NewRun(ctx, pg.FileCopy)
	if err != nil {
		return out, err
	}
	defer func() { _ = tpl.DropRun(context.WithoutCancel(ctx), db) }()
	var all []*session
	open := func(name string, stmts []string) (*session, error) {
		c, err := srv.Connect(ctx, db, "difftest:"+name)
		if err != nil {
			return nil, err
		}
		if _, err := c.Exec(ctx, "SET deadlock_timeout = '100ms'"); err != nil {
			return nil, err
		}
		s := &session{name: name, conn: c, todo: slices.Clone(stmts)}
		all = append(all, s)
		return s, nil
	}
	defer func() {
		for _, s := range all {
			_ = s.conn.Close(context.WithoutCancel(ctx))
		}
	}()
	mig, err := open("migration", []string{w.migration})
	if err != nil {
		return out, err
	}
	if w.timeout {
		if _, err := mig.conn.Exec(ctx, "SET lock_timeout = '2s'"); err != nil {
			return out, err
		}
	}
	apps := make([]*session, len(w.sessions))
	for i, st := range w.sessions {
		if apps[i], err = open(fmt.Sprintf("app%d", i+1), st); err != nil {
			return out, err
		}
	}
	steps := map[*session]int{}
	note := func(err error) {
		var pe *pgconn.PgError
		if errors.As(err, &pe) && pe.Code == "40P01" {
			out.deadlock = true
		}
	}
	noteMig := func(err error) {
		note(err)
		var pe *pgconn.PgError
		if err != nil && (!errors.As(err, &pe) || pe.Code != "40P01" && pe.Code != "55P03") {
			out.broken = err
		}
	}
	for _, i := range schedule {
		s := mig
		if i >= 0 {
			s = apps[i]
		}
		if s == mig && !withMigration {
			continue
		}
		// A session whose last statement is still blocked cannot be sent
		// its next one; that step is left out of this schedule.
		if s.busy != nil {
			done, err := s.settle(wait)
			note(err)
			if !done {
				continue
			}
		}
		steps[s]++
		id := fmt.Sprintf("%s.%d", s.name, steps[s])
		s.send(ctx)
		done, err := s.settle(wait)
		if s == mig {
			noteMig(err)
		} else {
			note(err)
		}
		if !done && s != mig {
			out.blocked[id] = true
		}
		// Others may have been released by this step.
		for _, o := range all {
			if o != s {
				_, err := o.settle(10 * time.Millisecond)
				if o == mig {
					noteMig(err)
				} else {
					note(err)
				}
			}
		}
	}
	for _, s := range all {
		_, err := s.settle(5 * time.Second)
		if s == mig {
			noteMig(err)
		} else {
			note(err)
		}
	}
	return out, nil
}

// schedules lists every order of the steps that keeps each session's own
// order: the migration's one step and each app session's steps.
func schedules(w workload) [][]int {
	left := make([]int, len(w.sessions))
	for i, s := range w.sessions {
		left[i] = len(s)
	}
	var out [][]int
	var rec func(cur []int, mig bool)
	rec = func(cur []int, mig bool) {
		done := !mig
		for _, n := range left {
			done = done && n == 0
		}
		if done {
			out = append(out, slices.Clone(cur))
			return
		}
		if mig {
			rec(append(cur, -1), false)
		}
		for i := range left {
			if left[i] > 0 {
				left[i]--
				rec(append(cur, i), mig)
				left[i]++
			}
		}
	}
	rec(nil, true)
	return out
}

// judge is the second judge's answer and the schedule that shows it.
func judge(ctx context.Context, srv *pg.Server, w workload) (stall bool, why string, err error) {
	tpl, err := srv.NewTemplate(ctx, setup)
	if err != nil {
		return false, "", err
	}
	defer func() { _ = tpl.Drop(context.WithoutCancel(ctx)) }()
	for _, sch := range schedules(w) {
		with, err := run(ctx, srv, tpl, w, sch, true)
		if err != nil {
			return false, "", err
		}
		if with.broken != nil {
			return false, "", fmt.Errorf("the migration fails on its own: %w", with.broken)
		}
		without, err := run(ctx, srv, tpl, w, sch, false)
		if err != nil {
			return false, "", err
		}
		if with.deadlock && !without.deadlock {
			return true, fmt.Sprintf("deadlock only with the migration, schedule %v", sch), nil
		}
		if w.timeout {
			continue // every wait for the migration is bounded
		}
		for id := range with.blocked {
			if !without.blocked[id] {
				return true, fmt.Sprintf("%s blocked only with the migration, schedule %v", id, sch), nil
			}
		}
	}
	return false, "", nil
}

func interlock(bin, path string) (string, error) {
	cmd := exec.Command(bin, "explore", "-k", "2", "-budget", "1000", path)
	out, err := cmd.CombinedOutput()
	code := 0
	var ee *exec.ExitError
	switch {
	case errors.As(err, &ee):
		code = ee.ExitCode()
	case err != nil:
		return "", err
	}
	switch code {
	case 0:
		return "safe", nil
	case 1:
		return "stall", nil
	}
	return fmt.Sprintf("exit %d", code), fmt.Errorf("%s", strings.TrimSpace(string(out)))
}

func main() { os.Exit(realMain()) }

// realMain runs the comparison and returns the exit code: 0 when every
// judged workload agrees, 1 on a disagreement, 2 when it cannot start.
func realMain() int {
	n := flag.Int("n", 40, "workloads to generate")
	seed := flag.Uint64("seed", 1, "random seed")
	bin := flag.String("interlock", "bin/interlock", "interlock binary")
	dir := flag.String("o", "", "folder to write each workload to (a temporary one if empty)")
	flag.Parse()
	ctx := context.Background()
	srv, err := pg.Open(ctx, pg.DSN())
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	defer func() { _ = srv.Close(context.WithoutCancel(ctx)) }()
	if *dir == "" {
		if *dir, err = os.MkdirTemp("", "difftest"); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
	}
	r := rand.New(rand.NewPCG(*seed, 0))
	agree, disagree, broken := 0, 0, 0
	for i := range *n {
		w := generate(r)
		name := fmt.Sprintf("diff_%03d", i+1)
		path := filepath.Join(*dir, name+".yaml")
		if err := os.WriteFile(path, []byte(w.yaml(name)), 0o644); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		truth, why, err := judge(ctx, srv, w)
		if err != nil {
			fmt.Printf("%s: judge broke: %v\n", name, err)
			broken++
			continue
		}
		got, ierr := interlock(*bin, path)
		want := "safe"
		if truth {
			want = "stall"
		}
		switch {
		case ierr != nil:
			fmt.Printf("%s: interlock %s: %v\n", name, got, firstLine(ierr.Error()))
			broken++
		case got == want:
			agree++
		default:
			disagree++
			fmt.Printf("DISAGREE %s: timing says %s (%s), Interlock says %s\n  %s\n", name, want, why, got, path)
		}
	}
	fmt.Printf("%d workloads: %d agree, %d disagree, %d could not be judged\n", *n, agree, disagree, broken)
	if disagree > 0 {
		return 1
	}
	return 0
}

func firstLine(s string) string {
	l, _, _ := strings.Cut(s, "\n")
	return l
}
