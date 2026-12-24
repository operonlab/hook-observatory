package handlers

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/joneshong/hook-observatory/internal/core"
)

type uiStep struct {
	name, key, value string
	failed           bool
}

func uiAsk(text string) string {
	b, _ := json.Marshal(map[string]any{"type": "user", "message": map[string]any{"content": text}})
	return string(b)
}

func uiUse(id string, s uiStep) string {
	b, _ := json.Marshal(map[string]any{"type": "assistant", "message": map[string]any{"content": []any{
		map[string]any{"type": "tool_use", "id": id, "name": s.name, "input": map[string]any{s.key: s.value}},
	}}})
	r, _ := json.Marshal(map[string]any{"type": "user", "message": map[string]any{"content": []any{
		map[string]any{"type": "tool_result", "tool_use_id": id, "is_error": s.failed, "content": "x"},
	}}})
	return string(b) + "\n" + string(r)
}

func uiSetup(t *testing.T, config string) (run func(final string, lines ...string) core.HookResult, ledger func() string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOOK_NOTICE_ONCE", filepath.Join(dir, "once"))
	t.Setenv("CLAUDE_CODE_ENTRYPOINT", "")
	oldConfig, oldLedger := uiConfigPath, uiLedgerPath
	uiConfigPath, uiLedgerPath = filepath.Join(dir, "config.json"), filepath.Join(dir, "ledger.jsonl")
	t.Cleanup(func() { uiConfigPath, uiLedgerPath = oldConfig, oldLedger })
	if config != "" {
		if err := os.WriteFile(uiConfigPath, []byte(config), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	run = func(final string, lines ...string) core.HookResult {
		path := filepath.Join(dir, "t.jsonl")
		if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		in, _ := json.Marshal(map[string]any{"session_id": "s1", "transcript_path": path, "last_assistant_message": final})
		return uiEvidenceHandle("Stop", "", nil, string(in))
	}
	ledger = func() string { b, _ := os.ReadFile(uiLedgerPath); return string(b) }
	return run, ledger
}

var (
	uiEdit = uiStep{"Edit", "file_path", "/w/src/App.tsx", false}
	uiLook = uiStep{"Bash", "command", "playwright-cli -s=a screenshot", false}
)

func TestUIEvidenceRemindsTheModelWhenNobodyLooked(t *testing.T) {
	run, ledger := uiSetup(t, "")
	r := run("改好了，已上線。", uiAsk("改一下"), uiUse("e1", uiEdit))
	if r.IsBlock() || !strings.Contains(r.ModelContext, "/w/src/App.tsx") || r.Message != "" {
		t.Fatalf("want a model-only reminder, got %+v", r)
	}
	if !strings.Contains(ledger(), `"kind":"remind"`) {
		t.Fatalf("hit not recorded: %q", ledger())
	}
}

func TestUIEvidenceLooks(t *testing.T) {
	second := uiStep{"Write", "file_path", "/w/src/app.css", false}
	cases := []struct {
		name  string
		want  bool
		steps []uiStep
	}{
		{"looked after the edit", false, []uiStep{uiEdit, uiLook}},
		{"looked, then edited again", true, []uiStep{uiEdit, uiLook, second}},
		{"looked only before", true, []uiStep{uiLook, uiEdit}},
		{"opened a screenshot", false, []uiStep{uiEdit, {"Read", "file_path", "/x/after.png", false}}},
		{"sent a browser agent", false, []uiStep{uiEdit, {"Agent", "subagent_type", "browser", false}}},
		{"used a browser tool", false, []uiStep{uiEdit, {"mcp__x__browser_click", "ref", "1", false}}},
		{"only ran unit tests", true, []uiStep{uiEdit, {"Bash", "command", "npm test", false}}},
		{"backend file", false, []uiStep{{"Edit", "file_path", "/w/src/app.py", false}}},
		{"test file", false, []uiStep{{"Edit", "file_path", "/w/src/App.test.tsx", false}}},
		{"scratch page", false, []uiStep{{"Write", "file_path", "/private/tmp/x/a.html", false}}},
		{"the edit failed", false, []uiStep{{"Edit", "file_path", "/w/src/App.tsx", true}}},
		{"the look failed", true, []uiStep{uiEdit, {"Bash", "command", "playwright-cli open x", true}}},
		{"only said the word", true, []uiStep{uiEdit, {"Bash", "command", "echo screenshot", false}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			run, _ := uiSetup(t, "")
			lines := []string{uiAsk("go")}
			for i, s := range c.steps {
				lines = append(lines, uiUse(string(rune('a'+i)), s))
			}
			if got := run("好了。", lines...).ModelContext != ""; got != c.want {
				t.Fatalf("reminded=%v, want %v", got, c.want)
			}
		})
	}
}

func TestUIEvidenceStaysQuiet(t *testing.T) {
	for name, final := range map[string]string{
		"says it was not looked at": "提交了，但**畫面我完全沒在瀏覽器測過**。",
		"not opened yet":            "改好了，還沒在瀏覽器看過，因為服務沒開。",
		"still running":             "等背景這輪測試跑完；我剛改了檔案。",
		"will report later":         "背景還在重出和驗收，跑完會通知我。",
	} {
		t.Run(name, func(t *testing.T) {
			run, _ := uiSetup(t, "")
			if r := run(final, uiAsk("go"), uiUse("e1", uiEdit)); r.ModelContext != "" {
				t.Fatal("should have stayed quiet")
			}
		})
	}
	long := "圖做好了。" + strings.Repeat("逐個查了程式和排程。", 30) + "其中一個服務還在跑。"
	run, _ := uiSetup(t, "")
	if run(long, uiAsk("go"), uiUse("e1", uiEdit)).ModelContext == "" {
		t.Fatal("those words deep in a long answer are about something else")
	}
	// The honest wording must not swallow a plain claim that mentions the page.
	run, _ = uiSetup(t, "")
	if run("畫面改好了，沒有問題。", uiAsk("go"), uiUse("e1", uiEdit)).ModelContext == "" {
		t.Fatal("a claim is not an admission")
	}
}

func TestUIEvidenceOncePerLastEditAndOnlyThisTurn(t *testing.T) {
	run, _ := uiSetup(t, "")
	lines := []string{uiAsk("go"), uiUse("e1", uiEdit)}
	if run("好了。", lines...).ModelContext == "" {
		t.Fatal("first stop should remind")
	}
	if run("好了。", lines...).ModelContext != "" {
		t.Fatal("the same edit must not be raised twice: it would loop")
	}
	if run("好了。", append(lines, uiUse("e2", uiEdit))...).ModelContext == "" {
		t.Fatal("a later edit is a new one")
	}
	if run("答完了。", append(lines, uiAsk("另一個問題"))...).ModelContext != "" {
		t.Fatal("an earlier turn's edit is not this turn's")
	}
}

func TestUIEvidenceStaysQuietWhenItCannotRemember(t *testing.T) {
	run, _ := uiSetup(t, `{"mode":"block"}`)
	blocked := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocked, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOOK_NOTICE_ONCE", filepath.Join(blocked, "once")) // a directory that cannot exist
	if run("好了。", uiAsk("go"), uiUse("e1", uiEdit)).IsBlock() {
		t.Fatal("would block the same edit on every stop")
	}
}

func TestUIEvidenceModesAndGuards(t *testing.T) {
	run, _ := uiSetup(t, `{"mode":"block"}`)
	if !run("好了。", uiAsk("go"), uiUse("e1", uiEdit)).IsBlock() {
		t.Fatal("block mode should block")
	}
	run, _ = uiSetup(t, `{"mode":"off"}`)
	if r := run("好了。", uiAsk("go"), uiUse("e1", uiEdit)); r.IsBlock() || r.ModelContext != "" {
		t.Fatal("off should do nothing")
	}
	run, ledger := uiSetup(t, `{"mode":"loud"}`)
	if run("好了。", uiAsk("go"), uiUse("e1", uiEdit)).ModelContext == "" || !strings.Contains(ledger(), `"kind":"error"`) {
		t.Fatal("a bad config falls back to remind and says so")
	}
	if r := uiEvidenceHandle("Stop", "", nil, `{"stop_hook_active":true,"transcript_path":"/nope"}`); r.ModelContext != "" {
		t.Fatal("never remind inside a stop-hook continuation")
	}
}
