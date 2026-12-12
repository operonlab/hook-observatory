package core

// HookResult mirrors handlers/base.py HookResult.
//
// Decision semantics:
//
//	"block"   → veto the tool call (highest priority in merge)
//	"approve" → pre-approve (bypasses user prompts)
//	""        → passthrough (default)
//
// Text vs Message vs ModelContext:
//
//	Text         — raw passthrough content (UserPromptSubmit injection)
//	Message      — shown in Claude Code UI, to the operator only
//	ModelContext — injected into the model's context (hookSpecificOutput
//	               .additionalContext)
//
// Message and ModelContext reach different readers, and a handler whose warning
// is only actionable by the model (rewrite this before the tool runs) has to
// opt into ModelContext — the operator sees the warning as the call happens,
// which is too late to change what the call does.
//
// UpdatedInput rewrites the tool_input (PreToolUse rewrite).
//
// SessionTitle renames the session's peer-visible name (UserPromptSubmit
// only — hookSpecificOutput.sessionTitle, verified live on Claude Code
// 2.1.271). Unlike Message/ModelContext it is not read by the model at all;
// Claude Code itself applies it to the running session.
type HookResult struct {
	Decision     string
	Reason       string
	Message      string
	ModelContext string
	Text         string
	UpdatedInput map[string]any
	SessionTitle string

	// MessageLevel sorts Message against the other handlers' messages in the
	// same turn. The zero value is LevelInfo, so every Message() caller keeps
	// its existing behaviour; only Notice.Result() raises it.
	MessageLevel Level
}

// Allow returns a no-op result (passthrough).
func Allow() HookResult { return HookResult{} }

// Block returns a block decision with reason.
func Block(reason string) HookResult {
	return HookResult{Decision: "block", Reason: reason}
}

// Approve returns an approve decision.
func Approve() HookResult {
	return HookResult{Decision: "approve"}
}

// Message returns a result carrying a UI message only.
func Message(msg string) HookResult {
	return HookResult{Message: msg}
}

// MessageToModel returns a result delivered to both readers: the operator's UI
// and the model's context. For warnings the model is the one who can act on.
func MessageToModel(msg string) HookResult {
	return HookResult{Message: msg, ModelContext: msg}
}

// TextResult returns a passthrough-text result (for UserPromptSubmit).
func TextResult(text string) HookResult {
	return HookResult{Text: text}
}

// IsBlock reports whether the result is a block decision.
func (r HookResult) IsBlock() bool { return r.Decision == "block" }

// IsApprove reports whether the result is an approve decision.
func (r HookResult) IsApprove() bool { return r.Decision == "approve" }

// accumulator holds the merged state across multiple handler results.
// Mirrors handlers/__init__.py _merge_result state dict.
type accumulator struct {
	Decision         string
	Reason           string
	Messages         []noticeMsg
	ModelContexts    []string
	PassthroughParts []string
	UpdatedInput     map[string]any
	SessionTitle     string
}

// merge folds a single HookResult into the accumulator.
// Priority: block > approve > passthrough.
//
// Block reasons ACCUMULATE rather than overwrite. Several critical Stop
// handlers can veto the same turn (a goal continuation and the uncommitted-
// changes review gate, say); handler order inside package handlers is just
// filename order, so an overwrite meant whichever file sorted last silently
// erased the other's reason and the model never saw it. Reason stays a string
// so buildOutput and every existing caller are unchanged.
func (a *accumulator) merge(r HookResult) {
	switch r.Decision {
	case "block":
		a.Decision = "block"
		if a.Reason == "" {
			a.Reason = r.Reason
		} else if r.Reason != "" {
			a.Reason += "\n\n" + r.Reason
		}
	case "approve":
		if a.Decision != "block" {
			a.Decision = "approve"
		}
	}
	if r.Message != "" {
		a.Messages = append(a.Messages, noticeMsg{Text: r.Message, Level: r.MessageLevel})
	}
	if r.ModelContext != "" {
		a.ModelContexts = append(a.ModelContexts, r.ModelContext)
	}
	if r.Text != "" {
		a.PassthroughParts = append(a.PassthroughParts, r.Text)
	}
	if r.UpdatedInput != nil {
		a.UpdatedInput = r.UpdatedInput
	}
	// First non-empty wins — same-turn handlers racing to rename the session
	// should not fight over the last word.
	if r.SessionTitle != "" && a.SessionTitle == "" {
		a.SessionTitle = r.SessionTitle
	}
}
