// Package handlers — scheduler_health.go
// SessionStart handler.
//
// Reports launchd scheduler jobs whose last run failed, grouped by the error
// they failed with, plus jobs that have never run at all — status 0 covers both
// "succeeded" and "never started", and only the log files tell them apart.
//
// Why this is a hook and not a scheduled job: on 2026-08-28 a commit added
// `from uuid_utils import uuid7` to schedules/bin/ws_gate.py, the wrapper every
// gated job runs through. The package was not installed for that interpreter,
// so the gate died at import and took all 56 gated jobs with it — including
// ws-schedule-auditor, the job whose whole purpose is noticing this. Three days
// passed with 185 KB of identical tracebacks accumulating and no signal at all.
// A watchdog that shares a failure mode with what it watches is not a watchdog.
// This runs on Claude Code's hook path, so a dead scheduler cannot silence it.
package handlers

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/joneshong/hook-observatory/internal/core"
	"github.com/joneshong/hook-observatory/internal/textutil"
)

func init() {
	core.Register("SessionStart", core.Entry{
		Matcher:    "",
		Handler:    schedulerHealthHandle,
		Critical:   false,
		ModuleName: "maintenance",
		ClaudeOnly: true,
	})
}

const (
	schedulerLogsRel  = "workshop/outputs/scheduler/logs"
	schedulerPrefix   = "com.joneshong.scheduler."
	schedulerTailSize = 4096 // .err files reach hundreds of KB; only the tail is current
)

func schedulerHealthHandle(_, _ string, _ map[string]any, _ string) core.HookResult {
	home, err := os.UserHomeDir()
	if err != nil {
		return core.Allow()
	}
	res := core.RunCmd([]string{"launchctl", "list"}, "", 3*time.Second, "")
	if res == nil || res.ExitCode != 0 {
		// launchctl unavailable is "cannot tell", not "healthy" — but there is
		// no one to tell at session start, and a hook that shouts about its own
		// broken probe every session is the noise this handler exists to avoid.
		return core.Allow()
	}
	return schedulerHealthReport(res.Stdout, filepath.Join(home, schedulerLogsRel), true)
}

// schedulerHealthReport is the testable half: `launchctl list` output and the
// log directory are passed in, so a test needs neither. withDelta is false in
// tests so they never touch the shared notice ledger.
func schedulerHealthReport(launchctlOut, logsDir string, withDelta bool) core.HookResult {
	failed := schedulerFailedJobs(launchctlOut)
	neverRan := schedulerNeverRanJobs(launchctlOut, logsDir)
	if len(failed) == 0 && len(neverRan) == 0 {
		// A healthy fleet is not news. A handler that reports its own no-ops
		// every session teaches the operator to skim the whole session banner,
		// and the handlers with something real to say share that banner.
		return core.Allow()
	}

	byReason := map[string][]string{}
	for _, job := range failed {
		reason := schedulerJobReason(logsDir, job)
		byReason[reason] = append(byReason[reason], job)
	}

	// Widest blast radius first.
	reasons := make([]string, 0, len(byReason))
	for r := range byReason {
		reasons = append(reasons, r)
	}
	sort.Slice(reasons, func(i, j int) bool {
		if len(byReason[reasons[i]]) != len(byReason[reasons[j]]) {
			return len(byReason[reasons[i]]) > len(byReason[reasons[j]])
		}
		return reasons[i] < reasons[j]
	})

	lines := make([]string, 0, len(reasons))
	for _, r := range reasons {
		jobs := byReason[r]
		sort.Strings(jobs)
		who := jobs[0]
		if len(jobs) > 1 {
			who = fmt.Sprintf("%s 等 %d 個", jobs[0], len(jobs))
		}
		lines = append(lines, fmt.Sprintf("%s — %s", who, r))
	}

	if len(neverRan) > 0 {
		sort.Strings(neverRan)
		who := neverRan[0]
		if len(neverRan) > 1 {
			who = fmt.Sprintf("%s 等 %d 個", neverRan[0], len(neverRan))
		}
		// State the evidence alongside the finding: the reader can check both
		// halves in one command, and does not have to take "never ran" on faith.
		lines = append(lines, fmt.Sprintf("%s — 從未執行過（status 0，但 .log 與 .err 都不存在）", who))
	}

	head := fmt.Sprintf("排程有 %d 個 job 上次執行失敗", len(failed))
	switch {
	case len(failed) == 0:
		head = fmt.Sprintf("排程有 %d 個 job 從未執行過", len(neverRan))
	case len(neverRan) > 0:
		head = fmt.Sprintf("排程有 %d 個 job 上次執行失敗、%d 個從未執行過", len(failed), len(neverRan))
	}

	action := "cat ~/workshop/outputs/scheduler/logs/<job>.err"
	if len(failed) == 0 {
		// There is no .err to read for a job that never started.
		action = "launchctl print gui/$UID/com.joneshong.scheduler.<job>"
	}

	notice := core.Notice{
		Tag:    "scheduler-health",
		Level:  core.LevelAlert,
		Head:   head,
		Detail: strings.Join(lines, "\n"),
		Action: action,
	}
	if withDelta {
		// Without a delta, "68 jobs failing" read three sessions running is
		// wallpaper. With one, a spreading outage reads differently from a known
		// one that is draining. Empty session id means "compare against the last
		// reading", which is exactly the SessionStart semantics.
		notice.Delta = core.NoticeDelta("scheduler-health", "", "", len(failed)+len(neverRan))
	}
	return notice.Result()
}

// schedulerNeverRanJobs returns the scheduler jobs launchd reports at exit
// status 0 which have produced neither a .log nor a .err.
//
// Status 0 does not only mean "the last run succeeded" — it is equally what a
// job that has never run at all reports, and `launchctl list` cannot tell the
// two apart. Measured 2026-09-01: ws-db-restore-drill, the quarterly proof that
// the database backups can actually be restored, sat at status 0 having emitted
// nothing since it was registered. Reading that as health is how a restore
// drill goes years without anyone noticing it never fired.
//
// A run that succeeded silently does not land here. launchd creates the files
// named by StandardOutPath/StandardErrorPath when it launches the job, whether
// or not the job ever writes to them — the 9 zero-byte .log and 13 zero-byte
// .err files on this fleet are that mechanism's fingerprint. So an *empty* file
// means "ran, said nothing" while an *absent* file means "never launched". The
// precondition is that the plist names both paths, which every one of the 91
// scheduler plists does; sync.py generates them from one template.
func schedulerNeverRanJobs(launchctlOut, logsDir string) []string {
	var never []string
	corroborated := false
	for _, line := range strings.Split(launchctlOut, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 || !strings.HasPrefix(fields[2], schedulerPrefix) {
			continue
		}
		if status, err := strconv.Atoi(fields[1]); err != nil || status != 0 {
			continue
		}
		job := strings.TrimPrefix(fields[2], schedulerPrefix)
		_, logErr := os.Stat(filepath.Join(logsDir, job+".log"))
		_, errErr := os.Stat(filepath.Join(logsDir, job+".err"))
		if logErr == nil || errErr == nil {
			corroborated = true
			continue
		}
		never = append(never, job)
	}
	// Every healthy job looking like it never ran means the log directory is
	// wrong or unreadable, not that the fleet never started — and that reading
	// would indict all 53 of them at once. Absence only carries a finding once
	// something present proves the convention holds on this machine. "Cannot
	// tell" belongs in neither the healthy nor the broken bucket.
	if !corroborated {
		return nil
	}
	return never
}

// schedulerFailedJobs returns the scheduler jobs whose last exit status was
// non-zero, per `launchctl list` (columns: PID, status, label).
//
// The exit status is the authority here, not the .err file. StandardErrorPath
// collects anything a job writes to stderr, INFO logging included, and it is
// never truncated — so "the .err file has content" and even "it was written
// today" both report healthy jobs as broken. Measured 2026-08-31:
// ws-litellm-history-sync writes an INFO line to stderr on every successful
// run, and an earlier draft of this handler duly reported it as failing.
//
// A job with a PID is running right now, and its status belongs to the
// instance before it — a KeepAlive daemon restarted with SIGKILL shows -9
// for as long as the healthy replacement lives.
func schedulerFailedJobs(launchctlOut string) []string {
	var failed []string
	for _, line := range strings.Split(launchctlOut, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 || !strings.HasPrefix(fields[2], schedulerPrefix) || fields[0] != "-" {
			continue
		}
		status, err := strconv.Atoi(fields[1])
		if err != nil || status == 0 {
			continue
		}
		failed = append(failed, strings.TrimPrefix(fields[2], schedulerPrefix))
	}
	return failed
}

// schedulerJobReason describes why a job failed, refusing to guess when the
// stderr on disk belongs to an older run.
//
// StandardErrorPath is opened in append mode and never truncated, so a job that
// failed noisily in March and quietly today still has March's traceback sitting
// at the end of its .err. Attributing that to today's failure sends the reader
// to the wrong bug. Measured 2026-08-31: ws-config-health exited 1 over a failed
// hook-integrity check reported on *stdout*, while its .err still ended with a
// fifteen-hour-old ModuleNotFoundError — the first version of this handler
// grouped it under that stale cause.
//
// The .log file is the tiebreaker: both streams come from the same run, so a
// .log clearly newer than the .err means this run wrote no stderr at all.
func schedulerJobReason(logsDir, job string) string {
	errPath := filepath.Join(logsDir, job+".err")
	reason := schedulerErrReason(errPath)
	if reason == "" {
		return "（無 stderr 記錄，只有非零 exit code）"
	}

	errInfo, errStat := os.Stat(errPath)
	logInfo, logStat := os.Stat(filepath.Join(logsDir, job+".log"))
	if errStat == nil && logStat == nil &&
		logInfo.ModTime().Sub(errInfo.ModTime()) > schedulerStreamSkew {
		return "（本次失敗未寫 stderr，原因看 stdout）"
	}
	return reason
}

// schedulerStreamSkew is how far apart the two streams of one run may land
// before the older one is treated as belonging to an earlier run. A run writes
// both within seconds; a minute is slack, not signal.
const schedulerStreamSkew = time.Minute

// schedulerErrReason returns a one-line fingerprint of the last error in a
// stderr log, or "" when the file is missing or its tail carries nothing usable.
func schedulerErrReason(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil || info.Size() == 0 {
		return ""
	}
	offset := int64(0)
	if info.Size() > schedulerTailSize {
		offset = info.Size() - schedulerTailSize
	}
	buf := make([]byte, info.Size()-offset)
	if _, err := f.ReadAt(buf, offset); err != nil {
		return ""
	}

	lines := strings.Split(strings.TrimRight(string(buf), "\n"), "\n")
	// Walk backwards: the last non-empty line of a Python traceback is the
	// exception itself, which is what distinguishes one outage from another.
	// Frame lines say where, not what, and every job's frames differ — keying
	// on those would scatter one shared cause across N groups.
	for i := len(lines) - 1; i >= 0; i-- {
		line := schedulerStripANSI(strings.TrimSpace(lines[i]))
		line = strings.TrimSpace(line)
		if line == "" ||
			strings.HasPrefix(line, "File \"") ||
			line == "Traceback (most recent call last):" {
			continue
		}
		if len(line) > 120 {
			line = textutil.ClipBytes(line, 120) + "…"
		}
		return line
	}
	return ""
}

// schedulerStripANSI removes CSI escape sequences. Jobs that log with colour
// write them into stderr, and an escape-laden line renders as garbage in the
// session banner and never groups with its own duplicates.
func schedulerStripANSI(s string) string {
	if !strings.Contains(s, "\x1b") {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); {
		if s[i] == '\x1b' && i+1 < len(s) && s[i+1] == '[' {
			j := i + 2
			for j < len(s) && (s[j] < 0x40 || s[j] > 0x7e) {
				j++
			}
			i = j + 1
			continue
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}
