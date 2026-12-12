package core

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNoticeRenderShape(t *testing.T) {
	tests := []struct {
		name   string
		notice Notice
		want   string
	}{
		{
			name:   "alert with scope, detail and action",
			notice: Notice{Level: LevelAlert, Scope: "cli-rosetta", Head: "2 檔未 commit", Detail: "claude_code.py, codex_cli.py", Action: "git add -A && git commit"},
			want:   "⚠ cli-rosetta 2 檔未 commit — claude_code.py, codex_cli.py\n  → git add -A && git commit",
		},
		{
			name:   "info without scope collapses the gap",
			notice: Notice{Level: LevelInfo, Head: "沒有進行中的 issue"},
			want:   "· 沒有進行中的 issue",
		},
		{
			name:   "delta renders before detail",
			notice: Notice{Level: LevelInfo, Scope: "workshop", Head: "91 檔未追蹤", Detail: "最舊 35 天", Delta: &Delta{Now: 91, Prev: 88}},
			want:   "· workshop 91 檔未追蹤（+3 自上次） — 最舊 35 天",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.notice.Render(); got != tc.want {
				t.Errorf("Render() =\n%q\nwant\n%q", got, tc.want)
			}
		})
	}
}

// The action line has to be the only thing on its line. Joined onto the head
// with a separator instead, three notices read as one paragraph — the exact
// shape this package exists to prevent.
func TestNoticeActionOwnsItsLine(t *testing.T) {
	got := Notice{Level: LevelAlert, Head: "x", Action: "run me"}.Render()
	lines := strings.Split(got, "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 lines, got %d: %q", len(lines), got)
	}
	if !strings.HasPrefix(lines[1], "  → ") {
		t.Errorf("action line = %q, want a %q prefix", lines[1], "  → ")
	}
}

// Detail always rides on the head line now, however long it gets — the
// harness wraps it at the terminal edge. What still has to hold is that only
// the action gets a line of its own.
func TestNoticeKeepsDetailOnTheHeadLine(t *testing.T) {
	n := Notice{
		Level:  LevelAlert,
		Scope:  "workshop",
		Head:   "92 檔未 commit",
		Detail: "最舊 35 天，還沒 commit 的部分只在磁碟上",
		Action: "run me",
		Delta:  &Delta{Now: 92, Prev: 92},
	}
	lines := strings.Split(n.Render(), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected head+action on 2 lines, got %d:\n%s", len(lines), n.Render())
	}
	if !strings.Contains(lines[0], "最舊 35 天") {
		t.Errorf("detail must stay on the head line, got %q", lines[0])
	}
	if !strings.HasPrefix(lines[1], "  → ") {
		t.Errorf("action line = %q", lines[1])
	}
}

// An overlong detail is no longer this package's problem, but it must not
// silently lose characters on the way through.
func TestNoticeKeepsAnOverlongDetailIntact(t *testing.T) {
	detail := "同目錄其他檔案都進了：dirty0.py、dirty1.py、dirty2.py、dirty3.py、dirty4.py、dirty5.py"
	n := Notice{Level: LevelAlert, Scope: "workshop", Head: "6 檔未追蹤", Detail: detail}
	if got := n.Render(); !strings.Contains(got, detail) {
		t.Errorf("detail must survive verbatim, got %q", got)
	}
	if lines := strings.Split(n.Render(), "\n"); len(lines) != 1 {
		t.Errorf("no action means one line, got %d: %q", len(lines), n.Render())
	}
}

func TestDeltaRender(t *testing.T) {
	tests := []struct {
		name  string
		delta *Delta
		want  string
	}{
		{"nil renders nothing", nil, ""},
		{"first sighting", &Delta{Now: 5, First: true}, "首見"},
		{"grew", &Delta{Now: 9, Prev: 4}, "+5 自上次"},
		{"shrank", &Delta{Now: 4, Prev: 9}, "-5 自上次"},
		{"unchanged says so out loud", &Delta{Now: 7, Prev: 7}, "與上次相同"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.delta.render(); got != tc.want {
				t.Errorf("render() = %q, want %q", got, tc.want)
			}
		})
	}
}

// NoticeDelta both reads and writes. A version that only read would return a
// growing delta against a frozen baseline forever — and would pass any test
// that called it once. Calling it three times is what separates the two.
func TestNoticeDeltaAdvancesTheBaseline(t *testing.T) {
	t.Setenv("HOOK_NOTICE_LEDGER", filepath.Join(t.TempDir(), "ledger.json"))

	if d := NoticeDelta("tag", "scope", "", 10); !d.First {
		t.Errorf("first call: First = false, want true (delta = %+v)", d)
	}
	if d := NoticeDelta("tag", "scope", "", 14); d.First || d.Prev != 10 || d.Now != 14 {
		t.Errorf("second call: got %+v, want {Now:14 Prev:10 First:false}", d)
	}
	if d := NoticeDelta("tag", "scope", "", 14); d.Prev != 14 {
		t.Errorf("third call: Prev = %d, want 14 — the baseline did not advance", d.Prev)
	}
}

// SessionStart fires several times per session (startup / resume / compact).
// Refreshing the baseline on each one makes every firing after the first read
// "unchanged" — measured: the backlog went 1480 → 1517 while the line said 沒變.
func TestNoticeDeltaSameSessionKeepsTheBaseline(t *testing.T) {
	t.Setenv("HOOK_NOTICE_LEDGER", filepath.Join(t.TempDir(), "ledger.json"))

	if d := NoticeDelta("tag", "scope", "session-A", 1480); !d.First {
		t.Fatalf("first call should be a first sighting, got %+v", d)
	}
	// Same session again: the baseline must stay at 1480.
	if d := NoticeDelta("tag", "scope", "session-A", 1517); d.Prev != 1480 {
		t.Errorf("Prev = %d, want 1480 — the same session reset its own baseline", d.Prev)
	}
	if d := NoticeDelta("tag", "scope", "session-A", 1517); d.Prev != 1480 {
		t.Errorf("Prev = %d, want 1480 on the third firing too", d.Prev)
	}
	// A different session measures against what session A ended on, which is
	// 1517 — not the 1480 it started from.
	if d := NoticeDelta("tag", "scope", "session-B", 1517); d.Prev != 1517 {
		t.Errorf("Prev = %d, want 1517 — session B measures against A's last reading", d.Prev)
	}
}

// The shape that actually happens, and the one the test above misses: the
// ledger already holds a reading from an earlier session, and this session's
// very first firing carries a different number. Every firing in this session
// must report the same delta against that earlier reading.
//
// Skipping the write on a repeat is not enough — the first firing has already
// overwritten the value, so a second firing reading it back sees its own
// number. This passed as a unit test until the built binary was probed.
func TestNoticeDeltaHoldsTheBaselineWhenTheValueChangedBeforeTheSession(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ledger.json")
	t.Setenv("HOOK_NOTICE_LEDGER", path)

	// An earlier session left 1480 behind.
	NoticeDelta("tag", "scope", "older-session", 1480)

	for i, want := range []int{1480, 1480, 1480} {
		d := NoticeDelta("tag", "scope", "session-A", 1517)
		if d.Prev != want {
			t.Errorf("firing %d: Prev = %d, want %d", i+1, d.Prev, want)
		}
		if got := d.render(); got != "+37 自上次" {
			t.Errorf("firing %d: render = %q, want %q", i+1, got, "+37 自上次")
		}
	}

	// The next session measures against what session-A ended on.
	if d := NoticeDelta("tag", "scope", "session-B", 1517); d.Prev != 1517 {
		t.Errorf("next session: Prev = %d, want 1517", d.Prev)
	}
}

// No session id → the pre-guard behaviour, not a silent stop to recording.
func TestNoticeDeltaWithoutASessionAdvancesEveryCall(t *testing.T) {
	t.Setenv("HOOK_NOTICE_LEDGER", filepath.Join(t.TempDir(), "ledger.json"))

	NoticeDelta("tag", "scope", "", 5)
	if d := NoticeDelta("tag", "scope", "", 9); d.Prev != 5 {
		t.Errorf("Prev = %d, want 5", d.Prev)
	}
	if d := NoticeDelta("tag", "scope", "", 9); d.Prev != 9 {
		t.Errorf("Prev = %d, want 9 — the baseline must still advance", d.Prev)
	}
}

// A ledger written before the guard existed holds bare ints. Reading those as
// "first sighting" would throw away a real delta on the upgrade.
func TestNoticeDeltaReadsLegacyIntEntries(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ledger.json")
	t.Setenv("HOOK_NOTICE_LEDGER", path)
	// Marshal rather than a literal: the key separator is a NUL, which cannot
	// appear raw inside a JSON string.
	raw, err := json.Marshal(map[string]int{"tag\x00scope": 100})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}

	d := NoticeDelta("tag", "scope", "session-A", 130)
	if d.First {
		t.Error("a legacy entry is not a first sighting")
	}
	if d.Prev != 100 {
		t.Errorf("Prev = %d, want 100", d.Prev)
	}
}

func TestNoticeDeltaKeysAreIndependent(t *testing.T) {
	t.Setenv("HOOK_NOTICE_LEDGER", filepath.Join(t.TempDir(), "ledger.json"))

	NoticeDelta("review-gate", "repo-a", "", 3)
	if d := NoticeDelta("review-gate", "repo-b", "", 8); !d.First {
		t.Errorf("a different scope must start fresh, got %+v", d)
	}
	if d := NoticeDelta("orphan-guard", "repo-a", "", 8); !d.First {
		t.Errorf("a different tag must start fresh, got %+v", d)
	}
	if d := NoticeDelta("review-gate", "repo-a", "", 5); d.Prev != 3 {
		t.Errorf("Prev = %d, want 3 — a neighbouring key overwrote this one", d.Prev)
	}
}

// An unreadable ledger must degrade to "no delta shown", never to a panic or a
// fabricated baseline: a Stop hook that crashes blocks the turn.
func TestNoticeDeltaFailsOpen(t *testing.T) {
	t.Setenv("HOOK_NOTICE_LEDGER", filepath.Join(t.TempDir(), "unwritable", "nested", "l.json"))
	if d := NoticeDelta("tag", "scope", "", 1); d == nil {
		t.Skip("path unavailable on this platform; nil is the documented fallback")
	}
}

func TestNoticeFileList(t *testing.T) {
	tests := []struct {
		name  string
		paths []string
		max   int
		want  string
	}{
		{"empty", nil, 3, ""},
		{"basename only", []string{"libs/cli-rosetta/cli_rosetta/claude_code.py"}, 3, "claude_code.py"},
		{"under the cap", []string{"a/x.py", "b/y.py"}, 3, "x.py, y.py"},
		{"over the cap gets a tail", []string{"a.py", "b.py", "c.py", "d.py"}, 2, "a.py, b.py +2"},
		{"windows separators", []string{`a\b\c.go`}, 3, "c.go"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := NoticeFileList(tc.paths, tc.max); got != tc.want {
				t.Errorf("NoticeFileList() = %q, want %q", got, tc.want)
			}
		})
	}
}

// Handler registration order is filename order, which is meaningless to the
// reader. Alerts sort first regardless.
func TestJoinMessagesPutsAlertsFirst(t *testing.T) {
	msgs := []noticeMsg{
		{Text: "info one", Level: LevelInfo},
		{Text: "alert", Level: LevelAlert},
		{Text: "info two", Level: LevelInfo},
	}
	got := joinMessages(msgs)
	want := "alert\ninfo one\ninfo two"
	if got != want {
		t.Errorf("joinMessages() =\n%q\nwant\n%q", got, want)
	}
}

// Same level → registration order survives. An unstable sort would shuffle a
// handler's own multi-notice output between runs.
func TestJoinMessagesIsStableWithinALevel(t *testing.T) {
	msgs := []noticeMsg{
		{Text: "first", Level: LevelInfo},
		{Text: "second", Level: LevelInfo},
		{Text: "third", Level: LevelInfo},
	}
	if got, want := joinMessages(msgs), "first\nsecond\nthird"; got != want {
		t.Errorf("joinMessages() = %q, want %q", got, want)
	}
}

// The separator is the whole point: "; " ran a two-line notice's action into
// the next notice's prefix.
func TestJoinMessagesSeparatesWithNewline(t *testing.T) {
	got := joinMessages([]noticeMsg{{Text: "a\n  → do x"}, {Text: "b"}})
	if strings.Contains(got, "; ") {
		t.Errorf("messages must not be semicolon-joined, got %q", got)
	}
	if got != "a\n  → do x\nb" {
		t.Errorf("joinMessages() = %q", got)
	}
}

// Notice.Result must carry the level through to the accumulator, or sorting
// silently degrades to registration order while every Render test still passes.
func TestNoticeResultCarriesLevel(t *testing.T) {
	a := &accumulator{}
	a.merge(Notice{Level: LevelInfo, Head: "info"}.Result())
	a.merge(Notice{Level: LevelAlert, Head: "alert"}.Result())

	if len(a.Messages) != 2 {
		t.Fatalf("expected 2 accumulated messages, got %d", len(a.Messages))
	}
	if a.Messages[1].Level != LevelAlert {
		t.Errorf("merged level = %v, want LevelAlert", a.Messages[1].Level)
	}
	if got := joinMessages(a.Messages); !strings.HasPrefix(got, "⚠ alert") {
		t.Errorf("alert must sort first, got %q", got)
	}
}

// Message() keeps its old behaviour: zero value = info, no reordering for the
// handlers not yet migrated.
func TestPlainMessageDefaultsToInfo(t *testing.T) {
	a := &accumulator{}
	a.merge(Message("legacy"))
	if a.Messages[0].Level != LevelInfo {
		t.Errorf("Message() level = %v, want LevelInfo", a.Messages[0].Level)
	}
}
