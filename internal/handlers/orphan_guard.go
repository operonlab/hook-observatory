// Package handlers — orphan_guard.go
// Stop handler wrapping ~/.claude/scripts/orphan_artifact_guard.py.
//
// Why it lives inside the dispatcher rather than as its own settings.json
// entry: the harness prints one "Stop says" block per hook ENTRY, not per
// handler. Twenty handlers here already merge into a single block through the
// accumulator; the orphan guard was a second entry, so it was always a second
// block that no amount of formatting inside either side could join.
//
// Moving it in makes the accumulator the single merge point for everything the
// operator reads at Stop — including the alert-before-info ordering, which
// cannot span two entries.
//
// The Python keeps its own `--list` CLI and stays independently runnable; only
// the settings.json entry is removed.
package handlers

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/joneshong/hook-observatory/internal/core"
)

// orphanGuardTimeout bounds the subprocess. The script's own budget after the
// 2026-08-27 N+1 fix is ~0.24s (it was 1.0–1.9s when it ran `git ls-files`
// once per untracked file); 5s is headroom for a cold page cache on a large
// repo, still well inside the Stop hook's 20s ceiling.
const orphanGuardTimeout = 5 * time.Second

func init() {
	core.Register("Stop", core.Entry{
		Matcher:    "",
		Handler:    orphanGuardHandle,
		Critical:   false,
		ModuleName: "maintenance",
	})
}

func orphanGuardHandle(eventType, _ string, _ map[string]any, rawInput string) core.HookResult {
	if eventType != "Stop" {
		return core.Allow()
	}
	// Same kill-switch the standalone wrapper honoured, kept working after the
	// move so an operator's existing escape hatch does not silently stop.
	if os.Getenv("WORKSHOP_DISABLE_ORPHANGUARD") == "1" {
		return core.Allow()
	}

	py, script, ok := orphanGuardPaths()
	if !ok {
		return core.Allow()
	}

	r := core.RunCmd([]string{py, script}, rawInput, orphanGuardTimeout, "")
	if r == nil || r.ExitCode != 0 {
		return core.Allow() // fail-open: this check must never end a turn
	}

	var out struct {
		SystemMessage string `json:"systemMessage"`
		NoticeLevel   string `json:"hookNoticeLevel"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(r.Stdout)), &out); err != nil {
		return core.Allow()
	}
	if out.SystemMessage == "" {
		return core.Allow()
	}

	// The level rides in its own field rather than being read back off the
	// "⚠"/"·" prefix: the prefix is how a level is displayed, not how it is
	// stored, and inferring it here would make a rendering detail into a
	// cross-process contract.
	level := core.LevelInfo
	if out.NoticeLevel == "alert" {
		level = core.LevelAlert
	}
	return core.HookResult{Message: out.SystemMessage, MessageLevel: level}
}

// orphanGuardPaths pins the interpreter to the uv-managed python3. The hook
// runs with a minimal PATH, where a bare `python3` resolves to whichever
// interpreter the launching process happened to have — brew's, most often,
// which has none of this workspace's packages.
func orphanGuardPaths() (py, script string, ok bool) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", "", false
	}
	py = filepath.Join(home, ".local", "bin", "python3")
	script = filepath.Join(home, ".claude", "scripts", "orphan_artifact_guard.py")
	if _, err := os.Stat(py); err != nil {
		return "", "", false
	}
	if _, err := os.Stat(script); err != nil {
		return "", "", false
	}
	return py, script, true
}
