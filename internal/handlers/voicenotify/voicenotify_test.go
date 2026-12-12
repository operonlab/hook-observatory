package voicenotify

import (
	"strings"
	"testing"
)

func TestIsIntermediateChinese(t *testing.T) {
	cases := map[string]bool{
		"接下來我會處理這個": true,
		"好的，我先來看看":  true,
		"讓我繼續處理":    true,
		"您希望我怎麼做？":  true,
		"請選擇":       true,
		"任務已全部完成":   false,
		"測試通過":      false,
	}
	for msg, want := range cases {
		if got := IsIntermediate(msg); got != want {
			t.Errorf("IsIntermediate(%q)=%v want %v", msg, got, want)
		}
	}
}

func TestIsIntermediateEnglish(t *testing.T) {
	cases := map[string]bool{
		"Let me continue with the next step": true,
		"I'll now run the tests":             true,
		"starting with the config file":      true,
		"Alright, moving on to the database": true,
		"All tests passed. Done.":            false,
		"Job complete.":                      false,
	}
	for msg, want := range cases {
		if got := IsIntermediate(msg); got != want {
			t.Errorf("IsIntermediate(%q)=%v want %v", msg, got, want)
		}
	}
}

func TestIsIntermediateQuestionTail(t *testing.T) {
	if !IsIntermediate("Does this approach work for you?") {
		t.Fatal("trailing ? must be detected as intermediate")
	}
	if IsIntermediate("The answer was 42.") {
		t.Fatal("declarative sentence must not match")
	}
	if IsIntermediate("") {
		t.Fatal("empty string must not match")
	}
}

func TestIsIntermediateTailOnly(t *testing.T) {
	// Pattern should only match the LAST 300 characters.
	prefix := strings.Repeat("完成任務。", 100) // 500+ chars of "done" text
	if IsIntermediate(prefix) {
		t.Fatal("tail-only scan should not match body containing no intermediate signal")
	}
	// Add intermediate signal at tail
	withTail := prefix + "接下來我會再檢查"
	if !IsIntermediate(withTail) {
		t.Fatal("intermediate signal at tail must match")
	}
}

func TestGetIdentPriority(t *testing.T) {
	t.Setenv("TMUX_PANE", "%42")
	if got := GetIdent("session-xyz"); got != "%42" {
		t.Fatalf("TMUX_PANE must win: got %q", got)
	}
	t.Setenv("TMUX_PANE", "")
	if got := GetIdent("session-xyz"); got != "session-xyz" {
		t.Fatalf("session_id fallback: got %q", got)
	}
	if got := GetIdent(""); !strings.HasPrefix(got, "pid-") {
		t.Fatalf("ppid fallback: got %q", got)
	}
}

func TestBuildStopMessageDefault(t *testing.T) {
	t.Setenv("TMUX_PANE", "")
	t.Setenv("CLAUDE_LABEL", "")
	msg := BuildStopMessage()
	if msg == "" || !strings.Contains(msg, "任務完成") {
		t.Fatalf("expected '任務完成' message, got %q", msg)
	}
}

func TestBuildStopMessageWithLabel(t *testing.T) {
	t.Setenv("TMUX_PANE", "")
	t.Setenv("CLAUDE_LABEL", "auth-refactor")
	msg := BuildStopMessage()
	if !strings.Contains(msg, "auth-refactor") {
		t.Fatalf("label must be injected: got %q", msg)
	}
}

func TestTeammateTypesContainsCommon(t *testing.T) {
	for _, k := range []string{"Plan", "worker", "general-purpose"} {
		if !TeammateTypes[k] {
			t.Errorf("expected teammate type %q", k)
		}
	}
	if TeammateTypes["not-a-teammate"] {
		t.Error("unknown type must not be flagged as teammate")
	}
}

func TestCheckerPIDPathStripsPercent(t *testing.T) {
	got := checkerPIDPath("%42")
	if got != "/tmp/tts-checker-42.pid" {
		t.Fatalf("unexpected checker pid path: %s", got)
	}
}

func TestCnNumeralDigitRange(t *testing.T) {
	if cnNumeral("3") != "三" {
		t.Error("3 → 三")
	}
	if cnNumeral("9") != "九" {
		t.Error("9 → 九")
	}
	// Out-of-range → passthrough
	if cnNumeral("42") != "42" {
		t.Error("two-digit passthrough failed")
	}
	if cnNumeral("abc") != "abc" {
		t.Error("non-numeric passthrough failed")
	}
}

func TestTitleLabel(t *testing.T) {
	cases := map[string]string{
		// kitty graphics APC payloads that tmux stored as the pane title
		// (2026-10-24: 「少爺，Ga=d,d=I,i=1,q=2任務完成了」).
		"Ga=d,d=I,i=1,q=2": "",
		"Ga=T,U=1,q=2,f=100,i=3,c=10,r=5;iVBORw0KGgo": "",
		"Gi=7,s=1,v=1,a=q,t=d,f=24;AAAA":              "",
		"✳ Seedance vs H3 six-clip test":              "Seedance vs H3 six-clip test",
		"⠐ Go build fix":                              "Go build fix",
		"Claude Code":                                 "",
		"joneshong@mini":                              "",
	}
	for in, want := range cases {
		if got := titleLabel(in); got != want {
			t.Errorf("titleLabel(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestIsWordCharCJK(t *testing.T) {
	if !isWordChar('好') {
		t.Error("CJK char must be word-like")
	}
	if isWordChar(' ') {
		t.Error("space must not be word")
	}
	if !isWordChar('_') {
		t.Error("underscore must be word")
	}
}

func TestNotifySilenced(t *testing.T) {
	// main (interactive) session: no opt-out env → speaks.
	t.Setenv("CLAUDE_VOICE", "")
	t.Setenv("CMUX_NO_NOTIFY", "")
	if NotifySilenced() {
		t.Error("no opt-out env → must NOT be silenced (main session speaks)")
	}
	// spawned automation worker (agentctl/mjs/headless) carries CMUX_NO_NOTIFY=1.
	t.Setenv("CMUX_NO_NOTIFY", "1")
	if !NotifySilenced() {
		t.Error("CMUX_NO_NOTIFY=1 → must be silenced (spawned sub-agent)")
	}
	// global TTS kill switch still works independently.
	t.Setenv("CMUX_NO_NOTIFY", "")
	t.Setenv("CLAUDE_VOICE", "0")
	if !NotifySilenced() {
		t.Error("CLAUDE_VOICE=0 → must be silenced")
	}
}
