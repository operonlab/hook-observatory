package handlers

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// --- transcript fixtures -------------------------------------------------

func writeTranscript(t *testing.T, entries []map[string]any) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "session.jsonl")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	enc := json.NewEncoder(f)
	for _, e := range entries {
		if err := enc.Encode(e); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

func userMsg(text string) map[string]any {
	return map[string]any{
		"type":    "user",
		"message": map[string]any{"content": text},
	}
}

func toolResultMsg() map[string]any {
	return map[string]any{
		"type": "user",
		"message": map[string]any{
			"content": []map[string]any{{"type": "tool_result", "content": "ok"}},
		},
	}
}

func assistantText(text string) map[string]any {
	return map[string]any{
		"type": "assistant",
		"message": map[string]any{
			"content": []map[string]any{{"type": "text", "text": text}},
		},
	}
}

func assistantToolUse() map[string]any {
	return map[string]any{
		"type": "assistant",
		"message": map[string]any{
			"content": []map[string]any{{"type": "tool_use", "name": "Bash", "input": map[string]any{}}},
		},
	}
}

const fabricatedTable = `Memory analysis:
| Rank | Process | PID | MB |
|------|---------|-----|-----|
| 1 | qemu-system | 817 | 4275 |
| 2 | Claude | 4448 | 2223 |
Total used: 17.96 GB (74.8%), swap 2.33 GB.`

// --- turn extraction -----------------------------------------------------

func TestGroundingGateLastTurnFabricated(t *testing.T) {
	path := writeTranscript(t, []map[string]any{
		userMsg("earlier question"),
		assistantToolUse(),
		toolResultMsg(),
		assistantText("earlier grounded answer 123 MB"),
		userMsg("analyze my mac memory"),
		assistantText(fabricatedTable),
	})
	uses, text, err := groundingGateLastTurn(path)
	if err != nil {
		t.Fatal(err)
	}
	if uses != 0 {
		t.Fatalf("want 0 tool uses in last turn, got %d", uses)
	}
	if text == "" || !groundingGateLooksLikeData(text) {
		t.Fatalf("fabricated table should look like data; text=%q", text)
	}
}

func TestGroundingGateLastTurnGrounded(t *testing.T) {
	path := writeTranscript(t, []map[string]any{
		userMsg("analyze my mac memory"),
		assistantToolUse(),
		toolResultMsg(), // tool_result carrier must NOT reset the turn
		assistantText(fabricatedTable),
	})
	uses, _, err := groundingGateLastTurn(path)
	if err != nil {
		t.Fatal(err)
	}
	if uses != 1 {
		t.Fatalf("want 1 tool use in last turn, got %d", uses)
	}
}

// --- data heuristic ------------------------------------------------------

func TestGroundingGateLooksLikeData(t *testing.T) {
	cases := []struct {
		name string
		text string
		want bool
	}{
		{"fabricated table", fabricatedTable, true},
		{"pid claim", "The culprit is PID 4448 using too much memory.", true},
		{"measure pile", "Used 17.96 GB, free 4.94 GB, swap 2.33 GB, cache 1.2 GB, total 24 GB.", true},
		{"casual prose one number", "There are 3 ways to approach this refactor.", false},
		{"plain answer", "Kyoto in August is hot; bring light clothes.", false},
		{"code discussion", "Set max_tokens and retry twice if it fails.", false},
	}
	for _, c := range cases {
		if got := groundingGateLooksLikeData(c.text); got != c.want {
			t.Errorf("%s: want %v got %v", c.name, c.want, got)
		}
	}
}

// --- end-to-end handler decisions ----------------------------------------

func stopInput(t *testing.T, transcript string, stopHookActive bool) string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"hook_event_name":  "Stop",
		"transcript_path":  transcript,
		"stop_hook_active": stopHookActive,
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestGroundingGateBlocksFabrication(t *testing.T) {
	t.Setenv("ANTHROPIC_BASE_URL", "http://127.0.0.1:3456")
	path := writeTranscript(t, []map[string]any{
		userMsg("analyze my mac memory"),
		assistantText(fabricatedTable),
	})
	res := groundingGateHandle("Stop", "", nil, stopInput(t, path, false))
	if res.Decision != "block" {
		t.Fatalf("want block, got %+v", res)
	}
}

func TestGroundingGateAllowsGroundedTurn(t *testing.T) {
	t.Setenv("ANTHROPIC_BASE_URL", "http://127.0.0.1:3456")
	path := writeTranscript(t, []map[string]any{
		userMsg("analyze my mac memory"),
		assistantToolUse(),
		toolResultMsg(),
		assistantText(fabricatedTable),
	})
	res := groundingGateHandle("Stop", "", nil, stopInput(t, path, false))
	if res.Decision == "block" {
		t.Fatalf("grounded turn must not block, got %+v", res)
	}
}

func TestGroundingGateAllowsHonestLabel(t *testing.T) {
	t.Setenv("ANTHROPIC_BASE_URL", "http://127.0.0.1:3456")
	path := writeTranscript(t, []map[string]any{
		userMsg("analyze my mac memory"),
		assistantText(fabricatedTable + "\n(from model memory, unverified)"),
	})
	res := groundingGateHandle("Stop", "", nil, stopInput(t, path, false))
	if res.Decision == "block" {
		t.Fatalf("labeled answer must not block, got %+v", res)
	}
}

func TestGroundingGateAllowsNativeSession(t *testing.T) {
	t.Setenv("ANTHROPIC_BASE_URL", "")
	path := writeTranscript(t, []map[string]any{
		userMsg("analyze my mac memory"),
		assistantText(fabricatedTable),
	})
	res := groundingGateHandle("Stop", "", nil, stopInput(t, path, false))
	if res.Decision == "block" {
		t.Fatalf("native session must never be gated, got %+v", res)
	}
}

func TestGroundingGateLoopGuard(t *testing.T) {
	t.Setenv("ANTHROPIC_BASE_URL", "http://127.0.0.1:3456")
	path := writeTranscript(t, []map[string]any{
		userMsg("analyze my mac memory"),
		assistantText(fabricatedTable),
	})
	res := groundingGateHandle("Stop", "", nil, stopInput(t, path, true))
	if res.Decision == "block" {
		t.Fatalf("stop_hook_active must never re-block, got %+v", res)
	}
}

func TestGroundingGateAllowsPlainProse(t *testing.T) {
	t.Setenv("ANTHROPIC_BASE_URL", "http://127.0.0.1:3456")
	path := writeTranscript(t, []map[string]any{
		userMsg("what should I eat tonight"),
		assistantText("Try the ramen place near the station; it closes at nine."),
	})
	res := groundingGateHandle("Stop", "", nil, stopInput(t, path, false))
	if res.Decision == "block" {
		t.Fatalf("plain prose must not block, got %+v", res)
	}
}
