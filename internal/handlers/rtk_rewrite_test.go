package handlers

import (
	"testing"

	"github.com/joneshong/hook-observatory/internal/core"
)

func TestRtkRewriteNonBash(t *testing.T) {
	// Edge: non-Bash tool → always allow
	res := rtkRewriteHandle("PreToolUse", "Write", map[string]any{"command": "ls -la"}, "")
	if res.IsBlock() || res.UpdatedInput != nil {
		t.Errorf("non-Bash tool should passthrough, got %+v", res)
	}
}

func TestRtkRewriteEmptyCommand(t *testing.T) {
	// Edge: empty command → allow
	res := rtkRewriteHandle("PreToolUse", "Bash", map[string]any{"command": ""}, "")
	if res.IsBlock() || res.UpdatedInput != nil {
		t.Errorf("empty command should allow, got %+v", res)
	}
}

func TestRtkRewriteAlreadyRtk(t *testing.T) {
	// Edge: command already starts with `rtk ` → allow (skip re-rewriting)
	res := rtkRewriteHandle("PreToolUse", "Bash", map[string]any{"command": "rtk ls -la"}, "")
	if res.IsBlock() || res.UpdatedInput != nil {
		t.Errorf("already-rtk command should allow, got %+v", res)
	}
}

// `rtk rewrite` speaks a four-value exit protocol, not a two-value one:
//
//	0 = rewrite, no ask/deny rule matched
//	1 = no RTK equivalent
//	2 = deny rule matched (leave it to the native deny path)
//	3 = ask rule matched — stdout still carries a valid rewrite
//
// Exit 3 is the default path for most commands, so treating it as failure
// silently drops nearly every rewrite. See rtk-ai/rtk#1145, #2372.
func TestRtkRewriteDecideExitProtocol(t *testing.T) {
	cases := []struct {
		name     string
		exitCode int
		stdout   string
		cmd      string
		want     string // expected rewritten command; "" means passthrough
	}{
		{"exit0 rewrites", 0, "rtk ls -la /tmp\n", "ls -la /tmp", "rtk ls -la /tmp"},
		{"exit3 rewrites", 3, "rtk ls -la /tmp\n", "ls -la /tmp", "rtk ls -la /tmp"},
		{"exit3 read", 3, "rtk read /etc/hosts\n", "cat /etc/hosts", "rtk read /etc/hosts"},
		{"exit1 passthrough", 1, "", "echo hello", ""},
		{"exit2 deny passthrough", 2, "rtk rm -rf x", "rm -rf x", ""},
		{"exit3 empty stdout", 3, "  \n", "ls", ""},
		{"exit3 unchanged", 3, "ls -la /tmp", "ls -la /tmp", ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := rtkRewriteDecide(tc.exitCode, tc.stdout, tc.cmd)
			if res.IsBlock() {
				t.Fatalf("rtk_rewrite must never block, got %q", res.Reason)
			}
			got := ""
			if res.UpdatedInput != nil {
				got, _ = res.UpdatedInput["command"].(string)
			}
			if got != tc.want {
				t.Errorf("exit=%d stdout=%q: got rewrite %q, want %q",
					tc.exitCode, tc.stdout, got, tc.want)
			}
		})
	}
}

// Headless runs match --allowedTools against the rewritten command, so only
// the interactive CLI may rewrite. Needs a real rtk: without one, both paths
// return Allow and the test could not tell them apart.
func TestRtkRewriteOnlyInInteractiveCLI(t *testing.T) {
	if core.Cfg().GetTool("rtk") == "" {
		t.Skip("rtk not installed")
	}
	for _, ep := range []string{"sdk-cli", "sdk-ts", ""} {
		t.Setenv("CLAUDE_CODE_ENTRYPOINT", ep)
		res := rtkRewriteHandle("PreToolUse", "Bash", map[string]any{"command": "ls -la /tmp"}, "")
		if res.UpdatedInput != nil {
			t.Errorf("entrypoint %q must not rewrite, got %v", ep, res.UpdatedInput)
		}
	}
	t.Setenv("CLAUDE_CODE_ENTRYPOINT", "cli")
	res := rtkRewriteHandle("PreToolUse", "Bash", map[string]any{"command": "ls -la /tmp"}, "")
	if got, _ := res.UpdatedInput["command"].(string); got != "rtk ls -la /tmp" {
		t.Errorf("interactive cli should rewrite, got %q", got)
	}
}

func TestRtkRewriteNoRtkBinary(t *testing.T) {
	// Happy path: rtk binary not found → allow (fail-open)
	// GetTool("rtk") returns "" if not installed; test just verifies we allow
	res := rtkRewriteHandle("PreToolUse", "Bash", map[string]any{"command": "ls -la /tmp"}, "")
	// Result is either allow (no rtk) or UpdatedInput (rtk installed)
	// In both cases should NOT block
	if res.IsBlock() {
		t.Errorf("rtk_rewrite should never block, got: %q", res.Reason)
	}
}
