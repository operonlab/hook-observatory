package voicenotify

import (
	"os"
	"strings"
	"time"
)

// ttsQuietFilePath is the canonical quiet-file location. Overridden by tests
// via t.TempDir() + the exported setter — never hard-coded in callers.
//
// wsched writes this file (MkdirAll + atomic rename); hook-observatory only
// reads it. Intentional asymmetry: hooks must not modify scheduler state.
var ttsQuietFilePath = os.Getenv("HOME") + "/.claude/data/quiet/tts"

// SetTTSQuietFilePath replaces the path used by TtsQuietFileSilenced. Tests
// call this with a t.TempDir() path so they never touch the real file.
func SetTTSQuietFilePath(p string) {
	ttsQuietFilePath = p
}

// TtsQuietFileSilenced reports whether the TTS quiet-file currently requests
// silence. Rules (fail-open: bad/missing file → NOT silenced):
//
//   - File absent                          → not silenced
//   - File exists, content empty/whitespace → silenced indefinitely
//   - File exists, content is RFC3339/ISO timestamp not yet reached → silenced
//   - File exists, timestamp already passed → not silenced (treat as expired)
//   - File exists, unrecognised content    → not silenced
func TtsQuietFileSilenced() bool {
	data, err := os.ReadFile(ttsQuietFilePath)
	if err != nil {
		// File absent (os.ErrNotExist) or unreadable → not silenced.
		return false
	}

	content := strings.TrimSpace(string(data))
	if content == "" {
		// Empty file → indefinite silence.
		return true
	}

	// Try to parse as RFC3339 / ISO 8601 (time.RFC3339 covers both common forms).
	until, err := time.Parse(time.RFC3339, content)
	if err != nil {
		// Unrecognised format → fail-open, not silenced.
		return false
	}

	return time.Now().Before(until)
}
