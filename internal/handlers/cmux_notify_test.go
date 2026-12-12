package handlers

import (
	"strings"
	"testing"
	"time"

	"github.com/joneshong/hook-observatory/internal/core"
)

// stubSend swaps the sendFn seam to count channel-send calls (args[0] ending
// in /channel), returning a synthetic CmdResult so the tmux-display call still
// resolves loc. Discriminating by args[0] keeps the tmux-display RunCmd from
// inflating the relay count (per review lens-4). Returns the counter + restore.
func stubSend() (*int, func()) {
	var n int
	orig := sendFn
	sendFn = func(args []string, stdin string, timeout time.Duration, cwd string) *core.CmdResult {
		if len(args) > 0 && strings.HasSuffix(args[0], "/channel") {
			n++
		}
		return &core.CmdResult{Stdout: "default:1.2"}
	}
	return &n, func() { sendFn = orig }
}

func TestRelaySkipsReentrant(t *testing.T) {
	// re-entrant Stop (stop_hook_active=true) is the dominant duplicate source —
	// same completion fires the Stop hook twice. Must relay zero times.
	t.Setenv("TMUX", "1")
	n, restore := stubSend()
	defer restore()
	cmuxNotifyHandle("Stop", "", nil,
		`{"hook_event_name":"Stop","session_id":"t1","cwd":"/tmp","stop_hook_active":true}`)
	if *n != 0 {
		t.Errorf("re-entrant Stop must not relay, got %d sends", *n)
	}
}

func TestRelaySkipsTeammate(t *testing.T) {
	t.Setenv("TMUX", "1")
	n, restore := stubSend()
	defer restore()
	cmuxNotifyHandle("Stop", "", nil,
		`{"hook_event_name":"Stop","session_id":"t2","cwd":"/tmp","agent_type":"explorer"}`)
	if *n != 0 {
		t.Errorf("teammate/subagent Stop must not relay, got %d sends", *n)
	}
}

func TestRelaySendsNormalStop(t *testing.T) {
	t.Setenv("TMUX", "1")
	n, restore := stubSend()
	defer restore()
	cmuxNotifyHandle("Stop", "", nil,
		`{"hook_event_name":"Stop","session_id":"t3","cwd":"/tmp"}`)
	if *n != 1 {
		t.Errorf("normal Stop should relay exactly once, got %d sends", *n)
	}
}

func TestRelayPayloadCarriesSessionID(t *testing.T) {
	// MF2: relay-side dedup needs session_id in the payload (Stop has no
	// top-level message, so msg collapses). Assert the channel-send payload
	// includes the session_id we passed in.
	t.Setenv("TMUX", "1")
	var payload string
	orig := sendFn
	sendFn = func(args []string, stdin string, timeout time.Duration, cwd string) *core.CmdResult {
		if len(args) > 3 && strings.HasSuffix(args[0], "/channel") {
			payload = args[3]
		}
		return &core.CmdResult{Stdout: "default:1.2"}
	}
	defer func() { sendFn = orig }()
	cmuxNotifyHandle("Stop", "", nil,
		`{"hook_event_name":"Stop","session_id":"sid-xyz","cwd":"/tmp"}`)
	if !strings.Contains(payload, `"session_id":"sid-xyz"`) {
		t.Errorf("relay payload must carry session_id, got: %s", payload)
	}
}

func TestCmuxSkipsWhenNoNotifyEnv(t *testing.T) {
	// L1 spawn-side opt-out: automation (agentctl workers / headless claude -p)
	// sets CMUX_NO_NOTIFY=1 — payload is indistinguishable from interactive, so
	// the env is the only reliable signal. Must skip before any relay.
	t.Setenv("TMUX", "1")
	t.Setenv("CMUX_NO_NOTIFY", "1")
	n, restore := stubSend()
	defer restore()
	cmuxNotifyHandle("Stop", "", nil,
		`{"hook_event_name":"Stop","session_id":"auto-1","cwd":"/tmp"}`)
	if *n != 0 {
		t.Errorf("CMUX_NO_NOTIFY=1 must skip relay entirely, got %d sends", *n)
	}
}

func TestRelayDropsIdleNotification(t *testing.T) {
	// Idle "waiting for your input" reminders fire every few minutes per idle
	// pane and all pile onto the focused surface — drop them. Attention-worthy
	// notifications (permission / ask) carry other text and still relay.
	t.Setenv("TMUX", "1")
	n, restore := stubSend()
	defer restore()
	cmuxNotifyHandle("Notification", "", nil,
		`{"hook_event_name":"Notification","session_id":"n1","message":"Claude is waiting for your input"}`)
	if *n != 0 {
		t.Errorf("idle waiting Notification must be dropped, got %d sends", *n)
	}
	cmuxNotifyHandle("Notification", "", nil,
		`{"hook_event_name":"Notification","session_id":"n2","message":"Permission needed to run a command"}`)
	if *n != 1 {
		t.Errorf("non-idle Notification must still relay, got %d total sends", *n)
	}
}

func TestCmuxNotifyEventMapping(t *testing.T) {
	// Invariant: every Claude Code event we register for must have a mapping.
	wantEvents := []string{"UserPromptSubmit", "SessionStart", "Stop", "Notification"}
	for _, ev := range wantEvents {
		if _, ok := cmuxEventMap[ev]; !ok {
			t.Errorf("missing cmux mapping for %s", ev)
		}
	}
}

func TestCmuxNotifyKebabCaseValues(t *testing.T) {
	// cmux's `hooks claude <subcmd>` only accepts the kebab-case names from
	// /Applications/cmux.app/Contents/Resources/bin/claude HOOKS_JSON.
	want := map[string]string{
		"UserPromptSubmit": "prompt-submit",
		"SessionStart":     "session-start",
		"Stop":             "stop",
		"Notification":     "notification",
	}
	for ev, expected := range want {
		if got := cmuxEventMap[ev]; got != expected {
			t.Errorf("cmuxEventMap[%q] = %q, want %q", ev, got, expected)
		}
	}
}

func TestCmuxNotifyUnknownEvent(t *testing.T) {
	// Defensive: dispatcher should never call us with an unmapped event, but
	// if it does we must allow (no panic, no subprocess).
	res := cmuxNotifyHandle("PreToolUse", "", nil, "{}")
	if res.IsBlock() {
		t.Errorf("unmapped event should passthrough, got block: %q", res.Reason)
	}
}

func TestCmuxNotifyNeverBlocks(t *testing.T) {
	// Hard invariant: cmux is a downstream notifier — its failures must never
	// block the Claude Code event chain.
	for ev := range cmuxEventMap {
		res := cmuxNotifyHandle(ev, "", nil, `{"hook_event_name":"`+ev+`","cwd":"/tmp"}`)
		if res.IsBlock() {
			t.Errorf("event %s should never block, got: %q", ev, res.Reason)
		}
	}
}
