package handlers

import (
	"encoding/json"

	"github.com/joneshong/hook-observatory/internal/core"
)

// noticeSessionID is the session whose pane a notice is shown in: the Claude
// Code session in the environment when there is one, else the payload's
// session_id, else "".
//
// It exists so every Notice with a Delta reads the id the same way. The id is
// what keeps a handler's repeat firings inside one session from resetting the
// delta baseline — SessionStart alone fires on startup, resume and compact, and
// without this each of those would silently make the next one say "unchanged".
//
// The environment wins because that is where the notice goes: the sink files a
// notice under core.ClaudeSessionID(). A child CLI started from a session (Codex,
// a headless claude) inherits that id and runs these hooks under a session_id
// of its own, new on every run; keyed on the payload, each run counted as a
// first time and the parent's pane got the PM candidate line on every one of
// them — 63 times in one session on 2026-10-09.
//
// An empty result is the documented fallback, not an error: NoticeDelta then
// advances the baseline every call, which is the pre-guard behaviour.
func noticeSessionID(rawInput string) string {
	if id := core.ClaudeSessionID(); id != "" {
		return id
	}
	if rawInput == "" {
		return ""
	}
	var payload map[string]any
	if json.Unmarshal([]byte(rawInput), &payload) != nil {
		return ""
	}
	id, _ := payload["session_id"].(string)
	return id
}
