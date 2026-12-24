package handlers

import (
	"path/filepath"
	"strings"
	"testing"
)

// A child CLI started from a Claude Code session (Codex, a headless claude)
// inherits its CLAUDE_CODE_SESSION_ID and runs the same hooks under its own
// session_id. Its notices land in the parent's pane, so the record of what that
// pane has shown must be the parent's too.
func TestNoticeSessionIDIsThePaneTheNoticeIsShownIn(t *testing.T) {
	t.Setenv("CLAUDE_SESSION_ID", "")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "parent")
	if got := noticeSessionID(`{"session_id":"child-1"}`); got != "parent" {
		t.Fatalf("under a Claude Code session the pane's id wins, got %q", got)
	}
	if got := noticeSessionID(""); got != "parent" {
		t.Fatalf("a payload with no id still belongs to the pane, got %q", got)
	}

	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	if got := noticeSessionID(`{"session_id":"child-1"}`); got != "child-1" {
		t.Fatalf("outside one, the payload's own id, got %q", got)
	}
	if got := noticeSessionID("not json"); got != "" {
		t.Fatalf("neither: empty, got %q", got)
	}
}

func TestPMStopFromChildCLIsNamesTheCandidateOnceInTheParentPane(t *testing.T) {
	origState := pmStateFile
	t.Cleanup(func() { pmStateFile = origState })
	pmStateFile = filepath.Join(t.TempDir(), "state.json")
	pmSaveState(pmStopState(81))
	t.Setenv("PM_AUTOPILOT_REPO", "owner/repo")
	t.Setenv("HOOK_NOTICE_ONCE", t.TempDir())
	t.Setenv("CLAUDE_SESSION_ID", "")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "parent")

	shown := 0
	for _, child := range []string{"codex-1", "codex-2", "codex-3", "parent"} {
		res := pmAutopilotHandle("Stop", "", nil, `{"session_id":"`+child+`"}`)
		if strings.Contains(res.Message, "#81") {
			shown++
		}
	}
	if shown != 1 {
		t.Fatalf("the parent pane should name #81 once across its own and its children's Stops, named it %d times", shown)
	}
}
