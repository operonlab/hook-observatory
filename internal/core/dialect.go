package core

import (
	"encoding/json"
	"strings"
)

// Dialect identifies which CLI's hook protocol this invocation speaks.
// Agentic CLIs use different input layouts and
// allow/deny vocabulary AND a different default policy — see the matrix in
// ~/.claude/plans/hook-observatory-cross-cli-dialect-adapter.md.
//
// The dispatcher keeps a single neutral representation internally; only the
// input parse (parseInputDialect) and the output render (renderOutput) are
// dialect-aware. This is horizontal compatibility: every CLI is a first-class
// peer, none is forced to imitate Claude Code.
const (
	DialectClaude   = "claude"
	DialectGemini   = "gemini"
	DialectQwen     = "qwen"
	DialectAgy      = "agy"
	DialectCopilot  = "copilot"
	DialectOpencode = "opencode"
	DialectGrok     = "grok"
	DialectCodex    = "codex"
	DialectKimi     = "kimi"
	DialectHermes   = "hermes"
)

// NormalizeDialect resolves a raw --dialect flag value to a known dialect,
// defaulting to claude (the original protocol) for empty/unknown values so
// existing Claude Code installs keep working with no flag.
func NormalizeDialect(d string) string {
	switch strings.ToLower(strings.TrimSpace(d)) {
	case "claude", "claude-code", "claudecode":
		return DialectClaude
	case "gemini", "gemini-cli":
		return DialectGemini
	case "qwen", "qwen-code", "qwencode":
		return DialectQwen
	case "agy", "antigravity", "antigravity-cli":
		return DialectAgy
	case "copilot", "copilot-cli", "github-copilot":
		return DialectCopilot
	case "opencode":
		return DialectOpencode
	case "grok", "grok-cli", "grok-build", "xai":
		return DialectGrok
	case "codex", "codex-cli", "openai-codex":
		return DialectCodex
	case "kimi", "kimi-code", "kimi-cli":
		return DialectKimi
	case "hermes", "hermes-agent":
		return DialectHermes
	default:
		return DialectClaude
	}
}

// parseInputDialect extracts (toolName, toolInput) from a hook payload
// according to the calling CLI's input layout. Fail-open: returns zero values
// on malformed JSON or missing fields (handlers then run as catch-all only).
//
// Layout families (verified — agy/copilot from first-hand probes, not docs):
//
//	claude/gemini/qwen/opencode → top-level  tool_name + tool_input (object)
//	agy/antigravity             → nested     toolCall.name + toolCall.args (PascalCase keys)
//	copilot                     → top-level  toolName + toolArgs (JSON-encoded STRING)
//	grok                        → top-level  toolName + toolInput (object); docs 10-hooks.md
func parseInputDialect(dialect, raw string) (toolName string, toolInput map[string]any) {
	toolInput = map[string]any{}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
		return
	}

	switch dialect {
	case DialectAgy:
		// Antigravity: {"toolCall":{"name":"run_command","args":{"CommandLine":...,"Cwd":...}}}
		if tc, ok := parsed["toolCall"].(map[string]any); ok {
			if n, ok := tc["name"].(string); ok {
				toolName = n
			}
			if a, ok := tc["args"].(map[string]any); ok {
				toolInput = a
			}
		}
	case DialectCopilot:
		if n, ok := parsed["tool_name"].(string); ok {
			toolName = n
			if ti, ok := parsed["tool_input"].(map[string]any); ok {
				toolInput = ti
			}
		} else {
			// Copilot camelCase hooks encode toolArgs as a JSON string.
			if n, ok := parsed["toolName"].(string); ok {
				toolName = n
			}
			if s, ok := parsed["toolArgs"].(string); ok && s != "" {
				var args map[string]any
				if err := json.Unmarshal([]byte(s), &args); err == nil {
					toolInput = args
				}
			} else if a, ok := parsed["toolArgs"].(map[string]any); ok {
				toolInput = a
			}
		}
	case DialectGrok:
		// Grok Build TUI (user-guide/10-hooks.md): toolName + toolInput object.
		// Example: {"hookEventName":"pre_tool_use","toolName":"run_terminal_command",
		//           "toolInput":{"command":"npm test"},...}
		if n, ok := parsed["toolName"].(string); ok {
			toolName = n
		}
		if ti, ok := parsed["toolInput"].(map[string]any); ok {
			toolInput = ti
		}
	default:
		// claude, gemini, qwen, opencode (shim normalizes to this shape).
		if n, ok := parsed["tool_name"].(string); ok {
			toolName = n
		}
		if ti, ok := parsed["tool_input"].(map[string]any); ok {
			toolInput = ti
		}
	}

	// Canonicalize to the tool name + arg keys that handler matchers expect
	// (bash_safety matches "Bash" and reads "command"), so security handlers
	// fire across every dialect — not just claude.
	toolName = canonicalToolName(dialect, toolName)
	canonicalizeArgs(dialect, toolInput)
	return
}

// canonicalToolNames maps each dialect's native tool names to the canonical
// Claude Code names that handler matchers expect. Unlisted names pass through
// unchanged (observability-only, matched by catch-all handlers).
//
// Shell execution is mapped where its native name is verified. Non-shell tools
// are mapped where the CLI's tool names are documented or first-hand verified. agy's
// non-shell tool names are NOT yet first-hand verified, so only run_command is
// listed — guessing would risk mis-tagging a benign tool as Bash. See plan §6.
var canonicalToolNames = map[string]map[string]string{
	DialectAgy: {
		"run_command": "Bash", // first-hand verified via probe
	},
	DialectGemini: {
		"run_shell_command": "Bash",
		"write_file":        "Write",
		"replace":           "Edit",
		"read_file":         "Read",
	},
	DialectQwen: {
		"run_shell_command": "Bash",
		"write_file":        "Write",
		"replace":           "Edit",
		"read_file":         "Read",
	},
	DialectCopilot: {
		"bash": "Bash",
	},
	DialectOpencode: {
		"bash":  "Bash",
		"edit":  "Edit",
		"write": "Write",
		"read":  "Read",
	},
	DialectHermes: {
		"terminal":   "Bash",  // ~/.hermes/hermes-agent/tools/terminal_tool.py:1822,1827
		"read_file":  "Read",  // ~/.hermes/hermes-agent/tools/file_tools.py:1275
		"write_file": "Write", // ~/.hermes/hermes-agent/tools/file_tools.py:1297
		"patch":      "Edit",  // ~/.hermes/hermes-agent/tools/file_tools.py:1315,1332-1350
	},
	// Ground-truthed from Grok Build TUI tool ids (user-guide + --tools examples).
	DialectGrok: {
		"run_terminal_command": "Bash",
		"run_terminal_cmd":     "Bash", // alias seen in some docs
		"read_file":            "Read",
		"search_replace":       "Edit",
		"web_search":           "WebSearch",
		"web_fetch":            "WebFetch",
		"grep":                 "Grep",
	},
}

func canonicalToolName(dialect, name string) string {
	if m, ok := canonicalToolNames[dialect]; ok {
		if c, ok := m[name]; ok {
			return c
		}
	}
	return name
}

// canonicalizeArgs aliases CLI-specific argument keys to the canonical keys
// handlers read, without dropping the originals. agy uses PascalCase
// CommandLine/Cwd.
func canonicalizeArgs(dialect string, args map[string]any) {
	if dialect == DialectAgy {
		aliasArg(args, "CommandLine", "command")
		aliasArg(args, "Cwd", "cwd")
	}
	if dialect == DialectHermes {
		// read_file / write_file / patch name the target "path"
		// (~/.hermes/hermes-agent/tools/file_tools.py); write/edit guards read file_path.
		aliasArg(args, "path", "file_path")
	}
}

func aliasArg(args map[string]any, from, to string) {
	if v, ok := args[from]; ok {
		if _, exists := args[to]; !exists {
			args[to] = v
		}
	}
}

// renderOutput converts the merged accumulator into the calling CLI's output
// dialect.
//
// The critical asymmetry: default-allow CLIs (claude, gemini, qwen, opencode)
// may stay silent / minimal on allow, but default-DENY CLIs (agy, copilot)
// MUST emit an explicit allow token — otherwise every tool call is rejected
// (this was the agy lock-up). Verified first-hand: agy needs {"decision":"allow"}.
//
// SAFETY RED LINE: the claude path delegates to buildOutput. It must never emit
// an unconditional permission "allow" for claude, or it would bypass Claude
// Code's user permission prompts.
func renderOutput(dialect, eventType string, a *accumulator) string {
	// UserPromptSubmit passthrough text is dialect-agnostic, unless the
	// dialect is claude and a handler also set SessionTitle — a claude-only
	// hookSpecificOutput field (see buildOutput) that needs the structured
	// envelope instead of bare stdout. Other dialects have no sessionTitle
	// concept, so passthrough text still wins there exactly as it did before.
	sessionTitleForClaude := dialect == DialectClaude && a.SessionTitle != ""
	if eventType == "UserPromptSubmit" && len(a.PassthroughParts) > 0 && !sessionTitleForClaude {
		return strings.Join(a.PassthroughParts, "\n")
	}

	if dialect == DialectClaude || dialect == DialectCodex || dialect == DialectKimi || dialect == DialectHermes {
		return buildOutput(eventType, a) // claude's own hook-output contract
	}

	blocked := a.Decision == "block"
	out := map[string]any{}

	switch dialect {
	case DialectAgy:
		// Verified first-hand (decision matrix probe, agy 1.1.0, 2026-07-10):
		// agy's vocabulary is allow / deny. The pre-1.1.0 token "accept" now
		// fails hard with `unknown pre-tool hook decision "accept"` and the
		// call is rejected even under --dangerously-skip-permissions. "block"
		// is NOT honored (the tool runs anyway) — only "deny" actually rejects.
		if blocked {
			out["decision"] = "deny"
			if a.Reason != "" {
				out["reason"] = a.Reason
			}
		} else {
			out["decision"] = "allow" // default-deny → explicit allow required
		}
	case DialectCopilot:
		if blocked {
			out["permissionDecision"] = "deny"
			if a.Reason != "" {
				out["permissionDecisionReason"] = a.Reason
			}
		} else {
			out["permissionDecision"] = "allow" // fail-closed → be explicit
		}
	case DialectGemini, DialectQwen:
		if blocked {
			out["decision"] = "deny"
			if a.Reason != "" {
				out["reason"] = a.Reason
			}
		} else {
			out["decision"] = "allow"
		}
	case DialectOpencode:
		// Consumed by the opencode plugin shim, which throws on "block".
		if blocked {
			out["decision"] = "block"
			if a.Reason != "" {
				out["reason"] = a.Reason
			}
		} else {
			out["decision"] = "allow"
		}
	case DialectGrok:
		// Docs (10-hooks.md): allow → {"decision":"allow"}; deny →
		// {"decision":"deny","reason":"..."}. Exit 2 also means deny (see DialectExit).
		if blocked {
			out["decision"] = "deny"
			if a.Reason != "" {
				out["reason"] = a.Reason
			}
		} else {
			out["decision"] = "allow"
		}
	default:
		return buildOutput(eventType, a)
	}

	// Surface handler messages (budget warnings, systemMessage) where the
	// dialect has a field for it. All five non-claude CLIs accept systemMessage.
	if len(a.Messages) > 0 {
		out["systemMessage"] = joinMessages(a.Messages)
	}
	return mustMarshal(out)
}

// DialectExit reports the process exit code + stderr text for a rendered output
// under a given dialect.
//
// Most CLIs read the stdout JSON decision and expect exit 0 (the "always exit 0"
// contract). qwen/gemini PreToolUse, however, gate on the EXIT CODE (2 = block)
// and do NOT parse the stdout JSON decision — verified first-hand against qwen
// 0.17.1's cli.js, where PreToolUse honors only the exit code (the JSON-decision
// path is a different event, PermissionRequest). So a deny must exit 2 with the
// reason on stderr. The stdout JSON is still emitted as a belt-and-suspenders
// signal for versions/CLIs that do parse it.
//
// agy is excluded: it honors stdout decision:deny at exit 0 (verified). claude
// and opencode also stay exit 0. Grok, codex, kimi, hermes and copilot document
// exit 2 as a deny; they get both the stdout JSON and exit 2.
func DialectExit(dialect, output string) (code int, stderr string) {
	// main passes the raw --dialect flag; aliases must gate like canonical names.
	dialect = NormalizeDialect(dialect)
	switch dialect {
	case DialectQwen, DialectGemini, DialectGrok, DialectCodex, DialectKimi, DialectHermes:
		var o map[string]any
		if err := json.Unmarshal([]byte(output), &o); err == nil {
			blocked := o["decision"] == "deny"
			if dialect == DialectCodex || dialect == DialectKimi || dialect == DialectHermes {
				blocked = blocked || o["decision"] == "block"
				if specific, ok := o["hookSpecificOutput"].(map[string]any); ok && specific["permissionDecision"] == "deny" {
					blocked = true
					if reason, ok := specific["permissionDecisionReason"].(string); ok && reason != "" {
						return 2, reason
					}
				}
			}
			if blocked {
				reason, _ := o["reason"].(string)
				return 2, reason
			}
		}
	case DialectCopilot:
		// Docs: exit 2 is a deny for preToolUse. Whether the Claude-compatible
		// (PascalCase) path reads the flat permissionDecision is unverified, so
		// exit 2 backs it up.
		var o map[string]any
		if err := json.Unmarshal([]byte(output), &o); err == nil && o["permissionDecision"] == "deny" {
			reason, _ := o["permissionDecisionReason"].(string)
			return 2, reason
		}
	}
	return 0, ""
}
