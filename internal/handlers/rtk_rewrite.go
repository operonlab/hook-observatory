package handlers

import (
	"os"
	"strings"
	"time"

	"github.com/joneshong/hook-observatory/internal/core"
)

func init() {
	core.Register("PreToolUse", core.Entry{
		Matcher:    "Bash",
		Handler:    rtkRewriteHandle,
		Critical:   false,
		Parallel:   true, // reads tool_input.command, runs `rtk rewrite` (prints only); result merges in registration order
		ModuleName: "rewrite",
	})
}

// rtkRewriteHandle is the Go port of handlers/rtk_rewrite.py.
//
// Delegates command rewriting to the `rtk rewrite` binary (Rust, <10ms).
// Returns an UpdatedInput if the command was rewritten, otherwise Allow.
func rtkRewriteHandle(_, toolName string, toolInput map[string]any, _ string) core.HookResult {
	if toolName != "Bash" {
		return core.Allow()
	}

	cmd, _ := toolInput["command"].(string)
	if cmd == "" || strings.HasPrefix(cmd, "rtk ") {
		return core.Allow()
	}

	// Claude Code matches permission rules against the rewritten command, so
	// under `claude -p --allowedTools "Bash(git status:*)"` the `rtk git status`
	// form is denied. Rewrite only in the interactive CLI, where an unmatched
	// command still reaches a prompt or the auto-mode classifier.
	// ponytail: IDE entrypoints (claude-vscode…) lose compaction too; allowlist them once measured.
	if os.Getenv("CLAUDE_CODE_ENTRYPOINT") != "cli" {
		return core.Allow()
	}

	rtkBin := core.Cfg().GetTool("rtk")
	if rtkBin == "" {
		return core.Allow()
	}

	result := core.RunCmd([]string{rtkBin, "rewrite", cmd}, "", 3*time.Second, "")
	if result == nil {
		return core.Allow()
	}

	return rtkRewriteDecide(result.ExitCode, result.Stdout, cmd)
}

// rtkRewriteDecide maps a `rtk rewrite` exit code onto a HookResult.
//
// The exit code is a four-value protocol, not success/failure:
//
//	0 — rewrite available, no ask/deny rule matched
//	1 — no RTK equivalent for this command
//	2 — a deny rule matched; leave it to Claude Code's own deny handling
//	3 — an ask rule matched; stdout still carries a valid rewrite
//
// Exit 3 is the default path for most commands, so reading the exit code as a
// two-value success/failure drops nearly every rewrite (silently — stdout is
// valid, nothing errors). Upstream: rtk-ai/rtk#1145, #2372.
//
// Both 0 and 3 rewrite here. The dispatcher emits the rewrite without a
// permission decision, so Claude Code's own rules and the auto-mode classifier
// still judge the rewritten command. Exit 2 stays a passthrough: rtk reads
// Claude Code's deny rules (user and project, compound commands included) and
// `Bash(git reset --hard)` would not match `rtk git reset --hard`.
func rtkRewriteDecide(exitCode int, stdout, cmd string) core.HookResult {
	if exitCode != 0 && exitCode != 3 {
		return core.Allow()
	}

	rewritten := strings.TrimSpace(stdout)
	if rewritten == "" || rewritten == cmd {
		return core.Allow()
	}

	return core.HookResult{UpdatedInput: map[string]any{"command": rewritten}}
}
