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

// egFixture builds a throwaway ~/.claude checkout with one staged file, and
// points egHomeDir at it for the duration of the test. Nothing here touches the
// operator's real tree: this gate reads a receipt and blocks commits, and a test
// that ran against live state would block the session that is running it.
func egFixture(t *testing.T, staged string) (home, repo string) {
	t.Helper()
	home = t.TempDir()
	repo = filepath.Join(home, ".claude")
	if err := os.MkdirAll(filepath.Join(repo, filepath.Dir(staged)), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"init", "-q"},
		{"config", "user.email", "t@example.com"},
		{"config", "user.name", "t"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	if err := os.WriteFile(filepath.Join(repo, staged), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	add := exec.Command("git", "add", staged)
	add.Dir = repo
	if out, err := add.CombinedOutput(); err != nil {
		t.Fatalf("git add: %v\n%s", err, out)
	}

	prev := egHomeDir
	egHomeDir = func() (string, error) { return home, nil }
	t.Cleanup(func() { egHomeDir = prev })
	return home, repo
}

func egWriteReceipt(t *testing.T, home string, at time.Time) {
	t.Helper()
	p := filepath.Join(home, egReceiptRel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(map[string]any{"at": float64(at.Unix()), "evals": 6})
	if err := os.WriteFile(p, raw, 0o644); err != nil {
		t.Fatal(err)
	}
}

func egCall(repo string) (blocked bool, reason string) {
	res := evalGateHandle("PreToolUse", "Bash",
		map[string]any{"command": "git commit -m x"},
		`{"cwd":"`+repo+`"}`)
	return res.IsBlock(), res.Reason
}

func TestEvalGateBlocksWithoutReceipt(t *testing.T) {
	// The state a fresh machine is in. Nothing has ever proven the gates work,
	// and a commit touching them is exactly when that matters.
	_, repo := egFixture(t, "rules/coding-discipline.md")
	blocked, reason := egCall(repo)
	if !blocked {
		t.Fatal("missing receipt must block")
	}
	// Asserting on the specific branch, not just "it blocked". Both block paths
	// mention eval_run.py, and disabling the no-receipt branch still ends in a
	// block — the zero time it falls through with is older than every file, so
	// the staleness branch catches it and the test cannot tell the two apart. A
	// mutation probe on 2026-09-01 walked straight through the looser assertion.
	if !strings.Contains(reason, "找不到 eval 通過紀錄") {
		t.Errorf("must block on the missing-receipt branch, got: %q", reason)
	}
}

func TestEvalGateBlocksWhenRuleEditedAfterReceipt(t *testing.T) {
	// The case the gate exists for: the suite passed, then a rule changed, so
	// what passed is no longer what is being committed.
	home, repo := egFixture(t, "rules/bash-safety.md")
	egWriteReceipt(t, home, time.Now().Add(-time.Hour))
	blocked, reason := egCall(repo)
	if !blocked {
		t.Fatal("rule newer than receipt must block")
	}
	if !strings.Contains(reason, "rules/bash-safety.md") {
		t.Errorf("block must name the stale file, got: %q", reason)
	}
}

func TestEvalGateAllowsWhenReceiptIsNewer(t *testing.T) {
	home, repo := egFixture(t, "rules/bash-safety.md")
	egWriteReceipt(t, home, time.Now().Add(time.Minute))
	if blocked, reason := egCall(repo); blocked {
		t.Errorf("receipt newer than the file must allow, got block: %q", reason)
	}
}

func TestEvalGateIgnoresUncoveredPaths(t *testing.T) {
	// The suite says nothing about agents/, so neither does this gate. A gate
	// that fires on everything gets routed around.
	_, repo := egFixture(t, "agents/worker.md")
	if blocked, reason := egCall(repo); blocked {
		t.Errorf("uncovered path must allow even with no receipt, got: %q", reason)
	}
}

func TestEvalGateIgnoresOtherRepos(t *testing.T) {
	// ~/workshop has a scripts/ too. Only the ~/.claude checkout is in scope.
	home := t.TempDir()
	other := filepath.Join(home, "workshop")
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatal(err)
	}
	prev := egHomeDir
	egHomeDir = func() (string, error) { return home, nil }
	t.Cleanup(func() { egHomeDir = prev })

	if blocked, reason := egCall(other); blocked {
		t.Errorf("commit outside ~/.claude must allow, got: %q", reason)
	}
}

func TestEvalGateIgnoresNonCommitCommands(t *testing.T) {
	_, repo := egFixture(t, "rules/coding-discipline.md")
	for _, cmd := range []string{"ls -la", "git status", "git merge --abort"} {
		res := evalGateHandle("PreToolUse", "Bash",
			map[string]any{"command": cmd}, `{"cwd":"`+repo+`"}`)
		if res.IsBlock() {
			t.Errorf("%q must not be gated, got: %q", cmd, res.Reason)
		}
	}
}

func TestEvalGateAllowsWhenGitCannotBeRead(t *testing.T) {
	// Fail-open, matching verify_commit: blocking a commit over a measurement
	// that never happened is the worse failure. The directory is not a repo, so
	// `git diff --cached` fails and the gate has nothing to stand on.
	home := t.TempDir()
	repo := filepath.Join(home, ".claude")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	prev := egHomeDir
	egHomeDir = func() (string, error) { return home, nil }
	t.Cleanup(func() { egHomeDir = prev })

	if blocked, reason := egCall(repo); blocked {
		t.Errorf("unreadable git state must allow, got: %q", reason)
	}
}

func TestEvalGateIgnoresTextThatCannotRun(t *testing.T) {
	_, repo := egFixture(t, "rules/coding-discipline.md")
	run := func(cmd string) bool {
		return evalGateHandle("PreToolUse", "Bash", map[string]any{"command": cmd}, `{"cwd":"`+repo+`"}`).IsBlock()
	}
	for _, cmd := range []string{
		"grep -n 'git commit' notes.md",
		"grep -n 'git commit' notes.md; echo 'git merge'",
		"git merge --quit; git merge --quit",
		"git merge --quit; git log --grep='git commit'",
	} {
		if run(cmd) {
			t.Errorf("nothing here writes a commit: %q", cmd)
		}
	}
	if cmd := "grep -n 'git commit' notes.md; git commit -m x"; !run(cmd) {
		t.Errorf("commit must reach the eval gate: %q", cmd)
	}
}

func TestEvalGateNoCommitFormDoesNotCoverAChainedCommit(t *testing.T) {
	// verify_commit closed this on 2026-09-21; eval_gate kept the old test.
	_, repo := egFixture(t, "rules/coding-discipline.md")
	for _, cmd := range []string{
		"git merge --abort && git commit -m x",
		"git merge --abort; git merge topic",
		"git cherry-pick --skip || git cherry-pick abc1234",
	} {
		res := evalGateHandle("PreToolUse", "Bash", map[string]any{"command": cmd}, `{"cwd":"`+repo+`"}`)
		if !res.IsBlock() || !strings.Contains(res.Reason, "EVAL GATE") {
			t.Errorf("a chained commit must reach the eval gate: %q", cmd)
		}
	}
}

func TestEvalGateReadsTheRepoTheCommitIsIn(t *testing.T) {
	// The first -C in the command may belong to a look at some other repo.
	_, repo := egFixture(t, "rules/coding-discipline.md")
	other := t.TempDir()
	run := func(cmd, cwd string) bool {
		return evalGateHandle("PreToolUse", "Bash", map[string]any{"command": cmd}, `{"cwd":"`+cwd+`"}`).IsBlock()
	}
	for _, cmd := range []string{
		"git -C " + other + " log -1; git commit -m x",
		"git -C " + other + " commit -m y; git -C " + repo + " commit -m x",
	} {
		if !run(cmd, repo) {
			t.Errorf("commit in the covered repo must reach the eval gate: %q", cmd)
		}
	}
	if cmd := "git -C " + repo + " log -1; git commit -m x"; run(cmd, other) {
		t.Errorf("commit elsewhere must not reach the eval gate: %q", cmd)
	}
}
