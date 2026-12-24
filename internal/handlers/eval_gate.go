package handlers

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/joneshong/hook-observatory/internal/core"
)

// eval_gate.go — PreToolUse handler.
//
// The chokepoint for ~/.claude/evals/gates.json. That suite proves each gate in
// scripts/ still catches the defect it was written for; without something
// standing in front of a commit, running it is a thing one remembers to do, and
// a check nobody is forced to run is an SDK, not a gate.
//
// It does not run the suite here. Each eval mutates a real file and restores it,
// and doing that in the seconds before a commit means a crash mid-probe leaves a
// doctored rule in the tree the commit is about to record. So the suite writes a
// receipt when it passes, and this reads it: were the gates exercised after the
// files under them last changed?
//
// Scope is deliberately narrow — only commits in the ~/.claude checkout, and only
// when the staged set touches something the suite actually covers.
func init() {
	core.Register("PreToolUse", core.Entry{
		Matcher: "Bash",
		Handler: evalGateHandle,
		// Critical, so it shares phase 1 with verify_commit rather than being the
		// handler a busy turn's 5s budget quietly drops. Both may block; the
		// dispatcher concatenates reasons, so the operator sees both at once.
		Critical:   true,
		ModuleName: "safety",
	})
}

const egGitTimeout = 5 * time.Second

// var, not a direct os.UserHomeDir() call, so tests can point the whole gate at
// a throwaway tree. Same reason vcMarker is a var: a test that runs against the
// real ~/.claude reads and writes the operator's live state mid-session.
var egHomeDir = func() (string, error) { return os.UserHomeDir() }

// egReceiptRel is where eval_run.py files a clean sweep. Under data/, which is
// gitignored: it records what happened on this machine, not what the commit says.
const egReceiptRel = ".claude/data/eval/last-pass.json"

// egCoveredPrefixes are the paths the suite has something to say about. scripts/
// is here because the gates themselves live there — editing a gate is exactly
// when you want to know it still catches things.
var egCoveredPrefixes = []string{"rules/", "hooks/", "scripts/", "references/", "CLAUDE.md"}

func evalGateHandle(_, toolName string, toolInput map[string]any, rawInput string) core.HookResult {
	if toolName != "Bash" {
		return core.Allow()
	}
	command, _ := toolInput["command"].(string)
	command, gated := vcGatedCommand(command)
	if !gated {
		return core.Allow()
	}

	home, err := egHomeDir()
	if err != nil {
		return core.Allow()
	}
	claudeDir := filepath.Join(home, ".claude")
	for _, repo := range vcCommitRepos(command, rawInput) {
		// Only this checkout has rules/ and hooks/ under those names. A commit in
		// another repo staging a file called rules/foo.md is not what this guards.
		if repo != claudeDir && !strings.HasPrefix(repo, claudeDir+string(os.PathSeparator)) {
			continue
		}
		if result := egCheckRepo(home, repo); result.IsBlock() {
			return result
		}
	}
	return core.Allow()
}

func egCheckRepo(home, repo string) core.HookResult {
	staged := egStagedCovered(repo)
	if len(staged) == 0 {
		return core.Allow()
	}

	receiptAt, ok := egReceiptTime(filepath.Join(home, egReceiptRel))
	if !ok {
		return core.Block(
			"⚠️ EVAL GATE: 這次 commit 動到 " + strings.Join(egTrim(staged), ", ") +
				"，但找不到 eval 通過紀錄。\n" +
				"跑一次：~/.local/bin/python3 ~/.claude/scripts/eval_run.py\n" +
				"（用 touch 的 marker 已被消耗要重新 touch；claude-verify 的收據不會被消耗，內容沒變就直接重試）",
		)
	}

	stale := egChangedSince(repo, staged, receiptAt)
	if len(stale) == 0 {
		return core.Allow()
	}
	return core.Block(fmt.Sprintf(
		"⚠️ EVAL GATE: eval 於 %s 通過，之後這 %d 個受涵蓋的檔案又被改過：\n  %s\n"+
			"重跑：~/.local/bin/python3 ~/.claude/scripts/eval_run.py\n"+
			"（用 touch 的 marker 已被消耗要重新 touch；claude-verify 的收據不會被消耗，內容沒變就直接重試）",
		receiptAt.Format("15:04:05"), len(stale), strings.Join(egTrim(stale), "\n  ")))
}

// egStagedCovered lists staged paths that the eval suite covers.
//
// Returns nothing whenever it cannot tell — no git, timeout, not a repo.
// Blocking a commit over a measurement that never happened is the worse failure,
// so "could not determine" reads as "do not block", matching verify_commit.
func egStagedCovered(repo string) []string {
	r := core.RunCmd([]string{"git", "diff", "--cached", "--name-only"}, "", egGitTimeout, repo)
	if r == nil || r.ExitCode != 0 {
		return nil
	}
	var out []string
	for _, path := range strings.Split(r.Stdout, "\n") {
		path = strings.TrimSpace(path)
		if path == "" {
			continue
		}
		for _, p := range egCoveredPrefixes {
			if strings.HasPrefix(path, p) {
				out = append(out, path)
				break
			}
		}
	}
	return out
}

// egChangedSince returns those paths whose file on disk is newer than the receipt.
// A path that cannot be stat'd is skipped rather than assumed stale — a staged
// deletion has no file to compare, and there is nothing for the suite to check.
func egChangedSince(repo string, paths []string, at time.Time) []string {
	var out []string
	for _, path := range paths {
		fi, err := os.Stat(filepath.Join(repo, path))
		if err != nil {
			continue
		}
		if fi.ModTime().After(at) {
			out = append(out, path)
		}
	}
	return out
}

func egReceiptTime(path string) (time.Time, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return time.Time{}, false
	}
	var rec struct {
		At float64 `json:"at"`
	}
	if json.Unmarshal(raw, &rec) != nil || rec.At <= 0 {
		return time.Time{}, false
	}
	return time.Unix(int64(rec.At), 0), true
}

// egTrim caps a path list so a wide refactor does not push the real instruction
// off the top of a terminal.
func egTrim(paths []string) []string {
	if len(paths) <= 5 {
		return paths
	}
	return append(append([]string{}, paths[:5]...),
		fmt.Sprintf("… 另有 %d 個", len(paths)-5))
}
