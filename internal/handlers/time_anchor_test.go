package handlers

import (
	"strings"
	"testing"
	"time"
)

// A session can stay open for days; the date in the system prompt is frozen at
// session start, so the only reliable "now" is the one injected every turn.
func TestTimeAnchorInjectsTaipeiNowEveryTurn(t *testing.T) {
	old := timeAnchorNow
	defer func() { timeAnchorNow = old }()

	cases := []struct {
		utc  time.Time
		want string
	}{
		// 2026-12-07 13:05 UTC = 21:05 Monday in Taipei
		{time.Date(2026, 12, 7, 13, 5, 0, 0, time.UTC), "現在時刻：2026-12-07（週一）21:05 Asia/Taipei"},
		// crosses midnight: 2026-02-28 16:30 UTC = 2026-03-01 00:30 Sunday in Taipei
		{time.Date(2026, 2, 28, 16, 30, 0, 0, time.UTC), "現在時刻：2026-03-01（週日）00:30 Asia/Taipei"},
	}
	for _, tc := range cases {
		timeAnchorNow = func() time.Time { return tc.utc }
		res := timeAnchorUserPrompt("UserPromptSubmit", "", nil, `{"prompt":"x"}`)
		if strings.TrimSpace(res.Text) != tc.want {
			t.Fatalf("got %q, want %q", res.Text, tc.want)
		}
	}
}

func TestTimeAnchorIgnoresOtherEvents(t *testing.T) {
	res := timeAnchorUserPrompt("PostToolUse", "Bash", nil, `{}`)
	if res.Text != "" {
		t.Fatalf("injected on PostToolUse: %q", res.Text)
	}
}
