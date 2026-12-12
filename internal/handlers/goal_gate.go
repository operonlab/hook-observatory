// Package handlers — goal_gate.go
// Stop hook handler — an objective that survives a turn boundary.
//
// `goalkeep start --session <id> --objective "…" --gate "<cmd>"` (see
// stations/goalkeep/cli.py) writes a state file; this handler then refuses to
// let that session end until the gate command ACTUALLY EXITS 0, handing the
// model the objective plus the gate's real exit status and output.
//
// Opt-in by existence, not by config: core.Config.IsHandlerEnabled defaults to
// TRUE for unknown module names (internal/core/config.go:124-136), so a
// config.yaml entry would be redundant. With no state file this handler does
// nothing at all — the file IS the switch.
//
// Continuation is produced only by an EXECUTED check. An armed goal with an
// empty gate list never blocks: "keep working" as English prose is not
// enforcement, and a gate that never ran has proved nothing.
//
// Anti-spin (ported from prime-agent packages/coding-agent/src/core/
// autonomous.ts:294-311,374-423): before running anything, hash the worktree.
// If it is byte-identical to the snapshot taken after the last failed gate,
// the model replied without editing anything — re-running the gate would burn
// the same seconds for the same answer. Re-block with the CACHED failure and
// burn a retry instead. At the ceiling the goal goes `stalled` and the session
// is ALLOWED to end; an autonomous stop that cannot stop is worse than none.
//
// Three-state verdict, never folded: pass (exit 0) / fail (non-zero, Block) /
// timeout (Message — a check that could not finish is neither a pass nor a
// failure, and reporting it as either is a false signal).
package handlers

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/joneshong/hook-observatory/internal/core"
)

// goalKeepDir is a var (not const) so tests can redirect writes to a temp dir
// — same env seam as agentRegistryDir (agent_registry.go:58-63). Without the
// override, a test exec'ing the real binary would arm goals in the live
// ~/.claude/data/goalkeep and gate the owner's next real session.
var goalKeepDir = func() string {
	if d := os.Getenv("GOALKEEP_DIR"); d != "" {
		return d
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "/tmp/goalkeep"
	}
	return filepath.Join(home, ".claude", "data", "goalkeep")
}()

const (
	goalGateDefaultTimeoutS = 10
	// Critical handlers run with no dispatcher budget (dispatcher.go:155-161),
	// but Claude Code's own Stop-hook timeout still bounds this process. A gate
	// allowed to outlive it would be killed mid-run and read as a phantom
	// failure, so cap well under.
	goalGateMaxTimeoutS = 30
	// Snapshot sentinel for a cwd git cannot describe (not a repo, no HEAD,
	// git missing). Comparing equal to itself keeps the retry ceiling reachable
	// — an unbounded blocker is the one failure this gate must not have.
	// ponytail: gates then run once per arm in a non-git cwd; upgrade path is a
	// content hash of the gate's own declared inputs if that ever matters.
	goalGateSnapshotUnavailable = "sha256:unavailable"
	goalGateMaxOutputChars      = 2000
)

// goalKeepSessionRe bounds a session_id to one path component before it is
// joined onto goalKeepDir. The id arrives from the hook payload (trust
// boundary), and "../../x" would otherwise read an arbitrary JSON file.
var goalKeepSessionRe = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

func init() {
	core.Register("Stop", core.Entry{
		Matcher:    "",
		Handler:    goalGateHandle,
		Critical:   true,
		ModuleName: "stopgate",
	})
}

// goalKeepFailure is the cached result of the last failed gate, replayed
// verbatim when the worktree has not changed.
type goalKeepFailure struct {
	Cmd      string `json:"cmd"`
	ExitCode int    `json:"exit_code"`
	Output   string `json:"output"`
}

// goalKeepAttempt is one append-only ledger entry.
//
//	N       — 1-based sequence number in attempts[] (NOT the retry counter)
//	Rerun   — whether the gate was actually executed for this entry
//	Verdict — pass | fail | timeout | unchanged
type goalKeepAttempt struct {
	N        int    `json:"n"`
	At       int64  `json:"at"`
	Snapshot string `json:"snapshot"`
	Rerun    bool   `json:"rerun"`
	Verdict  string `json:"verdict"`
	Cmd      string `json:"cmd"`
	ExitCode int    `json:"exit_code"`
}

// goalKeepState mirrors stations/goalkeep/cli.py's on-disk schema. Both
// processes write this file, so field names are the contract.
//
// Attempt counts CONSECUTIVE no-edit Stops, not gate failures: a model that is
// genuinely editing files never burns a retry, which is what makes max_retries
// a spin ceiling rather than a work ceiling.
type goalKeepState struct {
	Schema          int               `json:"schema"`
	SessionID       string            `json:"session_id"`
	Objective       string            `json:"objective"`
	Cwd             string            `json:"cwd"`
	Status          string            `json:"status"`
	Version         int               `json:"version"`
	Gates           []string          `json:"gates"`
	GateTimeoutS    int               `json:"gate_timeout_s"`
	MaxRetries      int               `json:"max_retries"`
	Attempt         int               `json:"attempt"`
	StartedAt       int64             `json:"started_at"`
	LastSnapshot    string            `json:"last_snapshot"`
	LastFailure     goalKeepFailure   `json:"last_failure"`
	Attempts        []goalKeepAttempt `json:"attempts"`
	AbandonedReason string            `json:"abandoned_reason,omitempty"`
}

func goalGateHandle(eventType, _ string, _ map[string]any, rawInput string) core.HookResult {
	if eventType != "Stop" {
		return core.Allow()
	}

	var input map[string]any
	if json.Unmarshal([]byte(rawInput), &input) != nil {
		return core.Allow()
	}

	// Never fight a previous stop-hook block: without this the block is an
	// infinite loop, because our own Block is what re-fires the Stop hook.
	if active, _ := input["stop_hook_active"].(bool); active {
		return core.Allow()
	}

	// CLIs without a per-turn Stop still fold sessionEnd into Stop (see
	// DispatchDialect). Blocking a session END is wrong — there is no turn left
	// to continue into.
	if strField(input, "hook_event_name") == "SessionEnd" {
		return core.Allow()
	}

	path, ok := goalKeepPath(strField(input, "session_id"))
	if !ok {
		return core.Allow()
	}
	goal := goalKeepLoad(path)
	// Absent, unparseable (a torn write from the other writer), or stood down.
	if goal == nil || goal.Status != "active" {
		return core.Allow()
	}
	// An armed goal with nothing to check must never block.
	if len(goal.Gates) == 0 {
		return core.Allow()
	}

	cwd := goal.Cwd
	if cwd == "" {
		cwd = strField(input, "cwd")
	}

	effectiveCwd, cwdNote, resolved := goalGateResolveCwd(cwd)
	if !resolved {
		// Neither cwd nor any of its ancestors exists, or none of the
		// surviving ancestors sits inside a git repo — nowhere to even try
		// running the gates. Same three-state shape as the res==nil path
		// below: not pass, not fail, nothing written to the ledger.
		return goalGateNotice(
			fmt.Sprintf("cwd %q 不存在，也找不到所屬 repo", cwd),
			"證明不了完成，不算通過也不算失敗", "")
	}

	snapshot := goalGateSnapshot(effectiveCwd)
	// 快照量不到（非 git 工作目錄、git 逾時、無 HEAD）時 goalGateSnapshot 回傳
	// 一個**常數**，於是「與上次相同」恆為真——閘會從第二次 Stop 起再也不重跑，
	// 改成重播快取的舊失敗，直到 retries 燒完轉 stalled。使用者看到的是
	// 「我修好了，它還在講同一個失敗」。
	//
	// 量不到 ≠ 沒變。量不到就重跑——多跑幾次閘的成本，遠低於靜默重播錯誤狀態。
	if snapshot != goalGateSnapshotUnavailable &&
		snapshot == goal.LastSnapshot && goal.LastFailure.Cmd != "" {
		return goalGateUnchanged(path, goal, snapshot, cwdNote)
	}
	return goalGateRun(path, goal, effectiveCwd, snapshot, cwdNote)
}

// goalGateCwdResolveTimeout bounds the `git rev-parse --show-toplevel` probe
// used to recover from a vanished cwd. Short and separate from the user's own
// gate timeout — this only asks git a question, it never runs anything the
// operator wrote.
const goalGateCwdResolveTimeout = 3 * time.Second

// goalGateResolveCwd finds where to actually run the gates.
//
// An empty cwd means the goal file never recorded one; RunCmd already treats
// "" as "inherit the hook process's own directory" (runcmd.go:34-36), so that
// is left alone — it is not the "went missing" case this exists for.
//
// A non-empty cwd that no longer exists is exactly what worktree-first
// (git-workflow.md) leaves behind: a goal armed inside
// `.worktrees/<branch>/...`, the branch merges, the worktree gets removed per
// the normal SOP — every goal armed inside ANY worktree hits this. Walk up to
// the nearest surviving ancestor and ask git where ITS repo root is: the
// worktree is gone, but the repo it was cut from is still there.
//
// ok=false only when no ancestor of cwd exists at all, or none of the
// surviving ancestors sits inside a git repo. Never silent either way — the
// caller folds note (or the cwd itself, when ok is false) into every outcome
// message of this Stop, so the fallback is visible rather than a quiet
// substitution.
func goalGateResolveCwd(cwd string) (effective, note string, ok bool) {
	if cwd == "" {
		return "", "", true
	}
	if info, err := os.Stat(cwd); err == nil && info.IsDir() {
		return cwd, "", true
	}

	ancestor := cwd
	for {
		parent := filepath.Dir(ancestor)
		if parent == ancestor {
			return "", "", false // walked to the filesystem root, nothing existed
		}
		ancestor = parent
		if info, err := os.Stat(ancestor); err == nil && info.IsDir() {
			break
		}
	}

	r := core.RunCmd([]string{"git", "-C", ancestor, "rev-parse", "--show-toplevel"},
		"", goalGateCwdResolveTimeout, "")
	if r == nil || r.TimedOut || r.ExitCode != 0 {
		return "", "", false
	}
	root := strings.TrimSpace(r.Stdout)
	if root == "" {
		return "", "", false
	}
	if info, err := os.Stat(root); err != nil || !info.IsDir() {
		return "", "", false
	}
	return root, fmt.Sprintf("cwd %s 已不存在（worktree 清掉了？），改在 %s 執行", cwd, root), true
}

// goalGateWithNote prepends a non-empty fallback note to an outcome body so
// every result this Stop can produce says when the gate ran somewhere other
// than the cwd the goal was armed with.
func goalGateWithNote(body, note string) string {
	if note == "" {
		return body
	}
	return note + "\n\n" + body
}

// goalGateUnchanged handles a Stop where nothing in the worktree moved since
// the last failed gate: no rerun, one retry burned, cached failure replayed.
func goalGateUnchanged(path string, goal *goalKeepState, snapshot, cwdNote string) core.HookResult {
	goal.Attempt++
	goalGateRecord(goal, goalKeepAttempt{
		Snapshot: snapshot,
		Rerun:    false,
		Verdict:  "unchanged",
		Cmd:      goal.LastFailure.Cmd,
		ExitCode: goal.LastFailure.ExitCode,
	})

	if goal.Attempt > goal.MaxRetries {
		goal.Status = "stalled"
		if err := goalKeepSave(path, goal); err != nil {
			// The allow path is the safe one — say so and let the session end.
			return goalGateNotice(goalGateStallMessage(goal),
				goalGateWithNote("狀態寫入也失敗："+err.Error(), cwdNote), goalGateReArm(goal))
		}
		return goalGateNotice(goalGateStallMessage(goal), cwdNote, goalGateReArm(goal))
	}

	if err := goalKeepSave(path, goal); err != nil {
		// Blocking without a durable record of having blocked is how an
		// infinite blocker is born: the retry counter would never advance.
		return goalGateNotice("記錄不了這次嘗試，改為放行",
			goalGateWithNote("寧可放行也不盲目擋："+err.Error(), cwdNote), "")
	}
	return core.Block(goalGateWithNote(goalGateUnchangedReason(goal), cwdNote))
}

// goalGateRun executes every gate in order and produces the three-state verdict.
//
// cwd is the EFFECTIVE directory (already resolved by goalGateResolveCwd);
// cwdNote is non-empty only when that resolution fell back to a repo root
// other than the one the goal was armed with, and gets folded into whichever
// outcome this Stop produces so the fallback is never a silent substitution.
func goalGateRun(path string, goal *goalKeepState, cwd, preSnapshot, cwdNote string) core.HookResult {
	timeout := time.Duration(goalGateTimeout(goal.GateTimeoutS)) * time.Second
	lastCmd := ""

	for _, gate := range goal.Gates {
		lastCmd = gate
		res := core.RunCmd([]string{"/bin/sh", "-c", gate}, "", timeout, cwd)

		if res == nil {
			// Could not even start. Not a pass, not a failure — and not a
			// ledger entry either, since none of the four verdicts is true.
			return goalGateNotice(
				fmt.Sprintf("gate %q 根本沒跑起來（cwd=%s）", gate, cwd),
				goalGateWithNote("證明不了完成，不算通過也不算失敗", cwdNote), "")
		}

		if res.TimedOut {
			goalGateRecord(goal, goalKeepAttempt{
				Snapshot: preSnapshot,
				Rerun:    true,
				Verdict:  "timeout",
				Cmd:      gate,
				ExitCode: res.ExitCode,
			})
			// Deliberately do NOT arm last_snapshot/last_failure: there is no
			// failure to replay, and caching this would turn "could not finish"
			// into a blocking verdict on the next Stop.
			_ = goalKeepSave(path, goal)
			return goalGateNotice(
				fmt.Sprintf("gate %q 逾時 %ds", gate, goalGateTimeout(goal.GateTimeoutS)),
				goalGateWithNote("證明不了完成，不算通過也不算失敗", cwdNote), "")
		}

		if res.ExitCode != 0 {
			output := goalGateTail(strings.TrimSpace(
				strings.TrimRight(res.Stdout, "\n")+"\n"+strings.TrimRight(res.Stderr, "\n")),
				goalGateMaxOutputChars)
			// Post-run snapshot, matching autonomous.ts:320: a gate that
			// rewrites the worktree itself (a formatter) would otherwise look
			// "changed" on every single Stop and never reach the ceiling.
			postSnapshot := goalGateSnapshot(cwd)
			goal.LastSnapshot = postSnapshot
			goal.LastFailure = goalKeepFailure{
				Cmd:      gate,
				ExitCode: res.ExitCode,
				Output:   output,
			}
			goalGateRecord(goal, goalKeepAttempt{
				Snapshot: postSnapshot,
				Rerun:    true,
				Verdict:  "fail",
				Cmd:      gate,
				ExitCode: res.ExitCode,
			})
			if err := goalKeepSave(path, goal); err != nil {
				return goalGateNotice("記錄不了這次失敗，改為放行",
					goalGateWithNote("寧可放行也不盲目擋："+err.Error(), cwdNote), "")
			}
			return core.Block(goalGateWithNote(goalGateFailReason(goal), cwdNote))
		}
	}

	// Every gate green.
	goal.LastSnapshot = ""
	goal.LastFailure = goalKeepFailure{}
	goal.Attempt = 0
	goalGateRecord(goal, goalKeepAttempt{
		Snapshot: preSnapshot,
		Rerun:    true,
		Verdict:  "pass",
		Cmd:      lastCmd,
		ExitCode: 0,
	})
	_ = goalKeepSave(path, goal)
	if cwdNote != "" {
		// A pass still ends the session — the fallback must reach the
		// operator here too, not just on the block/notice paths.
		return core.Message(cwdNote)
	}
	return core.Allow()
}

// --- reasons -------------------------------------------------------------

func goalGateFailReason(goal *goalKeepState) string {
	var b strings.Builder
	b.WriteString("Goal not met — this session cannot end yet.\n\n")
	b.WriteString("Objective: " + goal.Objective + "\n")
	b.WriteString("Gate: " + goal.LastFailure.Cmd + "\n")
	b.WriteString(fmt.Sprintf("exit=%d\n", goal.LastFailure.ExitCode))
	if goal.LastFailure.Output != "" {
		b.WriteString("Output:\n" + goal.LastFailure.Output + "\n")
	}
	b.WriteString("\nFix the failure, then stop again. Editing files re-runs the gate; " +
		fmt.Sprintf("stopping without editing does not (%d no-edit retries left).",
			goal.MaxRetries-goal.Attempt))
	return b.String()
}

func goalGateUnchangedReason(goal *goalKeepState) string {
	var b strings.Builder
	b.WriteString("Goal not met — this session cannot end yet.\n\n")
	b.WriteString("Objective: " + goal.Objective + "\n")
	b.WriteString("Gate: " + goal.LastFailure.Cmd + "\n")
	b.WriteString(fmt.Sprintf("exit=%d\n", goal.LastFailure.ExitCode))
	b.WriteString(fmt.Sprintf(
		"not rerun: workspace unchanged since the previous failed gate (attempt %d/%d)\n",
		goal.Attempt, goal.MaxRetries))
	if goal.LastFailure.Output != "" {
		b.WriteString("Output (cached from that run):\n" + goal.LastFailure.Output + "\n")
	}
	b.WriteString("\nEdit source files, tests, or a blocker artifact before finishing again.")
	return b.String()
}

// goalGateNotice is the shared shape for every goal-gate outcome that lets the
// session end without having proved the objective. They are all alerts: the
// gate exists to convert "I verified it" from a claim into an exit code, and
// each of these paths is that conversion failing to happen.
func goalGateNotice(head, detail, action string) core.HookResult {
	return core.Notice{
		Tag:    "goal-gate",
		Level:  core.LevelAlert,
		Head:   head,
		Detail: detail,
		Action: action,
	}.Result()
}

func goalGateStallMessage(goal *goalKeepState) string {
	return fmt.Sprintf("重試 %d 次都沒有編輯，%q 始終未被證明", goal.Attempt, goal.Objective)
}

func goalGateReArm(goal *goalKeepState) string {
	return fmt.Sprintf("goalkeep start --session %s --objective … --gate …", goal.SessionID)
}

// --- worktree snapshot ----------------------------------------------------

// goalGateSnapshot digests the worktree so an unedited reply is detectable:
// sha256(git rev-parse HEAD || git status --porcelain -z -uall || git diff HEAD).
//
// HEAD is in the digest because work here is finished by committing it: edit,
// commit, and both status and `diff HEAD` are empty again. Without HEAD that
// reads as "nothing happened", and the gate replays its stale failure until
// the ceiling while the worktree is clean and green (measured 2026-09-22, the
// ai-receipt session: three Stops in a row replaying a failure from before the
// feature existed).
//
// ponytail: untracked file CONTENT is not hashed (status lists such files by
// name only, and `diff HEAD` excludes them), so editing an untracked file can
// still read as "unchanged". That errs toward letting the session end, never
// toward a false block. Upgrade path: hash the untracked paths' bytes the way
// autonomous.ts hashUntrackedFiles does, if a real workflow trips on it.
func goalGateSnapshot(cwd string) string {
	if cwd == "" {
		return goalGateSnapshotUnavailable
	}
	head := core.RunCmd(
		[]string{"git", "--no-optional-locks", "rev-parse", "HEAD"},
		"", 5*time.Second, cwd,
	)
	if head == nil || head.TimedOut || head.ExitCode != 0 {
		return goalGateSnapshotUnavailable
	}
	status := core.RunCmd(
		[]string{"git", "--no-optional-locks", "status", "--porcelain", "-z", "-uall"},
		"", 5*time.Second, cwd,
	)
	if status == nil || status.TimedOut || status.ExitCode != 0 {
		return goalGateSnapshotUnavailable
	}
	diff := core.RunCmd(
		[]string{"git", "--no-optional-locks", "diff", "--no-ext-diff", "HEAD"},
		"", 5*time.Second, cwd,
	)
	if diff == nil || diff.TimedOut || diff.ExitCode != 0 {
		return goalGateSnapshotUnavailable
	}
	h := sha256.New()
	h.Write([]byte(head.Stdout))
	h.Write([]byte("\x00||\x00"))
	h.Write([]byte(status.Stdout))
	h.Write([]byte("\x00||\x00"))
	h.Write([]byte(diff.Stdout))
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}

// --- state ----------------------------------------------------------------

func goalKeepPath(sessionID string) (string, bool) {
	if sessionID == "." || sessionID == ".." || !goalKeepSessionRe.MatchString(sessionID) {
		return "", false
	}
	return filepath.Join(goalKeepDir, sessionID+".json"), true
}

func goalKeepLoad(path string) *goalKeepState {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var goal goalKeepState
	if json.Unmarshal(raw, &goal) != nil {
		return nil
	}
	return &goal
}

// goalKeepSave writes atomically (temp file in the SAME directory + rename).
// The CLI is the second writer; a partial write would be truncated JSON, which
// goalKeepLoad reads as "no goal" — i.e. the gate would silently switch itself
// off. Every write bumps version.
func goalKeepSave(path string, goal *goalKeepState) error {
	goal.Version++
	raw, err := json.MarshalIndent(goal, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".tmp.*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		os.Remove(tmpName)
		return err
	}
	return nil
}

func goalGateRecord(goal *goalKeepState, entry goalKeepAttempt) {
	entry.N = len(goal.Attempts) + 1
	entry.At = time.Now().Unix()
	goal.Attempts = append(goal.Attempts, entry)
}

func goalGateTimeout(seconds int) int {
	if seconds <= 0 {
		return goalGateDefaultTimeoutS
	}
	if seconds > goalGateMaxTimeoutS {
		return goalGateMaxTimeoutS
	}
	return seconds
}

// goalGateTail keeps the last n characters (rune-safe, so a truncated boundary
// never emits a broken UTF-8 sequence into the reason).
func goalGateTail(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return "…(truncated)…\n" + string(r[len(r)-n:])
}
