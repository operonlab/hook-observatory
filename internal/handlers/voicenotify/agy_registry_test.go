package voicenotify

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Real turn-start / tool-call lines captured from cli-20260706_212800.log.
const (
	realAgyStartLine   = `I0706 21:28:37.153782 15123 server.go:1170] Sending user message to conversation e657e6ba-78f6-4289-8071-2000849fca17 (items=1, media=0)` + "\n"
	realAgyPreToolLine = `I0706 21:28:40.267897 15123 json_hook_caller.go:145] JSON hook "jsonhook__hook-observatory_PreToolUse_0_0": executing command` + "\n"
	realAgyConvUUID    = "e657e6ba-78f6-4289-8071-2000849fca17"
)

func TestExtractAgyConvUUID(t *testing.T) {
	if got := extractAgyConvUUID(realAgyStartLine); got != realAgyConvUUID {
		t.Errorf("extractAgyConvUUID = %q, want %q", got, realAgyConvUUID)
	}
	if got := extractAgyConvUUID("no marker here"); got != "" {
		t.Errorf("absent marker should yield empty, got %q", got)
	}
}

func TestAgyLogBusyPath(t *testing.T) {
	dir := withTempRegistry(t)
	got := agyLogBusyPath("/Users/x/.gemini/antigravity-cli/log/cli-20260706_212800.log")
	want := filepath.Join(dir, "agy-log-"+tail8("cli-20260706_212800")+".json")
	if got != want {
		t.Errorf("agyLogBusyPath = %s, want %s", got, want)
	}
}

// TestAgyBusyWindow drives the same onLine dispatch agyWatchLoop uses, over a
// real captured turn (start → tool call → stop), asserting the busy entry opens
// on the start marker (with the conversation uuid as session_id) and is deleted
// on the Stop marker.
func TestAgyBusyWindow(t *testing.T) {
	dir := withTempRegistry(t)
	logPath := writeTmp(t, "") // gives us a path; content written below
	busyPath := agyLogBusyPath(logPath)

	var curUUID string
	onLine := func(line string) {
		switch {
		case strings.Contains(line, agyStartMarker):
			curUUID = extractAgyConvUUID(line)
			writeLogBusy(agyLogBusyPath(logPath), "agy", curUUID)
		case strings.Contains(line, agyPreToolMarker):
			writeLogBusy(agyLogBusyPath(logPath), "agy", curUUID)
		case strings.Contains(line, agyStopMarker):
			deleteLogBusy(agyLogBusyPath(logPath))
		}
	}

	// Turn start → busy with conversation uuid.
	onLine(realAgyStartLine)
	rec := readRec(t, busyPath)
	if rec["state"] != "busy" || rec["session_id"] != realAgyConvUUID {
		t.Fatalf("start marker should open busy with uuid, got %v", rec)
	}
	if rec["cli"] != "agy" {
		t.Fatalf("cli = %v, want agy", rec["cli"])
	}

	// Tool call → still busy (heartbeat refresh keeps the same uuid).
	onLine(realAgyPreToolLine)
	rec = readRec(t, busyPath)
	if rec["state"] != "busy" || rec["session_id"] != realAgyConvUUID {
		t.Fatalf("pretool should keep busy+uuid, got %v", rec)
	}

	// Turn end → entry deleted (busy-window-only).
	onLine(realAgyStopLine)
	if _, err := os.Stat(busyPath); !os.IsNotExist(err) {
		t.Fatalf("stop marker should delete busy entry, stat err=%v", err)
	}
	_ = dir
}
