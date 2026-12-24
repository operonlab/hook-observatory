package voicenotify

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"syscall"
	"time"
)

// debugLog appends a single diagnostic line to /tmp/voice-notify.log
// (VOICE_NOTIFY_LOG overrides it, so tests stay out of the live log).
// Silent on any error — TTS path must never fail because of logging.
// Always on: Stop outcomes and which playback tier spoke are read from here.
func debugLog(event, ident, outcome, extra, tail string) {
	path := os.Getenv("VOICE_NOTIFY_LOG")
	if path == "" {
		path = "/tmp/voice-notify.log"
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	ts := time.Now().Format("2006-01-02T15:04:05.000")
	line := fmt.Sprintf("%s event=%s ident=%s outcome=%s extra=%q tail=%q\n", ts, event, ident, outcome, extra, tail)
	_, _ = f.WriteString(line)
}

// Handle is the Go port of voice_notify.py:handle. Returns true if the caller
// should treat the event as "handled" (the core dispatcher ignores return
// and always returns Allow — this is kept for future use / tests).
// NotifySilenced reports whether this session opted out of completion
// notifications. Returns true when ANY of the following holds:
//   - CLAUDE_VOICE=0  (global TTS kill-switch)
//   - CMUX_NO_NOTIFY=1  (spawn-side mark for automation sub-sessions —
//     agentctl/mjs workers, headless `claude -p`; same env the cmux relay
//     honours, so one mark silences both banner and TTS)
//   - quiet-file present and not expired (wsched-managed runtime mute)
func NotifySilenced() bool {
	return os.Getenv("CLAUDE_VOICE") == "0" ||
		os.Getenv("CMUX_NO_NOTIFY") == "1" ||
		TtsQuietFileSilenced()
}

func Handle(eventType, toolName string, rawInput string) {
	if NotifySilenced() {
		return
	}

	switch eventType {
	case "PreToolUse":
		if toolName == "AskUserQuestion" {
			ident := GetIdent("")
			CancelPendingTTS(ident)
			if DebounceOK("ask", "") {
				EnqueueTTS(AskPhrases[rand.Intn(len(AskPhrases))])
			}
		}

	case "SubagentStart":
		data := parseEventData(rawInput)
		ident := GetIdent(stringField(data, "session_id"))
		TrackSubagentStart(ident)

	case "SubagentStop":
		data := parseEventData(rawInput)
		sessionID := stringField(data, "session_id")
		ident := GetIdent(sessionID)
		TrackSubagentStop(ident)
		if DebounceOK("subagent_stop", sessionID) {
			playSoundEffect()
		}

	case "Stop":
		data := parseEventData(rawInput)
		sessionID := stringField(data, "session_id")
		ident := GetIdent(sessionID)
		msgTail := stringField(data, "last_assistant_message")
		if n := len([]rune(msgTail)); n > 60 {
			msgTail = string([]rune(msgTail)[n-60:])
		}

		// Guard 0: skip non-Claude Stop events.
		hookName := stringField(data, "hook_event_name")
		if hookName != "" && hookName != "Stop" {
			debugLog("Stop", ident, "skip_hook_name", hookName, msgTail)
			return
		}
		// Guard 0.5: skip teammate/sub-agent Stops.
		agentType := stringField(data, "agent_type")
		if agentType == "" {
			agentType = stringField(data, "subagent_type")
		}
		if agentType != "" && TeammateTypes[agentType] {
			debugLog("Stop", ident, "skip_teammate", agentType, msgTail)
			return
		}
		// Guard 0.6: skip host-harness background sessions (cmux auto-titling
		// etc.). Marker is dropped by HandleUserPromptSubmit when the inbound
		// prompt matches a system-prompt template; consumed once here so the
		// Stop event silently disappears instead of producing duplicate TTS.
		if mp := SystemMarkerPath(sessionID); mp != "" {
			if _, err := os.Stat(mp); err == nil {
				_ = os.Remove(mp)
				debugLog("Stop", ident, "skip_system_session", "", msgTail)
				return
			}
		}
		// Guard 1: skip re-entrant stop hook.
		if boolField(data, "stop_hook_active") {
			debugLog("Stop", ident, "skip_reentrant", "", msgTail)
			return
		}
		// Guard 2: skip intermediate-state messages.
		if IsIntermediate(stringField(data, "last_assistant_message")) {
			debugLog("Stop", ident, "skip_intermediate", "", msgTail)
			return
		}
		// Guards 1.5 + 1.7 inside handleStopWithTracking.
		if DebounceOK("stop", sessionID) {
			debugLog("Stop", ident, "passed", "", msgTail)
			startStopAnnouncement(ident, sessionID,
				stringField(data, "transcript_path"),
				stringField(data, "last_assistant_message"))
		} else {
			debugLog("Stop", ident, "skip_debounce", "", msgTail)
		}
	}
}

func handleStopWithTracking(ident, msg string) {
	if GetRedis() == nil {
		EnqueueTTS(msg)
		return
	}

	active := ActiveSubagents(ident)
	lastAct := LastActivityTs(ident)
	now := nowSeconds()

	// Guard 1.5: sub-agents still running → defer.
	// Guard 1.7: recent sub-agent activity within settle window → defer.
	if active > 0 || (lastAct > 0 && (now-lastAct) < float64(SettleWindow)) {
		deferAnnouncement(ident, msg)
		return
	}
	EnqueueTTS(msg)
}

func deferAnnouncement(ident, msg string) {
	payload, err := json.Marshal(map[string]any{"msg": msg, "queued_at": nowSeconds()})
	if err != nil {
		EnqueueTTS(msg)
		return
	}
	if err := SetPending(ident, string(payload)); err != nil {
		EnqueueTTS(msg)
		return
	}
	SpawnChecker(ident)
}

func playSoundEffect() {
	if !SubagentSoundEnabled() {
		return
	}
	if _, err := os.Stat(SubagentSoundPath); err != nil {
		return
	}
	cmd := exec.Command("afplay", "-v", SubagentVolume(), SubagentSoundPath)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Stdout = nil
	cmd.Stderr = nil
	if err := cmd.Start(); err != nil {
		return
	}
	_ = cmd.Process.Release()
}

func parseEventData(raw string) map[string]any {
	if raw == "" {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return nil
	}
	return m
}

func stringField(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	if v, ok := m[key].(string); ok {
		return v
	}
	return ""
}

func boolField(m map[string]any, key string) bool {
	if m == nil {
		return false
	}
	if v, ok := m[key].(bool); ok {
		return v
	}
	return false
}
