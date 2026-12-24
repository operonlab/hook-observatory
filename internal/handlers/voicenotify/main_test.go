package voicenotify

import (
	"os"
	"path/filepath"
	"testing"
)

// TestMain points debugLog at a throwaway file: without it every test run
// appended lines to the live /tmp/voice-notify.log the owner reads outcomes
// from.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "voicenotify-test")
	if err != nil {
		panic("voicenotify tests need an isolated log: " + err.Error())
	}
	os.Setenv("VOICE_NOTIFY_LOG", filepath.Join(dir, "voice-notify.log"))

	code := m.Run()

	os.RemoveAll(dir)
	os.Exit(code)
}
