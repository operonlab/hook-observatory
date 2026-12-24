package core

import (
	"encoding/json"
	"strings"
	"testing"
)

// --- Input parsing: each dialect's layout ---

func TestParseInputDialect_Agy(t *testing.T) {
	// First-hand probe format: nested toolCall.name + toolCall.args (PascalCase).
	// run_command canonicalizes to Bash; original PascalCase args preserved.
	raw := `{"toolCall":{"name":"run_command","args":{"CommandLine":"ls","Cwd":"/tmp"}},"conversationId":"x"}`
	name, in := parseInputDialect(DialectAgy, raw)
	if name != "Bash" {
		t.Errorf("agy tool name: got %q want Bash (canonicalized)", name)
	}
	if in["CommandLine"] != "ls" {
		t.Errorf("agy args: got %v", in)
	}
}

func TestParseInputDialect_Copilot(t *testing.T) {
	// Copilot encodes toolArgs as a JSON STRING, not an object.
	// bash canonicalizes to Bash; command decoded from the JSON string.
	raw := `{"toolName":"bash","toolArgs":"{\"command\":\"ls\"}"}`
	name, in := parseInputDialect(DialectCopilot, raw)
	if name != "Bash" {
		t.Errorf("copilot tool name: got %q want Bash (canonicalized)", name)
	}
	if in["command"] != "ls" {
		t.Errorf("copilot args (json-string decode): got %v", in)
	}
}

func TestParseInputDialect_Grok(t *testing.T) {
	// Grok docs: toolName + toolInput object; run_terminal_command → Bash.
	raw := `{"hookEventName":"pre_tool_use","toolName":"run_terminal_command","toolInput":{"command":"rm -rf /"},"sessionId":"abc"}`
	name, in := parseInputDialect(DialectGrok, raw)
	if name != "Bash" {
		t.Errorf("grok tool name: got %q want Bash (canonicalized)", name)
	}
	if in["command"] != "rm -rf /" {
		t.Errorf("grok args: got %v", in)
	}
}

func TestParseInputDialect_ClaudeFamily(t *testing.T) {
	raw := `{"tool_name":"Bash","tool_input":{"command":"ls"}}`
	for _, d := range []string{DialectClaude, DialectGemini, DialectQwen} {
		name, in := parseInputDialect(d, raw)
		if name != "Bash" || in["command"] != "ls" {
			t.Errorf("dialect %s parse: got %q %v", d, name, in)
		}
	}
}

func TestNewDialectAliasesAndInputs(t *testing.T) {
	for _, tc := range []struct {
		name, want, tool, canonical string
	}{
		{"codex-cli", DialectCodex, "Bash", "Bash"},
		{"openai-codex", DialectCodex, "Bash", "Bash"},
		{"kimi-code", DialectKimi, "bash", "bash"},
		{"kimi-cli", DialectKimi, "bash", "bash"},
		{"hermes-agent", DialectHermes, "terminal", "Bash"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := NormalizeDialect(tc.name); got != tc.want {
				t.Fatalf("NormalizeDialect(%q) = %q, want %q", tc.name, got, tc.want)
			}
			raw, _ := json.Marshal(map[string]any{"tool_name": tc.tool, "tool_input": map[string]any{"command": "ls"}})
			name, args := parseInputDialect(tc.want, string(raw))
			if name != tc.canonical || args["command"] != "ls" {
				t.Errorf("parse = %q %v, want %q command=ls", name, args, tc.canonical)
			}
		})
	}
}

func TestCopilotPascalCaseInput(t *testing.T) {
	for _, raw := range []string{
		`{"tool_name":"Bash","tool_input":{"command":"ls"}}`,
		`{"toolName":"bash","toolArgs":"{\"command\":\"ls\"}"}`,
	} {
		name, args := parseInputDialect(DialectCopilot, raw)
		if name != "Bash" || args["command"] != "ls" {
			t.Errorf("parse %s = %q %v", raw, name, args)
		}
	}
}

func TestNewDialectExitShapes(t *testing.T) {
	for _, dialect := range []string{DialectCodex, DialectKimi, DialectHermes} {
		for _, output := range []string{
			`{"decision":"block","reason":"unsafe"}`,
			`{"decision":"deny","reason":"unsafe"}`,
			`{"hookSpecificOutput":{"permissionDecision":"deny","permissionDecisionReason":"unsafe"}}`,
		} {
			code, reason := DialectExit(dialect, output)
			if code != 2 || reason != "unsafe" {
				t.Errorf("%s %s: exit=%d reason=%q", dialect, output, code, reason)
			}
		}
		blocked := renderOutput(dialect, "PreToolUse", &accumulator{Decision: "block", Reason: "unsafe"})
		if code, reason := DialectExit(dialect, blocked); code != 2 || reason != "unsafe" {
			t.Errorf("%s rendered block: exit=%d reason=%q output=%s", dialect, code, reason, blocked)
		}
		allowed := renderOutput(dialect, "PreToolUse", &accumulator{})
		if code, _ := DialectExit(dialect, allowed); code != 0 || allowed != "{}" {
			t.Errorf("%s rendered allow: exit=%d output=%s", dialect, code, allowed)
		}
	}
}

func TestParseInputDialect_FailOpen(t *testing.T) {
	// Malformed JSON → zero values, never panic.
	for _, d := range []string{DialectClaude, DialectAgy, DialectCopilot} {
		name, in := parseInputDialect(d, "not-json")
		if name != "" || len(in) != 0 {
			t.Errorf("dialect %s on garbage: got %q %v", d, name, in)
		}
	}
}

// --- Output rendering: vocabulary + default policy per dialect ---

func TestRenderOutput_ClaudeSafetyRedline(t *testing.T) {
	// SAFETY: claude allow MUST be exactly "{}" — never an unconditional
	// permission "allow", which would bypass Claude Code's permission prompts.
	out := renderOutput(DialectClaude, "PreToolUse", &accumulator{})
	if strings.TrimSpace(out) != "{}" {
		t.Fatalf("claude allow must be {} (no permission bypass), got %s", out)
	}
	if strings.Contains(out, "allow") {
		t.Fatalf("claude allow output must not contain an allow token, got %s", out)
	}
	// claude block keeps legacy decision:block.
	outB := renderOutput(DialectClaude, "PreToolUse", &accumulator{Decision: "block", Reason: "danger"})
	if !strings.Contains(outB, `"decision":"block"`) || !strings.Contains(outB, "danger") {
		t.Errorf("claude block, got %s", outB)
	}
}

func TestRenderOutput_AgyDefaultDeny(t *testing.T) {
	// agy is default-DENY: allow path MUST emit explicit allow (verified
	// first-hand against agy 1.1.0; the older "accept" token now fails with
	// `unknown pre-tool hook decision "accept"`).
	out := renderOutput(DialectAgy, "PreToolUse", &accumulator{})
	if !strings.Contains(out, `"decision":"allow"`) {
		t.Errorf("agy allow must be explicit allow, got %s", out)
	}
	if strings.Contains(out, "accept") {
		t.Errorf("agy must not emit pre-1.1.0 accept token, got %s", out)
	}
	// agy's reject token is "deny", NOT "block" (verified: block is ignored).
	outB := renderOutput(DialectAgy, "PreToolUse", &accumulator{Decision: "block", Reason: "danger"})
	if !strings.Contains(outB, `"decision":"deny"`) || !strings.Contains(outB, "danger") {
		t.Errorf("agy reject must be deny, got %s", outB)
	}
	if strings.Contains(outB, `"block"`) {
		t.Errorf("agy must not emit block (ignored by agy), got %s", outB)
	}
}

func TestRenderOutput_CopilotFailClosed(t *testing.T) {
	out := renderOutput(DialectCopilot, "PreToolUse", &accumulator{})
	if !strings.Contains(out, `"permissionDecision":"allow"`) {
		t.Errorf("copilot allow must be explicit, got %s", out)
	}
	outB := renderOutput(DialectCopilot, "PreToolUse", &accumulator{Decision: "block", Reason: "no"})
	if !strings.Contains(outB, `"permissionDecision":"deny"`) || !strings.Contains(outB, "permissionDecisionReason") {
		t.Errorf("copilot deny, got %s", outB)
	}
}

func TestRenderOutput_GeminiQwen(t *testing.T) {
	for _, d := range []string{DialectGemini, DialectQwen} {
		out := renderOutput(d, "PreToolUse", &accumulator{})
		if !strings.Contains(out, `"decision":"allow"`) {
			t.Errorf("%s allow, got %s", d, out)
		}
		outB := renderOutput(d, "PreToolUse", &accumulator{Decision: "block", Reason: "x"})
		if !strings.Contains(outB, `"decision":"deny"`) {
			t.Errorf("%s deny, got %s", d, outB)
		}
	}
}

func TestRenderOutput_Grok(t *testing.T) {
	out := renderOutput(DialectGrok, "PreToolUse", &accumulator{})
	if !strings.Contains(out, `"decision":"allow"`) {
		t.Errorf("grok allow must be explicit, got %s", out)
	}
	outB := renderOutput(DialectGrok, "PreToolUse", &accumulator{Decision: "block", Reason: "unsafe"})
	if !strings.Contains(outB, `"decision":"deny"`) || !strings.Contains(outB, "unsafe") {
		t.Errorf("grok deny, got %s", outB)
	}
	// Exit 2 on deny (docs: exit 2 = explicit deny).
	code, stderr := DialectExit(DialectGrok, outB)
	if code != 2 || stderr != "unsafe" {
		t.Errorf("DialectExit grok deny: code=%d stderr=%q want 2/unsafe", code, stderr)
	}
	codeOK, _ := DialectExit(DialectGrok, out)
	if codeOK != 0 {
		t.Errorf("DialectExit grok allow: code=%d want 0", codeOK)
	}
}

func TestRenderOutput_AllDialectsValidJSON(t *testing.T) {
	// Every dialect must emit parseable JSON on allow — critical for Copilot,
	// whose preToolUse is fail-closed (non-JSON/non-zero would deny).
	for _, d := range []string{DialectClaude, DialectGemini, DialectQwen, DialectAgy, DialectCopilot, DialectOpencode, DialectGrok} {
		out := renderOutput(d, "PreToolUse", &accumulator{})
		var v any
		if err := json.Unmarshal([]byte(out), &v); err != nil {
			t.Errorf("dialect %s emitted invalid JSON %q: %v", d, out, err)
		}
	}
}

func TestRenderOutput_MessagePropagation(t *testing.T) {
	// Non-claude dialects surface handler messages as systemMessage.
	out := renderOutput(DialectAgy, "PreToolUse", &accumulator{Messages: []noticeMsg{{Text: "hi"}}})
	if !strings.Contains(out, `"systemMessage":"hi"`) {
		t.Errorf("agy systemMessage, got %s", out)
	}
}

func TestNormalizeDialect(t *testing.T) {
	cases := map[string]string{
		"agy": "agy", "antigravity": "agy", "AGY": "agy", " antigravity-cli ": "agy",
		"copilot": "copilot", "github-copilot": "copilot",
		"qwen-code": "qwen", "gemini-cli": "gemini",
		"opencode": "opencode",
		"grok":     "grok", "grok-cli": "grok", "xai": "grok", "GROK": "grok",
		"": "claude", "weird-unknown": "claude",
	}
	for in, want := range cases {
		if got := NormalizeDialect(in); got != want {
			t.Errorf("NormalizeDialect(%q)=%q want %q", in, got, want)
		}
	}
}

// --- Tool-name + arg canonicalization (security handlers fire cross-dialect) ---

func TestCanonicalToolName(t *testing.T) {
	cases := []struct{ d, in, want string }{
		{DialectAgy, "run_command", "Bash"},
		{DialectGemini, "run_shell_command", "Bash"},
		{DialectGemini, "write_file", "Write"},
		{DialectQwen, "replace", "Edit"},
		{DialectCopilot, "bash", "Bash"},
		{DialectOpencode, "edit", "Edit"},
		{DialectGrok, "run_terminal_command", "Bash"},
		{DialectGrok, "search_replace", "Edit"},
		{DialectGrok, "read_file", "Read"},
		{DialectAgy, "unknown_tool", "unknown_tool"}, // unmapped → pass-through
		{DialectClaude, "Bash", "Bash"},
	}
	for _, c := range cases {
		if got := canonicalToolName(c.d, c.in); got != c.want {
			t.Errorf("canonicalToolName(%s,%q)=%q want %q", c.d, c.in, got, c.want)
		}
	}
}

func TestParseInputDialect_AgyCanonicalizes(t *testing.T) {
	// run_command → Bash so bash_safety's "Bash" matcher fires; CommandLine →
	// command so it reads the shell string. Originals preserved.
	raw := `{"toolCall":{"name":"run_command","args":{"CommandLine":"ls","Cwd":"/tmp"}}}`
	name, in := parseInputDialect(DialectAgy, raw)
	if name != "Bash" {
		t.Errorf("agy run_command should canonicalize to Bash, got %q", name)
	}
	if in["command"] != "ls" {
		t.Errorf("agy CommandLine should alias to command, got %v", in)
	}
	if in["CommandLine"] != "ls" {
		t.Errorf("original CommandLine should be preserved, got %v", in)
	}
}

// End-to-end through DispatchDialect: agy lock-up regression — a benign tool
// call must NOT come back empty (which agy reads as default-deny).
func TestDispatchDialect_AgyNeverEmptyOnAllow(t *testing.T) {
	raw := `{"toolCall":{"name":"run_command","args":{"CommandLine":"echo hi"}}}`
	out := strings.TrimSpace(DispatchDialect("PreToolUse", "agy", raw))
	if out == "{}" || out == "" {
		t.Fatalf("agy allow must never be empty/{} (would lock up), got %q", out)
	}
	if !strings.Contains(out, `"decision":"allow"`) {
		t.Errorf("agy allow should carry allow, got %s", out)
	}
}

// qwen/gemini PreToolUse gate on exit code, not stdout JSON — a deny must exit 2.
func TestDialectExit(t *testing.T) {
	cases := []struct {
		dialect, output string
		wantCode        int
	}{
		{DialectQwen, `{"decision":"deny","reason":"x"}`, 2},
		{DialectQwen, `{"decision":"allow"}`, 0},
		{DialectGemini, `{"decision":"deny","reason":"y"}`, 2},
		{DialectAgy, `{"decision":"deny","reason":"z"}`, 0},  // agy honors stdout at exit 0
		{DialectClaude, `{"decision":"block"}`, 0},           // claude: always exit 0
		{DialectCopilot, `{"permissionDecision":"deny"}`, 2}, // copilot: stdout JSON plus exit 2 (docs: exit 2 = deny)
	}
	for _, c := range cases {
		if code, _ := DialectExit(c.dialect, c.output); code != c.wantCode {
			t.Errorf("DialectExit(%s,%s)=%d want %d", c.dialect, c.output, code, c.wantCode)
		}
	}
	if _, s := DialectExit(DialectQwen, `{"decision":"deny","reason":"boom"}`); s != "boom" {
		t.Errorf("qwen deny stderr=%q want boom", s)
	}
}

// DialectExit receives the raw --dialect flag, so an alias must gate the same
// way as the canonical name: a block that exits 0 under "kimi-code" is a gate
// that silently stopped working for whoever wrote the alias in their config.
func TestDialectExit_AliasesBlockLikeCanonical(t *testing.T) {
	block := `{"decision":"block","reason":"nope"}`
	for _, alias := range []string{"codex-cli", "openai-codex", "kimi-code", "kimi-cli", "hermes-agent"} {
		if code, stderr := DialectExit(alias, block); code != 2 || stderr != "nope" {
			t.Errorf("%s: code=%d stderr=%q, want 2 / nope", alias, code, stderr)
		}
	}
}

// Hermes file tools name the path "path"; the write/edit guards read
// "file_path". The alias keeps the original key.
func TestParseInputDialect_HermesPathAliasesFilePath(t *testing.T) {
	raw := `{"tool_name":"write_file","tool_input":{"path":"/tmp/x/SKILL.md","content":"hi"}}`
	name, in := parseInputDialect(DialectHermes, raw)
	if name != "Write" || in["file_path"] != "/tmp/x/SKILL.md" || in["path"] != "/tmp/x/SKILL.md" {
		t.Fatalf("name=%q input=%v", name, in)
	}
}

// Copilot documents exit 2 as deny for preToolUse; its Claude-compatible
// (PascalCase) path is not confirmed to read the flat permissionDecision, so a
// deny must also exit 2 or it may run the tool.
func TestDialectExit_CopilotDenyExitsTwo(t *testing.T) {
	out := `{"permissionDecision":"deny","permissionDecisionReason":"nope"}`
	if code, stderr := DialectExit("copilot", out); code != 2 || stderr != "nope" {
		t.Fatalf("code=%d stderr=%q, want 2 / nope", code, stderr)
	}
	if code, _ := DialectExit("copilot", `{"permissionDecision":"allow"}`); code != 0 {
		t.Fatalf("allow exited %d", code)
	}
}

// Copilot's camelCase per-turn stop event is agentStop.
func TestNormalizeEventName_CopilotAgentStop(t *testing.T) {
	if got := normalizeEventName("agentStop"); got != "Stop" {
		t.Fatalf("agentStop -> %q, want Stop", got)
	}
}
