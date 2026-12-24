package handlers

// time_anchor.go — inject the current Asia/Taipei time on every prompt.
//
// The date in Claude Code's system prompt is fixed when the session starts, and
// sessions here stay open for days, so "today" / "yesterday" drift silently.
// One line per turn (~25 tokens) is the only always-on injection; everything
// else stays conditional. Pattern from walkpod1007's Life-OS hook layer
// (12/7 talk, public notes page "hook 送進什麼"); that hook is not in their repos.

import (
	"fmt"
	"time"

	"github.com/joneshong/hook-observatory/internal/core"
)

func init() {
	core.Register("UserPromptSubmit", core.Entry{
		Matcher:    "",
		Handler:    timeAnchorUserPrompt,
		Critical:   false,
		Parallel:   true,       // reads the clock and time zone only, writes nothing
		ModuleName: "external", // memory-layer injection, switched with recall (handler budget)
	})
}

// timeAnchorNow is swapped in tests.
var timeAnchorNow = time.Now

var timeAnchorWeekday = [...]string{"週日", "週一", "週二", "週三", "週四", "週五", "週六"}

// timeAnchorZone falls back to a fixed +08:00 when the tz database is missing;
// Taipei has no DST, so the fallback prints the same wall-clock time.
func timeAnchorZone() *time.Location {
	if loc, err := time.LoadLocation("Asia/Taipei"); err == nil {
		return loc
	}
	return time.FixedZone("Asia/Taipei", 8*3600)
}

func timeAnchorUserPrompt(eventType, _ string, _ map[string]any, _ string) core.HookResult {
	if eventType != "UserPromptSubmit" {
		return core.Allow()
	}
	now := timeAnchorNow().In(timeAnchorZone())
	return core.TextResult(fmt.Sprintf("現在時刻：%s（%s）%s Asia/Taipei",
		now.Format("2006-01-02"), timeAnchorWeekday[now.Weekday()], now.Format("15:04")))
}
