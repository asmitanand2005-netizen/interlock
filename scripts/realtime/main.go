// Realtime judges workloads by running them in plain PostgreSQL at full
// speed on big tables, and compares the answer with Interlock's.
//
// Interlock plays a workload one step at a time and decides from lock tables
// and a hold for each migration statement. This judge shares none of that. It
// grows the workload's tables to millions of rows, starts the sessions at
// chosen moments and lets them run: the migration never pauses, and an app
// session pauses only between two statements of one transaction, as an app
// does. It then measures how long each app statement waited for a lock, and
// plays the same timing without the migration to see how much of the wait was
// the migration's doing. So it can see what a step-by-step search cannot: a
// slow app statement, a long migration statement, an instant transaction.
//
// Answers:
//
//	stall     an app statement waited for a table lock because of the
//	          migration, for longer than an instant and than its lock_timeout
//	          allows, or a deadlock came with it
//	row-stall the same for a row lock, which Interlock does not report
//	bounded   it waited behind a migration that was itself waiting, and
//	          lock_timeout ended that. Interlock passes this when the
//	          migration only queues for the app's table, and reports it when
//	          the migration holds that table and waits for another
//	safe      no such wait in the timings played, which is not a proof
//
// It reads the wait a session reports in pg_stat_activity, never pg_locks.
//
//	go run ./scripts/realtime -interlock bin/interlock corpus/stall/catalog
//	go run ./scripts/realtime -interlock bin/interlock -n 40 -seed 1
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"time"

	"github.com/asmitanand2005-netizen/interlock/internal/pg"
	"github.com/asmitanand2005-netizen/interlock/internal/workload"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

// row is one workload's result, a line of the -o file.
type row struct {
	File      string   `json:"file"`
	Judge     string   `json:"judge"`
	Why       string   `json:"why,omitempty"`
	Timing    string   `json:"timing,omitempty"`
	Played    int      `json:"played"`
	Directed  int      `json:"directed"`
	Notes     []string `json:"notes,omitempty"`
	Interlock string   `json:"interlock,omitempty"`
	Compare   string   `json:"compare,omitempty"`
	Seconds   float64  `json:"seconds"`
}

// run returns the exit code: 0 when nothing disagrees, 1 on a disagreement, 2
// when a workload could not be judged or the judge could not start.
func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fl := flag.NewFlagSet("realtime", flag.ContinueOnError)
	fl.SetOutput(stderr)
	n := fl.Int("n", 0, "random workloads to generate and judge, besides any files named")
	seed := fl.Uint64("seed", 1, "random seed, for the workloads and the timings")
	bin := fl.String("interlock", "", "interlock binary to compare with (none if empty)")
	dir := fl.String("dir", "", "folder for the generated workloads (a temporary one if empty)")
	out := fl.String("o", "", "file to append each result to, one JSON object a line")
	var o options
	fl.IntVar(&o.rows, "rows", 5_000_000, "rows to grow each generated table to")
	fl.IntVar(&o.plays, "plays", 40, "most timings to play for a workload")
	fl.IntVar(&o.copies, "copies", 1, "copies of each app session to run at once")
	fl.StringVar(&o.deploy, "deploy", deployStatements, "how the migration is sent: statements (one at a time) or string (all in one query, as many tools send a file)")
	fl.DurationVar(&o.tolerate, "tolerate", 5*time.Second, "longest lock_timeout that counts as a bound on the app's wait")
	if err := fl.Parse(args); err != nil {
		return 2
	}
	fail := func(err error) int { say(stderr, "error: %v\n", err); return 2 }
	if o.rows < 1 || o.plays < 1 || o.copies < 1 || o.deploy != deployStatements && o.deploy != deployString {
		return fail(errors.New("-rows, -plays and -copies must be 1 or more, and -deploy statements or string"))
	}
	files, err := workloads(fl.Args())
	if err != nil {
		return fail(err)
	}
	if *n > 0 {
		if *dir == "" {
			if *dir, err = os.MkdirTemp("", "realtime"); err != nil {
				return fail(err)
			}
		}
		made, err := writeRandom(*dir, *n, *seed)
		if err != nil {
			return fail(err)
		}
		files = append(files, made...)
	}
	if len(files) == 0 {
		return fail(errors.New("name workload files or folders, or generate some with -n"))
	}
	log := io.Discard
	if *out != "" {
		f, err := os.OpenFile(*out, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			return fail(err)
		}
		defer func() { _ = f.Close() }()
		log = f
	}
	srv, err := pg.Open(ctx, pg.DSN())
	if err != nil {
		return fail(err)
	}
	defer func() { _ = srv.Close(context.WithoutCancel(ctx)) }()
	j := &judge{srv: srv, opts: o}
	defer j.close(context.WithoutCancel(ctx))

	count := map[string]int{}
	for i, f := range files {
		if ctx.Err() != nil {
			return fail(ctx.Err())
		}
		start := time.Now()
		r := row{File: f}
		if *bin != "" {
			r.Interlock = interlock(ctx, *bin, f)
		}
		// The timings of a workload do not depend on which others are judged.
		rnd := rand.New(rand.NewPCG(*seed, nameSeed(filepath.Base(f))))
		if w, err := workload.Load(f); err != nil {
			r.Judge, r.Why = unjudged, firstLine(err.Error())
		} else {
			v := j.judge(ctx, w, rnd)
			r.Judge, r.Why, r.Timing, r.Played, r.Directed, r.Notes = v.answer, v.why, v.timing, v.played, v.directed, v.notes
		}
		r.Compare = compare(r.Judge, r.Interlock)
		r.Seconds = time.Since(start).Round(100 * time.Millisecond).Seconds()
		count[r.Compare]++
		show(stdout, i+1, len(files), r)
		b, err := json.Marshal(r)
		if err != nil {
			return fail(err)
		}
		if _, err := fmt.Fprintf(log, "%s\n", b); err != nil {
			return fail(err)
		}
	}
	say(stdout, "\n%d workloads", len(files))
	for _, k := range []string{agree, missed, falseAlarm, rowOnly, policy, judgedOnly, notCompared} {
		if count[k] > 0 {
			say(stdout, ", %d %s", count[k], k)
		}
	}
	say(stdout, "\n")
	switch {
	case count[missed]+count[falseAlarm] > 0:
		return 1
	case count[notCompared] > 0:
		return 2
	}
	return 0
}

// The ways the two answers compare.
const (
	agree       = "agree"
	missed      = "MISSED by Interlock"
	falseAlarm  = "flagged by Interlock but not seen"
	rowOnly     = "row stall, out of Interlock's scope"
	policy      = "bounded wait that Interlock reports"
	judgedOnly  = "judged"
	notCompared = "could not be compared"
)

// compare sets the judge's answer against Interlock's: "" when Interlock did
// not run.
func compare(judged, interlock string) string {
	switch {
	case judged == unjudged:
		return notCompared
	case interlock == "":
		return judgedOnly
	case interlock != "pass" && interlock != "finding":
		return notCompared
	case judged == stall && interlock == "pass":
		return missed
	case judged == rowStall && interlock == "pass":
		return rowOnly
	case judged == bounded && interlock == "finding":
		return policy
	case judged != stall && interlock == "finding":
		return falseAlarm
	}
	return agree
}

// say prints to the terminal, where a failed write has nowhere to be told.
func say(w io.Writer, format string, a ...any) { _, _ = fmt.Fprintf(w, format, a...) }

func show(w io.Writer, i, n int, r row) {
	say(w, "[%d/%d] %s: %s", i, n, r.File, r.Judge)
	if r.Interlock != "" {
		say(w, "; Interlock: %s; %s", r.Interlock, r.Compare)
	}
	say(w, " (%.0f s)\n", r.Seconds)
	if r.Why != "" {
		say(w, "    %s\n", r.Why)
	}
	if r.Timing != "" {
		say(w, "    timing: %s\n", r.Timing)
	}
	if r.Judge == safe {
		say(w, "    %d timings played, %d of them from the %d that cover each order and pause\n", r.Played, min(r.Played, r.Directed), r.Directed)
	}
	for _, s := range r.Notes {
		say(w, "    note: %s\n", s)
	}
}

// interlock is Interlock's answer on a file: pass, finding, or the exit code
// with its first line of error.
func interlock(ctx context.Context, bin, path string) string {
	cmd := exec.CommandContext(ctx, bin, "explore", "-k", "2", "-budget", "3000", path)
	var errb bytes.Buffer
	cmd.Stderr = &errb
	err := cmd.Run()
	var ee *exec.ExitError
	switch {
	case err == nil:
		return "pass"
	case !errors.As(err, &ee):
		return err.Error()
	case ee.ExitCode() == 1:
		return "finding"
	}
	return strings.TrimSpace(fmt.Sprintf("exit %d %s", ee.ExitCode(), firstLine(errb.String())))
}

// workloads lists the files named and the .yaml and .yml files in the folders
// named, subfolders included.
func workloads(args []string) ([]string, error) {
	var out []string
	for _, a := range args {
		st, err := os.Stat(a)
		if err != nil {
			return nil, err
		}
		if !st.IsDir() {
			out = append(out, a)
			continue
		}
		err = filepath.WalkDir(a, func(p string, d fs.DirEntry, err error) error {
			if ext := strings.ToLower(filepath.Ext(p)); err == nil && !d.IsDir() && (ext == ".yaml" || ext == ".yml") {
				out = append(out, p)
			}
			return err
		})
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

func nameSeed(s string) uint64 {
	h := uint64(14695981039346656037) // FNV-1a
	for _, c := range []byte(s) {
		h = (h ^ uint64(c)) * 1099511628211
	}
	return h
}

func firstLine(s string) string {
	l, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return l
}
