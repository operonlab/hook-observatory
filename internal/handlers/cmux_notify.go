// cmux_notify.go — forwards Claude Code hook events to the cmux GUI daemon.
//
// Replaces the earlier "settings.json has cmux hooks in parallel with
// hook-observatory" arrangement so hook-observatory is the single dispatcher
// and cmux becomes a downstream consumer like voice_notify / sentinel_notify.
//
// tmux caveat (cmux 0.64.x): the cmux daemon does responsibility-based peer
// audit on its control socket and REJECTS every write from a process inside a
// tmux subtree (tmux server is parented to launchd, outside cmux.app's tree) —
// `cmux hooks claude` / `cmux notify` both return "broken pipe" from there.
// So when $TMUX is set we cannot talk to cmux directly. Instead we publish the
// event onto session-channel (a local bus reachable from inside tmux), and a
// listener running INSIDE a cmux surface (cmux-notify-relay.py, a dedicated
// cmux tab) consumes it and issues the native `cmux notify --surface`.
package handlers

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/joneshong/hook-observatory/internal/core"
	"github.com/joneshong/hook-observatory/internal/handlers/voicenotify"
)

// cmuxProducerLog appends one diagnostic line per Stop/Notification with the
// fields used to identify automation sub-sessions (transcript_path, agent_type).
// Gated by the presence of /tmp/cmux-debug-on (file gate, not env — so it can
// be toggled for ALL panes' hook processes at once: touch to enable, rm to stop).
func cmuxProducerLog(eventType, sid string, hook map[string]any) {
	if _, err := os.Stat("/tmp/cmux-debug-on"); err != nil {
		return
	}
	f, err := os.OpenFile("/tmp/cmux-notify-producer.log", os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	sha, _ := hook["stop_hook_active"].(bool)
	at := strField(hook, "agent_type") + strField(hook, "subagent_type")
	fmt.Fprintf(f, "%s ev=%s sid=%s sha=%t at=%q tp=%q\n",
		time.Now().Format("15:04:05"), eventType, sid, sha, at, strField(hook, "transcript_path"))
}

// Claude Code event name → cmux's kebab-case subcommand under `cmux hooks claude`.
// Sourced from /Applications/cmux.app/Contents/Resources/bin/claude HOOKS_JSON.
var cmuxEventMap = map[string]string{
	"UserPromptSubmit": "prompt-submit",
	"SessionStart":     "session-start",
	"Stop":             "stop",
	"Notification":     "notification",
}

var tmuxBin = findTmux()

// findTmux: Homebrew's path first, because a hook can run with a PATH that lacks it.
func findTmux() string {
	for _, p := range []string{"/opt/homebrew/bin/tmux", "/usr/local/bin/tmux", "/home/linuxbrew/.linuxbrew/bin/tmux"} {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return "tmux"
}

const (
	cmuxBin           = "/opt/homebrew/bin/cmux"
	cmuxNotifyTimeout = 5 * time.Second
	relayTopic        = "cmux-notify"
)

// sendFn is a test seam over core.RunCmd. Production = core.RunCmd; tests swap
// it to count channel-send calls (discriminating by args[0]) without spawning
// real subprocesses.
var sendFn = core.RunCmd

func init() {
	entry := core.Entry{
		Handler:    cmuxNotifyHandle,
		Critical:   false,
		ModuleName: "notify",
	}
	for ev := range cmuxEventMap {
		core.Register(ev, entry)
	}
}

func cmuxNotifyHandle(eventType, _ string, _ map[string]any, raw string) core.HookResult {
	cmuxEvent, ok := cmuxEventMap[eventType]
	if !ok {
		return core.Allow()
	}

	// L1 spawn-side opt-out: automation (mjs / agentctl / headless `claude -p`)
	// sets CMUX_NO_NOTIFY=1 so its agent completions stay silent. Verified
	// 2026-06-08: headless and interactive Stop hook payloads are IDENTICAL
	// (same transcript dir, agent_type empty, stop_hook_active false), so an
	// env from the spawning side is the only reliable "this is automation"
	// signal — payload-based detection is impossible.
	// L2 quiet-file: wsched writes ~/.claude/data/quiet/tts to mute TTS and
	// cmux banners together (same gate, same file, consistent UI silence).
	if os.Getenv("CMUX_NO_NOTIFY") == "1" || voicenotify.TtsQuietFileSilenced() {
		return core.Allow()
	}

	// Inside tmux the cmux socket is unreachable (peer audit). Relay via
	// session-channel to the in-cmux listener instead of writing the socket.
	if os.Getenv("TMUX") != "" {
		relayViaChannel(eventType, raw)
		return core.Allow()
	}

	// Direct (cmux surface): socket reachable → native path, unchanged.
	// Fire-and-observe: cmux daemon down or socket hiccup must not break the
	// rest of the hook chain. core.RunCmd already swallows non-zero exits.
	core.RunCmd([]string{cmuxBin, "hooks", "claude", cmuxEvent}, raw, cmuxNotifyTimeout, "")
	return core.Allow()
}

// relayViaChannel publishes an attention-worthy event onto session-channel so
// the in-cmux listener can raise a native cmux notification. Only Stop and
// Notification warrant a banner; prompt-submit / session-start are skipped.
//
// NOTE: the handler's `data` arg is tool_input (PreToolUse/PostToolUse only);
// Notification/Stop carry message/cwd at the TOP LEVEL, so we parse `raw`.
func relayViaChannel(eventType, raw string) {
	if eventType != "Stop" && eventType != "Notification" {
		return
	}

	var hook map[string]any
	_ = json.Unmarshal([]byte(raw), &hook)
	sid := strField(hook, "session_id")
	cmuxProducerLog(eventType, sid, hook)

	// Stop-only guards. Notification is always attention-worthy → no dedup.
	// In tmux the relay track is the ONLY banner source (the native
	// `cmux hooks claude stop` is a silent no-op inside tmux), so suppressing
	// duplicates here is sufficient for tmux-relayed banners.
	if eventType == "Stop" {
		// Guard 1 (primary, zero false-positive): re-entrant stop hook — the
		// same completion re-fires Stop with stop_hook_active=true. Mirrors
		// voicenotify handler.go:98.
		if b, _ := hook["stop_hook_active"].(bool); b {
			return
		}
		// Guard 2: teammate/sub-agent Stops must not raise a parent banner.
		// Mirrors voicenotify handler.go:78-85.
		at := strField(hook, "agent_type")
		if at == "" {
			at = strField(hook, "subagent_type")
		}
		if at != "" && voicenotify.TeammateTypes[at] {
			return
		}
	}

	// Notification: drop the idle "waiting for your input" reminder. With many
	// tmux panes sharing one focused cmux surface it re-fires every few minutes
	// per idle pane — pure noise on the surface the user is looking at.
	// Attention-worthy notifications (permission / ask) carry a different
	// message and still pass through.
	if eventType == "Notification" &&
		strings.Contains(strField(hook, "message"), "waiting for your input") {
		return
	}

	loc := ""
	if r := sendFn([]string{tmuxBin, "display", "-p",
		"#{session_name}:#{window_index}.#{pane_index}"}, "", 2*time.Second, ""); r != nil {
		loc = strings.TrimSpace(r.Stdout)
	}

	// session_id lets the relay-side dedup key on (event, session_id); Stop
	// has no top-level message, so msg is empty and cannot be a dedup key.
	payload := map[string]any{
		"v":          1,
		"event":      eventType,
		"msg":        strField(hook, "message"),
		"loc":        loc,
		"cwd":        strField(hook, "cwd"),
		"session_id": sid,
	}
	js, err := json.Marshal(payload)
	if err != nil {
		return
	}

	channelBin := os.Getenv("HOME") + "/.local/bin/channel"
	sendFn([]string{channelBin, "send", relayTopic, string(js),
		"--tag", strings.ToLower(eventType)}, "", cmuxNotifyTimeout, "")
}

func strField(m map[string]any, k string) string {
	if m == nil {
		return ""
	}
	if v, ok := m[k].(string); ok {
		return v
	}
	return ""
}
