package handlers

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// rmGitRepo builds a real git repo with one commit that is then reverted via
// `git revert --no-edit`. Returns the repo top-level and the reverted commit's
// full SHA. Skips if git is unavailable.
func rmGitRepo(t *testing.T) (repo, revertedFull string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	dir := t.TempDir()
	run := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run("init", "-q")
	run("config", "user.email", "t@t.co")
	run("config", "user.name", "tester")
	if err := os.WriteFile(filepath.Join(dir, "f.txt"), []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "f.txt")
	run("commit", "-q", "-m", "feat: add feature X")
	full := run("rev-parse", "HEAD")
	run("revert", "--no-edit", "HEAD")
	return run("rev-parse", "--show-toplevel"), full
}

// rmSetPaths points all three package paths at fresh temp files and registers
// cleanup. Returns the three paths.
func rmSetPaths(t *testing.T) (state, claims, warnings string) {
	t.Helper()
	dir := t.TempDir()
	state = filepath.Join(dir, "revert-memory-state.json")
	claims = filepath.Join(dir, "commit-claims.jsonl")
	warnings = filepath.Join(dir, "confidence-gate-warnings.jsonl")
	oldState, oldClaims, oldWarn := rmStatePath, rmClaimsPath, rmWarningsPath
	rmStatePath, rmClaimsPath, rmWarningsPath = state, claims, warnings
	t.Cleanup(func() { rmStatePath, rmClaimsPath, rmWarningsPath = oldState, oldClaims, oldWarn })
	return
}

func rmWriteClaim(t *testing.T, path string, c clClaim) {
	t.Helper()
	b, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.Write(append(b, '\n')); err != nil {
		t.Fatal(err)
	}
}

func rmStartInput(t *testing.T, cwd string) string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"hook_event_name": "SessionStart", "cwd": cwd})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// --- revert detection ----------------------------------------------------

func TestRevertMemoryDetectsRevertedCommit(t *testing.T) {
	repo, reverted := rmGitRepo(t)
	_, claims, _ := rmSetPaths(t)
	rmWriteClaim(t, claims, clClaim{
		Ts:   time.Now().UTC().Format(time.RFC3339),
		Repo: repo,
		Sha:  reverted,
	})

	res := revertMemoryHandle("SessionStart", "", nil, rmStartInput(t, repo))
	if res.Message == "" {
		t.Fatalf("expected a digest message, got none: %+v", res)
	}
	if !strings.Contains(res.Message, "被 revert") {
		t.Errorf("missing revert finding: %q", res.Message)
	}
	if !strings.Contains(res.Message, reverted[:7]) {
		t.Errorf("digest should name reverted sha7 %s: %q", reverted[:7], res.Message)
	}
	// The pairing arrow, not the old "reverted by" wording: what has to survive
	// a reformat is that the digest still links each reverted sha to the commit
	// that reverted it, not the phrase used to say so.
	if !strings.Contains(res.Message, reverted[:7]+" ← ") {
		t.Errorf("digest should pair the reverted sha with its reverter: %q", res.Message)
	}
}

func TestRevertMemoryAdvancesLastSeen(t *testing.T) {
	repo, _ := rmGitRepo(t)
	state, _, _ := rmSetPaths(t)

	before := time.Now().Add(-2 * time.Second)
	_ = revertMemoryHandle("SessionStart", "", nil, rmStartInput(t, repo))

	raw, err := os.ReadFile(state)
	if err != nil {
		t.Fatalf("state file not written: %v", err)
	}
	var st struct {
		LastSeen int64 `json:"last_seen"`
	}
	if err := json.Unmarshal(raw, &st); err != nil {
		t.Fatal(err)
	}
	if time.Unix(st.LastSeen, 0).Before(before) {
		t.Errorf("last_seen not advanced to ~now: %d", st.LastSeen)
	}
}

func TestRevertMemoryEmptyLedgerShortCircuits(t *testing.T) {
	repo, _ := rmGitRepo(t)
	state, _, _ := rmSetPaths(t) // claims file never created → empty ledger

	res := revertMemoryHandle("SessionStart", "", nil, rmStartInput(t, repo))
	if res.Message != "" {
		t.Errorf("empty ledger must inject nothing, got: %q", res.Message)
	}
	if _, err := os.Stat(state); err != nil {
		t.Errorf("last_seen must still be written on the empty path: %v", err)
	}
}

func TestRevertMemoryNonRepoCwdShortCircuits(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	rmSetPaths(t)
	plain := t.TempDir() // not a git repo

	res := revertMemoryHandle("SessionStart", "", nil, rmStartInput(t, plain))
	if res.Message != "" || res.Decision != "" {
		t.Errorf("non-repo cwd must Allow with no message, got: %+v", res)
	}
}

func TestRevertMemoryIgnoresOtherRepoClaims(t *testing.T) {
	repo, reverted := rmGitRepo(t)
	_, claims, _ := rmSetPaths(t)
	// Same reverted SHA but recorded against a different repo → not our concern.
	rmWriteClaim(t, claims, clClaim{
		Ts:   time.Now().UTC().Format(time.RFC3339),
		Repo: "/some/other/repo",
		Sha:  reverted,
	})

	res := revertMemoryHandle("SessionStart", "", nil, rmStartInput(t, repo))
	if res.Message != "" {
		t.Errorf("claims from another repo must be ignored, got: %q", res.Message)
	}
}

// --- confidence-gate warning addendum ------------------------------------

func TestRevertMemoryWarningsAddendum(t *testing.T) {
	repo, _ := rmGitRepo(t)
	_, _, warnings := rmSetPaths(t)
	line, err := json.Marshal(map[string]any{"ts": time.Now().UTC().Format(time.RFC3339)})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(warnings, append(line, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}

	res := revertMemoryHandle("SessionStart", "", nil, rmStartInput(t, repo))
	if !strings.Contains(res.Message, "confidence-gate") {
		t.Errorf("expected confidence-gate addendum, got: %q", res.Message)
	}
	if !strings.Contains(res.Message, "1 筆未驗證") {
		t.Errorf("expected count of 1, got: %q", res.Message)
	}
}

func TestRevertMemoryWrongEventIgnored(t *testing.T) {
	res := revertMemoryHandle("Stop", "", nil, "{}")
	if res.Decision != "" || res.Message != "" {
		t.Errorf("non-SessionStart must Allow, got: %+v", res)
	}
}
