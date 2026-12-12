package handlers

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// Heartbeat text is cut to fit the agents topic. Cutting by byte splits a
// multi-byte character, and the JSON encoder then sends U+FFFD in its place.
func TestSessionChannelHeartbeatTextStaysValidUTF8(t *testing.T) {
	long := strings.Repeat("碰撞🙂", 60)

	cases := map[string]string{
		"tool":     sessionChannelToolText("Bash", "echo "+long),
		"snapshot": sessionChannelSnapshotText(map[string]any{"cli": "claude", "role": "main", "task": long}, "heartbeat"),
		"trunc":    sessionChannelTrunc(long, 10),
		"preview":  sessionChannelToolPreview("Bash", map[string]any{"command": "echo " + long}),
		// 44 bytes of 3-byte characters before ".md": a 47-byte tail cut lands mid-character.
		"path": sessionChannelToolPreview("Read", map[string]any{"file_path": "/data/" + strings.Repeat("中", 30) + ".md"}),
	}
	for name, text := range cases {
		if !utf8.ValidString(text) {
			t.Errorf("%s: invalid UTF-8 after truncation: %q", name, text)
		}
		if strings.ContainsRune(text, utf8.RuneError) {
			t.Errorf("%s: replacement character in %q", name, text)
		}
	}
}

func TestSessionChannelHeartbeatTextKeepsItsLimits(t *testing.T) {
	if got := sessionChannelToolText("Bash", strings.Repeat("x", 200)); got != "Bash "+strings.Repeat("x", 72)+"..." {
		t.Errorf("ASCII tool text: got %q", got)
	}
	if got := utf8.RuneCountInString(sessionChannelToolText("Bash", strings.Repeat("中", 200))); got != 80 {
		t.Errorf("CJK tool text: %d characters, want 80", got)
	}
	if got := sessionChannelTrunc(strings.Repeat("中", 20), 10); got != strings.Repeat("中", 10)+"…" {
		t.Errorf("trunc: got %q", got)
	}
	task := sessionChannelSnapshotText(map[string]any{"task": strings.Repeat("中", 100)}, "heartbeat")
	if got := utf8.RuneCountInString(task); got != 48 {
		t.Errorf("snapshot task: %d characters, want 48", got)
	}
}
