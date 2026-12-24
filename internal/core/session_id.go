package core

import (
	"os"
	"strings"
)

// ClaudeSessionID returns the current Claude Code session id, or "" when the
// harness did not supply one.
//
// Seven handlers used to read os.Getenv("CLAUDE_SESSION_ID") directly. The
// harness sets CLAUDE_CODE_SESSION_ID, so every one of those lookups returned
// empty and silently took its fallback branch. The evidence sat in production
// the whole time: ~/.hook-observatory/markers/ held exactly one file,
// `.deckcast-ship-degraded-unknown`, where "unknown" is the fallback literal
// for a missing id.
//
// Consequences differed per caller — plan_impl_gate (renamed plan_impl_notice
// on 2026-09-08; kept here under the name it had at the time) collapsed every session
// onto a single shared marker, session_namer's colour hint returned early and
// did nothing — which is why this is one helper rather than seven edits. It
// lives in core because voicenotify is a separate package and needs it too.
//
// The legacy name is still consulted so a rename in either direction is
// survivable; it costs one lookup and buys a migration window.
func ClaudeSessionID() string {
	if v := strings.TrimSpace(os.Getenv("CLAUDE_CODE_SESSION_ID")); v != "" {
		return v
	}
	return strings.TrimSpace(os.Getenv("CLAUDE_SESSION_ID"))
}
