package handlers

// external.go — Go port of handlers/external.py
//
// Wraps four sub-handlers that call external scripts:
//   - recall        → UserPromptSubmit  (memvault recall)
//   - skill_tracker → PostToolUse/Skill (skill usage tracker) [Go in-process]
//   - progressive_extract → PreCompact  (fire-and-forget extraction) [stdin-pipe optimised]
//   - sync_login    → SessionStart      (Playwright profile sync)
//
// All are deferrable. Any error → fail-open (core.Allow()).

import (
	"bytes"
	"encoding/json"
	"fmt"
	"github.com/joneshong/hook-observatory/internal/textutil"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/joneshong/hook-observatory/internal/core"
	portregistry "github.com/joneshong/hook-observatory/internal/portregistry"
)

// recallEndpoint is the Core API URL for server-side recall text building.
// Replaces the former fork of ~/workshop/mcp/memvault/scripts/recall.py.
// Resolved from the cross-language port registry (core = 10000).
var recallEndpoint = portregistry.URL("core", "/api/memvault/recall/text", 10000)

func init() {
	// cascade recall 自動注入已恢復 (2026-06-17)。
	// 已加防護：(a) builder.py 組裝時過濾 __quarantined__ tag 的 block（主防線）；
	//           (b) relevance floor 0.5 擋低分記憶（輔助）；
	//           (c) background wrapper 標記注入為背景記憶非當前指令。
	// 原因：UserPromptSubmit push 比 pull 更低延遲，且防護已補齊。
	core.Register("UserPromptSubmit", core.Entry{
		Matcher:    "",
		Handler:    externalRecall,
		Critical:   false,
		Parallel:   true, // HTTP POST to Core + its own recall-hook.log; no other UserPromptSubmit handler reads either
		ModuleName: "external",
	})
	core.Register("PostToolUse", core.Entry{
		Matcher:    "Skill",
		Handler:    externalSkillTracker,
		Critical:   false,
		ModuleName: "external",
	})
	core.Register("PreCompact", core.Entry{
		Matcher:    "",
		Handler:    externalProgressiveExtract,
		Critical:   false,
		ModuleName: "external",
	})
	core.Register("SessionStart", core.Entry{
		Matcher:    "",
		Handler:    handoffSessionStart,
		Critical:   false,
		ModuleName: "external",
	})
	core.Register("SessionStart", core.Entry{
		Matcher:    "",
		Handler:    externalSyncLogin,
		Critical:   false,
		ModuleName: "external",
	})
}

func memvaultScripts() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, "workshop", "mcp", "memvault", "scripts")
}

// externalRecall POSTs the hook stdin payload to Core's recall/text endpoint
// and injects the returned markdown into the UserPromptSubmit passthrough.
//
// The old Python version forked `python3 recall.py` and piped stdin; that
// logic now lives server-side in core/src/modules/memvault/recall_text.
// Any error is fail-open (core.Allow()), but every call leaves one line in the
// recall log: from the outside "core is down" and "nothing relevant to inject"
// look identical (no injection), so only the log can tell them apart.
func externalRecall(_, _ string, _ map[string]any, rawInput string) core.HookResult {
	if strings.TrimSpace(rawInput) == "" {
		return core.Allow()
	}
	t0 := time.Now()
	outboundInput := rawInput
	if entrypoint := os.Getenv("CLAUDE_CODE_ENTRYPOINT"); entrypoint != "" {
		var input map[string]any
		if err := json.Unmarshal([]byte(rawInput), &input); err == nil && input != nil {
			input["entrypoint"] = entrypoint
			if encoded, err := json.Marshal(input); err == nil {
				outboundInput = string(encoded)
			}
		}
	}
	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := core.PostInternalJSON(client, recallEndpoint, strings.NewReader(outboundInput))
	if err != nil {
		recallLog(t0, "error", "connect", 0, 0, err)
		return core.Allow()
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		_, _ = io.Copy(io.Discard, resp.Body)
		recallLog(t0, "error", "http_status", resp.StatusCode, 0, nil)
		return core.Allow()
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		recallLog(t0, "error", "read_body", resp.StatusCode, 0, err)
		return core.Allow()
	}
	if len(bytes.TrimSpace(body)) == 0 {
		recallLog(t0, "empty", "", resp.StatusCode, 0, nil)
		return core.Allow()
	}
	recallLog(t0, "ok", "", resp.StatusCode, len(body), nil)
	return core.TextResult(string(body))
}

// recallLog appends one JSONL line per recall call. Logging must never affect
// the hook, so every failure here is ignored.
// ponytail: unbounded append (~150 B/turn), add rotation if the file passes ~50 MB.
func recallLog(t0 time.Time, outcome, kind string, status, bytesOut int, err error) {
	path := os.Getenv("MEMVAULT_RECALL_LOG")
	if path == "" {
		home, herr := os.UserHomeDir()
		if herr != nil {
			return
		}
		path = filepath.Join(home, "Claude", "memvault", "logs", "recall-hook.log")
	}
	rec := map[string]any{
		"ts":      time.Now().UTC().Format(time.RFC3339),
		"outcome": outcome,
		"ms":      time.Since(t0).Milliseconds(),
	}
	if kind != "" {
		rec["kind"] = kind
	}
	if status != 0 {
		rec["status"] = status
	}
	if bytesOut != 0 {
		rec["bytes"] = bytesOut
	}
	if err != nil {
		rec["err"] = err.Error()
	}
	line, merr := json.Marshal(rec)
	if merr != nil {
		return
	}
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	f, ferr := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if ferr != nil {
		return
	}
	_, _ = f.Write(append(line, '\n'))
	_ = f.Close()
}

// externalSkillTracker is a Go in-process port of skill_tracker.py.
//
// Triggered as PostToolUse/Skill. Reads rawInput JSON, checks for "Skill" in
// tool_name (matched upstream by Matcher, but we re-check for safety), extracts
// skill metadata, POSTs to Core API, and falls back to JSONL on failure.
// If the skill is a "knowledge skill" and the response body > 200 chars we
// also POST a memory block.
func externalSkillTracker(_, _ string, _ map[string]any, rawInput string) core.HookResult {
	go skillTrackerInProc(rawInput)
	return core.Allow()
}

// ---------------------------------------------------------------------------
// skill_tracker in-process implementation
// ---------------------------------------------------------------------------

const skillTrackerSpaceID = "default"

// skillTrackerCoreAPI is resolved from the cross-language port registry
// (core = 10000) at package init.
var skillTrackerCoreAPI = portregistry.URL("core", "", 10000)

var skillTrackerKnowledgeSkills = map[string]bool{
	"smart-search":      true,
	"company-intel":     true,
	"competitive-intel": true,
	"content-writer":    true,
	"brainstorming":     true,
	"meeting-insights":  true,
}

func skillTrackerInProc(rawInput string) {
	// Parse stdin JSON
	var input map[string]any
	if err := json.Unmarshal([]byte(rawInput), &input); err != nil {
		return
	}

	// Filter: only process Skill tool calls (Matcher already filtered, belt-and-suspenders)
	toolName, _ := input["tool_name"].(string)
	if !strings.Contains(toolName, "Skill") {
		return
	}

	// Extract fields
	toolInput, _ := input["tool_input"].(map[string]any)
	skillName := skillTrackerExtractName(toolInput)
	sessionID, _ := input["session_id"].(string)
	cwd, _ := input["cwd"].(string)
	invokedAt := time.Now().UTC().Format("2006-01-02T15:04:05Z")

	// Detect outcome from tool_response
	rawResponse := ""
	if tr := input["tool_response"]; tr != nil {
		if b, err := json.Marshal(tr); err == nil {
			rawResponse = string(b)
		}
	}
	rawResponseLower := strings.ToLower(rawResponse)
	outcome := "success"
	if strings.Contains(rawResponseLower, "error") || strings.Contains(rawResponseLower, "failed") {
		outcome = "failure"
	}

	skillTrackerLog(fmt.Sprintf("skill='%s' session='%s' outcome='%s'", skillName, sessionID, outcome))

	// Build POST body
	postBody := map[string]any{
		"skill_name":     skillName,
		"source_session": sessionID,
		"cwd":            cwd,
		"invoked_at":     invokedAt,
		"outcome":        outcome,
		"duration_ms":    nil,
	}
	bodyBytes, err := json.Marshal(postBody)
	if err != nil {
		skillTrackerLog("ERROR: failed to build POST body")
		return
	}

	// Primary: POST to Core API
	status := skillTrackerPost(
		skillTrackerCoreAPI+"/api/memvault/kg/skills/invoke?space_id="+skillTrackerSpaceID,
		bodyBytes, 5*time.Second,
	)

	if status == 201 {
		skillTrackerLog(fmt.Sprintf("API OK (201) skill='%s'", skillName))

		// Knowledge Flywheel: capture skill output as memory block
		if skillTrackerKnowledgeSkills[skillName] {
			cleanResp := rawResponse
			if len(cleanResp) > 2000 {
				cleanResp = textutil.ClipBytes(cleanResp, 2000)
			}
			if len(cleanResp) > 200 {
				topicPreview := cleanResp
				if len(topicPreview) > 80 {
					topicPreview = textutil.ClipBytes(topicPreview, 80)
				}
				topicPreview = strings.ReplaceAll(topicPreview, "\n", " ")

				blockBody := map[string]any{
					"topic":      fmt.Sprintf("skill:%s — %s", skillName, topicPreview),
					"content":    cleanResp,
					"block_type": "skill_knowledge",
					"tags":       []string{"skill:" + skillName, "auto-captured", "knowledge-flywheel"},
					"source":     "skill-tracker",
				}
				if blockBytes, err := json.Marshal(blockBody); err == nil {
					blockStatus := skillTrackerPost(
						skillTrackerCoreAPI+"/api/memvault/blocks?space_id="+skillTrackerSpaceID,
						blockBytes, 5*time.Second,
					)
					if blockStatus == 201 {
						skillTrackerLog(fmt.Sprintf("Knowledge captured for skill='%s' (%d chars)", skillName, len(cleanResp)))
					} else {
						skillTrackerLog(fmt.Sprintf("Knowledge capture failed (HTTP %d) for skill='%s'", blockStatus, skillName))
					}
				}
			} else {
				skillTrackerLog(fmt.Sprintf("Skipping knowledge capture — response too short (%d chars)", len(cleanResp)))
			}
		}
		return
	}

	skillTrackerLog(fmt.Sprintf("API FAIL (status=%d), writing to fallback JSONL", status))

	// Fallback: JSONL
	home, _ := os.UserHomeDir()
	fallbackFile := filepath.Join(home, "Claude", "memvault", "skill-invocations.jsonl")
	fallbackRecord := map[string]any{
		"skill_name":     skillName,
		"source_session": sessionID,
		"cwd":            cwd,
		"invoked_at":     invokedAt,
		"outcome":        outcome,
		"duration_ms":    nil,
		"ingested":       false,
	}
	if recBytes, err := json.Marshal(fallbackRecord); err == nil {
		if err2 := os.MkdirAll(filepath.Dir(fallbackFile), 0o755); err2 == nil {
			if f, err3 := os.OpenFile(fallbackFile, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err3 == nil {
				defer f.Close()
				fmt.Fprintf(f, "%s\n", recBytes)
				skillTrackerLog(fmt.Sprintf("JSONL written skill='%s'", skillName))
			}
		}
	}
}

// skillTrackerExtractName tries multiple field names to find the skill name.
func skillTrackerExtractName(toolInput map[string]any) string {
	if toolInput == nil {
		return "unknown"
	}
	for _, key := range []string{"skill_name", "name"} {
		if v, ok := toolInput[key].(string); ok && v != "" {
			return v
		}
	}
	// First string value fallback
	for _, v := range toolInput {
		if s, ok := v.(string); ok && s != "" {
			return s
		}
	}
	return "unknown"
}

// skillTrackerPost sends a JSON POST and returns the HTTP status code (0 on error).
func skillTrackerPost(url string, body []byte, timeout time.Duration) int {
	client := &http.Client{Timeout: timeout}
	resp, err := core.PostInternalJSON(client, url, bytes.NewReader(body))
	if err != nil {
		return 0
	}
	defer resp.Body.Close()
	return resp.StatusCode
}

// skillTrackerLog appends a timestamped line to the skill-tracker log.
func skillTrackerLog(msg string) {
	home, _ := os.UserHomeDir()
	logFile := filepath.Join(home, "Claude", "memvault", "logs", "skill-tracker.log")
	if err := os.MkdirAll(filepath.Dir(logFile), 0o755); err != nil {
		return
	}
	ts := time.Now().Format("15:04:05")
	line := fmt.Sprintf("[skill-tracker] %s %s\n", ts, msg)
	if f, err := os.OpenFile(logFile, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
		defer f.Close()
		_, _ = f.WriteString(line)
	}
}

// externalProgressiveExtract starts a detached card generator before this hook exits.
func externalProgressiveExtract(_, _ string, _ map[string]any, rawInput string) core.HookResult {
	var payload struct {
		SessionID      string `json:"session_id"`
		TranscriptPath string `json:"transcript_path"`
	}
	if json.Unmarshal([]byte(rawInput), &payload) != nil || !hcValidID(payload.SessionID) || payload.TranscriptPath == "" {
		return core.Allow()
	}
	binary, err := os.Executable()
	if err != nil {
		hcLog("error", "spawn: executable: "+err.Error())
		return core.Allow()
	}
	cmd := handoffSpawnCommand(binary, payload.SessionID, payload.TranscriptPath)
	null, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		hcLog("error", "spawn: devnull: "+err.Error())
		return core.Allow()
	}
	defer null.Close()
	cmd.Stdin = null
	cmd.Stdout = null
	cmd.Stderr = null
	if err := cmd.Start(); err != nil {
		hcLog("error", "spawn: start: "+err.Error())
	}
	return core.Allow()
}

// externalSyncLogin runs ~/.playwright-profiles/sync-login.sh --hook.
func externalSyncLogin(_, _ string, _ map[string]any, rawInput string) core.HookResult {
	home, _ := os.UserHomeDir()
	script := filepath.Join(home, ".playwright-profiles", "sync-login.sh")
	if _, err := os.Stat(script); err != nil {
		return core.Allow()
	}
	r := core.RunCmd([]string{script, "--hook"}, rawInput, 15*time.Second, "")
	if r == nil || r.ExitCode != 0 {
		return core.Allow()
	}
	return core.Allow()
}

// --- helpers -----------------------------------------------------------------

// pythonBin returns the canonical python3 path for this workshop.
func pythonBin() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "bin", "python3")
}

// shellQuote wraps s in single quotes, escaping any embedded single quotes.
func shellQuote(s string) string {
	result := "'"
	for _, ch := range s {
		if ch == '\'' {
			result += "'\\''"
		} else {
			result += string(ch)
		}
	}
	result += "'"
	return result
}
