// session_redact.go — SubagentStop near-real-time secret redaction.
//
// Second, near-instant layer on top of the 02:50 daily full-sweep: a
// subagent transcript can carry a leaked credential from the moment the
// subagent writes it until the next sweep catches it. SubagentStop fires the
// instant a subagent's own transcript file stops being written, so a
// single-file redaction pass there has no write-race with an active writer
// — unlike the *main* session transcript (still writing after this
// subagent stops), which stays on the daily sweep only.
//
// The redaction itself runs in Python (SDK: sdk_client.session_redactor) via
// a detached background process; this handler only parses the event,
// spawns, and returns — it must not block the SubagentStop dispatch path.
package handlers

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/joneshong/hook-observatory/internal/core"
)

func init() {
	// Critical, so no budget skips the redaction, and registered (by file
	// order) ahead of verify_completion, whose checks can take most of the
	// SubagentStop window: this only spawns and returns.
	core.Register("SubagentStop", core.Entry{
		Handler:    sessionRedactHandle,
		ModuleName: "sessionflow",
		Critical:   true,
	})
}

// sessionRedactSpawn launches the redaction wrapper for one transcript path.
// Replaced in tests to assert on the arguments without spawning a real
// process.
var sessionRedactSpawn = func(pythonPath, scriptPath, transcriptPath string) {
	cmd := exec.Command(pythonPath, scriptPath, transcriptPath)
	cmd.Stdin = nil
	cmd.Stdout = nil
	cmd.Stderr = nil
	if err := cmd.Start(); err != nil {
		return
	}
	_ = cmd.Process.Release()
}

// sessionRedactScriptPath returns the wrapper script's canonical path.
func sessionRedactScriptPath() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, "workshop", "scripts", "redact_transcript.py")
}

// sessionRedactHandle fires a single-file redaction sweep on the subagent's
// own transcript the instant it stops. Must return fast (parse + Start(),
// never Wait()) since this runs on the hot SubagentStop dispatch path.
func sessionRedactHandle(eventType, _ string, _ map[string]any, rawInput string) core.HookResult {
	if eventType != "SubagentStop" {
		return core.Allow()
	}

	var data map[string]any
	if strings.TrimSpace(rawInput) != "" {
		_ = json.Unmarshal([]byte(rawInput), &data)
	}
	if data == nil {
		return core.Allow()
	}

	path, _ := data["agent_transcript_path"].(string)
	path = strings.TrimSpace(path)
	if path == "" {
		return core.Allow()
	}
	if _, err := os.Stat(path); err != nil {
		return core.Allow()
	}

	sessionRedactSpawn(pythonBin(), sessionRedactScriptPath(), path)
	return core.Allow()
}
