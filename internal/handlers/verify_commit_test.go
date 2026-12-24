package handlers

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/joneshong/hook-observatory/internal/core"
)

// TestMain redirects vcMarker to a throwaway path for every test in this
// package. Without it the marker tests write and delete the real
// /tmp/.claude-verified — deleting the operator's live gate marker while they
// work, which surfaces as a VERIFICATION GATE block they did not earn. It also
// made TestVerifyCommitStaleMarkerBlocks flaky: anything else touching the real
// marker during the 1.1s sleep flipped the handler onto its "no marker" path,
// so the assertion on the filename failed for a reason unrelated to the code.
//
// It also points HOOKOBS_SESSION_NAMER_HOME at a throwaway home for tests that
// don't call withSessionNamerHome themselves; without it the session_color
// runner tests appended their fake sids to the real
// ~/.claude/logs/session-namer.log on every run.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "vcmarker")
	if err == nil {
		vcMarker = filepath.Join(dir, ".claude-verified")
		vcReceiptDir = filepath.Join(dir, ".claude-verified.d")
		defer os.RemoveAll(dir)
	}
	// Claude Code sets HOOK_NOTICES_SINK for its sessions; a test run from one
	// must not route the notices it asserts on to a file.
	os.Unsetenv("HOOK_NOTICES_SINK")
	// A test run inherits the session id of the Claude Code session that started
	// it; without this, notices the tests raise would be recorded as shown in that
	// real session and hidden from it afterwards.
	// The session id itself goes too: a notice's session is the environment's
	// before the payload's, so an inherited one would fold every test session
	// into the caller's and tests would pass or fail by where they were run.
	os.Unsetenv("CLAUDE_CODE_SESSION_ID")
	os.Unsetenv("CLAUDE_SESSION_ID")
	if once, err := os.MkdirTemp("", "noticeonce"); err == nil {
		os.Setenv("HOOK_NOTICE_ONCE", once)
		defer os.RemoveAll(once)
	}
	// Dispatch tests need the telemetry handlers on, which they are not by default.
	if root, err := os.MkdirTemp("", "hookobsroot"); err == nil && os.Getenv("HOOK_OBSERVATORY_ROOT") == "" {
		defer os.RemoveAll(root)
		_ = os.WriteFile(filepath.Join(root, "config.yaml"), []byte("handlers:\n  integrations:\n    telemetry: true\n"), 0o600)
		os.Setenv("HOOK_OBSERVATORY_ROOT", root)
	}
	if home, err := os.MkdirTemp("", "namerhome"); err == nil {
		os.Setenv("HOOKOBS_SESSION_NAMER_HOME", home)
		defer os.RemoveAll(home)
	}
	// A clone of the published repo is not at the default root, so the Anvil
	// tool registry loaded empty at init; read the checkout's own instead.
	if len(anvilMCPRegistry) == 0 {
		if root, err := filepath.Abs(filepath.Join("..", "..")); err == nil {
			anvilLoadRegistry(root)
		}
	}
	os.Exit(m.Run())
}

func vcReceiptGit(t *testing.T, repo string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = repo
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
}

func vcReceiptRepo(t *testing.T) string {
	t.Helper()
	repo := t.TempDir()
	vcReceiptGit(t, repo, "init", "-q")
	if err := os.WriteFile(filepath.Join(repo, "tracked.txt"), []byte("one"), 0o600); err != nil {
		t.Fatal(err)
	}
	vcReceiptGit(t, repo, "add", "tracked.txt")
	vcReceiptGit(t, repo, "commit", "-m", "initial")
	return repo
}

func vcReceiptDecision(repo string) core.HookResult {
	return verifyCommitHandle("PreToolUse", "Bash", map[string]any{"command": "git -C " + repo + " commit -m x"}, "")
}

func TestVerifyCommitReceiptMatchingApproves(t *testing.T) {
	repo := vcReceiptRepo(t)
	os.Remove(vcMarker)
	if _, _, _, _, err := VerifyMark(repo); err != nil {
		t.Fatal(err)
	}
	if got := vcReceiptDecision(repo); !got.IsApprove() {
		t.Fatalf("matching receipt: %+v", got)
	}
}

func TestVerifyCommitReceiptOtherRepoBlocks(t *testing.T) {
	a, b := vcReceiptRepo(t), vcReceiptRepo(t)
	os.Remove(vcMarker)
	if _, _, _, _, err := VerifyMark(a); err != nil {
		t.Fatal(err)
	}
	if got := vcReceiptDecision(b); !got.IsBlock() {
		t.Fatalf("other repo receipt: %+v", got)
	}
}

func TestVerifyCommitReceiptEarlierStatusDoesNotChooseRepo(t *testing.T) {
	a, b := vcReceiptRepo(t), vcReceiptRepo(t)
	os.Remove(vcMarker)
	if _, _, _, _, err := VerifyMark(a); err != nil {
		t.Fatal(err)
	}
	command := "git -C " + a + " status && git -C " + b + " commit -m x"
	got := verifyCommitHandle("PreToolUse", "Bash", map[string]any{"command": command}, "")
	if !got.IsBlock() {
		t.Fatalf("receipt for status repo approved commit elsewhere: %+v", got)
	}
}

func TestVerifyCommitReceiptBothGatedReposApprove(t *testing.T) {
	a, b := vcReceiptRepo(t), vcReceiptRepo(t)
	os.Remove(vcMarker)
	for _, repo := range []string{a, b} {
		if _, _, _, _, err := VerifyMark(repo); err != nil {
			t.Fatal(err)
		}
	}
	command := "git -C " + a + " commit -m x && git -C " + b + " commit -m x"
	got := verifyCommitHandle("PreToolUse", "Bash", map[string]any{"command": command}, "")
	if !got.IsApprove() {
		t.Fatalf("both repos verified: %+v", got)
	}
}

func TestVerifyCommitReceiptOnlyGatedRepoMatters(t *testing.T) {
	a, b := vcReceiptRepo(t), vcReceiptRepo(t)
	os.Remove(vcMarker)
	for _, repo := range []string{a, b} {
		if _, _, _, _, err := VerifyMark(repo); err != nil {
			t.Fatal(err)
		}
	}
	command := "git -C " + a + " status && git -C " + b + " commit -m x"
	got := verifyCommitHandle("PreToolUse", "Bash", map[string]any{"command": command}, "")
	if !got.IsApprove() {
		t.Fatalf("gated repo verified: %+v", got)
	}
}

func TestVerifyCommitReceiptMultipleCdAmbiguous(t *testing.T) {
	a, b := vcReceiptRepo(t), vcReceiptRepo(t)
	os.Remove(vcMarker)
	if _, _, _, _, err := VerifyMark(a); err != nil {
		t.Fatal(err)
	}
	command := "cd " + a + " && cd " + b + " && git commit -m x"
	got := verifyCommitHandle("PreToolUse", "Bash", map[string]any{"command": command}, "")
	if !got.IsBlock() {
		t.Fatalf("ambiguous cd approved: %+v", got)
	}
}

func TestVerifyCommitReceiptPayloadCwdApproves(t *testing.T) {
	a := vcReceiptRepo(t)
	os.Remove(vcMarker)
	if _, _, _, _, err := VerifyMark(a); err != nil {
		t.Fatal(err)
	}
	got := verifyCommitHandle("PreToolUse", "Bash", map[string]any{"command": "git commit -m x"}, `{"cwd":"`+a+`"}`)
	if !got.IsApprove() {
		t.Fatalf("payload cwd receipt: %+v", got)
	}
}

func TestVerifyCommitReceiptEmptyDirUsesLegacyMarker(t *testing.T) {
	old := vcReceiptDir
	vcReceiptDir = t.TempDir()
	t.Cleanup(func() { vcReceiptDir = old })
	if err := os.WriteFile(vcMarker, []byte("verified"), 0o600); err != nil {
		t.Fatal(err)
	}
	got := verifyCommitHandle("PreToolUse", "Bash", map[string]any{"command": "git commit -m x"}, "")
	if !got.IsApprove() {
		t.Fatalf("legacy marker: %+v", got)
	}
	if _, err := os.Stat(vcMarker); !os.IsNotExist(err) {
		t.Fatalf("marker not consumed: %v", err)
	}
}

func TestVerifyCommitReceiptTrackedEditBlocks(t *testing.T) {
	repo := vcReceiptRepo(t)
	os.Remove(vcMarker)
	if _, _, _, _, err := VerifyMark(repo); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "tracked.txt"), []byte("two"), 0o600); err != nil {
		t.Fatal(err)
	}
	got := vcReceiptDecision(repo)
	if !got.IsBlock() || !strings.Contains(got.Reason, "HEAD 或已追蹤檔案") {
		t.Fatalf("changed content needs stale note: %+v", got)
	}
}

func TestVerifyCommitReceiptPersistsUntilHeadMoves(t *testing.T) {
	repo := vcReceiptRepo(t)
	os.Remove(vcMarker)
	path, _, _, _, err := VerifyMark(repo)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if got := vcReceiptDecision(repo); !got.IsApprove() {
			t.Fatalf("unchanged content: %+v", got)
		}
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("receipt consumed: %v", err)
	}
	vcReceiptGit(t, repo, "commit", "--allow-empty", "-m", "move HEAD")
	if got := vcReceiptDecision(repo); !got.IsBlock() {
		t.Fatalf("moved HEAD: %+v", got)
	}
}

func TestVerifyCommitReceiptSubdirectoryAgrees(t *testing.T) {
	repo := vcReceiptRepo(t)
	os.Remove(vcMarker)
	sub := filepath.Join(repo, "sub")
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	resolved, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
	}
	if _, top, _, _, err := VerifyMark(sub); err != nil || top != resolved {
		t.Fatalf("subdirectory mark: %q %v", top, err)
	}
	if got := vcReceiptDecision(repo); !got.IsApprove() {
		t.Fatalf("toplevel consumer: %+v", got)
	}
}

func TestVerifyCommitReceiptKeyErrorBlocks(t *testing.T) {
	dir := t.TempDir()
	os.Remove(vcMarker)
	if _, _, _, _, err := VerifyMark(vcReceiptRepo(t)); err != nil {
		t.Fatal(err)
	}
	got := vcReceiptDecision(dir)
	if !got.IsBlock() || !strings.Contains(got.Reason, "收據無法計算") {
		t.Fatalf("non-repo must block with key error: %+v", got)
	}
}

func TestVerifyCommitReceiptGC(t *testing.T) {
	a, b := vcReceiptRepo(t), vcReceiptRepo(t)
	os.Remove(vcMarker)
	old, _, _, _, err := VerifyMark(a)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(a, "tracked.txt"), []byte("two"), 0o600); err != nil {
		t.Fatal(err)
	}
	keep, _, _, _, err := VerifyMark(a)
	if err != nil {
		t.Fatal(err)
	}
	other, _, _, _, err := VerifyMark(b)
	if err != nil {
		t.Fatal(err)
	}
	if got := vcReceiptDecision(a); !got.IsApprove() {
		t.Fatalf("matching receipt: %+v", got)
	}
	for path, want := range map[string]bool{old: false, keep: true, other: true} {
		_, err := os.Stat(path)
		if (err == nil) != want {
			t.Errorf("receipt %s present=%v want=%v", path, err == nil, want)
		}
	}
}

// The confidence gate reads a receipt's mtime as "verified at". Re-verifying
// content that already has a receipt must move that time forward, or a session
// that edits, reverts, and re-verifies still looks unverified.
func TestVerifyCommitReceiptRemarkRefreshesMtime(t *testing.T) {
	repo := vcReceiptRepo(t)
	path, _, _, _, err := VerifyMark(repo)
	if err != nil {
		t.Fatal(err)
	}
	stale := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(path, stale, stale); err != nil {
		t.Fatal(err)
	}
	if _, _, _, _, err := VerifyMark(repo); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if time.Since(info.ModTime()) > time.Minute {
		t.Fatalf("re-mark kept the old mtime %v", info.ModTime())
	}
}

func TestVerifyCommitReceiptBody(t *testing.T) {
	repo := vcReceiptRepo(t)
	path, top, _, _, err := VerifyMark(repo)
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]string
	b, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(b, &body) != nil || body["toplevel"] != top || body["head"] == "" || body["created"] == "" {
		t.Fatalf("invalid receipt body: %s %v", b, err)
	}
}

func TestVerifyCommitNonBash(t *testing.T) {
	// Edge: non-Bash tool → allow
	res := verifyCommitHandle("PreToolUse", "Write", map[string]any{"command": "git commit -m 'test'"}, "")
	if res.IsBlock() {
		t.Errorf("non-Bash tool should allow, got block: %q", res.Reason)
	}
}

func TestVerifyCommitNonCommit(t *testing.T) {
	// Happy path: Bash command that doesn't touch git commit → allow
	res := verifyCommitHandle("PreToolUse", "Bash", map[string]any{"command": "ls -la"}, "")
	if res.IsBlock() {
		t.Errorf("non-commit command should allow, got block: %q", res.Reason)
	}
}

func TestVerifyCommitTouchTextDoesNotApprove(t *testing.T) {
	// The marker phrase appearing in the command text used to approve outright.
	// It must not: every one of these was a way past the gate without the
	// marker ever existing.
	cases := []string{
		"touch /tmp/.claude-verified && git commit -m 'verified'",
		`git commit -m "touch /tmp/.claude-verified later"`,
		"touch /tmp/.claude-verified.bak && git commit -m x",
		"# touch /tmp/.claude-verified\ngit commit -m x",
	}
	for _, cmd := range cases {
		os.Remove(vcMarker)
		res := verifyCommitHandle("PreToolUse", "Bash", map[string]any{"command": cmd}, "")
		if !res.IsBlock() {
			t.Errorf("marker phrase in text must not approve: %q → decision=%q", cmd, res.Decision)
		}
	}
}

func TestVerifyCommitReachesGateForSpacedForms(t *testing.T) {
	// These did not fail the gate — they never reached it, because `git commit`
	// as a literal misses anything sitting between the two words.
	cases := []string{
		"git -C /tmp/repo commit -m x",
		"git -c user.name=v commit -m x",
		"git  commit -m x",
		"git -C /tmp/repo -c user.name=v commit -m x",
	}
	for _, cmd := range cases {
		os.Remove(vcMarker)
		res := verifyCommitHandle("PreToolUse", "Bash", map[string]any{"command": cmd}, "")
		if !res.IsBlock() {
			t.Errorf("commit form must reach the gate: %q → decision=%q", cmd, res.Decision)
		}
	}
}

func TestVerifyCommitReachesGateForCommitWritingSubcommands(t *testing.T) {
	// merge / revert / cherry-pick each write a commit without the word
	// "commit" appearing, so none of them used to reach the gate at all.
	cases := []string{
		"git merge --no-ff feature/x",
		"git merge feature/x -m 'merge: x'",
		"git -C /tmp/repo merge feature/x",
		"git revert HEAD",
		"git cherry-pick abc1234",
		"git merge --continue", // finishes the merge → writes a commit
		"git cherry-pick --continue",
	}
	for _, cmd := range cases {
		os.Remove(vcMarker)
		res := verifyCommitHandle("PreToolUse", "Bash", map[string]any{"command": cmd}, "")
		if !res.IsBlock() {
			t.Errorf("commit-writing subcommand must reach the gate: %q → decision=%q", cmd, res.Decision)
		}
	}
}

func TestVerifyCommitMergeBaseIsNotGated(t *testing.T) {
	// `\b` matches between `merge` and the `-` of `merge-base`, so a read-only
	// query got blocked as if it were the `merge` subcommand — observed live
	// blocking `git -C /x merge-base --is-ancestor a b`.
	cases := []string{
		"git -C /x merge-base --is-ancestor a b",
		"git merge-base --is-ancestor a b",
		"git merge-base HEAD origin/main",
	}
	for _, cmd := range cases {
		os.Remove(vcMarker)
		res := verifyCommitHandle("PreToolUse", "Bash", map[string]any{"command": cmd}, "")
		if res.IsBlock() {
			t.Errorf("merge-base is read-only and must not reach the gate: %q → %q", cmd, res.Reason)
		}
	}
}

func TestVerifyCommitSubcommandBoundaryStillGatesRealForms(t *testing.T) {
	// Narrowing the boundary to fix merge-base must not also let real
	// commit-writing forms slip past.
	cases := []string{
		"git merge --no-ff b",
		"git -C /x commit -m x",
		"git commit", // subcommand at the very end of the string, no trailing space
	}
	for _, cmd := range cases {
		os.Remove(vcMarker)
		res := verifyCommitHandle("PreToolUse", "Bash", map[string]any{"command": cmd}, "")
		if !res.IsBlock() {
			t.Errorf("commit-writing form must still reach the gate: %q → decision=%q", cmd, res.Decision)
		}
	}
}

func TestVerifyCommitShellMetacharsAfterSubcommandStillGated(t *testing.T) {
	// (\s|$) closed the merge-base hole but reopened another: a subcommand
	// glued directly to a shell metacharacter no longer matched at all, so
	// wrapping the same commit in `;`, `()`, `&&`, or a nested `bash -c`
	// string walked straight past the gate. The old `\b` caught every one of
	// these; `\s|$` does not.
	cases := []string{
		"git commit;echo x",
		"(git merge foo)",
		`bash -c "git commit -m x"`,
		"git commit&&git push",
	}
	for _, cmd := range cases {
		os.Remove(vcMarker)
		res := verifyCommitHandle("PreToolUse", "Bash", map[string]any{"command": cmd}, "")
		if !res.IsBlock() {
			t.Errorf("shell metachar glued to the subcommand must not escape the gate: %q → decision=%q", cmd, res.Decision)
		}
	}
}

func TestVerifyCommitReadOnlyAndPlumbingStillNotGated(t *testing.T) {
	// The fix for the shell-metachar bypass must not reopen either of the
	// two forms already carved out on purpose: merge-base (read-only) and
	// commit-tree (writes no ref by itself — see the comment on reCommitGate).
	cases := []string{
		"git -C /x merge-base --is-ancestor a b",
		"git commit-tree abc",
	}
	for _, cmd := range cases {
		os.Remove(vcMarker)
		res := verifyCommitHandle("PreToolUse", "Bash", map[string]any{"command": cmd}, "")
		if res.IsBlock() {
			t.Errorf("must still not reach the gate: %q → %q", cmd, res.Reason)
		}
	}
}

func TestVerifyCommitAllowsFormsThatWriteNothing(t *testing.T) {
	// Aborting a conflicted merge is exactly when a block is least welcome,
	// and there is nothing to have verified because nothing gets written.
	cases := []string{
		"git merge --abort",
		"git cherry-pick --abort",
		"git revert --abort",
		"git merge --quit",
		"git cherry-pick --skip",
		"git merge --no-commit feature/x",
		"git merge --ff-only origin/main",
		"git merge --squash feature/x",
	}
	for _, cmd := range cases {
		os.Remove(vcMarker)
		res := verifyCommitHandle("PreToolUse", "Bash", map[string]any{"command": cmd}, "")
		if res.IsBlock() {
			t.Errorf("form that writes no commit must not block: %q → %q", cmd, res.Reason)
		}
	}
}

func TestVerifyCommitAllowsNoCommitFormsWithGlobalOptions(t *testing.T) {
	// The gate itself matches `git -C <path> merge`, and `git -C` is the recommended
	// way to run git from a worktree without `cd`. The exemption has to read the
	// same shape, or a staging-only merge is blocked for a marker it cannot need.
	cases := []string{
		"git -C /Users/x/repo/.worktrees/feature/y merge --no-commit --no-ff main",
		"git -C /tmp/r merge --abort",
		"git -c core.editor=true merge --abort",
		"git -C /a -c user.name=x cherry-pick --skip",
	}
	for _, cmd := range cases {
		os.Remove(vcMarker)
		res := verifyCommitHandle("PreToolUse", "Bash", map[string]any{"command": cmd}, "")
		if res.IsBlock() {
			t.Errorf("form that writes no commit must not block: %q → %q", cmd, res.Reason)
		}
	}
}

func TestVerifyCommitNoCommitFormDoesNotCoverAChainedCommit(t *testing.T) {
	// One harmless invocation in the command must not wave through a second one
	// that does write a commit.
	cases := []string{
		"git merge --abort && git commit -m x",
		"git merge --abort; git merge topic",
		"git -C /r merge --no-commit main && git -C /r commit --no-edit",
		"git cherry-pick --skip || git cherry-pick abc1234",
		"git merge --abort && gh pr create --fill",
	}
	for _, cmd := range cases {
		os.Remove(vcMarker)
		res := verifyCommitHandle("PreToolUse", "Bash", map[string]any{"command": cmd}, "")
		if !res.IsBlock() {
			t.Errorf("a chained commit must still hit the gate: %q → decision=%q", cmd, res.Decision)
		}
	}
}

func TestVerifyCommitNoCommitFlagInsideMessageDoesNotEscape(t *testing.T) {
	// The 2026-08-21 hole was a phrase inside the command text deciding the
	// gate. Anchoring the exclusion to the position right after the subcommand
	// is what keeps a quoted flag from rebuilding it.
	cases := []string{
		`git merge -m "fix --abort handling" topic`,
		`git commit -m "revert --abort docs"`,
		`git revert -m 1 --no-edit HEAD  # not --abort`,
		`git cherry-pick -x abc1234 -m "mentions --skip"`,
	}
	for _, cmd := range cases {
		os.Remove(vcMarker)
		res := verifyCommitHandle("PreToolUse", "Bash", map[string]any{"command": cmd}, "")
		if !res.IsBlock() {
			t.Errorf("a flag quoted inside a message must not open the gate: %q → decision=%q", cmd, res.Decision)
		}
	}
}

func TestVerifyCommitMarkerPresent(t *testing.T) {
	// Create marker → should approve and consume
	f, err := os.CreateTemp("", ".claude-verified-*")
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	markerPath := f.Name()
	defer os.Remove(markerPath)

	// Temporarily swap the constant by using the real path
	// Since vcMarker is a package const (/tmp/.claude-verified), we test via real file
	if err := os.WriteFile(vcMarker, []byte{}, 0o644); err != nil {
		t.Skipf("cannot write to %s (likely read-only env): %v", vcMarker, err)
	}
	defer os.Remove(vcMarker)

	res := verifyCommitHandle("PreToolUse", "Bash", map[string]any{"command": "git commit -m 'msg'"}, "")
	if !res.IsApprove() {
		t.Errorf("marker present should approve, got decision=%q reason=%q", res.Decision, res.Reason)
	}
	// Marker should be consumed
	if _, err := os.Stat(vcMarker); err == nil {
		t.Error("marker should have been deleted after approval")
	}
}

func TestVerifyCommitNoMarkerBlocks(t *testing.T) {
	// Ensure marker does not exist
	os.Remove(vcMarker)

	res := verifyCommitHandle("PreToolUse", "Bash", map[string]any{"command": "git commit -m 'msg'"}, "")
	if !res.IsBlock() {
		t.Errorf("no marker should block, got decision=%q", res.Decision)
	}
	if !strings.Contains(res.Reason, "VERIFICATION GATE") {
		t.Errorf("expected VERIFICATION GATE in reason, got %q", res.Reason)
	}
}

func TestVerifyCommitGhPrCreate(t *testing.T) {
	// `gh pr create` also requires verification
	os.Remove(vcMarker)
	res := verifyCommitHandle("PreToolUse", "Bash", map[string]any{"command": "gh pr create --title 'test'"}, "")
	if !res.IsBlock() {
		t.Errorf("gh pr create without marker should block, got %q", res.Decision)
	}
}

// --- marker as machine evidence (owner decision 2026-08-21) -----------------

const vcTestCommitCmd = "git" + " commit -m x"

func vcTestRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, args := range [][]string{
		{"init", "-q"},
		{"config", "user.email", "t@t"},
		{"config", "user.name", "t"},
	} {
		if r := core.RunCmd(append([]string{"git"}, args...), "", 10*time.Second, dir); r == nil || r.ExitCode != 0 {
			t.Skipf("git unavailable for %v", args)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("one"), 0o644); err != nil {
		t.Fatal(err)
	}
	core.RunCmd([]string{"git", "add", "a.txt"}, "", 10*time.Second, dir)
	core.RunCmd([]string{"git", "commit", "-m", "init"}, "", 10*time.Second, dir)
	return dir
}

func TestVerifyCommitStaleMarkerBlocks(t *testing.T) {
	dir := vcTestRepo(t)
	raw := `{"cwd":"` + dir + `"}`

	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("two"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(vcMarker, []byte{}, 0o644); err != nil {
		t.Skipf("cannot write marker: %v", err)
	}
	defer os.Remove(vcMarker)

	// Filesystem mtime granularity — without this the second edit can land in
	// the same second as the mark and the test would prove nothing.
	time.Sleep(1100 * time.Millisecond)
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("three"), 0o644); err != nil {
		t.Fatal(err)
	}

	res := verifyCommitHandle("PreToolUse", "Bash",
		map[string]any{"command": vcTestCommitCmd}, raw)
	if !res.IsBlock() {
		t.Errorf("edit after the mark must block, got decision=%q", res.Decision)
	}
	if !strings.Contains(res.Reason, "a.txt") {
		t.Errorf("block reason should name the file, got %q", res.Reason)
	}
}

func TestVerifyCommitFreshMarkerApproves(t *testing.T) {
	dir := vcTestRepo(t)
	raw := `{"cwd":"` + dir + `"}`

	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("two"), 0o644); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1100 * time.Millisecond)
	if err := os.WriteFile(vcMarker, []byte{}, 0o644); err != nil {
		t.Skipf("cannot write marker: %v", err)
	}
	defer os.Remove(vcMarker)

	res := verifyCommitHandle("PreToolUse", "Bash",
		map[string]any{"command": vcTestCommitCmd}, raw)
	if !res.IsApprove() {
		t.Errorf("mark newer than every edit should approve, got %q %q", res.Decision, res.Reason)
	}
}

func TestVerifyCommitUndeterminableDoesNotBlock(t *testing.T) {
	// No repo to inspect → cannot tell → must not block on a measurement that
	// never happened.
	if err := os.WriteFile(vcMarker, []byte{}, 0o644); err != nil {
		t.Skipf("cannot write marker: %v", err)
	}
	defer os.Remove(vcMarker)

	res := verifyCommitHandle("PreToolUse", "Bash",
		map[string]any{"command": vcTestCommitCmd}, `{"cwd":""}`)
	if res.IsBlock() {
		t.Errorf("undeterminable must not block, got %q", res.Reason)
	}
}

func TestVerifyCommitStaleMarkerReadsTheRepoTheCommitIsIn(t *testing.T) {
	dir, other := vcTestRepo(t), vcTestRepo(t)
	if err := os.WriteFile(vcMarker, []byte{}, 0o644); err != nil {
		t.Skipf("cannot write marker: %v", err)
	}
	defer os.Remove(vcMarker)
	past := time.Now().Add(-time.Hour)
	if err := os.Chtimes(vcMarker, past, past); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("edited"), 0o644); err != nil {
		t.Fatal(err)
	}
	res := verifyCommitHandle("PreToolUse", "Bash",
		map[string]any{"command": "git -C " + other + " log -1; " + vcTestCommitCmd}, `{"cwd":"`+dir+`"}`)
	if !res.IsBlock() || !strings.Contains(res.Reason, "a.txt") {
		t.Errorf("edit in the committed repo must be seen, got %q %q", res.Decision, res.Reason)
	}
}
