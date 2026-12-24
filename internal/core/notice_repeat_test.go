package core

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func repeatOutput(t *testing.T, eventType string, texts ...string) (systemMessage, modelContext string) {
	t.Helper()
	a := &accumulator{}
	for _, text := range texts {
		level := LevelInfo
		if strings.HasPrefix(text, "⚠") {
			level = LevelAlert
		}
		a.Messages = append(a.Messages, noticeMsg{Text: text, Level: level})
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(buildOutput(eventType, a)), &out); err != nil {
		t.Fatal(err)
	}
	systemMessage, _ = out["systemMessage"].(string)
	if hs, ok := out["hookSpecificOutput"].(map[string]any); ok {
		modelContext, _ = hs["additionalContext"].(string)
	}
	return systemMessage, modelContext
}

func repeatSession(t *testing.T, session string) {
	t.Helper()
	t.Setenv("CLAUDE_CODE_SESSION_ID", session)
}

func TestAReplayedSessionStartIsShownOnceButAlwaysReachesTheModel(t *testing.T) {
	t.Setenv("HOOK_NOTICE_ONCE", t.TempDir())
	repeatSession(t, "s1")
	const status = "## GitHub PM Status\n- #81 auto-survey"

	shown, model := repeatOutput(t, "SessionStart", status)
	if shown != status || model != status {
		t.Fatalf("first start: operator %q, model %q", shown, model)
	}
	shown, model = repeatOutput(t, "SessionStart", status)
	if shown != "" {
		t.Fatalf("a resume or compaction replaying the same text should not show it again, got %q", shown)
	}
	if model != status {
		t.Fatalf("the model still gets the full context after a compaction, got %q", model)
	}

	repeatSession(t, "s2")
	if shown, _ := repeatOutput(t, "SessionStart", status); shown != status {
		t.Fatalf("another session has not seen it, got %q", shown)
	}
}

func TestAnUnchangedStateIsShownOncePerSession(t *testing.T) {
	t.Setenv("HOOK_NOTICE_ONCE", t.TempDir())
	repeatSession(t, "s1")
	const same = "⚠ workshop 2 檔未 commit（與上次相同） — a.py, b.py"

	if shown, _ := repeatOutput(t, "Stop", same); shown != same {
		t.Fatalf("first time it shows, got %q", shown)
	}
	if shown, _ := repeatOutput(t, "Stop", same); shown != "" {
		t.Fatalf("unchanged again: nothing new to read, got %q", shown)
	}
	const grew = "⚠ workshop 3 檔未 commit（與上次相同） — a.py, b.py, c.py"
	if shown, _ := repeatOutput(t, "Stop", grew); shown != grew {
		t.Fatalf("a different state shows, got %q", shown)
	}
}

func TestANoticeAboutSomethingThatHappenedShowsEveryTime(t *testing.T) {
	t.Setenv("HOOK_NOTICE_ONCE", t.TempDir())
	repeatSession(t, "s1")
	const skipped = "⚠ Stop 9 個 handler 逾時未跑 — 預算 5000ms"
	const changed = "⚠ workshop 2 檔未 commit（+1 自上次） — a.py, b.py"
	for i := 0; i < 2; i++ {
		shown, _ := repeatOutput(t, "Stop", skipped, changed)
		if shown != skipped+"\n"+changed {
			t.Fatalf("pass %d: each event and each change is news, got %q", i, shown)
		}
	}
}

func TestAStateThatChangedAndCameBackIsShownAgain(t *testing.T) {
	t.Setenv("HOOK_NOTICE_ONCE", t.TempDir())
	repeatSession(t, "s1")
	const two = "⚠ workshop 2 檔未 commit（與上次相同） — a.py, b.py"
	const three = "⚠ workshop 3 檔未 commit（與上次相同） — a.py, b.py, c.py"
	for i, step := range []struct {
		text string
		show bool
	}{{two, true}, {two, false}, {three, true}, {two, true}} {
		shown, _ := repeatOutput(t, "Stop", step.text)
		if (shown != "") != step.show {
			t.Fatalf("step %d: shown %q, want shown=%v", i, shown, step.show)
		}
	}
}

func TestAnAlertOnAStartEventShowsEveryTime(t *testing.T) {
	t.Setenv("HOOK_NOTICE_ONCE", t.TempDir())
	repeatSession(t, "s1")
	const timeout = "⚠ SessionStart 1 個 handler 逾時未跑 — 預算 5000ms"
	for i := 0; i < 2; i++ {
		if shown, _ := repeatOutput(t, "SessionStart", timeout); shown != timeout {
			t.Fatalf("start %d: an alert is news each time, got %q", i, shown)
		}
	}
}

func TestSessionStartPrunesTheSinkEvenWhenNothingIsShown(t *testing.T) {
	t.Setenv("HOOK_NOTICE_ONCE", t.TempDir())
	sink := t.TempDir()
	t.Setenv("HOOK_NOTICES_DIR", sink)
	t.Setenv("HOOK_NOTICES_SINK", "1")
	repeatSession(t, "s1")
	const status = "## GitHub PM Status"
	repeatOutput(t, "SessionStart", status)

	old := filepath.Join(sink, "gone.jsonl")
	if err := os.WriteFile(old, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	stale := time.Now().Add(-8 * 24 * time.Hour)
	if err := os.Chtimes(old, stale, stale); err != nil {
		t.Fatal(err)
	}
	if shown, _ := repeatOutput(t, "SessionStart", status); shown != "" {
		t.Fatalf("the replay is not shown, got %q", shown)
	}
	if _, err := os.Stat(old); err == nil {
		t.Fatal("a sink file untouched for over a week should be pruned at session start")
	}
}
