package core

import (
	"os"
	"testing"
)

// TestMain gives the whole package test binary a throwaway HOME.
//
// DispatchDialect appends a handler_timing line to the spool for every handler
// it invokes (timing.go), and the spool path is HOME-derived — without this,
// running the dispatcher tests would append test noise to the developer's real
// ~/.hook-observatory/spool/events.jsonl. Failing to isolate is fatal rather
// than silent, because the fallback is writing to that live file.
func TestMain(m *testing.M) {
	home, err := os.MkdirTemp("", "hook-observatory-core")
	if err != nil {
		panic("core tests need an isolated HOME: " + err.Error())
	}
	os.Setenv("HOME", home)
	// Claude Code sets HOOK_NOTICES_SINK for its sessions, so a test run from one
	// would route every notice to a file; tests that want the sink set it themselves.
	os.Unsetenv("HOOK_NOTICES_SINK")

	code := m.Run()

	os.RemoveAll(home)
	os.Exit(code)
}
