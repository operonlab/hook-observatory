package core

import (
	"encoding/json"
	"strings"
	"testing"
)

// Claude Code's hook contract has no "message" key; a message emitted under it
// is silently dropped. These two guard the key name on both output paths.
func TestBuildOutputBlockUsesSystemMessage(t *testing.T) {
	a := &accumulator{Decision: "block", Reason: "nope", Messages: []noticeMsg{{Text: "budget warning"}}}
	assertSystemMessageOnly(t, buildOutput("PreToolUse", a), "budget warning")
}

func TestBuildOutputNormalUsesSystemMessage(t *testing.T) {
	a := &accumulator{Messages: []noticeMsg{{Text: "STALL EXIT"}}}
	assertSystemMessageOnly(t, buildOutput("SessionStart", a), "STALL EXIT")
}

func assertSystemMessageOnly(t *testing.T, raw, want string) {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("output not valid JSON: %v\nraw=%s", err, raw)
	}
	if _, ok := out["message"]; ok {
		t.Errorf("output must not carry a \"message\" key (claude ignores it), got %s", raw)
	}
	got, ok := out["systemMessage"].(string)
	if !ok {
		t.Fatalf("expected a \"systemMessage\" string, got %s", raw)
	}
	if got != want {
		t.Errorf("systemMessage = %q, want %q", got, want)
	}
}

// systemMessage renders to the operator; only additionalContext reaches the
// model. A SessionStart handoff has to do both, and no other event may pay the
// per-call token cost of context injection.
func TestBuildOutputSessionStartAlsoInjectsContext(t *testing.T) {
	a := &accumulator{Messages: []noticeMsg{{Text: "[Context Relay] 接續自 pane-1 的工作"}}}
	raw := buildOutput("SessionStart", a)

	var out map[string]any
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("output not valid JSON: %v\nraw=%s", err, raw)
	}
	hso, ok := out["hookSpecificOutput"].(map[string]any)
	if !ok {
		t.Fatalf("SessionStart must carry hookSpecificOutput, got %s", raw)
	}
	if hso["hookEventName"] != "SessionStart" {
		t.Errorf("hookEventName = %v, want SessionStart", hso["hookEventName"])
	}
	if got := hso["additionalContext"]; got != "[Context Relay] 接續自 pane-1 的工作" {
		t.Errorf("additionalContext = %v", got)
	}
	if out["systemMessage"] != "[Context Relay] 接續自 pane-1 的工作" {
		t.Errorf("systemMessage must still be present for the operator, got %s", raw)
	}
}

func TestBuildOutputNonSessionStartHasNoAdditionalContext(t *testing.T) {
	for _, ev := range []string{"PreCompact", "PostToolUse", "Stop"} {
		raw := buildOutput(ev, &accumulator{Messages: []noticeMsg{{Text: "note"}}})
		if strings.Contains(raw, "additionalContext") {
			t.Errorf("%s must not inject model context, got %s", ev, raw)
		}
	}
}

// A handler whose warning only the model can act on opts into ModelContext.
// Verified against claude 2.1.246: a PreToolUse hook returning
// hookSpecificOutput.additionalContext has that text reach the model.
func TestBuildOutputModelContextReachesTheModel(t *testing.T) {
	for _, ev := range []string{"PreToolUse", "PostToolUse", "SubagentStart"} {
		a := &accumulator{Messages: []noticeMsg{{Text: "seen by the operator"}}, ModelContexts: []string{"seen by the model"}}
		raw := buildOutput(ev, a)

		var out map[string]any
		if err := json.Unmarshal([]byte(raw), &out); err != nil {
			t.Fatalf("output not valid JSON: %v\nraw=%s", err, raw)
		}
		hso, ok := out["hookSpecificOutput"].(map[string]any)
		if !ok {
			t.Fatalf("%s: ModelContext produced no hookSpecificOutput, got %s", ev, raw)
		}
		if hso["hookEventName"] != ev {
			t.Errorf("%s: hookEventName = %v", ev, hso["hookEventName"])
		}
		if hso["additionalContext"] != "seen by the model" {
			t.Errorf("%s: additionalContext = %v", ev, hso["additionalContext"])
		}
		if out["systemMessage"] != "seen by the operator" {
			t.Errorf("%s: operator message lost, got %s", ev, raw)
		}
	}
}

// Opt-in, not blanket-on: a handler that only set Message must not start
// costing model tokens on every tool call.
func TestBuildOutputMessageAloneStaysOutOfModelContext(t *testing.T) {
	raw := buildOutput("PreToolUse", &accumulator{Messages: []noticeMsg{{Text: "note"}}})
	if strings.Contains(raw, "additionalContext") {
		t.Errorf("plain message must not inject model context, got %s", raw)
	}
}

// A block still has to deliver the model context — the block reason explains
// the veto, the context explains what was found.
func TestBuildOutputBlockKeepsModelContext(t *testing.T) {
	raw := buildOutput("PreToolUse", &accumulator{
		Decision: "block", Reason: "nope", ModelContexts: []string{"seen by the model"},
	})
	if !strings.Contains(raw, "seen by the model") {
		t.Errorf("block path dropped the model context, got %s", raw)
	}
}

// A rewrite and a message are independent outputs; emitting one must not drop
// the other.
func TestBuildOutputRewriteKeepsMessage(t *testing.T) {
	a := &accumulator{
		UpdatedInput: map[string]any{"command": "safe"},
		Messages:     []noticeMsg{{Text: "rewrote your command"}},
	}
	raw := buildOutput("PreToolUse", a)

	var out map[string]any
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("output not valid JSON: %v\nraw=%s", err, raw)
	}
	if _, ok := out["hookSpecificOutput"]; !ok {
		t.Fatalf("rewrite output lost, got %s", raw)
	}
	if out["systemMessage"] != "rewrote your command" {
		t.Errorf("rewrite path swallowed the message, got %s", raw)
	}
}

// Codex under prodex runs with --modules=safety: the guardrails, nothing that
// rewrites commands or injects context. Unnamed entries must not slip through.
func TestModuleAllowlistRunsOnlyListedModules(t *testing.T) {
	Reset()
	t.Cleanup(func() { SetModuleAllowlist(nil) })
	rewriteCalled, unnamedCalled := false, false
	Register("PreToolUse", Entry{
		Matcher:    "Bash",
		ModuleName: "safety",
		Handler:    func(e, t string, ti map[string]any, r string) HookResult { return Block("guarded") },
		Critical:   true,
	})
	Register("PreToolUse", Entry{
		Matcher:    "Bash",
		ModuleName: "rewrite",
		Handler: func(e, t string, ti map[string]any, r string) HookResult {
			rewriteCalled = true
			return Allow()
		},
	})
	Register("PreToolUse", Entry{
		Matcher: "Bash",
		Handler: func(e, t string, ti map[string]any, r string) HookResult {
			unnamedCalled = true
			return Allow()
		},
	})
	SetModuleAllowlist([]string{"safety"})
	out := Dispatch("PreToolUse", `{"tool_name":"Bash","tool_input":{"command":"ls"}}`)
	if !strings.Contains(out, `"decision":"block"`) {
		t.Errorf("safety handler should still block, got %s", out)
	}
	if rewriteCalled || unnamedCalled {
		t.Errorf("restricted run called rewrite=%v unnamed=%v", rewriteCalled, unnamedCalled)
	}
}

func TestNoModuleAllowlistRunsEverything(t *testing.T) {
	Reset()
	SetModuleAllowlist(nil)
	rewriteCalled := false
	Register("PreToolUse", Entry{
		Matcher:    "Bash",
		ModuleName: "rewrite",
		Handler: func(e, t string, ti map[string]any, r string) HookResult {
			rewriteCalled = true
			return Allow()
		},
	})
	Dispatch("PreToolUse", `{"tool_name":"Bash","tool_input":{"command":"ls"}}`)
	if !rewriteCalled {
		t.Error("without an allowlist every enabled module must run")
	}
}

func TestDispatchEmptyRegistry(t *testing.T) {
	Reset()
	out := Dispatch("PreToolUse", `{"tool_name":"Bash","tool_input":{"command":"ls"}}`)
	if out != "{}" {
		t.Errorf("expected {} for empty registry, got %s", out)
	}
}

func TestDispatchBlockDecision(t *testing.T) {
	Reset()
	Register("PreToolUse", Entry{
		Matcher: "Bash",
		Handler: func(e, t string, ti map[string]any, r string) HookResult {
			return Block("dangerous command")
		},
		Critical: true,
	})
	out := Dispatch("PreToolUse", `{"tool_name":"Bash","tool_input":{"command":"rm -rf /"}}`)
	if !strings.Contains(out, `"decision":"block"`) || !strings.Contains(out, `"reason":"dangerous command"`) {
		t.Errorf("expected block decision with reason, got %s", out)
	}
}

func TestDispatchBlockOverridesApprove(t *testing.T) {
	Reset()
	Register("PreToolUse", Entry{
		Handler:  func(e, t string, ti map[string]any, r string) HookResult { return Approve() },
		Critical: true,
	})
	Register("PreToolUse", Entry{
		Handler:  func(e, t string, ti map[string]any, r string) HookResult { return Block("nope") },
		Critical: true,
	})
	out := Dispatch("PreToolUse", `{}`)
	if !strings.Contains(out, `"decision":"block"`) {
		t.Errorf("block should win over approve, got %s", out)
	}
}

func TestDispatchMatcherFiltering(t *testing.T) {
	Reset()
	called := false
	Register("PreToolUse", Entry{
		Matcher: "Bash",
		Handler: func(e, t string, ti map[string]any, r string) HookResult {
			called = true
			return Allow()
		},
		Critical: true,
	})
	Dispatch("PreToolUse", `{"tool_name":"Write","tool_input":{}}`)
	if called {
		t.Error("handler matching Bash should not fire for Write")
	}
	Dispatch("PreToolUse", `{"tool_name":"Bash","tool_input":{}}`)
	if !called {
		t.Error("handler matching Bash should fire for Bash")
	}
}

func TestDispatchUserPromptSubmitPassthrough(t *testing.T) {
	Reset()
	Register("UserPromptSubmit", Entry{
		Handler: func(e, t string, ti map[string]any, r string) HookResult { return TextResult("hello") },
	})
	Register("UserPromptSubmit", Entry{
		Handler: func(e, t string, ti map[string]any, r string) HookResult { return TextResult("world") },
	})
	out := Dispatch("UserPromptSubmit", `{}`)
	if out != "hello\nworld" {
		t.Errorf("expected 'hello\\nworld', got %q", out)
	}
}

// TestDispatchUserPromptSubmitSessionTitleFoldsPassthrough asserts that when a
// handler sets SessionTitle, the output switches to the structured
// hookSpecificOutput envelope and the raw passthrough text is not lost — it
// folds into additionalContext instead of leaving as bare stdout.
func TestDispatchUserPromptSubmitSessionTitleFoldsPassthrough(t *testing.T) {
	Reset()
	Register("UserPromptSubmit", Entry{
		Handler: func(e, t string, ti map[string]any, r string) HookResult { return TextResult("hello") },
	})
	Register("UserPromptSubmit", Entry{
		Handler: func(e, t string, ti map[string]any, r string) HookResult {
			return HookResult{SessionTitle: "fix-auth-bug"}
		},
	})
	out := Dispatch("UserPromptSubmit", `{}`)

	var parsed map[string]any
	if err := json.Unmarshal([]byte(out), &parsed); err != nil {
		t.Fatalf("expected valid JSON, got %q: %v", out, err)
	}
	hs, ok := parsed["hookSpecificOutput"].(map[string]any)
	if !ok {
		t.Fatalf("expected hookSpecificOutput object, got %q", out)
	}
	if hs["hookEventName"] != "UserPromptSubmit" {
		t.Errorf("hookEventName = %v, want UserPromptSubmit", hs["hookEventName"])
	}
	if hs["sessionTitle"] != "fix-auth-bug" {
		t.Errorf("sessionTitle = %v, want fix-auth-bug", hs["sessionTitle"])
	}
	if hs["additionalContext"] != "hello" {
		t.Errorf("additionalContext = %v, want %q (passthrough text must not be lost)", hs["additionalContext"], "hello")
	}
}

// TestDispatchUserPromptSubmitSessionTitleNoPassthrough covers the case where
// only a title fires — no additionalContext key should appear at all.
func TestDispatchUserPromptSubmitSessionTitleNoPassthrough(t *testing.T) {
	Reset()
	Register("UserPromptSubmit", Entry{
		Handler: func(e, t string, ti map[string]any, r string) HookResult {
			return HookResult{SessionTitle: "add-paper-search"}
		},
	})
	out := Dispatch("UserPromptSubmit", `{}`)

	var parsed map[string]any
	if err := json.Unmarshal([]byte(out), &parsed); err != nil {
		t.Fatalf("expected valid JSON, got %q: %v", out, err)
	}
	hs, ok := parsed["hookSpecificOutput"].(map[string]any)
	if !ok {
		t.Fatalf("expected hookSpecificOutput object, got %q", out)
	}
	if _, has := hs["additionalContext"]; has {
		t.Errorf("expected no additionalContext key when there is no passthrough text, got %q", out)
	}
	if hs["sessionTitle"] != "add-paper-search" {
		t.Errorf("sessionTitle = %v, want add-paper-search", hs["sessionTitle"])
	}
}

// TestDispatchUserPromptSubmitNoSessionTitleUnchanged is the regression guard:
// without any handler setting SessionTitle, UserPromptSubmit output must stay
// byte-identical to the pre-existing raw-text-join behaviour.
func TestDispatchUserPromptSubmitNoSessionTitleUnchanged(t *testing.T) {
	Reset()
	Register("UserPromptSubmit", Entry{
		Handler: func(e, t string, ti map[string]any, r string) HookResult { return TextResult("hello") },
	})
	Register("UserPromptSubmit", Entry{
		Handler: func(e, t string, ti map[string]any, r string) HookResult { return TextResult("world") },
	})
	out := Dispatch("UserPromptSubmit", `{}`)
	if out != "hello\nworld" {
		t.Errorf("without SessionTitle, output must stay byte-identical to today, got %q", out)
	}
}

func TestDispatchPanicRecovery(t *testing.T) {
	Reset()
	Register("PreToolUse", Entry{
		Handler: func(e, t string, ti map[string]any, r string) HookResult {
			panic("boom")
		},
		Critical: true,
	})
	out := Dispatch("PreToolUse", `{}`)
	if out != "{}" {
		t.Errorf("panicked handler should fail-open, got %s", out)
	}
}

func TestDispatchMalformedJSON(t *testing.T) {
	Reset()
	out := Dispatch("PreToolUse", `not-json`)
	if out != "{}" {
		t.Errorf("malformed JSON should return empty, got %s", out)
	}
}

func TestDispatchUpdatedInput(t *testing.T) {
	Reset()
	Register("PreToolUse", Entry{
		Matcher: "Bash",
		Handler: func(e, t string, ti map[string]any, r string) HookResult {
			return HookResult{UpdatedInput: map[string]any{"command": "safe"}}
		},
	})
	out := Dispatch("PreToolUse", `{"tool_name":"Bash","tool_input":{"command":"risky"}}`)
	if !strings.Contains(out, `"hookSpecificOutput"`) || !strings.Contains(out, `"updatedInput"`) {
		t.Errorf("expected hookSpecificOutput rewrite, got %s", out)
	}
	// A rewrite must not carry a permission decision: an "allow" here skips
	// Claude Code's permission rules and the auto-mode classifier.
	if strings.Contains(out, "permissionDecision") {
		t.Errorf("rewrite must leave the permission decision to Claude Code, got %s", out)
	}
}

func TestDispatchEventNameMapping(t *testing.T) {
	Reset()
	called := false
	Register("PreToolUse", Entry{
		Handler: func(e, t string, ti map[string]any, r string) HookResult {
			called = true
			return Allow()
		},
	})

	// Test various aliases for PreToolUse
	aliases := []string{"pre_tool_call", "BeforeTool", "beforeShellExecution", "pretoolcalldecidehook", "pretoolcall"}
	for _, alias := range aliases {
		called = false
		Dispatch(alias, `{}`)
		if !called {
			t.Errorf("expected alias %q to trigger PreToolUse handler", alias)
		}
	}

	// Test UserPromptSubmitted -> UserPromptSubmit
	Reset()
	calledPrompt := false
	Register("UserPromptSubmit", Entry{
		Handler: func(e, t string, ti map[string]any, r string) HookResult {
			calledPrompt = true
			return TextResult("ok")
		},
	})
	Dispatch("UserPromptSubmitted", `{}`)
	if !calledPrompt {
		t.Error("expected 'UserPromptSubmitted' to trigger 'UserPromptSubmit' handler")
	}
}
