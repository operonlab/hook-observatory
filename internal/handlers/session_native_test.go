package handlers

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/joneshong/hook-observatory/internal/core"
)

const nativeTitle = "Claude Code session 自動命名與 hook"

func nativeRec(source, name string) map[string]any {
	return map[string]any{
		"pid": 1, "kind": "interactive", "entrypoint": "cli", "tmux": "mini:@3.%5",
		"nameSource": source, "name": name,
	}
}

// nativeHome sets up one session: its registry record and transcript lines.
func nativeHome(t *testing.T, sid string, rec map[string]any, transcript ...string) string {
	t.Helper()
	dir := withSessionNamerHome(t)
	t.Setenv("CLAUDE_SESSION_NAMER", "native")
	t.Setenv("CLAUDE_SESSION_NAMER_COLOR", "")
	t.Setenv("CLAUDE_CODE_SESSION_ID", sid)
	t.Setenv("TMUX_PANE", "%5")
	alive := sessionNativeAliveFn
	sessionNativeAliveFn = func(int) bool { return true }
	t.Cleanup(func() { sessionNativeAliveFn = alive })
	nativeWriteRec(t, dir, sid, rec)
	proj := filepath.Join(dir, ".claude", "projects", "-x")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(proj, sid+".jsonl"), []byte(strings.Join(transcript, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func nativeWriteRec(t *testing.T, dir, sid string, rec map[string]any) {
	t.Helper()
	rec["sessionId"] = sid
	data, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	sessions := sessionNamerSessionsDirFor(dir)
	if err := os.MkdirAll(sessions, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sessions, "1.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func aiTitleLine(title string) string { return `{"type":"ai-title","aiTitle":"` + title + `"}` }

// nativePane echoes typed text into the input box and, on Enter, runs onEnter
// the way Claude Code would apply the command.
type nativePane struct {
	box     string
	sent    []string
	onEnter func(cmd string)
}

func (p *nativePane) CapturePane(string) (string, error) {
	if p.box == "" {
		return idleEmptyScreen(), nil
	}
	return inputScreen(p.box), nil
}
func (p *nativePane) SendLiteral(_, text string) error { p.box += text; return nil }
func (p *nativePane) SendEnter(string) error {
	p.sent = append(p.sent, p.box)
	p.onEnter(p.box)
	p.box = ""
	return nil
}
func (p *nativePane) SendBackspace(_ string, n int) error {
	r := []rune(p.box)
	p.box = string(r[:len(r)-n])
	return nil
}
func (p *nativePane) InCopyMode(string) (bool, error)       { return false, nil }
func (p *nativePane) CurrentCommand(string) (string, error) { return "claude", nil }

func newNativePane(t *testing.T, dir, sid string) *nativePane {
	return &nativePane{onEnter: func(cmd string) {
		if name, ok := strings.CutPrefix(cmd, "/rename "); ok {
			nativeWriteRec(t, dir, sid, nativeRec("user", name))
		}
	}}
}

func TestSessionNativeRunTypesClaudeTitleThenColor(t *testing.T) {
	for source, name := range map[string]string{"auto": nativeTitle, "user": "memory-kernel", "hook": "old-name"} {
		t.Run(source, func(t *testing.T) {
			sid := "native-" + source
			big := `{"type":"user","message":"` + strings.Repeat("x", 3<<20) + `"}`
			dir := nativeHome(t, sid, nativeRec(source, name), aiTitleLine("舊標題"), big, aiTitleLine(nativeTitle))
			pane := newNativePane(t, dir, sid)
			sessionNativeRun(pane, sid, "%5", noSleep)

			want := []string{"/rename " + nativeTitle, "/color " + sessionNativeColorFor(sid)}
			if strings.Join(pane.sent, "|") != strings.Join(want, "|") {
				t.Fatalf("sent %q, want %q", pane.sent, want)
			}

			// A later manual /rename is the user's and must survive.
			nativeWriteRec(t, dir, sid, nativeRec("user", "mine"))
			pane.sent = nil
			sessionNativeRun(pane, sid, "%5", noSleep)
			if len(pane.sent) != 0 {
				t.Errorf("second run sent %q, want nothing", pane.sent)
			}
		})
	}
}

func TestSessionNativeRunSkipsWhatIsAlreadySet(t *testing.T) {
	sid := "native-set"
	dir := nativeHome(t, sid, nativeRec("hook", nativeTitle), aiTitleLine(nativeTitle), `{"type":"agent-color","agentColor":"red"}`)
	pane := newNativePane(t, dir, sid)
	sessionNativeRun(pane, sid, "%5", noSleep)
	if len(pane.sent) != 0 {
		t.Errorf("sent %q, want nothing", pane.sent)
	}
	if _, err := os.Stat(sessionNativeDonePath(sid)); err != nil {
		t.Errorf("settled session not marked done: %v", err)
	}
}

func TestSessionNativeRunWithoutClaudeTitleRetriesLater(t *testing.T) {
	sid := "native-untitled"
	dir := nativeHome(t, sid, nativeRec("user", "project-b5"), `{"type":"user"}`)
	pane := newNativePane(t, dir, sid)
	sessionNativeRun(pane, sid, "%5", noSleep)
	if len(pane.sent) != 0 {
		t.Errorf("sent %q, want nothing before Claude Code has a title", pane.sent)
	}
	if _, err := os.Stat(sessionNativeDonePath(sid)); err == nil {
		t.Error("marked done without a title")
	}
}

func TestSessionNativeRunNeverSubmitsUserText(t *testing.T) {
	sid := "native-typing"
	dir := nativeHome(t, sid, nativeRec("auto", nativeTitle), aiTitleLine(nativeTitle))
	pane := newNativePane(t, dir, sid)
	pane.box = "還沒打完的草稿"
	sessionNativeRun(pane, sid, "%5", noSleep)
	if len(pane.sent) != 0 || pane.box != "還沒打完的草稿" {
		t.Errorf("sent %q box %q, want the draft untouched", pane.sent, pane.box)
	}
	if _, err := os.Stat(sessionNativeDonePath(sid)); err == nil {
		t.Error("marked done although nothing was applied")
	}
}

func TestSessionNativeRunStopsWhenPaneChangesHands(t *testing.T) {
	sid := "native-moved"
	dir := nativeHome(t, sid, nativeRec("auto", nativeTitle), aiTitleLine(nativeTitle))
	pane := newNativePane(t, dir, sid)
	sessionNativeRun(pane, sid, "%5", func(time.Duration) {
		sessionNativeAliveFn = func(int) bool { return false } // restored by nativeHome's cleanup
	})
	if len(pane.sent) != 0 || pane.box != "" {
		t.Errorf("typed into a pane whose session is gone: %q %q", pane.sent, pane.box)
	}
}

func TestSessionPaneSubmitRestoresWideCharacterDraft(t *testing.T) {
	pane := &racingPane{nativePane: &nativePane{}}
	sessionPaneSubmit(pane, "%5", "/rename 中文標題", nil, func() bool { return true }, noSleep)
	if pane.box != "草稿" || len(pane.sent) != 0 {
		t.Errorf("box %q sent %q, want the draft back", pane.box, pane.sent)
	}
}

// racingPane has the user type a draft between the idle check and our text.
type racingPane struct {
	*nativePane
	raced bool
}

func (p *racingPane) SendLiteral(pane, text string) error {
	if !p.raced {
		p.raced = true
		p.box = "草稿"
	}
	return p.nativePane.SendLiteral(pane, text)
}

func TestSessionNativeLaunchesOnlyForTheSessionInThePane(t *testing.T) {
	cases := map[string]struct {
		mutate func(map[string]any)
		want   bool
	}{
		"own pane":        {func(map[string]any) {}, true},
		"other pane":      {func(r map[string]any) { r["tmux"] = "mini:@3.%15" }, false},
		"no pane":         {func(r map[string]any) { delete(r, "tmux") }, false},
		"headless":        {func(r map[string]any) { r["entrypoint"] = "sdk-cli" }, false},
		"not interactive": {func(r map[string]any) { r["kind"] = "bg" }, false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			rec := nativeRec("auto", "標題")
			tc.mutate(rec)
			nativeHome(t, "native-launch", rec)
			var cmd *exec.Cmd
			orig := sessionNamerStartFn
			sessionNamerStartFn = func(c *exec.Cmd) { cmd = c }
			t.Cleanup(func() { sessionNamerStartFn = orig })

			for _, fire := range []func() core.HookResult{
				func() core.HookResult { return sessionNamerHandle("Stop", "", nil, `{"session_id":"native-launch"}`) },
				func() core.HookResult { return sessionNamerHandleColorHint("UserPromptSubmit", "", nil, "") },
			} {
				cmd = nil
				fire()
				if (cmd != nil) != tc.want {
					t.Fatalf("launched = %v, want %v", cmd != nil, tc.want)
				}
				if cmd != nil && cmd.Args[1] != "--session-native-runner" {
					t.Errorf("args = %v: native mode must not call Haiku", cmd.Args)
				}
			}
		})
	}
}

func TestSessionColorPlainScreenDropsOnlyGhostText(t *testing.T) {
	rule := "\x1b[2m" + strings.Repeat("─", 40) + "\x1b[0m"
	screen := func(box string) string { return rule + "\n" + box + "\n" + rule }
	ghost := sessionColorParsePane(sessionColorPlainScreen(screen("\x1b[39m❯\u00a0\x1b[2m好，Claude 也改成 5 分鐘一次\x1b[0m")))
	if !ghost.Found || !ghost.Empty {
		t.Errorf("suggested text read as input: %+v", ghost)
	}
	typed := sessionColorParsePane(sessionColorPlainScreen(screen("\x1b[39m❯\u00a0真的草稿\x1b[0m")))
	if typed.Text != "真的草稿" {
		t.Errorf("typed text = %+v", typed)
	}
}

func TestSessionNativeCleanTitle(t *testing.T) {
	if got := sessionNativeCleanTitle(" 修\n復\x1b[31m  bug "); got != "修 復[31m bug" {
		t.Errorf("got %q", got)
	}
	got := []rune(sessionNativeCleanTitle(strings.Repeat("字", 80)))
	if len(got) != sessionNativeMaxTitleRunes || got[len(got)-1] != '…' {
		t.Errorf("long title = %q (%d runes)", string(got), len(got))
	}
}

func TestSessionNativeUsesNewestRecordOfAResumedSession(t *testing.T) {
	dir := withSessionNamerHome(t)
	sessions := sessionNamerSessionsDirFor(dir)
	if err := os.MkdirAll(sessions, 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(file, source string, startedAt int) {
		rec := nativeRec(source, "n-"+source)
		rec["sessionId"], rec["startedAt"] = "native-resumed", startedAt
		data, _ := json.Marshal(rec)
		if err := os.WriteFile(filepath.Join(sessions, file), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, files := range [][2]string{{"1.json", "2.json"}, {"2.json", "1.json"}} {
		write(files[0], "auto", 100)
		write(files[1], "user", 200)
		if rec, ok := sessionNativeRecordFor("native-resumed"); !ok || rec.NameSource != "user" {
			t.Errorf("stale record in %s won: %+v", files[0], rec)
		}
	}
}

func TestSessionNativeRetriedColorNeverRenamesAgain(t *testing.T) {
	sid := "native-color-retry"
	dir := nativeHome(t, sid, nativeRec("auto", nativeTitle), aiTitleLine(nativeTitle))
	pane := newNativePane(t, dir, sid)
	typing := &typingAfterRename{nativePane: pane}
	sessionNativeRun(typing, sid, "%5", noSleep)
	if len(pane.sent) != 1 {
		t.Fatalf("setup: sent %q, want only the rename", pane.sent)
	}

	nativeWriteRec(t, dir, sid, nativeRec("user", "mine"))
	pane.sent = nil
	sessionNativeRun(pane, sid, "%5", noSleep)
	if want := "/color " + sessionNativeColorFor(sid); len(pane.sent) != 1 || pane.sent[0] != want {
		t.Errorf("sent %q, want only %q", pane.sent, want)
	}
}

// typingAfterRename keeps the box busy once the rename has been submitted.
type typingAfterRename struct{ *nativePane }

func (p *typingAfterRename) CapturePane(pane string) (string, error) {
	if len(p.sent) > 0 {
		return inputScreen("草稿"), nil
	}
	return p.nativePane.CapturePane(pane)
}

func TestSessionPaneSubmitClearsItsTextWhenCaptureFails(t *testing.T) {
	pane := &failingPane{nativePane: &nativePane{}}
	sessionPaneSubmit(pane, "%5", "/rename 中文", nil, func() bool { return true }, noSleep)
	if pane.box != "" || len(pane.sent) != 0 {
		t.Errorf("box %q sent %q, want our text removed", pane.box, pane.sent)
	}
}

type failingPane struct{ *nativePane }

func (p *failingPane) CapturePane(pane string) (string, error) {
	if p.box != "" {
		return "", os.ErrDeadlineExceeded
	}
	return p.nativePane.CapturePane(pane)
}
