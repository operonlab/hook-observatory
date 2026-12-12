package handlers

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/joneshong/hook-observatory/internal/core"
)

// spoolMaxStringBytes caps any single string inside a spooled event payload.
//
// The hook input is spooled after redaction, so a Bash tool_response carries its
// entire stdout — measured at ~6KB per line, 47MB/day, 563MB over 12 days. The
// only consumer (cmd/hook-dashboard) reads exactly two payload fields,
// data.session_id and data.tool_name, both far below this cap; the bulk is
// stored for nobody.
//
// 2KB keeps the head of a response, which is where a human debugging a hook
// looks first, and the marker keeps the original length as a recoverable fact
// even though the text is gone. Raise this only alongside a consumer that
// actually reads the body.
const spoolMaxStringBytes = 2048

func init() {
	entry := core.Entry{
		Handler:    observabilityHandle,
		ModuleName: "telemetry",
	}
	for _, ev := range []string{
		"PreToolUse", "PostToolUse", "Stop", "Notification",
		"SessionEnd", "UserPromptSubmit", "SessionStart",
		"SubagentStart", "SubagentStop", "PreCompact",
	} {
		core.Register(ev, entry)
	}
}

// observabilityHandle is the Go port of handlers/observability.py.
//
// Appends every hook event as a single JSONL line to the spool file.
// Format matches Python byte-for-byte:
//
//	{"event_type":"...","ts":"YYYY-MM-DDTHH:MM:SS.000Z","data":{...}}
func observabilityHandle(eventType, _ string, _ map[string]any, rawInput string) core.HookResult {
	line, ok := spoolLine(eventType, rawInput, secretsGuardLoadFingerprints(), time.Now())
	if ok {
		_ = appendSpoolLine(core.Cfg().GetSpoolDir(), line)
	}
	return core.Allow()
}

func spoolLine(eventType string, rawInput string, fps map[string]string, now time.Time) ([]byte, bool) {
	if strings.TrimSpace(rawInput) == "" {
		return nil, false
	}
	var data any
	if err := json.Unmarshal([]byte(rawInput), &data); err != nil {
		return nil, false
	}

	// Python uses datetime.utcnow().strftime("%Y-%m-%dT%H:%M:%S.000Z").
	// Note the hardcoded ".000Z" — milliseconds are always zero in Python impl.
	ts := now.UTC().Format("2006-01-02T15:04:05") + ".000Z"

	entry := map[string]any{
		"event_type": eventType,
		"ts":         ts,
		"data":       capStrings(redactSpoolValues(data, fps)),
	}
	line, err := json.Marshal(entry)
	if err != nil {
		return nil, false
	}
	return line, true
}

func appendSpoolLine(dir string, line []byte) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	_ = os.Chmod(dir, 0o700)
	f, err := os.OpenFile(filepath.Join(dir, "events.jsonl"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := f.Chmod(0o600); err != nil {
		return err
	}
	_, err = f.Write(append(line, '\n'))
	return err
}

// capStrings walks a decoded payload and caps every oversized string, returning
// the same value otherwise. Maps and slices are rewritten in place because
// json.Unmarshal into `any` hands us fresh containers nobody else holds.
//
// The cut lands on a rune boundary: slicing mid-rune would emit invalid UTF-8,
// which json.Marshal silently rewrites to U+FFFD, corrupting the very text the
// truncation was trying to preserve the head of.
func capStrings(v any) any {
	switch t := v.(type) {
	case string:
		if len(t) <= spoolMaxStringBytes {
			return t
		}
		cut := spoolMaxStringBytes
		// Keep a redaction marker intact when its start falls before the cap.
		if start := strings.LastIndexByte(t[:cut], '['); start >= 0 && strings.HasPrefix(t[start:], "[REDACTED:") {
			if end := strings.IndexByte(t[start:], ']'); end >= 0 && start+end >= cut {
				cut = start + end + 1
			}
		}
		for cut < len(t) && cut > 0 && !utf8.RuneStart(t[cut]) {
			cut--
		}
		return t[:cut] + fmt.Sprintf("…<truncated, original %d bytes>", len(t))
	case map[string]any:
		for k, val := range t {
			t[k] = capStrings(val)
		}
		return t
	case []any:
		for i, val := range t {
			t[i] = capStrings(val)
		}
		return t
	default:
		return v
	}
}
