package handlers

import (
	"path/filepath"
	"testing"

	"github.com/joneshong/hook-observatory/internal/core"
)

// stopDispatchFixture seeds a busy registry entry, then wires the production
// registry plus one critical Stop gate into a clean dispatcher. The gate reports
// the registry state it observed while it ran and returns gateResult.
func stopDispatchFixture(t *testing.T, sid string, gateResult core.HookResult) (path string, seenByGate *string) {
	t.Helper()
	dir := withRegistryDir(t)
	path = filepath.Join(dir, "claude-"+agentRegistryKey(sid)+".json")

	core.Reset()
	t.Cleanup(core.Reset)
	RegisterAgentRegistry()

	seen := ""
	core.Register("Stop", core.Entry{
		Critical: true,
		Handler: func(_, _ string, _ map[string]any, _ string) core.HookResult {
			seen = agentRegistryState(path)
			return gateResult
		},
	})

	agentRegistryHandle("UserPromptSubmit", "", nil,
		`{"hook_event_name":"UserPromptSubmit","session_id":"`+sid+`"}`)
	if got := agentRegistryState(path); got != "busy" {
		t.Fatalf("seed state = %q, want busy", got)
	}
	return path, &seen
}

// A Stop gate can run long enough that Claude Code kills the whole hook process
// (2026-09-24: goal_gate ran a gate whose grandchild held the pipe open; the
// hook was killed at the 20s Stop timeout). Anything scheduled after the gates
// never runs, so the idle write must already have landed by the time any gate
// starts — otherwise the agent stays "busy" forever and the idle-restart
// sentinel waits out its full six hours.
func TestAgentRegistryStopIdleLandsBeforeGatesRun(t *testing.T) {
	sid := "gateseen0001aa"
	path, seen := stopDispatchFixture(t, sid, core.Allow())

	core.Dispatch("Stop", `{"hook_event_name":"Stop","session_id":"`+sid+`"}`)

	if *seen != "idle" {
		t.Errorf("state seen by a Stop gate = %q, want idle (a gate that outlives the hook timeout would strand it)", *seen)
	}
	if got := agentRegistryState(path); got != "idle" {
		t.Errorf("final state = %q, want idle", got)
	}
}

// A blocked Stop means the agent keeps working, so the entry must end busy even
// though the idle write already landed before the gates ran.
func TestAgentRegistryBlockedStopEndsBusy(t *testing.T) {
	sid := "blocked0001aaa"
	path, _ := stopDispatchFixture(t, sid, core.Block("goal gate failed"))

	core.Dispatch("Stop", `{"hook_event_name":"Stop","session_id":"`+sid+`"}`)

	if got := agentRegistryState(path); got != "busy" {
		t.Errorf("state after a blocked Stop = %q, want busy (the agent was told to keep going)", got)
	}
}
