package core

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func setupNoticeSink(t *testing.T, enabled, session string) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOOK_NOTICES_SINK", enabled)
	t.Setenv("HOOK_NOTICES_DIR", dir)
	t.Setenv("CLAUDE_CODE_SESSION_ID", session)
	t.Setenv("CLAUDE_SESSION_ID", "")
	return dir
}

func outputMap(t *testing.T, event string, a *accumulator) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal([]byte(buildOutput(event, a)), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestNoticeSinkStop(t *testing.T) {
	dir := setupNoticeSink(t, "1", "stop-session")
	msgs := []noticeMsg{{Text: "info text", Level: LevelInfo}, {Text: "alert text", Level: LevelAlert}}
	out := outputMap(t, "Stop", &accumulator{Messages: msgs})
	if _, ok := out["systemMessage"]; ok {
		t.Fatalf("unexpected inline message: %v", out)
	}
	data, err := os.ReadFile(filepath.Join(dir, "stop-session.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 2 {
		t.Fatalf("want 2 lines, got %d: %q", len(lines), data)
	}
	for i, want := range []struct{ level, text string }{{"alert", "alert text"}, {"info", "info text"}} {
		var got struct {
			TS    string `json:"ts"`
			Event string `json:"event"`
			Level string `json:"level"`
			Text  string `json:"text"`
		}
		if err := json.Unmarshal([]byte(lines[i]), &got); err != nil {
			t.Fatal(err)
		}
		if got.Event != "Stop" || got.Level != want.level || got.Text != want.text {
			t.Fatalf("line %d: %+v", i, got)
		}
		if _, err := time.Parse(time.RFC3339, got.TS); err != nil {
			t.Fatalf("line %d timestamp: %v", i, err)
		}
	}
}

func TestNoticeSinkSessionStart(t *testing.T) {
	dir := setupNoticeSink(t, "1", "start-session")
	msgs := []noticeMsg{{Text: "context", Level: LevelInfo}}
	out := outputMap(t, "SessionStart", &accumulator{Messages: msgs})
	if _, ok := out["systemMessage"]; ok {
		t.Fatalf("unexpected inline message: %v", out)
	}
	hs, ok := out["hookSpecificOutput"].(map[string]any)
	if !ok || hs["additionalContext"] != joinMessages(msgs) {
		t.Fatalf("model context changed: %v", out)
	}
	if _, err := os.Stat(filepath.Join(dir, "start-session.jsonl")); err != nil {
		t.Fatal(err)
	}
}

func TestNoticeSinkBlockStaysInline(t *testing.T) {
	dir := setupNoticeSink(t, "1", "blocked")
	out := outputMap(t, "Stop", &accumulator{Decision: "block", Reason: "reason", Messages: []noticeMsg{{Text: "blocked text"}}})
	if out["systemMessage"] != "blocked text" || out["decision"] != "block" || out["reason"] != "reason" {
		t.Fatalf("block output: %v", out)
	}
	assertNoNoticeFile(t, dir)
}

func TestNoticeSinkDisabled(t *testing.T) {
	dir := setupNoticeSink(t, "0", "disabled")
	out := outputMap(t, "Stop", &accumulator{Messages: []noticeMsg{{Text: "inline"}}})
	if out["systemMessage"] != "inline" {
		t.Fatalf("missing inline message: %v", out)
	}
	assertNoNoticeFile(t, dir)
}

func TestNoticeSinkMissingSession(t *testing.T) {
	dir := setupNoticeSink(t, "1", "")
	out := outputMap(t, "Stop", &accumulator{Messages: []noticeMsg{{Text: "inline"}}})
	if out["systemMessage"] != "inline" {
		t.Fatalf("missing fallback: %v", out)
	}
	assertNoNoticeFile(t, dir)
}

func TestNoticeSinkRejectsTraversal(t *testing.T) {
	dir := setupNoticeSink(t, "1", "../x")
	out := outputMap(t, "Stop", &accumulator{Messages: []noticeMsg{{Text: "inline"}}})
	if out["systemMessage"] != "inline" {
		t.Fatalf("missing fallback: %v", out)
	}
	assertNoNoticeFile(t, dir)
	if _, err := os.Stat(filepath.Join(filepath.Dir(dir), "x.jsonl")); !os.IsNotExist(err) {
		t.Fatalf("unexpected file outside sink dir: %v", err)
	}
}

func TestNoticeSinkWriteFailure(t *testing.T) {
	dir := setupNoticeSink(t, "1", "failed")
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOOK_NOTICES_DIR", file)
	out := outputMap(t, "Stop", &accumulator{Messages: []noticeMsg{{Text: "inline"}}})
	if out["systemMessage"] != "inline" {
		t.Fatalf("missing fallback: %v", out)
	}
}

// Any event's purely informational message goes to the band, not only
// SessionStart and Stop: a PreToolUse warning was still printed under the tool row.
func TestNoticeSinkToolEventWarning(t *testing.T) {
	for _, event := range []string{"PreToolUse", "PostToolUse"} {
		dir := setupNoticeSink(t, "1", "tool-"+event)
		out := outputMap(t, event, &accumulator{Messages: []noticeMsg{{Text: "warn text"}}})
		if _, ok := out["systemMessage"]; ok {
			t.Fatalf("%s: unexpected inline message: %v", event, out)
		}
		data, err := os.ReadFile(filepath.Join(dir, "tool-"+event+".jsonl"))
		if err != nil || !strings.Contains(string(data), `"event":"`+event+`"`) || !strings.Contains(string(data), "warn text") {
			t.Fatalf("%s: notice file %q, err %v", event, data, err)
		}
	}
}

// A message that rides on a decision is part of that decision; it stays inline.
func TestNoticeSinkDecisionStaysInline(t *testing.T) {
	dir := setupNoticeSink(t, "1", "decided")
	out := outputMap(t, "PreToolUse", &accumulator{Decision: "approve", Messages: []noticeMsg{{Text: "inline"}}})
	if out["systemMessage"] != "inline" {
		t.Fatalf("missing inline message: %v", out)
	}
	assertNoNoticeFile(t, dir)
}

func TestPruneNotices(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	for name, age := range map[string]time.Duration{"old.jsonl": 8 * 24 * time.Hour, "new.jsonl": 24 * time.Hour} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		mtime := now.Add(-age)
		if err := os.Chtimes(path, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}
	pruneNotices(dir, now)
	if _, err := os.Stat(filepath.Join(dir, "old.jsonl")); !os.IsNotExist(err) {
		t.Fatalf("old notice remains: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "new.jsonl")); err != nil {
		t.Fatalf("new notice removed: %v", err)
	}
}

func assertNoNoticeFile(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if filepath.Ext(entry.Name()) == ".jsonl" {
			t.Fatalf("unexpected notice file: %s", entry.Name())
		}
	}
}
