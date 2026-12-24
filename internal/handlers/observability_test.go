package handlers

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestCapStringsLeavesShortStringsAlone(t *testing.T) {
	// Happy path: anything under the cap must come back byte-identical.
	in := "ls -la"
	got := capStrings(in)
	if got != in {
		t.Errorf("short string was modified: %q -> %q", in, got)
	}
}

func TestCapStringsTruncatesAndRecordsOriginalLength(t *testing.T) {
	orig := strings.Repeat("x", spoolMaxStringBytes*3)
	got, ok := capStrings(orig).(string)
	if !ok {
		t.Fatalf("expected string back, got %T", capStrings(orig))
	}
	if len(got) >= len(orig) {
		t.Errorf("nothing was truncated: %d bytes in, %d out", len(orig), len(got))
	}
	// The original length must survive as a fact even though the text is gone —
	// the spool is the source of truth and nothing else records it.
	if !strings.Contains(got, "original 6144 bytes") {
		t.Errorf("truncation marker missing the original length, got tail %q", got[len(got)-60:])
	}
}

// The dashboard reads exactly data.session_id and data.tool_name. Truncation
// must never reach them, so this test pins that contract rather than the
// truncation mechanics.
func TestCapStringsPreservesDashboardFields(t *testing.T) {
	payload := map[string]any{
		"session_id":    "d7e661af-564b-4a83-a809-5c41a1831eed",
		"tool_name":     "Bash",
		"tool_response": strings.Repeat("y", spoolMaxStringBytes*2),
	}
	got := capStrings(payload).(map[string]any)

	if got["session_id"] != "d7e661af-564b-4a83-a809-5c41a1831eed" {
		t.Errorf("session_id was altered: %q", got["session_id"])
	}
	if got["tool_name"] != "Bash" {
		t.Errorf("tool_name was altered: %q", got["tool_name"])
	}
	if resp := got["tool_response"].(string); len(resp) >= spoolMaxStringBytes*2 {
		t.Errorf("tool_response was not truncated: %d bytes", len(resp))
	}
}

func TestCapStringsWalksNestedContainers(t *testing.T) {
	long := strings.Repeat("z", spoolMaxStringBytes*2)
	payload := map[string]any{
		"tool_input": map[string]any{"command": long},
		"messages":   []any{long, "short"},
	}
	got := capStrings(payload).(map[string]any)

	nested := got["tool_input"].(map[string]any)["command"].(string)
	if len(nested) >= len(long) {
		t.Errorf("nested map value not truncated: %d bytes", len(nested))
	}
	list := got["messages"].([]any)
	if len(list[0].(string)) >= len(long) {
		t.Errorf("slice element not truncated: %d bytes", len(list[0].(string)))
	}
	if list[1] != "short" {
		t.Errorf("short slice element was altered: %q", list[1])
	}
}

// A cut landing mid-rune produces invalid UTF-8, which json.Marshal silently
// rewrites to U+FFFD — the corruption would only show up in the spool, long
// after the fact.
func TestCapStringsCutsOnRuneBoundary(t *testing.T) {
	// 3 bytes per rune, so a byte-aligned cut at 2048 lands mid-rune.
	orig := strings.Repeat("繁", spoolMaxStringBytes)
	got := capStrings(orig).(string)

	if !utf8.ValidString(got) {
		t.Fatal("truncated string is not valid UTF-8")
	}
	if strings.ContainsRune(got, '�') {
		t.Error("truncated string contains a replacement char — the cut split a rune")
	}

	// Round-tripping through JSON must not change it either.
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var back string
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if back != got {
		t.Error("string changed across a JSON round-trip — invalid UTF-8 was rewritten")
	}
}

func TestCapStringsPassesThroughNonStrings(t *testing.T) {
	// Edge: numbers, bools and nil must survive untouched — the dashboard's
	// json decode depends on their types.
	payload := map[string]any{"duration_ms": 283.0, "interrupted": false, "err": nil}
	got := capStrings(payload).(map[string]any)

	if got["duration_ms"] != 283.0 {
		t.Errorf("number altered: %v", got["duration_ms"])
	}
	if got["interrupted"] != false {
		t.Errorf("bool altered: %v", got["interrupted"])
	}
	if got["err"] != nil {
		t.Errorf("nil altered: %v", got["err"])
	}
}
