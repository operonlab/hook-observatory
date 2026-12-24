package core

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Handler is the function signature every hook handler implements.
// Mirrors the Python signature in handlers/__init__.py.
type Handler func(eventType, toolName string, toolInput map[string]any, rawInput string) HookResult

// Entry is a registry entry: a (matcher, handler) pair + criticality flag.
//
// Matcher semantics:
//
//	""      → always run (catch-all)
//	"A|B|C" → run only when toolName ∈ {A, B, C}
//
// Critical handlers always run regardless of the 5s budget.
// ModuleName is used for config-driven enable/disable lookups.
type Entry struct {
	Matcher    string
	Handler    Handler
	Critical   bool
	ModuleName string
	// Parallel is safe only when this handler has no shared writes, read-after-write
	// dependency on another handler, or process-wide state changes.
	Parallel bool
	// ClaudeOnly entries are skipped when another CLI is calling: reports about
	// the operator's machine, which a coding agent elsewhere would take for its
	// own errors and go investigate.
	ClaudeOnly bool
}

// Observer brackets a dispatch without taking part in it: Before runs ahead of
// every handler, After runs once the merged decision is known and is exempt
// from the deferrable budget. Observers cannot vote. They carry bookkeeping
// that must not be starved by a slow handler — the host CLI kills a hook that
// overruns its timeout, and whatever was scheduled after the slow handler never
// runs (2026-09-24: the agent registry's Stop→idle write, left "busy" for good).
type Observer struct {
	ModuleName string
	Before     func(eventType, rawInput string)
	After      func(eventType, rawInput string, blocked bool)
}

var (
	regMu           sync.Mutex
	registry        = map[string][]Entry{}
	observers       = map[string][]Observer{}
	moduleAllowlist map[string]bool
)

// SetModuleAllowlist restricts this run to handlers whose ModuleName is listed
// (argv --modules=). Codex under prodex gets "safety" only: the guardrails
// without the rewriting and context injection. nil/empty restores everything.
func SetModuleAllowlist(names []string) {
	regMu.Lock()
	defer regMu.Unlock()
	moduleAllowlist = nil
	for _, n := range names {
		if moduleAllowlist == nil {
			moduleAllowlist = map[string]bool{}
		}
		moduleAllowlist[n] = true
	}
}

// moduleAllowed is called with regMu held.
func moduleAllowed(name string) bool {
	return moduleAllowlist == nil || moduleAllowlist[name]
}

// normalizeEventName maps event names from different CLI tools (e.g. Hermes, Copilot, Gemini, agy)
// to the internal standard event names registered by handlers.
func normalizeEventName(evt string) string {
	switch strings.ToLower(strings.TrimSpace(evt)) {
	// 1. Pre-Tool execution hooks
	case "pretooluse", "beforetool", "beforeshellexecution", "pretoolcalldecidehook", "pretoolcall", "pre_tool_call":
		return "PreToolUse"

	// 2. Post-Tool execution hooks
	case "posttooluse", "aftertool", "aftershellexecution", "posttoolcall", "postinvocation", "post_tool_call", "posttoolcallhook":
		return "PostToolUse"

	// 3. User Prompt submit hooks
	case "userpromptsubmit", "userpromptsubmitted", "oninteraction":
		return "UserPromptSubmit"

	// 4. Session Stop hooks
	case "stop", "sessionend", "sessionstop", "agentstop":
		return "Stop"

	// 5. Session Start hooks
	case "sessionstart":
		return "SessionStart"

	// 6. Subagent lifecycle hooks
	case "subagentstart":
		return "SubagentStart"
	case "subagentstop":
		return "SubagentStop"

	default:
		return evt
	}
}

// Register adds a handler entry to the registry.
// Called from handler init() functions.
func Register(eventType string, entry Entry) {
	regMu.Lock()
	defer regMu.Unlock()
	registry[eventType] = append(registry[eventType], entry)
}

// RegisterObserver adds an observer for an event type.
func RegisterObserver(eventType string, o Observer) {
	regMu.Lock()
	defer regMu.Unlock()
	observers[eventType] = append(observers[eventType], o)
}

// Reset wipes the registry. Tests use it to start from a known state.
func Reset() {
	regMu.Lock()
	defer regMu.Unlock()
	registry = map[string][]Entry{}
	observers = map[string][]Observer{}
}

func matches(matcher, toolName string) bool {
	if matcher == "" {
		return true
	}
	for _, part := range strings.Split(matcher, "|") {
		if part == toolName {
			return true
		}
	}
	return false
}

// safeCall invokes a handler with panic recovery (fail-open).
// Logs panics to general.log; normal returns are silent (hot path).
func safeCall(h Handler, moduleName, eventType, toolName string, toolInput map[string]any, rawInput string) (res HookResult) {
	defer func() {
		if r := recover(); r != nil {
			slog.Error("hook handler panic",
				"module", moduleName,
				"event", eventType,
				"tool", toolName,
				"panic", fmt.Sprint(r))
			res = Allow()
		}
	}()
	return h(eventType, toolName, toolInput, rawInput)
}

// safeObserve runs an observer callback with panic recovery (fail-open).
func safeObserve(moduleName, eventType string, fn func()) {
	defer func() {
		if r := recover(); r != nil {
			slog.Error("hook observer panic",
				"module", moduleName,
				"event", eventType,
				"panic", fmt.Sprint(r))
		}
	}()
	fn()
}

// Dispatch is the Claude Code entry point (back-compat shim). Existing callers
// and tests use the two-arg form; it speaks the claude dialect.
func Dispatch(eventType, rawInput string) string {
	return DispatchDialect(eventType, DialectClaude, rawInput)
}

// DispatchDialect is the dialect-aware entry point. Routes to matching handlers,
// merges results, returns the final output rendered in the calling CLI's hook
// dialect. The handler registry and merge logic are dialect-agnostic — only
// input parse (parseInputDialect) and output render (renderOutput) differ.
func DispatchDialect(eventType, dialect, rawInput string) string {
	dialect = NormalizeDialect(dialect)
	isSessionEnd := strings.ToLower(strings.TrimSpace(eventType)) == "sessionend"
	eventType = normalizeEventName(eventType)
	// These CLIs fire Stop per turn and SessionEnd at exit; do not repeat Stop.
	separateSessionEnd := map[string]bool{
		DialectClaude: true, DialectCodex: true, DialectKimi: true,
		DialectQwen: true, DialectGrok: true, DialectCopilot: true, DialectHermes: true,
	}
	if isSessionEnd && separateSessionEnd[dialect] {
		eventType = "SessionEnd"
	}
	alsoSessionEnd := eventType == "Stop" && isSessionEnd
	toolName, toolInput := parseInputDialect(dialect, rawInput)

	// Echo guard (cannibalize from oh-my-claudecode): strip pasted hook/Stop-hook
	// echoes from UserPromptSubmit prompts before dispatching to handlers,
	// preventing infinite trigger loops when prior hook output is re-pasted as
	// a new prompt. Re-marshal rawInput so handlers reading raw also see clean.
	if eventType == "UserPromptSubmit" {
		if prompt, ok := toolInput["prompt"].(string); ok && LooksLikeSystemEcho(prompt) {
			toolInput["prompt"] = StripSystemEchoes(prompt)
			if newRaw, err := json.Marshal(map[string]any{
				"tool_name":  toolName,
				"tool_input": toolInput,
			}); err == nil {
				rawInput = string(newRaw)
			}
		}
	}

	fromClaude := calledByClaude(dialect, rawInput)
	entries := enabledEntries(eventType, fromClaude)
	criticals, deferrables := splitByCriticality(entries)
	obs := enabledObservers(eventType)

	for _, o := range obs {
		if o.Before != nil {
			safeObserve(o.ModuleName, eventType, func() { o.Before(eventType, rawInput) })
		}
	}

	acc := &accumulator{}
	start := time.Now()
	budget := time.Duration(Cfg().GetBudgetMs()) * time.Millisecond
	deadline := hookDeadline(start, Cfg().GetTimeout(eventType), budget)
	mode := "sequential"
	if Cfg().TreeEnabled(eventType) {
		mode = "tree"
	}
	stats := dispatchPhase(mode, eventType, criticals, deferrables, toolName, toolInput, rawInput, budget, deadline, acc)

	blocked := acc.Decision == "block"
	for _, o := range obs {
		if o.After != nil {
			safeObserve(o.ModuleName, eventType, func() { o.After(eventType, rawInput, blocked) })
		}
	}

	if alsoSessionEnd {
		const sessionEnd = "SessionEnd"
		endEntries := enabledEntries(sessionEnd, fromClaude)
		endCriticals, endDeferrables := splitByCriticality(endEntries)
		endObservers := enabledObservers(sessionEnd)
		for _, o := range endObservers {
			if o.Before != nil {
				safeObserve(o.ModuleName, sessionEnd, func() { o.Before(sessionEnd, rawInput) })
			}
		}
		endMode := "sequential"
		if Cfg().TreeEnabled(sessionEnd) {
			endMode = "tree"
		}
		endStats := dispatchPhase(endMode, sessionEnd, endCriticals, endDeferrables, toolName, toolInput, rawInput, budget, deadline, acc)
		stats.handlers += endStats.handlers
		stats.skipped += endStats.skipped
		stats.handlerSum += endStats.handlerSum
		blocked = acc.Decision == "block"
		for _, o := range endObservers {
			if o.After != nil {
				safeObserve(o.ModuleName, sessionEnd, func() { o.After(sessionEnd, rawInput, blocked) })
			}
		}
	}

	recordDispatchTiming(eventType, mode, time.Since(start), stats)
	return renderOutput(dialect, eventType, acc)
}

func dispatchPhase(mode, eventType string, criticals, deferrables []Entry, toolName string, toolInput map[string]any, rawInput string, budget time.Duration, deadline time.Time, acc *accumulator) phaseStats {
	if mode == "tree" {
		return runTreePhase(eventType, criticals, deferrables, toolName, toolInput, rawInput, budget, deadline, acc)
	}
	return runHandlerPhase(eventType, criticals, deferrables, toolName, toolInput, rawInput, budget, deadline, acc)
}

// hookDeadline is when deferrable handlers stop starting: the event's hook
// timeout (when Claude Code kills this process, and with it every result the
// handlers already returned, a gate's block included), less a budget's worth
// of room for the last one to finish, or half the timeout when that is less.
func hookDeadline(start time.Time, timeoutSec int, budget time.Duration) time.Time {
	timeout := time.Duration(timeoutSec) * time.Second
	margin := budget
	if margin > timeout/2 {
		margin = timeout / 2
	}
	return start.Add(timeout - margin)
}

// deferrableMayStart reports whether a deferrable handler may still start, and
// when not, whether the deadline (rather than the phase's own budget) said so.
func deferrableMayStart(now, phaseStart, deadline time.Time, budget time.Duration) (ok, pastDeadline bool) {
	if now.After(deadline) {
		return false, true
	}
	return now.Sub(phaseStart) <= budget, false
}

func runHandlerPhase(eventType string, criticals, deferrables []Entry, toolName string, toolInput map[string]any, rawInput string, budget time.Duration, deadline time.Time, acc *accumulator) phaseStats {
	stats := phaseStats{}
	// Phase 1 — critical handlers, no budget
	for _, e := range criticals {
		if !matches(e.Matcher, toolName) {
			continue
		}
		hStart := time.Now()
		res := safeCall(e.Handler, e.ModuleName, eventType, toolName, toolInput, rawInput)
		dur := time.Since(hStart)
		acc.merge(res)
		recordHandlerTiming(eventType, e, toolName, dur)
		stats.handlers++
		stats.handlerSum += dur
	}

	// Phase 2 — deferrable handlers: a budget of their own, counted from the
	// first of them. Counted from the dispatch, a gate in phase 1 that runs a
	// project's checks (verify_completion, 15-23s on SubagentStop) spent it and
	// every notifier after it was skipped. The deadline still bounds the phase.
	phaseStart := time.Now()
	skipped, pastDeadline := 0, false
	for _, e := range deferrables {
		if !matches(e.Matcher, toolName) {
			continue
		}
		if ok, late := deferrableMayStart(time.Now(), phaseStart, deadline, budget); !ok {
			skipped++
			pastDeadline = pastDeadline || late
			continue
		}
		hStart := time.Now()
		res := safeCall(e.Handler, e.ModuleName, eventType, toolName, toolInput, rawInput)
		dur := time.Since(hStart)
		acc.merge(res)
		recordHandlerTiming(eventType, e, toolName, dur)
		stats.handlers++
		stats.handlerSum += dur
	}
	if skipped > 0 {
		slog.Warn("hook budget exceeded",
			"event", eventType,
			"tool", toolName,
			"skipped_handlers", skipped,
			"budget_ms", budget.Milliseconds(),
			"past_deadline", pastDeadline)
		// Alert, not info: handlers that never ran cannot report what they
		// would have found, so this line is the only trace that the turn's
		// checks were incomplete.
		detail := fmt.Sprintf("預算 %dms", budget.Milliseconds())
		if pastDeadline {
			detail = "再跑會撞到這個事件的 hook 逾時"
		}
		acc.merge(Notice{
			Tag:    "hook-budget",
			Level:  LevelAlert,
			Scope:  eventType,
			Head:   fmt.Sprintf("%d 個 handler 逾時未跑", skipped),
			Detail: detail,
		}.Result())
	}
	stats.skipped = skipped
	return stats
}

// calledByClaude reports whether Claude Code itself is calling. The dialect is
// not enough: ~/.codex/hooks.json passes no --dialect, so Codex arrives as
// "claude". Its transcript is always a rollout-*.jsonl; Claude Code's is
// <session id>.jsonl. An explicit null is Codex too (a run it keeps no transcript
// for); Claude Code always sends a path. When the payload cannot tell, the answer is yes, because a
// report shown once too often is cheaper than one that silently disappears.
func calledByClaude(dialect, rawInput string) bool {
	if dialect != DialectClaude {
		return false
	}
	var payload map[string]any
	if json.Unmarshal([]byte(rawInput), &payload) != nil {
		return true
	}
	transcript, sent := payload["transcript_path"]
	if sent && transcript == nil {
		return false
	}
	path, _ := transcript.(string)
	return !strings.HasPrefix(filepath.Base(path), "rollout-")
}

func enabledEntries(eventType string, fromClaude bool) []Entry {
	regMu.Lock()
	defer regMu.Unlock()
	raw := registry[eventType]
	out := make([]Entry, 0, len(raw))
	cfg := Cfg()
	for _, e := range raw {
		if e.ModuleName != "" && !cfg.IsHandlerEnabled(e.ModuleName) {
			continue
		}
		if !moduleAllowed(e.ModuleName) {
			continue
		}
		if e.ClaudeOnly && !fromClaude {
			continue
		}
		out = append(out, e)
	}
	return out
}

func enabledObservers(eventType string) []Observer {
	regMu.Lock()
	defer regMu.Unlock()
	cfg := Cfg()
	out := make([]Observer, 0, len(observers[eventType]))
	for _, o := range observers[eventType] {
		if o.ModuleName != "" && !cfg.IsHandlerEnabled(o.ModuleName) {
			continue
		}
		if !moduleAllowed(o.ModuleName) {
			continue
		}
		out = append(out, o)
	}
	return out
}

func splitByCriticality(entries []Entry) (criticals, deferrables []Entry) {
	for _, e := range entries {
		if e.Critical {
			criticals = append(criticals, e)
		} else {
			deferrables = append(deferrables, e)
		}
	}
	return
}

// buildOutput converts the accumulator into the final string output for the
// claude dialect. Handler messages go out as "systemMessage" — the Claude Code
// hook contract has no "message" key, so anything written there is dropped
// without a warning (see dialect.go for the non-claude CLIs). On SessionStart,
// and for any handler that set HookResult.ModelContext, they additionally go out
// as hookSpecificOutput.additionalContext — the only field that reaches the
// model rather than the operator.
func buildOutput(eventType string, a *accumulator) string {
	// UserPromptSubmit with passthrough parts → raw text join, unless a
	// handler also set SessionTitle (see below) — that path needs the
	// structured hookSpecificOutput envelope instead of raw stdout.
	if eventType == "UserPromptSubmit" && len(a.PassthroughParts) > 0 && a.SessionTitle == "" {
		return strings.Join(a.PassthroughParts, "\n")
	}

	// UserPromptSubmit rename: Claude Code reads hookSpecificOutput.sessionTitle
	// on this event and applies it to the running session's peer-visible name
	// (verified live on Claude Code 2.1.271 — a UserPromptSubmit hook emitting
	// this shape changed ~/.claude/sessions/<pid>.json's name/nameSource).
	// Whatever text would otherwise have left as raw stdout (the passthrough
	// join above) must not be dropped just because a title also fired this
	// turn, so it moves into additionalContext instead — plain stdout and
	// additionalContext both reach the model for this event, so the fold
	// keeps that semantics equivalent.
	if eventType == "UserPromptSubmit" && a.SessionTitle != "" {
		hs := map[string]any{
			"hookEventName": "UserPromptSubmit",
			"sessionTitle":  a.SessionTitle,
		}
		if len(a.PassthroughParts) > 0 {
			hs["additionalContext"] = strings.Join(a.PassthroughParts, "\n")
		}
		out := map[string]any{"hookSpecificOutput": hs}
		if len(a.Messages) > 0 {
			out["systemMessage"] = joinMessages(a.Messages)
		}
		attachModelContext(out, eventType, a)
		return mustMarshal(out)
	}

	// Block decision wins — no rewrite
	if a.Decision == "block" {
		out := map[string]any{"decision": "block"}
		if a.Reason != "" {
			out["reason"] = a.Reason
		}
		if len(a.Messages) > 0 {
			out["systemMessage"] = joinMessages(a.Messages)
		}
		attachModelContext(out, eventType, a)
		return mustMarshal(out)
	}

	// Rewrite path. No permissionDecision: Claude Code honors updatedInput on its
	// own and then runs its permission rules and auto-mode classifier on the
	// rewritten command (see the SAFETY RED LINE on renderOutput).
	if a.UpdatedInput != nil {
		out := map[string]any{
			"hookSpecificOutput": map[string]any{
				"hookEventName": "PreToolUse",
				"updatedInput":  a.UpdatedInput,
			},
		}
		// A handler that rewrote the input may also have something to say; the
		// rewrite must not swallow it.
		if len(a.Messages) > 0 {
			out["systemMessage"] = joinMessages(a.Messages)
		}
		attachModelContext(out, eventType, a)
		return mustMarshal(out)
	}

	// Normal case
	out := map[string]any{}
	if a.Decision != "" {
		out["decision"] = a.Decision
	}
	if len(a.Messages) > 0 {
		joined := joinMessages(a.Messages)
		shown := operatorMessages(eventType, a.Messages)
		routed := len(shown) == 0
		if eventType == "SessionStart" && noticeSinkEnabled() {
			if path, ok := noticeSinkPath(); ok {
				pruneNotices(noticeSinkDir(path), time.Now())
			}
		}
		// The mod owns display of informational notices on every event; one that
		// rides on a decision stays inline with it. Inline fallback keeps notices visible.
		if !routed && a.Decision == "" && noticeSinkEnabled() {
			if err := writeNotices(eventType, shown); err == nil {
				routed = true
			} else {
				slog.Warn("hook notice sink failed; rendering inline", "event", eventType, "err", err)
			}
		}
		if !routed {
			out["systemMessage"] = joinMessages(shown)
		}
		if eventType == "SessionStart" {
			// systemMessage renders to the operator only. SessionStart is the one
			// event here whose payload is meant for the model itself (context_relay
			// hands over a HANDOFF document), and additionalContext is the field
			// that reaches it — so SessionStart emits both. PreCompact has no
			// hookSpecificOutput schema at all, and the tool-call events carry
			// operator warnings that would cost model tokens on every call.
			out["hookSpecificOutput"] = map[string]any{
				"hookEventName":     "SessionStart",
				"additionalContext": joined,
			}
		}
	}
	attachModelContext(out, eventType, a)
	return mustMarshal(out)
}

// operatorMessages drops, from what the operator sees, the messages that only
// repeat what the same event said the last time it fired in this session: a
// state notice whose count has not moved, and the information SessionStart and
// SubagentStart put up afresh on every resume, compaction and subagent. One
// session's pane held 135 notices, most of them those (2026-10-09).
//
// Only the last firing counts, so a state that changed and came back is shown
// again. Alerts on those start events and notices about something that
// happened (a skipped handler) are shown every time. The model's copy of
// SessionStart is built from all of them, so a compaction still hands it the
// full context.
func operatorMessages(eventType string, msgs []noticeMsg) []noticeMsg {
	texts := make([]string, len(msgs))
	for i, m := range msgs {
		texts[i] = m.Text
	}
	encoded, _ := json.Marshal(texts)
	prevRaw, _ := SwapInSession("emitted\x00"+eventType, ClaudeSessionID(), string(encoded))
	var prev []string
	_ = json.Unmarshal([]byte(prevRaw), &prev)
	said := make(map[string]bool, len(prev))
	for _, text := range prev {
		said[text] = true
	}

	shown := make([]noticeMsg, 0, len(msgs))
	for _, m := range msgs {
		repeatsState := strings.Contains(m.Text, "（"+deltaUnchanged+"）")
		replayed := (eventType == "SessionStart" || eventType == "SubagentStart") && m.Level < LevelAlert
		if (repeatsState || replayed) && said[m.Text] {
			continue
		}
		shown = append(shown, m)
	}
	return shown
}

// attachModelContext writes hookSpecificOutput.additionalContext, the one field
// that reaches the model instead of the operator's UI.
//
// Opt-in per handler result rather than blanket-on for every event: a warning
// meant for the operator would otherwise cost model tokens on every single tool
// call, which is why systemMessage stays the default. Emitting both is safe —
// a CLI that does not recognize additionalContext for this event drops the key
// and the systemMessage still renders.
func attachModelContext(out map[string]any, eventType string, a *accumulator) {
	if len(a.ModelContexts) == 0 {
		return
	}
	joined := strings.Join(a.ModelContexts, "\n\n")
	hs, ok := out["hookSpecificOutput"].(map[string]any)
	if !ok {
		hs = map[string]any{"hookEventName": eventType}
		out["hookSpecificOutput"] = hs
	}
	if prev, _ := hs["additionalContext"].(string); prev != "" {
		hs["additionalContext"] = prev + "\n\n" + joined
		return
	}
	hs["additionalContext"] = joined
}

func mustMarshal(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "{}"
	}
	return string(b)
}
