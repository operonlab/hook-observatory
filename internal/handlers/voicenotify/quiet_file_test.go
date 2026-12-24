package voicenotify

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// withQuietFile sets the package-level path to a temp file under dir, writes
// content into it, and returns a restore func. Passing content="" creates the
// file but leaves it empty (indefinite-silence case).
func withQuietFile(t *testing.T, dir, content string) (restore func()) {
	t.Helper()
	p := filepath.Join(dir, "tts")
	if content == "" {
		if err := os.WriteFile(p, []byte{}, 0o644); err != nil {
			t.Fatalf("withQuietFile: write empty file: %v", err)
		}
	} else {
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatalf("withQuietFile: write file: %v", err)
		}
	}
	orig := ttsQuietFilePath
	ttsQuietFilePath = p
	return func() { ttsQuietFilePath = orig }
}

func TestTtsQuietFile_Absent(t *testing.T) {
	// File does not exist → hook must NOT be silenced.
	dir := t.TempDir()
	orig := ttsQuietFilePath
	ttsQuietFilePath = filepath.Join(dir, "tts") // path that does not exist
	defer func() { ttsQuietFilePath = orig }()

	if TtsQuietFileSilenced() {
		t.Error("absent quiet-file must not trigger silence")
	}
}

func TestTtsQuietFile_Empty(t *testing.T) {
	// Empty file → indefinite silence.
	restore := withQuietFile(t, t.TempDir(), "")
	defer restore()

	if !TtsQuietFileSilenced() {
		t.Error("empty quiet-file must trigger indefinite silence")
	}
}

func TestTtsQuietFile_NotYetExpired(t *testing.T) {
	// RFC3339 timestamp in the future → silenced.
	until := time.Now().Add(2 * time.Hour).Format(time.RFC3339)
	restore := withQuietFile(t, t.TempDir(), until)
	defer restore()

	if !TtsQuietFileSilenced() {
		t.Errorf("future timestamp %q must trigger silence", until)
	}
}

func TestTtsQuietFile_AlreadyExpired(t *testing.T) {
	// RFC3339 timestamp in the past → not silenced.
	until := time.Now().Add(-1 * time.Second).Format(time.RFC3339)
	restore := withQuietFile(t, t.TempDir(), until)
	defer restore()

	if TtsQuietFileSilenced() {
		t.Errorf("expired timestamp %q must not trigger silence", until)
	}
}

func TestTtsQuietFile_BadFormat(t *testing.T) {
	// Unrecognised content → fail-open (not silenced).
	restore := withQuietFile(t, t.TempDir(), "definitely-not-a-timestamp\n")
	defer restore()

	if TtsQuietFileSilenced() {
		t.Error("bad-format quiet-file must not trigger silence (fail-open)")
	}
}

// TestNotifySilenced_QuietFileIntegration verifies that NotifySilenced() picks
// up the quiet-file path via the OR chain (no env vars set).
func TestNotifySilenced_QuietFileIntegration(t *testing.T) {
	t.Setenv("CLAUDE_VOICE", "")
	t.Setenv("CMUX_NO_NOTIFY", "")

	restore := withQuietFile(t, t.TempDir(), "")
	defer restore()

	if !NotifySilenced() {
		t.Error("NotifySilenced must return true when quiet-file is present and empty")
	}
}
