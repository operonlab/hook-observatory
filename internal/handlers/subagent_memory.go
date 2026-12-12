package handlers

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/joneshong/hook-observatory/internal/core"
)

const subagentMemoryScannerMaxToken = 16 * 1024 * 1024
const subagentMemoryPendingMaxAge = 24 * time.Hour

// subagentMemoryRecallTimeout is a var so tests can simulate a cold core.
var subagentMemoryRecallTimeout = 6 * time.Second

// subagentMemoryLogPath is a var so tests can isolate the append-only hook log.
var subagentMemoryLogPath = func() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, "Claude", "memvault", "logs", "subagent-recall.log")
}()

var subagentMemoryPendingDir = func() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".claude", "data", "subagent-recall", "pending")
}()

func init() {
	core.Register("SubagentStart", core.Entry{
		Matcher:    "",
		Handler:    subagentMemoryMarkPending,
		Critical:   false,
		ModuleName: "external",
	})
	core.Register("PreToolUse", core.Entry{
		Matcher:    "",
		Handler:    subagentMemoryInjectOnFirstTool,
		Critical:   false,
		Parallel:   true, // its marker dir is touched only by this file, never by another PreToolUse handler
		ModuleName: "external",
	})
}

func subagentMemoryMarkPending(_ string, _ string, _ map[string]any, rawInput string) core.HookResult {
	var hook map[string]any
	if err := json.Unmarshal([]byte(rawInput), &hook); err != nil {
		subagentMemoryLog("SubagentStart", "", "", "skip: invalid hook input")
		return core.Allow()
	}

	agentID := strField(hook, "agent_id")
	agentType := strField(hook, "agent_type")
	if agentID == "" {
		subagentMemoryLog("SubagentStart", agentType, agentID, "skip: missing agent_id")
		return core.Allow()
	}
	if !subagentMemorySafeAgentID(agentID) {
		subagentMemoryLog("SubagentStart", agentType, agentID, "skip: unsafe agent_id")
		return core.Allow()
	}
	if err := os.MkdirAll(subagentMemoryPendingDir, 0o755); err != nil {
		subagentMemoryLog("SubagentStart", agentType, agentID, "skip: pending dir unavailable")
		return core.Allow()
	}
	subagentMemoryRemoveStalePending()
	if err := os.WriteFile(filepath.Join(subagentMemoryPendingDir, agentID), nil, 0o644); err != nil {
		subagentMemoryLog("SubagentStart", agentType, agentID, "skip: pending marker unwritable")
		return core.Allow()
	}
	subagentMemoryLog("SubagentStart", agentType, agentID, "pending")
	return core.Allow()
}

func subagentMemoryInjectOnFirstTool(_ string, _ string, _ map[string]any, rawInput string) core.HookResult {
	var hook map[string]any
	if json.Unmarshal([]byte(rawInput), &hook) != nil {
		return core.Allow()
	}

	agentID := strField(hook, "agent_id")
	if agentID == "" {
		return core.Allow()
	}
	agentType := strField(hook, "agent_type")
	if !subagentMemorySafeAgentID(agentID) {
		subagentMemoryLog("PreToolUse", agentType, agentID, "skip: unsafe agent_id")
		return core.Allow()
	}
	marker := filepath.Join(subagentMemoryPendingDir, agentID)
	content, _ := os.ReadFile(marker)
	if err := os.Remove(marker); err != nil {
		return core.Allow()
	}

	return subagentMemoryRecall(hook, string(content) == subagentMemoryRetryMark)
}

const subagentMemoryRetryMark = "retry"

// subagentMemoryRearm puts the marker back once when Core could not answer in
// time: a cold core keeps loading the reranker after the client gives up, so the
// agent's next tool call usually gets a warm answer.
func subagentMemoryRearm(agentID string, retried bool) string {
	if retried {
		return "no retry left"
	}
	if err := os.WriteFile(filepath.Join(subagentMemoryPendingDir, agentID), []byte(subagentMemoryRetryMark), 0o644); err != nil {
		return "retry not armed"
	}
	return "retry armed"
}

// subagentMemoryRecall reads the task Claude Code has already written to the
// spawned agent's transcript, then asks Core for read-only recall context.
func subagentMemoryRecall(hook map[string]any, retried bool) core.HookResult {
	agentID := strField(hook, "agent_id")
	agentType := strField(hook, "agent_type")
	transcriptPath := strField(hook, "transcript_path")
	cwd := strField(hook, "cwd")
	if transcriptPath == "" {
		subagentMemoryLog("PreToolUse", agentType, agentID, "skip: missing transcript_path transcript=unresolved")
		return core.Allow()
	}

	path, transcriptSource, ok := subagentMemoryTranscriptPath(transcriptPath, agentID)
	if !ok {
		subagentMemoryLog("PreToolUse", agentType, agentID, "skip: transcript not found transcript=unresolved")
		return core.Allow()
	}
	prompt, err := subagentMemoryLastPrompt(path)
	if err != nil {
		subagentMemoryLog("PreToolUse", agentType, agentID, "skip: transcript unreadable "+transcriptSource)
		return core.Allow()
	}
	prompt = subagentMemoryUnwrapTeammate(prompt)
	if prompt == "" {
		subagentMemoryLog("PreToolUse", agentType, agentID, "skip: no user prompt "+transcriptSource)
		return core.Allow()
	}
	if strings.Contains(prompt, "[no-memory]") {
		subagentMemoryLog("PreToolUse", agentType, agentID, "skip: [no-memory] "+transcriptSource)
		return core.Allow()
	}

	payload := map[string]string{
		"prompt": prompt,
		"cwd":    cwd,
		"origin": "subagent",
	}
	if entrypoint := os.Getenv("CLAUDE_CODE_ENTRYPOINT"); entrypoint != "" {
		payload["entrypoint"] = entrypoint
	}
	body, err := json.Marshal(payload)
	if err != nil {
		subagentMemoryLog("PreToolUse", agentType, agentID, "skip: request encoding failed "+transcriptSource)
		return core.Allow()
	}

	client := &http.Client{Timeout: subagentMemoryRecallTimeout}
	resp, err := core.PostInternalJSON(client, recallEndpoint, bytes.NewReader(body))
	if err != nil {
		rearm := subagentMemoryRearm(agentID, retried)
		subagentMemoryLog("PreToolUse", agentType, agentID, "skip: recall request failed ("+rearm+") "+transcriptSource)
		return core.Allow()
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, resp.Body)
		outcome := fmt.Sprintf("skip: recall HTTP %d", resp.StatusCode)
		if resp.StatusCode >= 500 {
			outcome += " (" + subagentMemoryRearm(agentID, retried) + ")"
		}
		subagentMemoryLog("PreToolUse", agentType, agentID, outcome+" "+transcriptSource)
		return core.Allow()
	}
	recall, err := io.ReadAll(resp.Body)
	if err != nil {
		subagentMemoryLog("PreToolUse", agentType, agentID, "skip: recall response unreadable "+transcriptSource)
		return core.Allow()
	}
	if len(bytes.TrimSpace(recall)) == 0 {
		subagentMemoryLog("PreToolUse", agentType, agentID, "skip: empty recall "+transcriptSource)
		return core.Allow()
	}

	subagentMemoryLog("PreToolUse", agentType, agentID, fmt.Sprintf("injected %d chars %s", len(recall), transcriptSource))
	return core.HookResult{ModelContext: string(recall)}
}

func subagentMemorySafeAgentID(agentID string) bool {
	return agentID != "." && agentID != ".." && !strings.ContainsAny(agentID, "/\\")
}

func subagentMemoryRemoveStalePending() {
	// ponytail: one ReadDir per SubagentStart, add an indexed expiry store if this directory grows large.
	entries, err := os.ReadDir(subagentMemoryPendingDir)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-subagentMemoryPendingMaxAge)
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil || info.IsDir() || !info.ModTime().Before(cutoff) {
			continue
		}
		_ = os.Remove(filepath.Join(subagentMemoryPendingDir, entry.Name()))
	}
}

func subagentMemoryTranscriptPath(transcriptPath, agentID string) (string, string, bool) {
	if filepath.Base(transcriptPath) == "agent-"+agentID+".jsonl" {
		return transcriptPath, "transcript=own", true
	}
	base := strings.TrimSuffix(transcriptPath, ".jsonl")
	direct := filepath.Join(base, "subagents", "agent-"+agentID+".jsonl")
	if info, err := os.Stat(direct); err == nil && !info.IsDir() {
		return direct, "transcript=derived-direct", true
	}
	matches, err := filepath.Glob(filepath.Join(base, "subagents", "workflows", "*", "agent-"+agentID+".jsonl"))
	if err != nil || len(matches) == 0 {
		return "", "", false
	}
	return matches[0], "transcript=derived-workflow", true
}

func subagentMemoryLastPrompt(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()

	var last string
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), subagentMemoryScannerMaxToken)
	for scanner.Scan() {
		var entry struct {
			Type    string `json:"type"`
			IsMeta  bool   `json:"isMeta"`
			Message struct {
				Content any `json:"content"`
			} `json:"message"`
		}
		// isMeta entries are harness system-reminders appended after the task.
		if json.Unmarshal(scanner.Bytes(), &entry) != nil || entry.Type != "user" || entry.IsMeta {
			continue
		}
		if text, ok := entry.Message.Content.(string); ok && strings.TrimSpace(text) != "" {
			last = text
		}
	}
	return last, scanner.Err()
}

func subagentMemoryUnwrapTeammate(text string) string {
	text = strings.TrimSpace(text)
	if !strings.HasPrefix(text, "<teammate-message") {
		return text
	}
	start := strings.Index(text, ">")
	end := strings.LastIndex(text, "</teammate-message>")
	if start == -1 || end == -1 || end < start {
		return ""
	}
	return strings.TrimSpace(text[start+1 : end])
}

func subagentMemoryLog(event, agentType, agentID, outcome string) {
	if err := os.MkdirAll(filepath.Dir(subagentMemoryLogPath), 0o755); err != nil {
		return
	}
	f, err := os.OpenFile(subagentMemoryLogPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = fmt.Fprintf(f, "%s event=%s agent_type=%q agent_id=%q %s\n", time.Now().UTC().Format(time.RFC3339), event, agentType, agentID, outcome)
}
