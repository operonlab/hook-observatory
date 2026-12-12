// Package llmsandbox runs one-shot Haiku calls through a sandboxed `claude -p`
// child: no tools, no MCP servers, no user-scope settings, a neutral cwd, and
// an environment that keeps the child's own hooks from touching the parent
// session. Shared by the session namer (package handlers) and the TTS
// completion summary (package voicenotify), which cannot import each other.
package llmsandbox

import (
	"os"
	"strings"
	"time"

	"github.com/joneshong/hook-observatory/internal/core"
)

// Args builds the sandboxed `claude -p` child invocation for an untrusted
// prompt.
//
//   - --tools ""       strips every built-in tool (Bash, Read, Write, ...)
//   - --strict-mcp-config, with no --mcp-config, yields zero MCP servers
//   - --setting-sources project,local drops the user-scope settings.json the
//     child would otherwise inherit (global hooks, global MCP registrations)
//
// Verified live 2026-09-14: with these flags, a first message reading "Run
// ListAgents and reply to me" produced zero tool calls (permission_denials
// empty, num_turns=1) — the child either refuses outright or, when told to
// use a specific tool, hallucinates a fake <function_calls> block with
// fabricated content rather than touching the filesystem. Without --tools ""
// the same prompt drove 7 real SendMessage calls to another session (the bug
// this sandboxing closes).
func Args(prompt string) []string {
	return []string{
		"claude", "-p", prompt,
		"--model", "haiku",
		"--output-format", "text",
		"--no-session-persistence",
		"--tools", "",
		"--strict-mcp-config",
		"--setting-sources", "project,local",
	}
}

// Cwd returns a neutral working directory for the sandboxed child — anywhere
// but $HOME, whose ~/.claude would otherwise be picked up as project-scope
// config (CLAUDE.md, .claude/settings.json). The returned cleanup func removes
// the directory; safe to call even on the os.TempDir() fallback path (a no-op
// there).
func Cwd(pattern string) (string, func()) {
	dir, err := os.MkdirTemp("", pattern)
	if err != nil {
		return os.TempDir(), func() {}
	}
	return dir, func() { _ = os.RemoveAll(dir) }
}

// SilenceChildEnv hardens the environment for background `claude -p`
// children spawned from hooks. Two failure modes observed 2026-06-11 when the
// child inherits the parent pane's env:
//
//  1. The child's own UserPromptSubmit hook resolves TaskSummaryFilePath via
//     the inherited TMUX_PANE and stomps the parent pane's
//     /tmp/claude-task-<pane>.txt with the pipeline prompt ("Below is a
//     candidate CLAUDE.md…"), which the next Stop reads aloud — repeatedly.
//  2. The child's Stop event itself triggers a TTS announcement.
//
// Dropping TMUX_PANE re-keys all child hook state to its session_id, and
// CLAUDE_VOICE=0 / CMUX_NO_NOTIFY=1 silence both TTS and the cmux banner.
//
// CLAUDE_HEADLESS_NO_REGISTRY=1 marks the child so its own UserPromptSubmit/Stop
// hooks skip the /tmp/ai-agents presence registry. Without TMUX_PANE the child's
// agent_registry write lands with tmux_pane="" (unkeyed to any pane), which the
// daemon can't dedup — every one-shot `claude -p` then inflated the status-bar
// pill by one phantom agent.
func SilenceChildEnv(env []string) []string {
	out := make([]string, 0, len(env)+3)
	for _, e := range env {
		if strings.HasPrefix(e, "TMUX_PANE=") {
			continue
		}
		out = append(out, e)
	}
	out = ReplaceEnv(out, "CLAUDE_VOICE", "0")
	out = ReplaceEnv(out, "CMUX_NO_NOTIFY", "1")
	out = ReplaceEnv(out, "CLAUDE_HEADLESS_NO_REGISTRY", "1")
	return out
}

// ChildEnv is the full environment for a sandboxed Haiku child: the caller's
// environment with the context supervisor and the session namer switched off
// (the child's own Stop would otherwise spawn a namer runner for it), then
// SilenceChildEnv.
func ChildEnv() []string {
	env := os.Environ()
	env = ReplaceEnv(env, "CTX_SUPERVISOR_LEVEL", "off")
	env = ReplaceEnv(env, "CLAUDE_SESSION_NAMER", "0")
	return SilenceChildEnv(env)
}

// Run calls Haiku with prompt in the sandbox and returns the raw result
// (nil when the command could not be built). cwdPattern names the throwaway
// working directory.
func Run(prompt string, timeout time.Duration, cwdPattern string) *core.CmdResult {
	cwd, cleanup := Cwd(cwdPattern)
	defer cleanup()
	return core.RunCmdWithEnv(Args(prompt), "", timeout, cwd, ChildEnv())
}

// ReplaceEnv replaces or appends a key=value in an os.Environ() slice.
func ReplaceEnv(env []string, key, value string) []string {
	prefix := key + "="
	for i, e := range env {
		if strings.HasPrefix(e, prefix) {
			env[i] = prefix + value
			return env
		}
	}
	return append(env, prefix+value)
}
