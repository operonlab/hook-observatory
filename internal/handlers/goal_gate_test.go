package handlers

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/joneshong/hook-observatory/internal/core"
)

// withGoalKeepDir points goalKeepDir at a fresh temp dir for the duration of a
// test — mirrors withRegistryDir in agent_registry_test.go so no test can write
// into the live ~/.claude/data/goalkeep.
func withGoalKeepDir(t *testing.T) string {
	t.Helper()
	orig := goalKeepDir
	dir := t.TempDir()
	goalKeepDir = dir
	t.Cleanup(func() { goalKeepDir = orig })
	return dir
}

// newGitRepo builds a scratch repo with one committed file so `git diff HEAD`
// resolves. Returns the repo path.
func newGitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, args := range [][]string{
		{"init", "-q"},
		{"add", "-A"},
		{"-c", "user.email=a@b", "-c", "user.name=c", "commit", "-qm", "init"},
	} {
		if args[0] == "add" {
			if err := os.WriteFile(filepath.Join(dir, "seed.txt"), []byte("seed\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	return dir
}

// gitIn runs one git command inside repo and fails the test if it errors.
func gitIn(t *testing.T, repo string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = repo
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func writeGoal(t *testing.T, dir string, goal map[string]any) string {
	t.Helper()
	sid, _ := goal["session_id"].(string)
	path := filepath.Join(dir, sid+".json")
	raw, err := json.MarshalIndent(goal, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func readGoal(t *testing.T, path string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("expected goal file %s: %v", path, err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("goal file is not valid JSON: %v", err)
	}
	return out
}

// baseGoal is an armed, active goal against repo with one failing gate.
func baseGoal(sid, repo string, gates ...string) map[string]any {
	g := make([]any, 0, len(gates))
	for _, c := range gates {
		g = append(g, c)
	}
	return map[string]any{
		"schema":         1,
		"session_id":     sid,
		"objective":      "make the check pass",
		"cwd":            repo,
		"status":         "active",
		"version":        1,
		"gates":          g,
		"gate_timeout_s": 10,
		"max_retries":    3,
		"attempt":        0,
		"started_at":     1,
		"last_snapshot":  "",
		"last_failure":   map[string]any{"cmd": "", "exit_code": 0, "output": ""},
		"attempts":       []any{},
	}
}

func stopPayload(sid, cwd string, extra map[string]any) string {
	p := map[string]any{
		"session_id":       sid,
		"cwd":              cwd,
		"hook_event_name":  "Stop",
		"stop_hook_active": false,
	}
	for k, v := range extra {
		p[k] = v
	}
	raw, _ := json.Marshal(p)
	return string(raw)
}

func fire(sid, cwd string, extra map[string]any) core.HookResult {
	return goalGateHandle("Stop", "", nil, stopPayload(sid, cwd, extra))
}

// --- opt-in inertness ----------------------------------------------------

func TestGoalGateWithoutAGoalFileIsInert(t *testing.T) {
	withGoalKeepDir(t)
	repo := newGitRepo(t)
	res := fire("nobody", repo, nil)
	if res.IsBlock() || res.Message != "" {
		t.Fatalf("no goal file must be a silent Allow, got %+v", res)
	}
}

func TestGoalGateIgnoresNonActiveGoals(t *testing.T) {
	for _, status := range []string{"stalled", "abandoned"} {
		t.Run(status, func(t *testing.T) {
			dir := withGoalKeepDir(t)
			repo := newGitRepo(t)
			goal := baseGoal("s1", repo, "false")
			goal["status"] = status
			writeGoal(t, dir, goal)
			if res := fire("s1", repo, nil); res.IsBlock() {
				t.Fatalf("status=%s must not block, got %+v", status, res)
			}
		})
	}
}

func TestGoalGateUnparseableGoalFileAllows(t *testing.T) {
	dir := withGoalKeepDir(t)
	repo := newGitRepo(t)
	// A torn write from the other writer must never wedge the session.
	if err := os.WriteFile(filepath.Join(dir, "s1.json"), []byte(`{"schema":1,"stat`), 0o644); err != nil {
		t.Fatal(err)
	}
	if res := fire("s1", repo, nil); res.IsBlock() {
		t.Fatalf("truncated goal file must allow, got %+v", res)
	}
}

func TestGoalGateWithNoGatesNeverBlocks(t *testing.T) {
	dir := withGoalKeepDir(t)
	repo := newGitRepo(t)
	path := writeGoal(t, dir, baseGoal("s1", repo))
	res := fire("s1", repo, nil)
	if res.IsBlock() {
		t.Fatalf("an empty gate list must never block, got %+v", res)
	}
	if entries := readGoal(t, path)["attempts"].([]any); len(entries) != 0 {
		t.Fatalf("no gate ran, so nothing may be recorded: %v", entries)
	}
}

// --- guards --------------------------------------------------------------

func TestGoalGateRespectsStopHookActive(t *testing.T) {
	dir := withGoalKeepDir(t)
	repo := newGitRepo(t)
	writeGoal(t, dir, baseGoal("s1", repo, "false"))
	res := fire("s1", repo, map[string]any{"stop_hook_active": true})
	if res.IsBlock() {
		t.Fatalf("stop_hook_active must short-circuit (infinite loop guard), got %+v", res)
	}
}

func TestGoalGateNeverBlocksSessionEnd(t *testing.T) {
	dir := withGoalKeepDir(t)
	repo := newGitRepo(t)
	writeGoal(t, dir, baseGoal("s1", repo, "false"))
	// normalizeEventName folds SessionEnd into Stop; recover it from the payload.
	res := fire("s1", repo, map[string]any{"hook_event_name": "SessionEnd"})
	if res.IsBlock() {
		t.Fatalf("blocking a session END is wrong, got %+v", res)
	}
}

func TestGoalGateIgnoresNonStopEvents(t *testing.T) {
	dir := withGoalKeepDir(t)
	repo := newGitRepo(t)
	writeGoal(t, dir, baseGoal("s1", repo, "false"))
	res := goalGateHandle("PreToolUse", "Bash", nil, stopPayload("s1", repo, nil))
	if res.IsBlock() {
		t.Fatalf("only Stop is gated, got %+v", res)
	}
}

// --- the executed check ---------------------------------------------------

func TestGoalGateBlocksWithRealGateOutput(t *testing.T) {
	dir := withGoalKeepDir(t)
	repo := newGitRepo(t)
	script := filepath.Join(repo, "check.sh")
	if err := os.WriteFile(script, []byte("echo BOOM-7f3a\nexit 3\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	commitAll(t, repo)
	path := writeGoal(t, dir, baseGoal("s1", repo, "sh check.sh"))

	res := fire("s1", repo, nil)
	if !res.IsBlock() {
		t.Fatalf("a failing gate must block, got %+v", res)
	}
	for _, want := range []string{"make the check pass", "sh check.sh", "BOOM-7f3a", "exit=3"} {
		if !strings.Contains(res.Reason, want) {
			t.Fatalf("reason must carry %q (real output, not a template), got:\n%s", want, res.Reason)
		}
	}

	goal := readGoal(t, path)
	if goal["status"] != "active" {
		t.Fatalf("a failing gate keeps the goal active, got %v", goal["status"])
	}
	if goal["version"].(float64) <= 1 {
		t.Fatalf("every write bumps version, got %v", goal["version"])
	}
	if snap, _ := goal["last_snapshot"].(string); !strings.HasPrefix(snap, "sha256:") {
		t.Fatalf("last_snapshot must be recorded, got %q", snap)
	}
	entries := goal["attempts"].([]any)
	if len(entries) != 1 {
		t.Fatalf("expected 1 ledger entry, got %d", len(entries))
	}
	e := entries[0].(map[string]any)
	if e["verdict"] != "fail" || e["rerun"] != true || e["exit_code"].(float64) != 3 {
		t.Fatalf("bad ledger entry: %+v", e)
	}
}

func TestGoalGatePassAllows(t *testing.T) {
	dir := withGoalKeepDir(t)
	repo := newGitRepo(t)
	path := writeGoal(t, dir, baseGoal("s1", repo, "true", "true"))

	res := fire("s1", repo, nil)
	if res.IsBlock() {
		t.Fatalf("all gates green must allow, got %+v", res)
	}
	goal := readGoal(t, path)
	entries := goal["attempts"].([]any)
	if len(entries) != 1 {
		t.Fatalf("expected 1 ledger entry, got %d", len(entries))
	}
	e := entries[len(entries)-1].(map[string]any)
	if e["verdict"] != "pass" || e["rerun"] != true {
		t.Fatalf("expected a rerun pass entry, got %+v", e)
	}
	if lf := goal["last_failure"].(map[string]any); lf["cmd"] != "" {
		t.Fatalf("a pass clears the cached failure, got %+v", lf)
	}
}

// --- the anti-spin guard --------------------------------------------------

func TestGoalGateDoesNotRerunGatesOnAnUnchangedWorktree(t *testing.T) {
	dir := withGoalKeepDir(t)
	repo := newGitRepo(t)
	// The tally lives OUTSIDE the repo: a file inside it would change the
	// snapshot and void the very thing this test measures.
	tally := filepath.Join(t.TempDir(), "gate-runs")
	gate := "sh -c 'date >> " + tally + "; exit 1'"
	path := writeGoal(t, dir, baseGoal("s1", repo, gate))

	if res := fire("s1", repo, nil); !res.IsBlock() {
		t.Fatalf("first Stop must block, got %+v", res)
	}
	if got := countLines(t, tally); got != 1 {
		t.Fatalf("gate must have run exactly once, ran %d times", got)
	}
	first := readGoal(t, path)

	res := fire("s1", repo, nil)
	if !res.IsBlock() {
		t.Fatalf("second Stop on an unchanged worktree must still block, got %+v", res)
	}
	if got := countLines(t, tally); got != 1 {
		t.Fatalf("unchanged worktree must NOT rerun the gate, ran %d times", got)
	}
	if !strings.Contains(res.Reason, "not rerun") || !strings.Contains(res.Reason, "workspace unchanged") {
		t.Fatalf("reason must say the gate was not rerun, got:\n%s", res.Reason)
	}
	if !strings.Contains(res.Reason, "exit=1") {
		t.Fatalf("the cached failure must still reach the model, got:\n%s", res.Reason)
	}

	second := readGoal(t, path)
	if second["attempt"].(float64) != first["attempt"].(float64)+1 {
		t.Fatalf("attempt must increment: %v → %v", first["attempt"], second["attempt"])
	}
	entries := second["attempts"].([]any)
	e := entries[len(entries)-1].(map[string]any)
	if e["verdict"] != "unchanged" || e["rerun"] != false {
		t.Fatalf("expected an unchanged/not-rerun ledger entry, got %+v", e)
	}
}

func TestGoalGateRerunsAfterTheWorktreeChanges(t *testing.T) {
	dir := withGoalKeepDir(t)
	repo := newGitRepo(t)
	tally := filepath.Join(t.TempDir(), "gate-runs")
	gate := "sh -c 'date >> " + tally + "; exit 1'"
	writeGoal(t, dir, baseGoal("s1", repo, gate))

	fire("s1", repo, nil)
	if err := os.WriteFile(filepath.Join(repo, "seed.txt"), []byte("edited\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if res := fire("s1", repo, nil); !res.IsBlock() {
		t.Fatalf("still-failing gate must block, got %+v", res)
	}
	if got := countLines(t, tally); got != 2 {
		t.Fatalf("an edited worktree must rerun the gate, ran %d times", got)
	}
}

func TestGoalGateRerunsAfterTheWorktreeChangesAreCommitted(t *testing.T) {
	dir := withGoalKeepDir(t)
	repo := newGitRepo(t)
	tally := filepath.Join(t.TempDir(), "gate-runs")
	gate := "sh -c 'date >> " + tally + "; exit 1'"
	writeGoal(t, dir, baseGoal("s1", repo, gate))

	fire("s1", repo, nil)
	// Work that is finished the way this repo finishes work: edited, then
	// committed. `git status` and `git diff HEAD` are both empty again, so a
	// snapshot blind to HEAD reads this as "nothing happened" and replays the
	// stale failure until the retry ceiling — which is what it did in the
	// ai-receipt session on 2026-09-22.
	if err := os.WriteFile(filepath.Join(repo, "seed.txt"), []byte("edited\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, repo, "add", "-A")
	gitIn(t, repo, "-c", "user.email=a@b", "-c", "user.name=c", "commit", "-qm", "work")

	if res := fire("s1", repo, nil); !res.IsBlock() {
		t.Fatalf("still-failing gate must block, got %+v", res)
	}
	if got := countLines(t, tally); got != 2 {
		t.Fatalf("a committed change must rerun the gate, ran %d times", got)
	}
}

// --- termination ----------------------------------------------------------

func TestGoalGateStallsAtTheCeilingAndAllows(t *testing.T) {
	dir := withGoalKeepDir(t)
	repo := newGitRepo(t)
	goal := baseGoal("s1", repo, "false")
	goal["max_retries"] = 1
	path := writeGoal(t, dir, goal)

	if res := fire("s1", repo, nil); !res.IsBlock() { // real run, fails
		t.Fatalf("Stop #1 must block, got %+v", res)
	}
	if res := fire("s1", repo, nil); !res.IsBlock() { // unchanged, attempt 1
		t.Fatalf("Stop #2 must block, got %+v", res)
	}
	res := fire("s1", repo, nil) // unchanged, attempt 2 > max_retries 1
	if res.IsBlock() {
		t.Fatalf("Stop #3 must NOT block — the ping-pong has to terminate, got %+v", res)
	}
	if res.Message == "" {
		t.Fatal("stalling must be announced, not silent")
	}
	goalNow := readGoal(t, path)
	if goalNow["status"] != "stalled" {
		t.Fatalf("expected status stalled, got %v", goalNow["status"])
	}
	// And it stays allowed forever after.
	if again := fire("s1", repo, nil); again.IsBlock() {
		t.Fatalf("a stalled goal must never block again, got %+v", again)
	}
}

// --- three-state verdict --------------------------------------------------

func TestGoalGateTimeoutIsAMessageNotAPassOrABlock(t *testing.T) {
	dir := withGoalKeepDir(t)
	repo := newGitRepo(t)
	goal := baseGoal("s1", repo, "sh -c 'sleep 60'")
	goal["gate_timeout_s"] = 1
	path := writeGoal(t, dir, goal)

	res := fire("s1", repo, nil)
	if res.IsBlock() {
		t.Fatalf("a check that could not finish is not a failure, got %+v", res)
	}
	if !strings.Contains(res.Message, "逾時") {
		t.Fatalf("the timeout must be surfaced, got %+v", res)
	}
	goalNow := readGoal(t, path)
	entries := goalNow["attempts"].([]any)
	if len(entries) != 1 {
		t.Fatalf("expected 1 ledger entry, got %d", len(entries))
	}
	e := entries[0].(map[string]any)
	if e["verdict"] != "timeout" {
		t.Fatalf("verdict must be timeout, never pass/fail, got %v", e["verdict"])
	}
	if snap, _ := goalNow["last_snapshot"].(string); snap != "" {
		t.Fatalf("a timeout must not arm the unchanged-cache, got %q", snap)
	}
}

func TestGoalGateClampsTheGateTimeout(t *testing.T) {
	if got := goalGateTimeout(0); got != goalGateDefaultTimeoutS {
		t.Fatalf("0 → default %d, got %d", goalGateDefaultTimeoutS, got)
	}
	if got := goalGateTimeout(600); got != goalGateMaxTimeoutS {
		t.Fatalf("600 → clamped %d, got %d", goalGateMaxTimeoutS, got)
	}
	if got := goalGateTimeout(5); got != 5 {
		t.Fatalf("5 → 5, got %d", got)
	}
}

// --- path safety ----------------------------------------------------------

func TestGoalGateRejectsTraversalSessionIDs(t *testing.T) {
	withGoalKeepDir(t)
	repo := newGitRepo(t)
	for _, sid := range []string{"../escape", "a/b", "", "."} {
		if res := fire(sid, repo, nil); res.IsBlock() {
			t.Fatalf("session_id %q must not resolve to a goal, got %+v", sid, res)
		}
	}
}

// --- helpers --------------------------------------------------------------

func commitAll(t *testing.T, repo string) {
	t.Helper()
	for _, args := range [][]string{
		{"add", "-A"},
		{"-c", "user.email=a@b", "-c", "user.name=c", "commit", "-qm", "wip"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
}

func countLines(t *testing.T, path string) int {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return 0
		}
		t.Fatal(err)
	}
	return len(strings.Split(strings.TrimRight(string(raw), "\n"), "\n"))
}

// --- vanished cwd: worktree-first removes the dir the goal was armed in ---

// TestGoalGateFallsBackWhenCwdWasRemoved reproduces a live incident: a goal
// armed with cwd inside a feature worktree; the worktree gets removed after
// merge (normal worktree-first SOP — every goal armed inside ANY worktree
// hits this). The gate must actually run somewhere, not just report a nil
// result with no reason.
func TestGoalGateFallsBackWhenCwdWasRemoved(t *testing.T) {
	dir := withGoalKeepDir(t)
	repo := newGitRepo(t)
	marker := filepath.Join(repo, "marker-only-in-root")
	if err := os.WriteFile(marker, []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	commitAll(t, repo)

	// Two levels missing, not one — proves the walk-up loop over parents, not
	// just a single filepath.Dir() call.
	gone := filepath.Join(repo, ".worktrees", "gone", "deeper", "sub")
	writeGoal(t, dir, baseGoal("s1", gone, "test -f marker-only-in-root"))

	res := fire("s1", gone, nil)
	if res.IsBlock() {
		t.Fatalf("gate passes once run in the fallback root, must not block: %+v", res)
	}
	if !strings.Contains(res.Message, repo) {
		t.Fatalf("outcome must name the fallback root %q so this is provably not a no-op `true`: %+v", repo, res)
	}
	if !strings.Contains(res.Message, "不存在") {
		t.Fatalf("outcome must say the original cwd went missing, got %+v", res)
	}
}

func TestGoalGateFallsBackAndStillBlocksOnFailingGate(t *testing.T) {
	dir := withGoalKeepDir(t)
	repo := newGitRepo(t)
	gone := filepath.Join(repo, ".worktrees", "gone", "deeper", "sub")
	writeGoal(t, dir, baseGoal("s1", gone, "false"))

	res := fire("s1", gone, nil)
	if !res.IsBlock() {
		t.Fatalf("a failing gate must still block after falling back, got %+v", res)
	}
	if !strings.Contains(res.Reason, repo) {
		t.Fatalf("block reason must name the fallback root %q, got %q", repo, res.Reason)
	}
}

// TestGoalGateNoFallbackAvailableDoesNotRun covers a cwd with no existing
// ancestor that is even a git repo — nothing to fall back to. Must read as
// "could not tell", not pass, not fail, and nothing recorded to the ledger.
func TestGoalGateNoFallbackAvailableDoesNotRun(t *testing.T) {
	dir := withGoalKeepDir(t)
	plain := t.TempDir() // deliberately not a git repo, and has no git ancestor
	gone := filepath.Join(plain, "gone", "sub")
	path := writeGoal(t, dir, baseGoal("s1", gone, "true"))

	res := fire("s1", gone, nil)
	if res.IsBlock() {
		t.Fatalf("an unresolvable cwd must not block, got %+v", res)
	}
	if !strings.Contains(res.Message, "不存在") {
		t.Fatalf("notice must say the cwd is missing, got %+v", res)
	}
	goal := readGoal(t, path)
	if entries := goal["attempts"].([]any); len(entries) != 0 {
		t.Fatalf("nothing ran, so nothing may be recorded: %v", entries)
	}
}

// --- 非 git 工作目錄：快照量不到 ≠ 沒變 ------------------------------------

// goalGateSnapshot 在非 git 目錄回傳常數 goalGateSnapshotUnavailable，
// 於是「快照與上次相同」恆為真 —— 閘從第二次 Stop 起就再也不重跑，
// 改成重播快取的舊失敗，直到 retries 燒完轉 stalled。
//
// 使用者看到的是：修好了、再 Stop、它仍宣稱同一個失敗。功能靜默失效。
//
// 這個路徑先前零覆蓋 —— 本檔既有 12 個測試全部走 newGitRepo()。
func TestGoalGateRerunsWhenSnapshotIsUnavailable(t *testing.T) {
	dir := withGoalKeepDir(t)
	plain := t.TempDir() // 刻意不是 git repo
	flag := filepath.Join(plain, "DONE")

	writeGoal(t, dir, baseGoal("s-nogit", plain, "test -f "+flag))

	// 第一次：gate 失敗，必須擋下
	if res := fire("s-nogit", plain, nil); !res.IsBlock() {
		t.Fatalf("gate 失敗時應擋下，got %+v", res)
	}

	// 把 gate 修好 —— 非 git 目錄，快照仍是 unavailable
	if err := os.WriteFile(flag, []byte("ok\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 第二次：必須真的重跑並放行，而不是重播上次的失敗
	res := fire("s-nogit", plain, nil)
	if res.IsBlock() {
		t.Fatalf("gate 已可通過，卻仍被擋 —— 閘沒有重跑（快照量不到被當成沒變）：%+v", res)
	}
}
