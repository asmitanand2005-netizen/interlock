package cli

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/asmitanand2005-netizen/interlock/internal/pg"
)

func run(ctx context.Context, args ...string) (int, string, string) {
	var out, errOut bytes.Buffer
	code := Main(ctx, args, &out, &errOut)
	return code, out.String(), errOut.String()
}

func TestExitCodes(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	for _, c := range []struct {
		name string
		args []string
		code int
		want string // in stdout, or stderr for exit 2
	}{
		{"stall found", []string{"explore", "testdata/unsafe.yaml"}, ExitFindings, "FAIL: found at k=1"},
		{"safe form passes", []string{"explore", "-all", "testdata/safe.yaml"}, ExitPass, "PASS: no failure in any schedule with at most 2 preemptions"},
		{"budget too small", []string{"explore", "-budget", "2", "testdata/safe.yaml"}, ExitIncomplete, "INCOMPLETE"},
		{"explore reports the holds", []string{"explore", "testdata/unsafe.yaml"}, ExitFindings, "hold: migration.1 brief (no scan and no rewrite)"},
		{"a lock the engine cannot pause in", []string{"explore", "testdata/vacuum_full.yaml"}, ExitError, "cannot be explored"},
		{"corpus counts controls that could alarm", []string{"corpus", "testdata/corpus_ok"}, ExitPass, "an app statement did wait for the migration: 0 of 1"},
		{"corpus as expected", []string{"corpus", "testdata/corpus_ok"}, ExitPass, "stall/stall            1 of 1 as expected"},
		{"corpus lists a hold that disagrees", []string{"corpus", "testdata/corpus_ok"}, ExitPass, "stall/index.yaml: migration.1 states hold: brief, measured long (scanned orders)"},
		{"corpus false alarm", []string{"corpus", "testdata/corpus_wrong/alarm.yaml"}, ExitFindings, "FALSE ALARM"},
		{"corpus miss", []string{"corpus", "testdata/corpus_wrong/miss.yaml"}, ExitFindings, "MISSED"},
		{"corpus budget too small", []string{"corpus", "-budget", "1", "testdata/corpus_ok"}, ExitIncomplete, "NOT complete"},
		{"corpus broken case", []string{"corpus", "testdata/corpus_broken"}, ExitError, ""},
		{"corpus of nothing", []string{"corpus", "testdata/none"}, ExitError, "none"},
		{"no command", nil, ExitError, "usage"},
		{"unknown command", []string{"replay"}, ExitError, "usage"},
		{"unknown flag", []string{"explore", "-x", "testdata/safe.yaml"}, ExitError, "-x"},
		{"no file", []string{"explore"}, ExitError, "usage"},
		{"missing file", []string{"explore", "testdata/none.yaml"}, ExitError, "none.yaml"},
		{"bad dsn", []string{"explore", "-dsn", "postgres://interlock:interlock@127.0.0.1:1/interlock?sslmode=disable", "testdata/safe.yaml"}, ExitError, "connect"},
	} {
		t.Run(c.name, func(t *testing.T) {
			code, out, errOut := run(ctx, c.args...)
			where := out
			if c.code == ExitError {
				where = errOut
			}
			if code != c.code || !strings.Contains(where, c.want) {
				t.Fatalf("exit %d, want %d with %q\nstdout:\n%s\nstderr:\n%s", code, c.code, c.want, out, errOut)
			}
		})
	}
}

// waitRuns waits until the CLI behind p has opened at least n connections,
// so the exploration is well under way.
func waitRuns(t *testing.T, p *proxy, n int) {
	t.Helper()
	for deadline := time.Now().Add(time.Minute); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		p.mu.Lock()
		got := p.accepted
		p.mu.Unlock()
		if got >= n {
			return
		}
	}
	t.Fatal("the exploration never got going")
}

// existing returns which of dbs still exist.
func existing(t *testing.T, ctx context.Context, dbs []string) []string {
	t.Helper()
	conn, err := pgx.Connect(ctx, pg.DSN())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	rows, err := conn.Query(ctx, "SELECT datname FROM pg_database WHERE datname = ANY($1) ORDER BY length(datname) DESC", dbs)
	if err != nil {
		t.Fatal(err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return names
}

// Ctrl-C mid-run: exit 2, every connection closed, every database the run
// created dropped.
func TestInterruptCleansUp(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	p, dsn := newProxy(t, pg.DSN())
	runCtx, interrupt := context.WithCancel(ctx)
	done := make(chan [3]any, 1)
	go func() {
		code, out, errOut := run(runCtx, "explore", "-all", "-dsn", dsn, "testdata/safe.yaml")
		done <- [3]any{code, out, errOut}
	}()
	waitRuns(t, p, 12)
	interrupt()
	r := <-done
	if r[0] != ExitError || !strings.Contains(r[2].(string), "interrupted") {
		t.Fatalf("exit %v, stderr %q", r[0], r[2])
	}
	for i := 0; p.open() > 0 && i < 200; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if n := p.open(); n > 0 {
		t.Fatalf("%d connections still open after the interrupt", n)
	}
	if dbs := p.databases(); len(dbs) == 0 {
		t.Fatal("the proxy saw no interlock database: the test checks nothing")
	} else if left := existing(t, ctx, dbs); len(left) > 0 {
		t.Fatalf("databases left after the interrupt: %v", left)
	}
}

// The server dies mid-run (the proxy cuts every connection): exit 2, never
// a pass or a finding.
func TestServerDiesMidRun(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	p, dsn := newProxy(t, pg.DSN())
	done := make(chan [3]any, 1)
	go func() {
		code, out, errOut := run(ctx, "explore", "-all", "-dsn", dsn, "testdata/safe.yaml")
		done <- [3]any{code, out, errOut}
	}()
	waitRuns(t, p, 12)
	p.cutAll()
	r := <-done
	// The CLI could not drop what it created; drop it here.
	t.Cleanup(func() {
		conn, err := pgx.Connect(context.Background(), pg.DSN())
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close(context.Background())
		for _, db := range existing(t, context.Background(), p.databases()) {
			if _, err := conn.Exec(context.Background(), "DROP DATABASE IF EXISTS "+pgx.Identifier{db}.Sanitize()+" WITH (FORCE)"); err != nil {
				t.Error(err)
			}
		}
	})
	if r[0] != ExitError {
		t.Fatalf("exit %v, want %d\nstdout:\n%s\nstderr:\n%s", r[0], ExitError, r[1], r[2])
	}
	t.Logf("stderr: %s", r[2])
}

// One broken workload makes the corpus exit 2, but the ones after it still
// run, and their results are printed.
func TestCorpusGoesOnAfterABrokenCase(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	code, out, errOut := run(ctx, "corpus", "testdata/corpus_broken")
	if code != ExitError || !strings.Contains(out, "nosuchtype") || !strings.Contains(out, "passed") {
		t.Fatalf("exit %d\nstdout:\n%s\nstderr:\n%s", code, out, errOut)
	}
}
