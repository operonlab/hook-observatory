package handlers

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/joneshong/hook-observatory/internal/core"
)

func init() {
	core.Register("PreToolUse", core.Entry{
		Matcher:    "Bash",
		Handler:    verifyCommitHandle,
		Critical:   true,
		ModuleName: "safety",
	})
}

// var, not const, so the test binary can point it at a throwaway path. The
// tests write and remove this marker; against the real path they delete the
// operator's live gate marker mid-session, which reads as "the gate is broken"
// and invites a --no-verify bypass. See TestMain in verify_commit_test.go.
var vcMarker = "/tmp/.claude-verified"

// Bounded so a slow or wedged repo degrades to "cannot tell" rather than
// stalling the hook. secret_scan runs git in this same position.
const vcGitTimeout = 5 * time.Second

// reCommitGate must survive the forms that put something between `git` and
// `commit`. The previous `git commit` literal missed `git -C <path> commit`,
// `git -c k=v commit` and even a double space — those did not fail the gate,
// they never reached it (measured 2026-08-21). commit_ledger.go carries the
// same note for the same reason.
//
// merge / revert / cherry-pick joined the list on 2026-08-26: each writes a
// commit without the word `commit` appearing anywhere, so all three walked
// straight past a gate whose whole job is to stand in front of commits. Found
// while auditing a merge this gate had let through.
//
// What they actually put at risk is narrower than it first looks — a merge can
// only carry content that was committed elsewhere, and that content met the
// gate on its way in. The exposure is conflict resolution: bytes that exist in
// no prior commit, authored during the merge, landing on the branch unverified.
// revert and cherry-pick are here for the same reason (both can stop for
// conflicts and both finish by writing a commit).
//
// The subcommand must be followed by whitespace or end-of-string, not just a
// `\b`. `\b` fires at any word/non-word boundary, so it also matched between
// `merge` and the `-` of `merge-base` — a read-only query — and blocked
// `git -C /x merge-base --is-ancestor a b` in a live session (2026-09-14).
//
// Whitespace-or-end alone (`\s|$`) went too far the other way: a subcommand
// glued straight to a shell metacharacter — `git commit;echo x`,
// `git commit&&git push` — stopped matching too, since `;` and `&` are
// neither whitespace nor end-of-string. `\b` had caught those by accident.
// `[^\w-]` closes that back up (any non-word, non-hyphen character, or
// end-of-string) while still excluding `-`, which is what keeps `merge-base`
// and `commit-tree` out.
//
// Trade-off taken knowingly: this still does not match `git commit-tree`,
// same as the whitespace-only version. commit-tree writes a real commit
// object, but not onto any ref by itself — a dangling object nothing points
// at is not unverified content on a branch, matching the exposure model
// above. Closing that plumbing path (and the matching `update-ref` / `branch
// -f` path, neither of which this gate has ever covered) is out of scope here.
var reCommitGate = regexp.MustCompile(`git(\s+-[cC]\s+\S+)*\s+(commit|merge|revert|cherry-pick)([^\w-]|$)|gh\s+pr\s+create\b`)

// reNoCommitForm matches the invocations of those three that finish without
// writing anything: aborting, quitting, skipping, staging-only, or a fast-forward
// that by definition introduces no new commit.
//
// The flag must sit immediately after the subcommand. Allowing it anywhere in
// the string would rebuild the hole removed on 2026-08-21, where a phrase inside
// a message decided the gate: `git merge -m "fix --abort handling" topic` would
// read as an abort and sail through. Anchoring to the position means a flag
// quoted inside a message cannot be mistaken for one that was actually passed.
//
// It is anchored (`^`) and applied to each gated invocation separately — see
// vcOnlyNoCommitForms. Matched anywhere in the command, one harmless
// `git merge --abort` exempted the whole string, so `git merge --abort && git
// commit -m x` committed with no marker (found 2026-09-21). The global options
// mirror reCommitGate: `git -C <path> merge --no-commit` is the same form.
var reNoCommitForm = regexp.MustCompile(`^git(\s+-[cC]\s+\S+)*\s+(merge|revert|cherry-pick)\s+--(abort|quit|skip|no-commit|ff-only|squash)\b`)

// vcOnlyNoCommitForms reports whether every gated invocation in command is one
// that writes nothing. A single invocation that could write a commit keeps the
// whole command behind the gate.
func vcOnlyNoCommitForms(command string) bool {
	locs := reCommitGate.FindAllStringIndex(command, -1)
	for _, loc := range locs {
		if !reNoCommitForm.MatchString(command[loc[0]:]) {
			return false
		}
	}
	return len(locs) > 0
}

// verifyCommitHandle is the Go port of handlers/verify_commit.py.
//
// Gates `git commit` and `gh pr create` with a matching content receipt first,
// then the legacy /tmp/.claude-verified marker.
func verifyCommitHandle(_, toolName string, toolInput map[string]any, rawInput string) core.HookResult {
	if toolName != "Bash" {
		return core.Allow()
	}

	command, _ := toolInput["command"].(string)
	// Forms like `git merge --abort` write nothing, so there is nothing to have
	// verified. Blocking them would make the gate an obstacle to cleaning up
	// after a failed merge, which is when it is least welcome.
	command, gated := vcGatedCommand(command)
	if !gated {
		return core.Allow()
	}

	// There used to be a branch here that approved outright whenever the command
	// text contained `touch /tmp/.claude-verified`, so that `touch … && git
	// commit` would not be blocked for a marker that the same command was about
	// to create. It approved on the shape of the string and nothing else: the
	// phrase inside a commit message, inside a shell comment, or attached to a
	// different filename all passed, and the marker never had to exist.
	//
	// Removed 2026-08-21 after confirming in a live session that the two-call
	// path works — touch in one tool call, a bare commit in the next — so the
	// branch was not load-bearing.
	receiptNote := ""
	if vcHasReceipts() {
		repos, ok := vcGatedRepos(command, rawInput)
		if !ok {
			receiptNote = "\n收據無法判定這條指令寫入哪個 repo（多個 -C 或非開頭的 cd），改用 marker 或拆成單獨一條指令。"
		} else {
			type matched struct{ top, key string }
			var matches []matched
			allMatch := true
			for _, repo := range repos {
				toplevel, _, key, keyErr := vcReceiptKey(repo)
				if keyErr != nil {
					receiptNote = "\n收據無法計算：" + keyErr.Error()
					allMatch = false
					continue
				}
				if _, statErr := os.Stat(filepath.Join(vcReceiptDir, key)); statErr != nil {
					if vcStaleReceiptFor(toplevel) {
						receiptNote = "\n此 worktree 有收據，但 HEAD 或已追蹤檔案在產生收據後已變更。"
					}
					allMatch = false
					continue
				}
				matches = append(matches, matched{toplevel, key})
			}
			// len guard: an empty target list must never read as "all matched".
			if allMatch && len(matches) > 0 {
				// The commit moves HEAD and retires these keys; keep them for retries.
				for _, m := range matches {
					vcGCReceipts(m.top, m.key)
				}
				return core.Approve()
			}
		}
	}

	info, err := os.Stat(vcMarker)
	if err != nil {
		// No marker → block with instructions
		return core.Block(
			"⚠️ VERIFICATION GATE: commit/PR 前必須先驗證。\n" +
				"1. 執行測試、build、lint 等驗證命令\n" +
				"2. 確認全部通過\n" +
				"3. 執行: claude-verify <repo>（執行 ~/.claude/hooks/hook-observatory --verify-mark <repo>；touch /tmp/.claude-verified 仍可使用）\n" +
				"4. 重新嘗試 commit" + receiptNote,
		)
	}

	// The marker proves someone signed off at some point. It does not prove the
	// tree still looks the way it did then — touch, edit, commit would sail
	// through. Owner decision 2026-08-21: treat the marker as machine evidence
	// rather than a human signature, so the gate derives that second half
	// itself instead of asking anyone to attest to it.
	if stale, detail := vcEditedSinceMark(info.ModTime(), command, rawInput); stale {
		_ = os.Remove(vcMarker)
		return core.Block(
			"⚠️ VERIFICATION GATE: 驗證後檔案又被改過，這次驗證不再對應現在的內容。\n" +
				detail + "\n" +
				"重跑驗證 → touch /tmp/.claude-verified → 再 commit",
		)
	}

	_ = os.Remove(vcMarker) // fail-open: ignore remove error
	return core.Approve()
}

// vcEditedSinceMark reports whether a tracked file changed after the marker was
// written. Untracked files are ignored: they are usually build output, and they
// are not what a commit is about to record.
//
// Returns false whenever it cannot tell — no repo, git unavailable, timeout.
// Blocking a commit on a measurement that did not happen is the worse failure
// here, so "could not determine" reads as "do not block" and says nothing.
func vcEditedSinceMark(markedAt time.Time, command, rawInput string) (bool, string) {
	var newer []string
	for _, repo := range vcCommitRepos(command, rawInput) {
		newer = append(newer, vcEditedIn(repo, markedAt)...)
	}
	if len(newer) == 0 {
		return false, ""
	}

	shown := newer
	if len(shown) > 5 {
		shown = shown[:5]
	}
	detail := fmt.Sprintf("驗證於 %s，之後這 %d 個檔案被改過：\n  %s",
		markedAt.Format("15:04:05"), len(newer), strings.Join(shown, "\n  "))
	if len(newer) > len(shown) {
		detail += fmt.Sprintf("\n  … 另有 %d 個", len(newer)-len(shown))
	}
	return true, detail
}

func vcEditedIn(repo string, markedAt time.Time) (newer []string) {
	if repo == "" {
		return nil
	}
	r := core.RunCmd([]string{"git", "status", "--porcelain"}, "", vcGitTimeout, repo)
	if r == nil || r.ExitCode != 0 {
		return nil
	}
	for _, line := range strings.Split(r.Stdout, "\n") {
		if len(line) < 4 || strings.HasPrefix(line, "??") {
			continue
		}
		path := strings.TrimSpace(line[3:])
		// Renames arrive as `old -> new`; the new path is the one on disk.
		if i := strings.Index(path, " -> "); i >= 0 {
			path = path[i+4:]
		}
		path = strings.Trim(path, `"`)
		fi, statErr := os.Stat(filepath.Join(repo, path))
		if statErr != nil {
			continue // deleted, or outside the worktree — nothing to compare
		}
		if fi.ModTime().After(markedAt) {
			newer = append(newer, path)
		}
	}
	return newer
}
