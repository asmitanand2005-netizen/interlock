// Command plantbugs checks that the tests catch deliberate bugs. For each
// bug it copies the module to a temporary directory, makes one small edit,
// checks the code still builds, and runs the tests that should notice: they
// must fail. A bug the tests miss, or an edit that no longer applies, makes
// the command exit 1.
//
// Run it from the module root with the database up: go run ./scripts/plantbugs
// With arguments, it plants only the bugs whose name contains one of them.
package main

import (
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// bug is one deliberate breakage: in file, old becomes new, and go test
// -run run in pkg must then fail.
type bug struct {
	name, file, old, new, pkg, run string
}

var bugs = []bug{
	// Oracle.
	{"ACCESS SHARE conflicts with nothing", "internal/oracle/modes.go",
		"AccessShare:          {AccessExclusive},", "AccessShare:          {},", "./internal/oracle", "."},
	{"queued lock checked before a held one", "internal/oracle/oracle.go",
		"case held != nil:", "case held != nil && queued == nil:", "./internal/oracle", "."},
	{"app-held block read as a queue stall", "internal/oracle/oracle.go",
		"stepOf); len(apps) > 0 {", "stepOf); false && len(apps) > 0 {", "./internal/oracle", "."},
	{"bounded and unbounded stalls swapped", "internal/oracle/oracle.go",
		"\t\t\tif bounded {", "\t\t\tif !bounded {", "./internal/oracle", "."},
	{"a migration deadlock labelled app-only", "internal/oracle/oracle.go",
		"\t\t\te.Kind = Deadlock", "\t\t\te.Kind = AppDeadlock", "./internal/oracle", "."},
	// Executor and pg.
	{"CREATE INDEX CONCURRENTLY retried without its cleanup", "internal/exec/executor.go",
		"if c, ok := workload.CleanupStep(u, e.indexSchema[u.Unit]); ok &&", "if c, ok := workload.CleanupStep(u, e.indexSchema[u.Unit]); false && ok &&",
		"./internal/exec", "TestConcurrentIndexRetryDropsInvalidIndex"},
	{"only the first deadlock cycle kept", "internal/exec/cycle.go",
		"\treturn out\n}", "\treturn out[:min(len(out), 1)]\n}", "./internal/exec", "TestFindCycles"},
	{"real timers left on", "internal/pg/server.go",
		`cfg.RuntimeParams[k] = "0"`, `_ = k`, "./internal/exec", "TestTimersAreSwitchedOff"},
	{"locks on uncommitted tables dropped", "internal/pg/locks.go",
		"(n.nspname IS NULL OR n.nspname NOT IN", "(n.nspname NOT IN", "./internal/pg", "TestLocksOnUncommittedTable"},
	{"a run's database not dropped", "internal/exec/executor.go",
		"err := e.tpl.DropRun(ctx, e.db)", "var err error", "./internal/explore", "TestSmallBudgetIsIncomplete"},
	// Loader.
	{"VACUUM allowed in a transaction", "internal/workload/sqltext.go",
		`\bCONCURRENTLY\b|VACUUM\b|CLUSTER`, `\bCONCURRENTLY\b|CLUSTER`, "./internal/workload", "."},
	{"SET of a timer accepted", "internal/workload/sqltext.go",
		"func setsTimer(sql string) (string, bool) {", "func setsTimer(sql string) (string, bool) {\n\tif true {\n\t\treturn \"\", false\n\t}", "./internal/workload", "."},
	{"col$a$ read as a dollar quote", "internal/workload/sqltext.go",
		`tag != "" && (i == 0 || !identByte(sql[i-1]))`, `tag != ""`, "./internal/workload", "."},
	{"workload version not required", "internal/workload/workload.go",
		"\tcase 0:\n\t\treturn fmt.Errorf(\"version is required", "\tcase -1:\n\t\treturn fmt.Errorf(\"version is required", "./internal/workload", "."},
	// Exploration.
	{"preemptions not counted", "internal/explore/dfs.go",
		"\t\t\treturn 1\n", "\t\t\treturn 0\n", "./internal/explore", "TestDFS"},
	{"replayed outcomes not compared", "internal/explore/dfs.go",
		"case c.obs != obs:", "case false && c.obs != obs:", "./internal/explore", "TestDFS"},
	{"replayed enabled sets not compared", "internal/explore/dfs.go",
		"} else if !slices.Equal(n.enabled, enabled) {", "} else if false {", "./internal/explore", "TestDFS"},
	{"budget ignored", "internal/explore/explore.go",
		"\t\tif res.Runs == opts.Budget {", "\t\tif false {", "./internal/explore", "TestSmallBudgetIsIncomplete"},
	{"giving up counted as fair", "internal/explore/explore.go",
		"\t\tif !t.Retry {", "\t\tif false && !t.Retry {", "./internal/explore", "TestClassify"},
	{"a stuck schedule passes", "internal/explore/explore.go",
		"len(rep.Waiting) > 0 || rep.Stuck {", "len(rep.Waiting) > 0 {", "./internal/explore", "TestClassify"},
	{"leaving a waiting migration costs a preemption", "internal/explore/dfs.go",
		"\t\tif e != workload.TimeoutStep && sessionOf(e) == session {", "\t\tif sessionOf(e) == session {", "./internal/explore", "TestTimeoutCost"},
	{"a step after the workload finished accepted", "internal/exec/run.go",
		"if next == len(schedule) || len(enabled) == 0 {", "if next == len(schedule) {", "./internal/exec", "TestTraceWrittenOnError|TestStepAfterTheEnd"},
	{"waiting sessions not a failure", "internal/explore/explore.go",
		"len(rep.Findings()) > 0 || len(rep.Waiting) > 0 || rep.Stuck {", "len(rep.Findings()) > 0 || rep.Stuck {", "./internal/explore", "TestClassify"},
	{"an incomplete search exits 0", "internal/cli/cli.go",
		"\t\treturn ExitIncomplete, nil", "\t\treturn ExitPass, nil", "./internal/cli", "TestExitCodes/budget"},
	// Measured hold.
	{"scans not seen", "internal/probe/probe.go",
		"if a.seqScans > b.seqScans ||", "if false ||", "./internal/probe", "TestMeasure"},
	{"rewrites not seen", "internal/probe/probe.go",
		"if a.filenode != b.filenode {", "if false {", "./internal/probe", "TestMeasure|TestIndexCopy"},
	{"scan counters read before they arrive", "internal/probe/probe.go",
		"SELECT pg_stat_force_next_flush()", "SELECT 1", "./internal/probe", "TestMeasure"},
	{"a foreign key checked through indexes is brief", "internal/probe/probe.go",
		"(!dmlShortcut && a.idxScans > b.idxScans)", "(!dmlShortcut && false)", "./internal/probe", "TestForeignKey"},
	{"TRUNCATE measured as a rewrite", "internal/probe/probe.go",
		"			if truncate {", "			if false && truncate {", "./internal/probe", "TestMeasure"},
	{"a batch judged by the plan of a tiny table", "internal/probe/probe.go",
		"SET LOCAL enable_seqscan = off", "SET LOCAL enable_seqscan = on", "./internal/probe", "TestMeasure"},
	{"earlier statements not applied", "internal/probe/probe.go",
		"return strong, tx.Commit(ctx)", "return strong, tx.Rollback(ctx)", "./internal/probe", "TestMeasureInOrder"},
	{"the stated hold wins over the measured one", "internal/probe/probe.go",
		"\tif h.Measured != \"\" {\n\t\treturn h.Measured\n\t}\n\treturn h.Stated\n", "\tif h.Stated != \"\" {\n\t\treturn h.Stated\n\t}\n\treturn h.Measured\n", "./internal/corpus", "TestEvaluateMeasuresTheHold"},
	// Corpus and mechanisms.
	{"a lock held throughout VACUUM FULL passes", "internal/probe/probe.go",
		"if workload.LocksThroughout(s.SQL) {", "if false {", "./internal/cli", "TestExitCodes/a_lock"},
	{"pattern 9 found by pattern 10's bug", "internal/oracle/oracle.go",
		"return h.Relation != e.Blocker.Relation", "return true", "./internal/oracle", "TestMechanism"},
	{"cycle locks read too late are trusted", "internal/oracle/oracle.go",
		"!allWait(d.cycle, d.waits)", "len(d.waits) == 0", "./internal/oracle", "TestDeadlockFromErrorDetail"},
	{"a group's held lock named a plain one", "internal/oracle/oracle.go",
		"if e.Hold == workload.HoldGroup {", "if false {", "./internal/oracle", "TestMechanism"},
	{"any finding of the right kind counts as found", "internal/corpus/corpus.go",
		" && e.Mechanism() == w.Mechanism", "", "./internal/corpus", "TestExpectedNeedsTheMechanism"},
	{"a false alarm scored as passed", "internal/corpus/corpus.go",
		`r.Case.Workload.Expect == "safe" && r.Failing != nil`, "false", "./internal/corpus", "TestJudge"},
	{"an unfinished search scored as passed", "internal/corpus/corpus.go",
		"\tcase !r.Search.Complete:", "\tcase false:", "./internal/corpus", "TestJudge"},
	{"a broken workload does not exit 2", "internal/cli/corpus.go",
		"case r.Verdict == corpus.Error:", "case false:", "./internal/cli", "TestCorpusGoesOn"},
	{"a miss does not exit 1", "internal/cli/corpus.go",
		"case !r.Verdict.OK() ||", "case", "./internal/cli", "TestExitCodes/corpus_miss"},
	{"noise keeps a transaction open on the migrated table", "internal/corpus/noise.go",
		"inBase && !inTransaction(stmts[:at])", "inBase", "./internal/corpus", "TestNoisyKeeps"},
	{"the noise session uses the migrated table", "internal/corpus/noise.go",
		"_, inBase := base.Sessions[name]; inBase &&", "_ = base;", "./internal/corpus", "TestNoisyKeeps"},
	{"the evaluation stops at any failure", "internal/explore/explore.go",
		"if stop, err = opts.StopWhen(run); err != nil {", "if _, err = opts.StopWhen(run); err != nil {", "./internal/explore", "TestStopWhen"},
	// Confirmation, reproduction files and checks.
	{"the migration is never taken out", "internal/exec/executor.go",
		"if e.mig != nil {\n\t\tif e.mig.inflight != nil {\n\t\t\t// Not marked", "if false {\n\t\tif e.mig.inflight != nil {\n\t\t\t// Not marked", "./internal/confirm", "TestFindingsAreConfirmed"},
	{"the migration's transaction is left open", "internal/exec/executor.go",
		`e.syncExec(e.mig, "ROLLBACK")`, `e.syncExec(e.mig, "BEGIN")`, "./internal/confirm", "TestFindingsAreConfirmed"},
	{"a removed migration is retried", "internal/exec/executor.go",
		"// Not marked as a lock_timeout, so it is never retried.", "e.mig.cancelled = true", "./internal/exec", "TestRemoveMigration"},
	{"a removed migration's later steps still run", "internal/exec/executor.go",
		"e.mig.next = len(e.mig.steps)", "_ = e.mig.next", "./internal/exec", "TestRemoveMigration"},
	{"the wrong session is cancelled", "internal/exec/executor.go",
		"pg.CancelBackend(ctx, e.monitor, e.mig.pid)", "pg.CancelBackend(ctx, e.monitor, e.order[len(e.order)-1].pid)", "./internal/confirm", "TestFindingsAreConfirmed"},
	{"taking out the wrong session confirms", "internal/confirm/confirm.go",
		"if !reflect.DeepEqual(s, after.Snapshot.Session(s.Name)) || !reflect", "if false && !reflect", "./internal/confirm", "TestTakingOutTheHolder"},
	{"a victim that still waits counts as released", "internal/confirm/confirm.go",
		"if why != \"\" {\n\t\t\treturn false, why, nil", "if why != \"\" {\n\t\t\treturn true, why, nil", "./internal/confirm", "TestAppsOwnWaits"},
	{"a cancelled victim counts as released", "internal/confirm/confirm.go",
		`if f.Code == "57014" || f.Code == "40P01" {`, `if false {`, "./internal/confirm", "TestWentThrough"},
	{"a deadlock without the migration is ignored", "internal/confirm/confirm.go",
		"if f.Deadlock && inCycle(f.Step) {", "if false {", "./internal/confirm", "TestFinishCycle"},
	{"a deadlock is confirmed without being shown again", "internal/confirm/confirm.go",
		"tr.Steps = append(tr.Steps, closing)\n\t\tif !x.shownAgain(tr) {", "tr.Steps = append(tr.Steps, closing)\n\t\tif false {", "./internal/confirm", "TestForgedDeadlock"},
	{"a reproduction file keeps the steps after the finding", "internal/repro/repro.go",
		"schedule[:ev.Step+1]", "schedule", "./internal/repro", "TestRoundTrip"},
	{"a reproduction file overwrites", "internal/repro/repro.go",
		"os.O_EXCL", "os.O_TRUNC", "./internal/repro", "TestWriteKeeps"},
	{"a replay that differs is accepted", "internal/confirm/confirm.go",
		"; o != w {", "; false {", "./internal/confirm", "TestReplayMustMatch"},
	{"an unconfirmed finding exits 0", "internal/cli/corpus.go",
		" || !r.Refuted()", "", "./internal/cli", "TestCorpusUnconfirmed"},
	{"a check ignores its own budget", "internal/cli/cli.go",
		"explore.Options{Budget: w.Check.Budget}", "explore.Options{}", "./internal/cli", "TestExitCodes/check_with"},
	{"an unconfirmed finding ends the search", "internal/cli/cli.go",
		"return real, err", "return true, err", "./internal/cli", "TestExploreGoesOn"},
	{"an unconfirmed finding is never tested again", "internal/confirm/confirm.go",
		"if !f.Result.Confirmed {", "if f.Run == run {", "./internal/confirm", "TestCollectorTests"},
	{"an unconfirmed finding is not shown", "internal/cli/cli.go",
		"for _, f := range found {", "for _, f := range found {\n\t\tif !f.Result.Confirmed {\n\t\t\tcontinue\n\t\t}", "./internal/cli", "TestExploreGoesOn"},
	{"the evaluation stops at an unconfirmed finding", "internal/corpus/corpus.go",
		"(f.Result.Confirmed || !confirmed) && ", "", "./internal/corpus", "TestExpectedNeeds"},
	{"an unconfirmed finding counts as the expected one", "internal/corpus/corpus.go",
		"if (f.Result.Confirmed || !confirmed) &&", "if (f.Result.Confirmed || true) &&", "./internal/corpus", "TestExpectedTakesOnlyConfirmed|TestEvaluateSearchesPast"},
	{"the unconfirmed finding is saved", "internal/cli/cli.go",
		"i := max(0, slices.IndexFunc", "i := 0 * max(0, slices.IndexFunc", "./internal/cli", "TestSavesTheConfirmed"},
	{"another failure does not end the search", "internal/cli/cli.go",
		"confirmed || explore.Classify(plan, rest) == explore.Fail", "confirmed", "./internal/cli", "TestOtherFailureEnds"},
	{"an interrupted test reads as a result", "internal/cli/cli.go",
		"confirmed == 0 && err == nil", "confirmed == 0", "./internal/cli", "TestConcludeAfterAnError"},
	{"an untested finding reads as not confirmed", "internal/confirm/confirm.go",
		"Untested: true, ", "", "./internal/confirm", "TestCollectorKeeps"},
	{"a finding is lost when the search breaks", "internal/cli/cli.go",
		"if err != nil && (res == nil || res.Failed == 0) {", "if err != nil {", "./internal/cli", "TestConcludeAfterAnError"},
	{"replay accepts any finding", "internal/cli/replay.go",
		"e.Key() != f.Finding.Signature || ", "", "./internal/cli", "TestExitCodes/replay_of"},
	// Baselines and the evaluation.
	{"session orders are ignored", "internal/explore/dfs.go",
		"if d.rank != nil {", "if false {", "./internal/explore", "TestDFSOrdered"},
	{"replays are not counted", "internal/explore/dfs.go",
		"d.replaying = true\n\t\t\t\td.Replays++", "d.replaying = true", "./internal/explore", "TestDFSCountsReplays"},
	{"random scheduling counts no preemptions", "internal/explore/random.go",
		"r.pre += preemption(r.session, enabled, id)", "_ = preemption(r.session, enabled, id)", "./internal/explore", "TestRandomSchedulesAre"},
	{"random scheduling ignores its seed", "internal/explore/random.go",
		"rand.NewPCG(seed, 0)", "rand.NewPCG(1, 0)", "./internal/explore", "TestRandomRepeats"},
	{"the Wilson interval drops the variance term", "internal/eval/stats.go",
		"p*(1-p)/nf+z*z/(4*nf*nf)", "z*z/(4*nf*nf)", "./internal/eval", "TestWilson"},
	{"the crude oracle ignores who blocks", "internal/eval/eval.go",
		"if slices.Contains(s.BlockedBy, workload.MigrationSession) {", "if true {", "./internal/eval", "TestCrude"},
	{"crude alarms on stalls count as false alarms", "internal/eval/eval.go",
		"\t\t\tif c.AnyWait {\n\t\t\t\tt.CrudeAnyWaitFound++", "\t\t\tif c.AnyWait {\n\t\t\t\tt.CrudeAnyWaitAlarms++", "./internal/eval", "TestTotal"},
	{"random scheduling stops at a failure", "internal/eval/eval.go",
		"explore.Options{All: true, Budget: cfg.Random.Schedules,", "explore.Options{Budget: cfg.Random.Schedules,", "./internal/eval", "TestRunSmall"},
	{"a random hit is any finding", "internal/eval/eval.go",
		"string(e.Kind) == w.ExpectFinding && e.Mechanism() == w.Mechanism", "true", "./internal/eval", "TestHit"},
	{"a group is not one transaction for squawk", "internal/eval/squawk.go",
		"b.WriteString(\"BEGIN;\\n\")", "b.WriteString(\"\")", "./internal/eval", "TestMigrationSQL"},
	// Reduction.
	{"a BEGIN goes without its COMMIT", "internal/reduce/reduce.go",
		"kept[Unit{name, c + 1}] = true", "_ = c", "./internal/reduce", "TestBuildMovesBoundariesTogether"},
	{"ddmin never tries complements", "internal/reduce/ddmin.go",
		"if !reduced && n > 2 {", "if false {", "./internal/reduce", "TestDDMin"},
	{"ddmin stops before it is 1-minimal", "internal/reduce/ddmin.go",
		"n = min(2*n, len(units))", "break", "./internal/reduce", "TestDDMin"},
	{"a reduced finding needs no holder", "internal/reduce/reduce.go",
		"if len(orig.Holders) == 0 {", "if true {", "./internal/reduce", "TestMatches"},
	{"a deadlock matches any cycle", "internal/reduce/reduce.go",
		"return slices.Equal(orig.Cycle, got.Cycle)", "return true", "./internal/reduce", "TestMatches"},
	{"reduced step names are not mapped back", "internal/reduce/reduce.go",
		"a.Step == toOld[b.Step]", "a.Step == b.Step", "./internal/reduce", "TestMatches"},
	{"an unresolved candidate keeps the finding", "internal/reduce/run.go",
		"case errors.Is(err, exec.ErrNotEnabled):\n\t\treturn Unresolved, nil", "case errors.Is(err, exec.ErrNotEnabled):\n\t\treturn Kept, nil", "./internal/reduce", "TestUnresolvedWhen"},
	{"a retry's cleanup step loses its name", "internal/reduce/reduce.go",
		"link(old+\".cleanup\", new+\".cleanup\")", "_ = new", "./internal/reduce", "TestBuildKeepsCleanup"},
	// Migration files and checks.
	{"a migration file's transaction is not a group", "internal/workload/migrationfile.go",
		"m.Group = append(m.Group, len(m.Statements))", "_ = open", "./internal/workload", "TestMigrationFromSQL"},
	{"a script is never split", "internal/workload/sqltext.go",
		"ends = append(ends, i)", "_ = ends", "./internal/workload", "TestSplitStatements"},
	{"a migration file is read from the current folder", "internal/workload/migrationfile.go",
		"filepath.Join(dir, filepath.FromSlash(m.File))", "filepath.FromSlash(m.File)", "./internal/workload", "TestLoadReadsTheMigrationFile"},
	{"a folder check keeps the first exit code", "internal/cli/cli.go",
		"if rank[code] > rank[worst] {", "if rank[code] > rank[worst] && worst == ExitPass {", "./internal/cli", "TestCheckOfAFolder"},
	{"a loaded migration keeps its file name", "internal/workload/migrationfile.go",
		"m.File = \"\" // read", "_ = m // read", "./internal/workload", "TestLoadReadsTheMigrationFile"},
	{"a bare timeout unit is accepted", "internal/workload/migrationfile.go",
		"var timeoutValueRE = regexp.MustCompile(`^(?:'([^']*)'|([0-9]+))$`)", "var timeoutValueRE = regexp.MustCompile(`^(?:'([^']*)'|([0-9a-z]+))$`)", "./internal/workload", "TestMigrationFromSQL$"},
	{"an escape string is split anyway", "internal/workload/migrationfile.go",
		"escapeStringRE.MatchString(code) {", "false && escapeStringRE.MatchString(code) {", "./internal/workload", "TestMigrationFromSQL$"},
	{"a missed cycle is not taken from the error", "internal/exec/executor.go",
		"if res.Cycles = errorCycles(finished); len(res.Cycles) > 0 {", "if res.Cycles = nil; len(res.Cycles) > 0 {", "./internal/exec", "TestMissedCycleComesFromTheError"},
	{"BEGIN options are dropped", "internal/workload/migrationfile.go",
		"switch strings.Join(words(code), \" \") {", "switch \"BEGIN\" {", "./internal/workload", "TestMigrationFromSQL$"},
	{"upper-case .YAML is skipped", "internal/cli/cli.go",
		"switch strings.ToLower(filepath.Ext(p)) {", "switch filepath.Ext(p) {", "./internal/cli", "TestWorkloadFiles"},
	{"a deadlock candidate gets one try", "internal/reduce/run.go",
		"tries = deadlockTries", "tries = 1", "./internal/reduce", "TestDeadlockCandidatesGetThreeTries"},
	{"vertical tab is whitespace", "internal/workload/sqltext.go",
		"const sqlSpace = \" \\t\\n\\r\\f\"", "const sqlSpace = \" \\t\\n\\r\\f\\v\"", "./internal/workload", "TestPostgresWhitespace"},
	{"words split only on spaces and line ends", "internal/workload/sqltext.go",
		"return strings.ContainsRune(sqlSpace, r) || r == ';' || r == '('", "return r == ' ' || r == '\\t' || r == '\\n' || r == '\\r' || r == ';' || r == '('", "./internal/workload", "TestPostgresWhitespace"},
	{"the poll never records a cycle", "internal/exec/executor.go",
		"\t\t\t\t\tif forgetPolledCycles {\n\t\t\t\t\t\tcontinue\n\t\t\t\t\t}", "\t\t\t\t\tif true {\n\t\t\t\t\t\tcontinue\n\t\t\t\t\t}", "./internal/exec", "TestPollSeesTheCycle"},
	{"a sub-millisecond lock_timeout is accepted", "internal/workload/workload.go",
		"if ms < 1 || ms > math.MaxInt32 {", "if ms < 0 || ms > math.MaxInt32 {", "./internal/workload", "TestLockTimeouts"},
	{"the migration's errors count as app errors", "internal/explore/explore.go",
		"if st.Outcome != exec.Failed || sessionOf(st.Step) == workload.MigrationSession {", "if st.Outcome != exec.Failed {", "./internal/explore", "TestAppFailure"},
	{"an interrupted setup drops on the cancelled context", "internal/pg/server.go",
		"if derr := t.Drop(context.WithoutCancel(ctx)); derr != nil {", "if derr := t.Drop(ctx); derr != nil {", "./internal/pg", "TestInterruptedSetupDropsTheTemplate"},
	{"an escape string in a statement is let through", "internal/workload/sqltext.go",
		"case escapeStringRE.MatchString(code):", "case false && escapeStringRE.MatchString(code):", "./internal/workload", "TestValidateErrors"},
	{"two-phase commit is let through", "internal/workload/sqltext.go",
		"case twoPhase(sql):", "case false && twoPhase(sql):", "./internal/workload", "TestValidateErrors"},
	{"the corpus skips a .yml file", "internal/corpus/corpus.go",
		`return fmt.Errorf("%s: name corpus workloads .yaml", p)`, "return nil", "./internal/corpus", "TestLoadExtensions"},
	{"the corpus matches the extension's case", "internal/corpus/corpus.go",
		"switch strings.ToLower(filepath.Ext(p)) {", "switch filepath.Ext(p) {", "./internal/corpus", "TestLoadExtensions"},
	{"lock_timeout rounds up, not half to even", "internal/workload/workload.go",
		"ms = math.RoundToEven(ms)\n", "ms = math.Ceil(ms)\n", "./internal/workload", "TestLockTimeouts"},
	{"a fraction is not rounded to the next smaller unit first", "internal/workload/workload.go",
		"if u.smaller > 0 {", "if false && u.smaller > 0 {", "./internal/workload", "TestLockTimeouts"},
	{"a leading-zero integer is read as decimal", "internal/workload/workload.go",
		"`^(0|[1-9][0-9]*|[0-9]*", "`^([0-9]+|[0-9]*", "./internal/workload", "TestLockTimeouts"},
	{"a handled app error stops the run", "internal/explore/explore.go",
		"workload.RollsBack(next[st.Step]):", "workload.RollsBack(next[st.Step]) && false:", "./internal/explore", "TestAppFailure"},
	{"a quoted timer name is let through", "internal/workload/sqltext.go",
		`case name == "ALL" && m[2] == "" || strings.HasSuffix(name, "_TIMEOUT"):`, `case name == "ALL" && m[2] == "" || strings.HasSuffix(name, "_TIMEOUT") && m[2] == "":`, "./internal/workload", "TestValidateErrors"},
	{"a dollar-quoted set_config name is not read", "internal/workload/sqltext.go",
		"\t\t\treturn body, true\n", "\t\t\treturn body + \"x\", true\n", "./internal/workload", "TestValidateErrors"},
	{"a computed set_config name is let through", "internal/workload/sqltext.go",
		"\t\tcase !ok:\n", "\t\tcase !ok && false:\n", "./internal/workload", "TestValidateErrors"},
	{"an UPDATE of pg_settings is let through", "internal/workload/sqltext.go",
		"if pgSettingsRE.MatchString(upper) {", "if false {", "./internal/workload", "TestValidateErrors"},
	{"a failed drop is reported as a clean interrupt", "internal/cli/cli.go",
		"&& !errors.Is(err, pg.ErrDropFailed)", "", "./internal/cli", "TestCleanlyInterrupted"},
	{"a migration file's lock_timeout is dropped", "internal/workload/migrationfile.go",
		"m.Settings = map[string]string{\"lock_timeout\": value}", "_ = value", "./internal/workload", "TestMigrationFromSQL|TestLoadReadsTheMigrationFile"},
	{"an unquoted leading zero in a file is kept", "internal/workload/migrationfile.go",
		"value = strings.TrimLeft(val[2], \"0\")", "value = val[2]", "./internal/workload", "TestFileTimeoutLeadingZero"},
	{"an app statement's error is ignored", "internal/explore/explore.go",
		"if err := ScheduleAppError(plan, trace, rep); err != nil {", "if err := ScheduleAppError(plan, trace, rep); false && err != nil {", "./internal/explore", "TestAppStatementErrorStopsTheSearch"},
	{"any app error is taken for a lock outcome", "internal/explore/explore.go",
		`case strings.HasPrefix(st.Code, "40"), st.Code == "55P03", st.Code == "25P02":`, `case st.Code != "":`, "./internal/explore", "TestAppFailure"},
	{"a timer's cancel is taken for a lock outcome", "internal/explore/explore.go",
		"\t\t\tcase cancelled(&st):\n", "\t\t\tcase cancelled(&st):\n\t\t\t\tcontinue\n", "./internal/explore", "TestAppFailure"},
	{"a typo before a rollback is accepted", "internal/explore/explore.go",
		"case dataErr && workload.RollsBack(next[st.Step]):", "case (dataErr || true) && workload.RollsBack(next[st.Step]):", "./internal/explore", "TestAppFailure"},
	{"a finding hides a timer's cancel", "internal/explore/explore.go",
		"\t\tif cancelled(st) {\n\t\t\treturn AppError(st)\n", "\t\tif false && cancelled(st) {\n\t\t\treturn AppError(st)\n", "./internal/explore", "TestScheduleAppError"},
	{"only the first failed app statement is looked at", "internal/explore/explore.go",
		"for _, st := range failed {", "for _, st := range failed[:min(1, len(failed))] {", "./internal/explore", "TestScheduleAppError"},
	{"idle-session timeouts are not timers", "internal/explore/explore.go",
		`case "57014", "57P05", "25P03":`, `case "57014":`, "./internal/explore", "TestAppFailure|TestScheduleAppError"},
	{"a RAISE the app rolls back after is refused", "internal/explore/explore.go",
		`"21", "22", "23", "44", "P0"}`, `"21", "22", "23", "44"}`, "./internal/explore", "TestAppFailure"},
	{"a user mapping is refused as outliving the run", "internal/workload/sqltext.go",
		"return outlivesRunRE.MatchString(s) && !userMappingRE.MatchString(s)", "return outlivesRunRE.MatchString(s) && userMappingRE != nil", "./internal/workload", "TestUserMappingStaysInTheDatabase"},
	{"CREATE ROLE is let through", "internal/workload/sqltext.go",
		`|(?:CREATE|ALTER|DROP)\s+(?:ROLE|USER|GROUP)|`, `|ALTER\s+(?:ROLE|USER|GROUP)|`, "./internal/workload", "TestValidateErrors"},
	{"a reduction keeps a candidate whose app statement fails", "internal/reduce/run.go",
		"if explore.ScheduleAppError(plan, trace, rep) != nil {", "if false {", "./internal/reduce", "TestUnresolvedWhenAnAppStatementFails"},
	{"replay ignores a failed app statement", "internal/cli/replay.go",
		"if err := explore.ScheduleAppError(plan, trace, rep); err != nil {", "if err := explore.ScheduleAppError(plan, trace, rep); false && err != nil {", "./internal/cli", "TestExitCodes"},
	{"SET inside a value is read as a timer", "internal/workload/sqltext.go",
		"quotedSetRE = regexp.MustCompile(`^(?:SET", "quotedSetRE = regexp.MustCompile(`(?:SET", "./internal/workload", "TestNotTimers"},
	{"a U& setting name is let through", "internal/workload/sqltext.go",
		`case strings.Contains(m[1], "U&"):`, "case false:", "./internal/workload", "TestValidateErrors"},
	{"a quoted set_config is let through", "internal/workload/sqltext.go",
		"regexp.MustCompile(`\"?SET_CONFIG\"?", "regexp.MustCompile(`SET_CONFIG", "./internal/workload", "TestValidateErrors"},
	{"ALTER ROLE in a statement is let through", "internal/workload/sqltext.go",
		"case OutlivesRun(sql):", "case false && OutlivesRun(sql):", "./internal/workload", "TestValidateErrors"},
	{"ALTER DATABASE in setup is let through", "internal/workload/workload.go",
		"if OutlivesRun(s) {", "if false && OutlivesRun(s) {", "./internal/workload", "TestValidateErrors"},
	{"a failed drop is not tagged", "internal/pg/server.go",
		`return fmt.Errorf("%w: list run databases: %w", ErrDropFailed, err)`, `return fmt.Errorf("list run databases: %w", err)`, "./internal/pg", "TestFailedDropIsTagged"},
	{"the corpus row keeps an upper-case .YAML", "internal/cli/corpus.go",
		`strings.EqualFold(ext, ".yaml") {`, `ext == ".yaml" {`, "./internal/cli", "TestRowName"},
	{"a quoted CONCURRENTLY 'false' is read as concurrent", "internal/workload/sqltext.go",
		"(?:'(?:FALSE|OFF)'|(?:FALSE|OFF|0)", "(?:(?:FALSE|OFF|0)", "./internal/workload", "TestQuotedConcurrentlyOff|TestNoTransaction"},
	{"a second YAML document is dropped", "internal/workload/workload.go",
		"if err := dec.Decode(&more); !errors.Is(err, io.EOF) {", "if err := dec.Decode(&more); false && !errors.Is(err, io.EOF) {", "./internal/workload", "TestOneDocumentPerFile"},
	{"COMMIT PREPARED in a file reads as COMMIT", "internal/workload/migrationfile.go",
		"if twoPhase(stmt) {", "if false && twoPhase(stmt) {", "./internal/workload", "TestFileCommitPrepared"},
	{"index reads under a function's table lock are ignored", "internal/probe/probe.go",
		"dmlShortcut := isDML(sql) && !strong", "dmlShortcut := isDML(sql) || strong", "./internal/probe", "TestHiddenWork"},
	{"the session's temp tables are left out of the counters", "internal/probe/probe.go",
		" OR n.oid = pg_my_temp_schema()", "", "./internal/probe", "TestHiddenWork"},
	{"TRUNCATE is brief whatever its trigger reads", "internal/probe/probe.go",
		"\tif strings.HasPrefix(norm, \"ANALYZE\") {", "\tif strings.HasPrefix(norm, \"TRUNCATE\") {\n\t\treturn workload.HoldBrief, \"empties the table\", nil\n\t}\n\tif strings.HasPrefix(norm, \"ANALYZE\") {", "./internal/probe", "TestHiddenWork"},
	{"ANALYZE is measured brief", "internal/probe/probe.go",
		"return workload.HoldLong, \"samples the table\"", "return workload.HoldBrief, \"samples the table\"", "./internal/probe", "TestHiddenWork"},
	{"a plain VACUUM is accepted", "internal/workload/sqltext.go",
		"\tcase strings.HasPrefix(s, \"VACUUM\"):\n\t\treturn true\n", "\tcase strings.HasPrefix(s, \"VACUUM\"):\n\t\treturn strings.Contains(s, \"FULL\")\n", "./internal/workload", "TestLocksThroughout"},
	{"any unconfirmed finding is excused", "internal/confirm/confirm.go",
		"return !r.Confirmed && !r.Untested && strings.Contains(r.Why, waitsAnyway)", "return !r.Confirmed", "./internal/confirm", "TestWaitsAnyway"},
	{"an excused schedule still fails explore", "internal/cli/cli.go",
		"if err != nil || real || !findings.Excused(run) {", "if err != nil || real || true {", "./internal/cli", "TestExitCodes"},
	{"corpus counts an excused schedule as failing", "internal/corpus/corpus.go",
		"if findings.Excused(run) {", "if false && findings.Excused(run) {", "./internal/corpus", "TestRefutedFindingIsExcused"},
	{"a refuted finding still fails the corpus", "internal/corpus/corpus.go",
		"return !c.Confirmed && !c.WaitsAnyway() })", "return !c.Confirmed })", "./internal/cli", "TestCorpusUnconfirmedFinding"},
	{"a read before the lock still counts as a long hold", "internal/probe/probe.go",
		"\t\t\tif !held {\n", "\t\t\tif false && !held {\n", "./internal/probe", "TestLockBeforeOrAfterTheRead"},
	{"the gate never finds the lock held", "internal/probe/probe.go",
		"\t\t\theld = overlaps(got, strong)\n", "\t\t\theld = overlaps(got, nil)\n", "./internal/probe", "TestLockBeforeOrAfterTheRead|TestHiddenWork"},
	{"a temp table the gate cannot lock reads as brief", "internal/probe/probe.go",
		"so the hold stays long.\n\t\treturn true, nil", "so the hold stays long.\n\t\treturn false, nil", "./internal/probe", "TestHiddenWork"},
	{"the app's schema change is not measured after", "internal/probe/probe.go",
		"if i < len(again) && again[i].Measured == workload.HoldLong && holds[i].Measured == workload.HoldBrief {", "if false && i < len(again) && again[i].Measured == workload.HoldLong && holds[i].Measured == workload.HoldBrief {", "./internal/probe", "TestHoldAfterAnAppSchemaChange"},
	{"a ROLLBACK block reads as committed", "internal/workload/migrationfile.go",
		"w[0] == \"ROLLBACK\" || w[0] == \"ABORT\"", "false && w[0] == \"\"", "./internal/workload", "TestMigrationFromSQL$"},
	{"a folder check ignores an error", "internal/cli/cli.go",
		"\t\t\tcode = ExitError\n", "", "./internal/cli", "TestCheckOfAFolderCountsALateError"},
	{"check skips subfolders", "internal/cli/cli.go",
		"\t\tif err != nil || d.IsDir() {\n\t\t\treturn err\n\t\t}\n\t\tif d.Type()", "\t\tif err != nil {\n\t\t\treturn err\n\t\t}\n\t\tif d.IsDir() {\n\t\t\tif filepath.Clean(p) != filepath.Clean(dir) {\n\t\t\t\treturn filepath.SkipDir\n\t\t\t}\n\t\t\treturn nil\n\t\t}\n\t\tif d.Type()", "./internal/cli", "TestWorkloadFiles$"},
	{"a linked folder is skipped", "internal/cli/cli.go",
		"err == nil && info.IsDir() {", "false && err == nil && info.IsDir() {", "./internal/cli", "TestWorkloadFilesRefusesALinkedFolder"},
	{"an unmeasured hold is guessed", "internal/probe/probe.go",
		"\treturn h.Stated\n}", "\tif h.Stated == \"\" {\n\t\treturn h.Guess\n\t}\n\treturn h.Stated\n}", "./internal/probe", "TestNotProbed"},
	{"explore runs with an unknown hold", "internal/cli/corpus.go",
		"if err := probe.Unknown(w, holds); err != nil {", "if err := probe.Unknown(w, holds); false && err != nil {", "./internal/cli", "TestExitCodes/a_hold"},
	{"corpus runs with an unknown hold", "internal/corpus/corpus.go",
		"if err := probe.Unknown(w, r.Holds); err != nil {", "if err := probe.Unknown(w, r.Holds); false && err != nil {", "./internal/cli", "TestExitCodes/corpus_does"},
	{"a CALL that commits stops the measuring", "internal/probe/probe.go",
		"case commitsInside(err) && applyAlone", "case false && commitsInside(err) && applyAlone", "./internal/probe", "TestUnprobedStatements"},
	{"a group is replayed statement by statement", "internal/probe/probe.go",
		"m.Group[n-1] <= upto {", "m.Group[n-1] < 0 {", "./internal/probe", "TestUnprobedStatements"},
	{"an earlier lock of the group is taken for the last one's", "internal/oracle/oracle.go",
		"own := held == nil && instant != nil", "own := instant != nil", "./internal/oracle", "TestGroupsInstantLast"},
	{"a group's last statement may wait without a bound", "internal/oracle/oracle.go",
		"mig.Pending == instantLast && bounded)", "mig.Pending == instantLast)", "./internal/oracle", "TestGroupsInstantLast"},
	{"a group's last statement is never instant", "internal/oracle/oracle.go",
		"case own && (", "case false && own && (", "./internal/oracle", "TestGroupsInstantLast"},
	{"work left for COMMIT is overlooked", "internal/workload/plan.go",
		"\t\tdefault:\n\t\t\treturn \"\"\n\t\t}\n\t}\n\treturn fmt.Sprintf(\"%s.%d\", MigrationSession, last)", "\t\tdefault:\n\t\t}\n\t}\n\treturn fmt.Sprintf(\"%s.%d\", MigrationSession, last)", "./internal/workload", "TestInstantLast"},
	{"a file name beside statements is accepted", "internal/workload/workload.go",
		"if m.File != \"\" {\n\t\treturn fmt.Errorf(\"migration.file %s: give", "if false {\n\t\treturn fmt.Errorf(\"migration.file %s: give", "./internal/workload", "TestValidateRefusesFileAndStatements"},
}

func main() {
	root, err := os.Getwd()
	if err != nil {
		fail(err)
	}
	missed, ran := 0, 0
	for i, b := range bugs {
		if !selected(b.name, os.Args[1:]) {
			continue
		}
		ran++
		start := time.Now()
		verdict, detail := plant(root, b)
		if verdict != "caught" {
			missed++
		}
		fmt.Printf("%2d %-8s %-55s %5.1fs %s\n", i+1, verdict, b.name, time.Since(start).Seconds(), detail)
	}
	fmt.Printf("%d of %d planted bugs caught\n", ran-missed, ran)
	if missed > 0 || ran == 0 {
		os.Exit(1)
	}
}

// selected reports whether name is among the bugs asked for: all of them
// when nothing is asked.
func selected(name string, want []string) bool {
	if len(want) == 0 {
		return true
	}
	for _, w := range want {
		if strings.Contains(name, w) {
			return true
		}
	}
	return false
}

// plant applies one bug to a copy of the module and runs its tests.
func plant(root string, b bug) (verdict, detail string) {
	dir, err := os.MkdirTemp("", "plantbugs")
	if err != nil {
		fail(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	if err := copyTree(root, dir); err != nil {
		fail(err)
	}
	path := filepath.Join(dir, filepath.FromSlash(b.file))
	src, err := os.ReadFile(path)
	if err != nil {
		return "broken", err.Error()
	}
	if n := strings.Count(string(src), b.old); n != 1 {
		return "broken", fmt.Sprintf("the edit matches %d places in %s", n, b.file)
	}
	if err := os.WriteFile(path, []byte(strings.Replace(string(src), b.old, b.new, 1)), 0o644); err != nil {
		fail(err)
	}
	if out, err := goCmd(dir, "vet", b.pkg); err != nil {
		return "broken", "does not build: " + firstLine(out)
	}
	out, err := goCmd(dir, "test", "-count=1", "-run", b.run, b.pkg)
	if err == nil {
		return "MISSED", "tests passed"
	}
	return "caught", firstFailure(out)
}

func goCmd(dir string, args ...string) (string, error) {
	cmd := exec.Command("go", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// copyTree copies the module, without .git.
func copyTree(from, to string) error {
	return filepath.WalkDir(from, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(from, path)
		if d.IsDir() && d.Name() == ".git" {
			return filepath.SkipDir
		}
		dst := filepath.Join(to, rel)
		if d.IsDir() {
			return os.MkdirAll(dst, 0o755)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(dst, data, 0o644)
	})
}

func firstFailure(out string) string {
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), "--- FAIL") {
			return strings.TrimSpace(l)
		}
	}
	return firstLine(out)
}

func firstLine(s string) string {
	l, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return l
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "plantbugs:", err)
	os.Exit(2)
}
