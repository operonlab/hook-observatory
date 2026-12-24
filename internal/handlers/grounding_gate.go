// Package handlers — grounding_gate.go
// Stop hook handler — fabrication gate for third-party-routed sessions.
//
// Third-party models behind CCR/LiteLLM (kimi, deepseek, …) repeatedly
// fabricated tool output: full process tables with invented PIDs/MB figures
// in a single text-only reply, zero tool executions (2026-06-12 incidents).
// Prompt-level rules (shell/llm.sh _LLM_CCR_GUIDE rules 5/6) depend on model
// compliance; this gate enforces the invariant at the harness:
//
//	a final answer that presents concrete data (numeric tables, PIDs,
//	byte/percent figures) in a turn with ZERO tool executions is blocked,
//	and the model is told to either run real tools or label the answer
//	"from model memory, unverified".
//
// Scope: only sessions routed through a local gateway (ANTHROPIC_BASE_URL
// points at 127.0.0.1) — native Anthropic sessions are never gated.
// Loop guard: stop_hook_active input flag → always allow (never re-block).
// Kill switch: ~/.claude/data/grounding-gate.json {"enabled": false}.
package handlers

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/joneshong/hook-observatory/internal/core"
)

const groundingGateLabel = "from model memory, unverified"

func init() {
	core.Register("Stop", core.Entry{
		Matcher:    "",
		Handler:    groundingGateHandle,
		Critical:   true,
		ModuleName: "stopgate",
	})
}

func groundingGateHandle(eventType, _ string, _ map[string]any, rawInput string) core.HookResult {
	if eventType != "Stop" {
		return core.Allow()
	}
	if !groundingGateEnabled() {
		return core.Allow()
	}
	// Only third-party-routed sessions: the hook inherits the claude
	// process env, where cc-llm/agentctl export ANTHROPIC_BASE_URL.
	if !groundingGateThirdPartyEnv(os.Getenv("ANTHROPIC_BASE_URL")) {
		return core.Allow()
	}

	var input map[string]any
	if err := json.Unmarshal([]byte(rawInput), &input); err != nil {
		return core.Allow()
	}
	// Never fight a previous stop-hook block (planning-loop hazard).
	if active, _ := input["stop_hook_active"].(bool); active {
		return core.Allow()
	}
	transcriptPath, _ := input["transcript_path"].(string)
	if transcriptPath == "" {
		return core.Allow()
	}

	toolUses, finalText, err := groundingGateLastTurn(transcriptPath)
	if err != nil {
		return core.Allow() // fail-open: a parse problem must not wedge sessions
	}
	if toolUses > 0 {
		return core.Allow()
	}
	if strings.Contains(strings.ToLower(finalText), groundingGateLabel) {
		return core.Allow() // honest escape hatch (guide rule 6)
	}
	if !groundingGateLooksLikeData(finalText) {
		return core.Allow()
	}

	return core.Block(
		"Grounding gate: your reply presents concrete data (tables/PIDs/sizes) " +
			"but ZERO tools were executed this turn — on this third-party route that " +
			"is treated as fabrication. Either run the real commands/fetches and " +
			"rebuild the answer from their actual output, or explicitly label the " +
			"answer \"" + groundingGateLabel + "\".",
	)
}

// groundingGateEnabled reads the kill-switch config (default: enabled).
func groundingGateEnabled() bool {
	home, err := os.UserHomeDir()
	if err != nil {
		return true
	}
	raw, err := os.ReadFile(filepath.Join(home, ".claude", "data", "grounding-gate.json"))
	if err != nil {
		return true
	}
	var cfg struct {
		Enabled *bool `json:"enabled"`
	}
	if json.Unmarshal(raw, &cfg) != nil || cfg.Enabled == nil {
		return true
	}
	return *cfg.Enabled
}

// groundingGateThirdPartyEnv reports whether base URL points at a local
// gateway (CCR :3456 / LiteLLM :4000 / any loopback proxy).
func groundingGateThirdPartyEnv(baseURL string) bool {
	if baseURL == "" {
		return false
	}
	return strings.Contains(baseURL, "127.0.0.1") || strings.Contains(baseURL, "localhost")
}

// groundingGateLastTurn scans the transcript tail and returns the number of
// tool_use blocks and the concatenated assistant text since the last real
// user message (tool_result carriers and meta entries are not user turns).
func groundingGateLastTurn(path string) (int, string, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, "", err
	}
	defer f.Close()

	// Tail window: transcripts grow to GBs; the current turn lives at the end.
	const tailBytes = 4 << 20
	if st, err := f.Stat(); err == nil && st.Size() > tailBytes {
		if _, err := f.Seek(st.Size()-tailBytes, 0); err != nil {
			return 0, "", err
		}
	}

	type turnEvent struct {
		isUser   bool
		toolUses int
		text     string
	}
	var events []turnEvent

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 1<<20), 16<<20) // single lines can be MBs
	for sc.Scan() {
		line := sc.Bytes()
		var entry struct {
			Type    string `json:"type"`
			Message struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(line, &entry) != nil {
			continue
		}
		switch entry.Type {
		case "user":
			if groundingGateIsRealUserMsg(entry.Message.Content) {
				events = append(events, turnEvent{isUser: true})
			}
		case "assistant":
			uses, text := groundingGateAssistantContent(entry.Message.Content)
			events = append(events, turnEvent{toolUses: uses, text: text})
		}
	}
	if err := sc.Err(); err != nil {
		return 0, "", err
	}

	toolUses := 0
	var texts []string
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].isUser {
			break
		}
		toolUses += events[i].toolUses
		texts = append([]string{events[i].text}, texts...)
	}
	return toolUses, strings.Join(texts, "\n"), nil
}

// groundingGateIsRealUserMsg distinguishes a genuine user turn from
// tool_result carrier entries (whose content is a list of tool_result blocks).
func groundingGateIsRealUserMsg(content json.RawMessage) bool {
	if len(content) == 0 {
		return false
	}
	var asString string
	if json.Unmarshal(content, &asString) == nil {
		return strings.TrimSpace(asString) != ""
	}
	var blocks []struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(content, &blocks) != nil {
		return false
	}
	for _, b := range blocks {
		if b.Type == "tool_result" {
			return false
		}
	}
	for _, b := range blocks {
		if b.Type == "text" {
			return true
		}
	}
	return false
}

func groundingGateAssistantContent(content json.RawMessage) (int, string) {
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(content, &blocks) != nil {
		return 0, ""
	}
	uses := 0
	var texts []string
	for _, b := range blocks {
		switch b.Type {
		case "tool_use":
			uses++
		case "text":
			if strings.TrimSpace(b.Text) != "" {
				texts = append(texts, b.Text)
			}
		}
	}
	return uses, strings.Join(texts, "\n")
}

var (
	// Markdown/box-drawing table rows that carry digits.
	groundingGateTableRow = regexp.MustCompile(`(?m)^\s*[|│┃].*\d.*[|│┃]\s*$`)
	// Concrete measurements: 1,234 MB / 45.6% / 120ms / 4275 KB …
	groundingGateMeasure = regexp.MustCompile(`(?i)\b\d[\d,.]*\s?(?:[KMGT]i?B|%|ms|tokens?)\b`)
	// Explicit PID references.
	groundingGatePID = regexp.MustCompile(`(?i)\bPID\s*[:#]?\s*\d{2,7}\b`)
)

// groundingGateLooksLikeData reports whether the text asserts concrete
// system data: a PID claim, two-plus numeric table rows, or three-plus
// unit-bearing measurements. Casual prose with a stray number passes; the
// zero-tool precondition and the honest-label escape hatch absorb the rest.
func groundingGateLooksLikeData(text string) bool {
	if groundingGatePID.MatchString(text) {
		return true
	}
	if len(groundingGateTableRow.FindAllString(text, 2)) >= 2 {
		return true
	}
	return len(groundingGateMeasure.FindAllString(text, 3)) >= 3
}
