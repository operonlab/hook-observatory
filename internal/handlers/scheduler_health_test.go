package handlers

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const gateTraceback = `Traceback (most recent call last):
  File "/Users/joneshong/workshop/schedules/bin/ws_gate.py", line 56, in <module>
    from uuid_utils import uuid7
ModuleNotFoundError: No module named 'uuid_utils'
`

// Shape of real `launchctl list` output: PID (or "-"), last exit status, label.
const launchctlSample = `-	1	com.joneshong.scheduler.ws-alpha
-	0	com.joneshong.scheduler.ws-healthy
-	1	com.joneshong.scheduler.ws-beta
1725	0	com.joneshong.scheduler.auth-service
-	1	com.joneshong.scheduler.ws-solo
-	1	com.apple.something.else
502	0	com.example.unrelated
`

func writeErr(t *testing.T, dir, job, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, job+".err"), []byte(body), 0o644); err != nil {
		t.Fatalf("write %s: %v", job, err)
	}
}

func TestSchedulerFailedJobsReadsExitStatus(t *testing.T) {
	got := schedulerFailedJobs(launchctlSample)
	want := []string{"ws-alpha", "ws-beta", "ws-solo"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("got %v, want %v", got, want)
			break
		}
	}
}

// The status column is the whole point: a job that writes to stderr on every
// successful run must not be reported. ws-litellm-history-sync does exactly
// that (an INFO line), and an earlier draft keyed on the .err file reported it
// as failing.
func TestSchedulerFailedJobsIgnoresHealthyJobsWithStderr(t *testing.T) {
	for _, job := range schedulerFailedJobs(launchctlSample) {
		if job == "ws-healthy" || job == "auth-service" {
			t.Errorf("exit status 0 must never be reported as failing: %s", job)
		}
	}
}

// A KeepAlive daemon that is running now reports the exit status of the
// instance before it. Measured 2026-09-29: workshop-launcher ran healthy for
// three days as PID 49818 while its "-9" (the previous instance, SIGKILLed on
// restart) was reported as a failed job every session.
func TestSchedulerFailedJobsIgnoresRunningJobs(t *testing.T) {
	out := "49818\t-9\tcom.joneshong.scheduler.workshop-launcher\n" +
		"311\t1\tcom.joneshong.scheduler.ws-daemon\n" +
		"-\t1\tcom.joneshong.scheduler.ws-dead\n"
	got := schedulerFailedJobs(out)
	if len(got) != 1 || got[0] != "ws-dead" {
		t.Fatalf("only the job that is not running may be reported, got %v", got)
	}
}

func TestSchedulerFailedJobsIgnoresNonSchedulerLabels(t *testing.T) {
	for _, job := range schedulerFailedJobs(launchctlSample) {
		if strings.Contains(job, "apple") || strings.Contains(job, "example") {
			t.Errorf("only scheduler labels belong here, got %s", job)
		}
	}
}

func TestSchedulerHealthHealthyFleetSaysNothing(t *testing.T) {
	clean := "-\t0\tcom.joneshong.scheduler.ws-alpha\n-\t0\tcom.joneshong.scheduler.ws-beta\n"
	res := schedulerHealthReport(clean, t.TempDir(), false)
	if res.Message != "" || res.IsBlock() {
		t.Errorf("healthy fleet should be silent, got %+v", res)
	}
}

func TestSchedulerHealthEmptyLaunchctlSaysNothing(t *testing.T) {
	res := schedulerHealthReport("", t.TempDir(), false)
	if res.Message != "" {
		t.Errorf("no jobs should be silent, got %q", res.Message)
	}
}

func TestSchedulerHealthGroupsBySharedCause(t *testing.T) {
	dir := t.TempDir()
	writeErr(t, dir, "ws-alpha", gateTraceback)
	writeErr(t, dir, "ws-beta", gateTraceback)
	writeErr(t, dir, "ws-solo", "Traceback (most recent call last):\n  File \"x.py\", line 1\nValueError: bad config\n")

	res := schedulerHealthReport(launchctlSample, dir, false)
	if res.Message == "" {
		t.Fatal("failing jobs must produce a notice")
	}
	if !strings.Contains(res.Message, "3") {
		t.Errorf("notice should carry the total, got %q", res.Message)
	}
	// The shared cause (2 jobs) must lead the lone one.
	iShared := strings.Index(res.Message, "uuid_utils")
	iSolo := strings.Index(res.Message, "bad config")
	if iShared < 0 || iSolo < 0 || iShared > iSolo {
		t.Errorf("widest blast radius should lead, got %q", res.Message)
	}
	// Two jobs sharing a cause collapse into one line, not two.
	if strings.Count(res.Message, "uuid_utils") != 1 {
		t.Errorf("shared cause should appear once, got %q", res.Message)
	}
}

// A non-zero exit with no stderr is still a failure and must be visible; going
// quiet there would hide exactly the jobs that die without saying why.
func TestSchedulerHealthReportsFailureWithNoErrFile(t *testing.T) {
	res := schedulerHealthReport("-\t1\tcom.joneshong.scheduler.ws-silent\n", t.TempDir(), false)
	if res.Message == "" {
		t.Fatal("a non-zero exit with no .err must still be reported")
	}
	if !strings.Contains(res.Message, "ws-silent") {
		t.Errorf("should name the job, got %q", res.Message)
	}
}

func TestSchedulerErrReasonPicksExceptionNotFrame(t *testing.T) {
	dir := t.TempDir()
	writeErr(t, dir, "x", gateTraceback)
	got := schedulerErrReason(filepath.Join(dir, "x.err"))
	want := "ModuleNotFoundError: No module named 'uuid_utils'"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestSchedulerErrReasonReadsTailOfHugeFile(t *testing.T) {
	dir := t.TempDir()
	// 300 KB of an older, resolved failure then the current one — the real
	// files look like this, appended to across days and never truncated.
	writeErr(t, dir, "big", strings.Repeat("OSError: an old resolved failure\n", 10000)+gateTraceback)
	got := schedulerErrReason(filepath.Join(dir, "big.err"))
	if got != "ModuleNotFoundError: No module named 'uuid_utils'" {
		t.Errorf("must report the newest failure, got %q", got)
	}
}

func TestSchedulerErrReasonStripsANSI(t *testing.T) {
	dir := t.TempDir()
	writeErr(t, dir, "coloured", "\x1b[2m2026-08-31T14:10:17Z\x1b[0m \x1b[31mRuntimeError: pool exhausted\x1b[0m\n")
	got := schedulerErrReason(filepath.Join(dir, "coloured.err"))
	if strings.Contains(got, "\x1b") {
		t.Errorf("escape sequences must not reach the banner: %q", got)
	}
	if !strings.Contains(got, "RuntimeError: pool exhausted") {
		t.Errorf("stripping must keep the message, got %q", got)
	}
}

// StandardErrorPath is append-only and never truncated, so a job that failed
// noisily last week and quietly today still ends its .err with last week's
// traceback. Attributing that to today's failure points at the wrong bug.
// Real case: ws-config-health exited 1 over a check reported on stdout while
// its .err still ended with a fifteen-hour-old ModuleNotFoundError.
func TestSchedulerJobReasonRejectsStaleStderr(t *testing.T) {
	dir := t.TempDir()
	writeErr(t, dir, "ws-stale", gateTraceback)
	logPath := filepath.Join(dir, "ws-stale.log")
	if err := os.WriteFile(logPath, []byte("FAIL something else entirely\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// The .err belongs to an earlier run; the .log is from this one.
	old := time.Now().Add(-15 * time.Hour)
	if err := os.Chtimes(filepath.Join(dir, "ws-stale.err"), old, old); err != nil {
		t.Fatal(err)
	}

	got := schedulerJobReason(dir, "ws-stale")
	if strings.Contains(got, "uuid_utils") {
		t.Errorf("stale stderr must not be attributed to this run, got %q", got)
	}
	if !strings.Contains(got, "stdout") {
		t.Errorf("should point the reader at stdout, got %q", got)
	}
}

// The complement: when both streams are from the same run, the stderr is the
// answer. Over-rejecting would make every reason "look at stdout" and strip the
// handler of the grouping that makes 56 failures read as one line.
func TestSchedulerJobReasonKeepsFreshStderr(t *testing.T) {
	dir := t.TempDir()
	writeErr(t, dir, "ws-fresh", gateTraceback)
	if err := os.WriteFile(filepath.Join(dir, "ws-fresh.log"), []byte("starting\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	got := schedulerJobReason(dir, "ws-fresh")
	if got != "ModuleNotFoundError: No module named 'uuid_utils'" {
		t.Errorf("same-run stderr is the reason, got %q", got)
	}
}

func TestSchedulerJobReasonNoStderrAtAll(t *testing.T) {
	got := schedulerJobReason(t.TempDir(), "ws-silent")
	if !strings.Contains(got, "exit code") {
		t.Errorf("a bare non-zero exit should say so, got %q", got)
	}
}

// No .log to compare against (a job that has never produced stdout) must not
// make the stderr unusable — there is nothing suggesting it is stale.
func TestSchedulerJobReasonNoLogFileKeepsStderr(t *testing.T) {
	dir := t.TempDir()
	writeErr(t, dir, "ws-nolog", gateTraceback)
	got := schedulerJobReason(dir, "ws-nolog")
	if got != "ModuleNotFoundError: No module named 'uuid_utils'" {
		t.Errorf("missing .log is not evidence of staleness, got %q", got)
	}
}

// ws-ran-before is the corroborating job: status 0 with output on disk, which
// is what proves the log directory is the right one. ws-drill is the quarterly
// job that has never fired. ws-broken belongs to the other half of the handler.
const launchctlNeverRanSample = `-	0	com.joneshong.scheduler.ws-ran-before
-	0	com.joneshong.scheduler.ws-drill
-	1	com.joneshong.scheduler.ws-broken
`

func touchLog(t *testing.T, dir, name string, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
}

// launchctl reports 0 both for "the last run succeeded" and for "there has
// never been a run". ws-db-restore-drill — the proof that database backups can
// be restored — sat in the second state reading as the first.
func TestSchedulerNeverRanJobsFindsStatusZeroWithNoOutputAtAll(t *testing.T) {
	dir := t.TempDir()
	touchLog(t, dir, "ws-ran-before.log", "ok\n")

	got := schedulerNeverRanJobs(launchctlNeverRanSample, dir)
	if len(got) != 1 || got[0] != "ws-drill" {
		t.Fatalf("only the job with neither stream should be reported, got %v", got)
	}
}

// The distinction the whole check rests on: launchd creates the file named by
// StandardOutPath when it launches the job, even if the job writes nothing. So
// an empty .log is evidence of a run, and treating it as absence would report
// every quiet-but-working job as never executed — 9 of them on this fleet.
func TestSchedulerNeverRanJobsTreatsAnEmptyLogAsHavingRun(t *testing.T) {
	dir := t.TempDir()
	touchLog(t, dir, "ws-ran-before.log", "ok\n")
	touchLog(t, dir, "ws-drill.log", "") // zero bytes: launched, said nothing

	if got := schedulerNeverRanJobs(launchctlNeverRanSample, dir); len(got) != 0 {
		t.Errorf("a zero-byte log means the job launched and stayed quiet, got %v", got)
	}
}

// Only .err present is the same evidence: launchd opened it, so the job ran.
func TestSchedulerNeverRanJobsAcceptsErrAloneAsEvidenceOfARun(t *testing.T) {
	dir := t.TempDir()
	touchLog(t, dir, "ws-ran-before.log", "ok\n")
	touchLog(t, dir, "ws-drill.err", "")

	if got := schedulerNeverRanJobs(launchctlNeverRanSample, dir); len(got) != 0 {
		t.Errorf("an .err alone still proves a launch, got %v", got)
	}
}

// If the log directory is wrong or unreadable, every status-0 job looks like it
// never ran and the handler would indict the whole fleet at once. Absence is
// only a finding once something present shows the convention holds here; short
// of that this is "cannot tell", which belongs in neither bucket.
func TestSchedulerNeverRanJobsStaysQuietWhenNothingCorroboratesTheLogDir(t *testing.T) {
	if got := schedulerNeverRanJobs(launchctlNeverRanSample, t.TempDir()); got != nil {
		t.Errorf("an empty log dir is 'cannot tell', not 'the fleet never started', got %v", got)
	}
	if got := schedulerNeverRanJobs(launchctlNeverRanSample, "/nonexistent/scheduler/logs"); got != nil {
		t.Errorf("an unreadable log dir is 'cannot tell', got %v", got)
	}
}

// A failing job is the other half of the handler and must not be double-counted
// here; its .err absence is already reported as a bare non-zero exit.
func TestSchedulerNeverRanJobsIgnoresFailingJobs(t *testing.T) {
	dir := t.TempDir()
	touchLog(t, dir, "ws-ran-before.log", "ok\n")
	for _, job := range schedulerNeverRanJobs(launchctlNeverRanSample, dir) {
		if job == "ws-broken" {
			t.Error("a non-zero exit is a failure, not a job that never ran")
		}
	}
}

// With no failures at all the handler used to go silent, which is how the never-
// run job stayed invisible. The notice must now fire, and must not claim the job
// failed — it did not fail, it never started.
func TestSchedulerHealthReportsNeverRanWhenNothingFailed(t *testing.T) {
	dir := t.TempDir()
	touchLog(t, dir, "ws-ran-before.log", "ok\n")
	clean := "-\t0\tcom.joneshong.scheduler.ws-ran-before\n-\t0\tcom.joneshong.scheduler.ws-drill\n"

	res := schedulerHealthReport(clean, dir, false)
	if res.Message == "" {
		t.Fatal("a job that has never executed must be visible even when nothing failed")
	}
	if !strings.Contains(res.Message, "ws-drill") {
		t.Errorf("should name the job, got %q", res.Message)
	}
	if strings.Contains(res.Message, "上次執行失敗") {
		t.Errorf("never-started is not a failure and must not be reported as one, got %q", res.Message)
	}
	// The evidence rides with the finding so the reader can check it.
	if !strings.Contains(res.Message, ".log") || !strings.Contains(res.Message, ".err") {
		t.Errorf("should say what the finding rests on, got %q", res.Message)
	}
	if strings.Contains(res.Message, "cat ~/workshop/outputs/scheduler/logs") {
		t.Errorf("there is no .err to cat for a job that never started, got %q", res.Message)
	}
}

// Both kinds at once: the counts must stay separate, because folding a never-
// started job into the failure total sends the reader to a .err that is not there.
func TestSchedulerHealthKeepsFailuresAndNeverRanApart(t *testing.T) {
	dir := t.TempDir()
	writeErr(t, dir, "ws-broken", gateTraceback)
	touchLog(t, dir, "ws-ran-before.log", "ok\n")

	res := schedulerHealthReport(launchctlNeverRanSample, dir, false)
	if !strings.Contains(res.Message, "1 個 job 上次執行失敗") {
		t.Errorf("should carry the failure count, got %q", res.Message)
	}
	if !strings.Contains(res.Message, "1 個從未執行過") {
		t.Errorf("should carry the never-ran count separately, got %q", res.Message)
	}
	if !strings.Contains(res.Message, "uuid_utils") {
		t.Errorf("the real failure's cause must survive, got %q", res.Message)
	}
}

func TestSchedulerErrReasonMissingAndEmpty(t *testing.T) {
	dir := t.TempDir()
	if got := schedulerErrReason(filepath.Join(dir, "nope.err")); got != "" {
		t.Errorf("missing file has no reason, got %q", got)
	}
	writeErr(t, dir, "empty", "")
	if got := schedulerErrReason(filepath.Join(dir, "empty.err")); got != "" {
		t.Errorf("empty file has no reason, got %q", got)
	}
}
