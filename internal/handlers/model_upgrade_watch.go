// model_upgrade_watch.go — SessionStart secondary safety net for Phase 4
// model upgrade audit pipeline.
//
// Daily Cronicle watcher (ws_model_upgrade_watcher.py, 03:55) is primary.
// This handler fires on every CC session start: if state.json's
// original_models has bumped past the last-audited snapshot (major/minor
// only, patch ignored), surface a UI message so 少爺 sees the alert
// hours before the daily watcher catches up.
//
// Does NOT trigger the audit itself (would slow session startup); only
// reports. Audit runs at next 03:55 (or manually via the watcher script).
package handlers

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/joneshong/hook-observatory/internal/core"
)

func init() {
	core.Register("SessionStart", core.Entry{
		Matcher:    "",
		Handler:    modelUpgradeWatchHandle,
		Critical:   false,
		ModuleName: "briefing",
		ClaudeOnly: true,
	})
}

func modelUpgradeWatchHandle(eventType, _ string, _ map[string]any, _ string) core.HookResult {
	if eventType != "SessionStart" {
		return core.Allow()
	}
	return muwSessionStart()
}

func muwSessionStart() core.HookResult {
	home, err := os.UserHomeDir()
	if err != nil {
		return core.Allow()
	}
	stateFile := filepath.Join(home, ".claude/data/model-policy/state.json")
	snapshotFile := filepath.Join(home, ".claude/data/model-policy/last-audited-snapshot.json")

	curr := muwReadOriginalModels(stateFile)
	if len(curr) == 0 {
		return core.Allow()
	}
	prev := muwReadSnapshotModels(snapshotFile)
	if len(prev) == 0 {
		// First run — daily watcher will init the snapshot, don't warn.
		return core.Allow()
	}
	bumps := muwDetectBumps(prev, curr)
	if len(bumps) == 0 {
		return core.Allow()
	}
	return core.Notice{
		Tag:    "model-upgrade",
		Level:  core.LevelAlert,
		Head:   fmt.Sprintf("%d 個模型自上次稽核後升版", len(bumps)),
		Detail: muwFormatMessage(bumps),
		Action: "~/.local/bin/python3 ~/workshop/schedules/runners/ws_model_upgrade_watcher.py（或等 03:55 排程）",
	}.Result()
}

// muwReadOriginalModels reads state.json and returns {"state:<key>": <model_id>, ...}.
// Empty map on any error — silent skip preserves session startup speed.
func muwReadOriginalModels(path string) map[string]string {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var root map[string]any
	if err := json.Unmarshal(data, &root); err != nil {
		return nil
	}
	raw, ok := root["original_models"].(map[string]any)
	if !ok {
		return nil
	}
	out := make(map[string]string, len(raw))
	for k, v := range raw {
		if s, ok := v.(string); ok && s != "" {
			out["state:"+k] = s
		}
	}
	return out
}

// muwReadSnapshotModels reads last-audited-snapshot.json {"models": {...}}.
func muwReadSnapshotModels(path string) map[string]string {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var root map[string]any
	if err := json.Unmarshal(data, &root); err != nil {
		return nil
	}
	raw, ok := root["models"].(map[string]any)
	if !ok {
		return nil
	}
	out := make(map[string]string, len(raw))
	for k, v := range raw {
		if s, ok := v.(string); ok && s != "" {
			out[k] = s
		}
	}
	return out
}

// muwNormalize extracts (major, minor) from a model ID like "claude-opus-4-7".
// Strips bracket suffix ("[1m]") and patch (".1"). Returns ok=false if fewer
// than two numeric segments — matches ws_model_upgrade_watcher.py logic.
func muwNormalize(model string) (string, string, bool) {
	if i := strings.Index(model, "["); i >= 0 {
		model = model[:i]
	}
	parts := strings.Split(model, "-")
	var nums []string
	for _, p := range parts {
		if dot := strings.Index(p, "."); dot >= 0 {
			p = p[:dot]
		}
		if _, err := strconv.Atoi(p); err == nil {
			nums = append(nums, p)
		}
	}
	if len(nums) < 2 {
		return "", "", false
	}
	return nums[0], nums[1], true
}

// muwIsMajorMinorBump returns true when (major, minor) differs.
// Patch-level changes (4-7 → 4-7.1) return false.
func muwIsMajorMinorBump(oldID, newID string) bool {
	oM, om, ok1 := muwNormalize(oldID)
	nM, nm, ok2 := muwNormalize(newID)
	if !ok1 || !ok2 {
		return false
	}
	return oM != nM || om != nm
}

// muwDetectBumps returns [(key, old, new), ...] for major/minor diffs only.
func muwDetectBumps(prev, curr map[string]string) [][3]string {
	var out [][3]string
	for key, newVal := range curr {
		oldVal, ok := prev[key]
		if !ok || oldVal == "" {
			continue
		}
		if oldVal == newVal {
			continue
		}
		if muwIsMajorMinorBump(oldVal, newVal) {
			out = append(out, [3]string{key, oldVal, newVal})
		}
	}
	return out
}

// muwFormatMessage renders the bumps inline: "opus: 4.8 → 5, sonnet: 4 → 5".
// One bullet per line plus two lines of instructions was four lines to say
// what the count and one comma-joined list say on one.
func muwFormatMessage(bumps [][3]string) string {
	parts := make([]string, len(bumps))
	for i, b := range bumps {
		parts[i] = fmt.Sprintf("%s: %s → %s", b[0], b[1], b[2])
	}
	return strings.Join(parts, ", ")
}
