package handlers

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// ---------------------------------------------------------------------------
// Parser fixtures
// ---------------------------------------------------------------------------

func TestSessionColorParsePane(t *testing.T) {
	tests := []struct {
		name      string
		screen    string
		wantFound bool
		wantEmpty bool
		wantText  string
	}{
		{
			// Live capture-pane -p does not pad trailing whitespace, and an
			// idle empty box renders "❯" followed by exactly one U+00A0
			// (NON-BREAKING SPACE) — verified against a real Claude Code
			// 2.1.272 pane. A plain-ASCII-space fixture would not have
			// caught the bug this once was (regexp \s / TrimRight(" ") both
			// miss NBSP), so this fixture uses the real byte.
			name: "idle empty",
			screen: strings.Join([]string{
				"───────────────────── test-instruction-request ─────────────────────",
				"❯ ",
				"───────────────────────────────────────────────────────────────────────",
				" ⏵⏵ auto-accept edits  |  Context: 12%",
			}, "\n"),
			wantFound: true,
			wantEmpty: true,
			wantText:  "",
		},
		{
			name: "busy with spinner above",
			screen: strings.Join([]string{
				"✻ Discombobulating… (12s · esc to interrupt)",
				"───────────────────── test-instruction-request ─────────────────────",
				"❯ ",
				"───────────────────────────────────────────────────────────────────────",
				" ⏵⏵ auto-accept edits  |  Context: 12%",
			}, "\n"),
			wantFound: true,
			wantEmpty: true,
			wantText:  "",
		},
		{
			name: "partial hello",
			screen: strings.Join([]string{
				"───────────────────── test-instruction-request ─────────────────────",
				"❯ hello                                                               ",
				"───────────────────────────────────────────────────────────────────────",
				" ⏵⏵ auto-accept edits  |  Context: 12%",
			}, "\n"),
			wantFound: true,
			wantEmpty: false,
			wantText:  "hello",
		},
		{
			name: "multi-line input",
			screen: strings.Join([]string{
				"───────────────────── test-instruction-request ─────────────────────",
				"❯ hello world this is a",
				"  pretty long line that wraps                                        ",
				"───────────────────────────────────────────────────────────────────────",
				" ⏵⏵ auto-accept edits  |  Context: 12%",
			}, "\n"),
			wantFound: true,
			wantEmpty: false,
			wantText:  "hello world this is a" + "pretty long line that wraps",
		},
		{
			name: "exact /color red",
			screen: strings.Join([]string{
				"───────────────────── test-instruction-request ─────────────────────",
				"❯ /color red                                                          ",
				"───────────────────────────────────────────────────────────────────────",
				" ⏵⏵ auto-accept edits  |  Context: 12%",
			}, "\n"),
			wantFound: true,
			wantEmpty: false,
			wantText:  "/color red",
		},
		{
			name: "user text glued in front",
			screen: strings.Join([]string{
				"───────────────────── test-instruction-request ─────────────────────",
				"❯ hello/color red                                                     ",
				"───────────────────────────────────────────────────────────────────────",
				" ⏵⏵ auto-accept edits  |  Context: 12%",
			}, "\n"),
			wantFound: true,
			wantEmpty: false,
			wantText:  "hello/color red",
		},
		{
			name: "top rule with embedded session name",
			screen: strings.Join([]string{
				"──────────────────── my-session-name ─────────────────",
				"❯                                                      ",
				"────────────────────────────────────────────────────────",
			}, "\n"),
			wantFound: true,
			wantEmpty: true,
			wantText:  "",
		},
		{
			name: "screen with no input box",
			screen: strings.Join([]string{
				"Hello there",
				"This is a normal AI response",
				"with some lines but no rule / prompt marker at all",
			}, "\n"),
			wantFound: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := sessionColorParsePane(tt.screen)
			if got.Found != tt.wantFound {
				t.Fatalf("Found = %v, want %v (state: %+v)", got.Found, tt.wantFound, got)
			}
			if !tt.wantFound {
				return
			}
			if got.Empty != tt.wantEmpty {
				t.Errorf("Empty = %v, want %v", got.Empty, tt.wantEmpty)
			}
			if got.Text != tt.wantText {
				t.Errorf("Text = %q, want %q", got.Text, tt.wantText)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// Runner, against a fake tmux
// ---------------------------------------------------------------------------

// fakeSessionColorTmux is a scripted sessionColorTmux: CapturePane returns
// screens[] in order (repeating the last entry once exhausted), and every
// Send* call is recorded for assertion instead of touching a real pane.
// inMode and command are scripted the same way as screens; left empty they
// default to "not in copy-mode" / "claude", so existing tests that don't
// care about either need no changes.
type fakeSessionColorTmux struct {
	screens       []string
	captureCalls  int
	sentLiteral   []string
	sentEnterN    int
	sentBackspace []int

	inMode      []bool
	inModeCalls int
	command     []string
	cmdCalls    int
}

func (f *fakeSessionColorTmux) CapturePane(pane string) (string, error) {
	idx := f.captureCalls
	f.captureCalls++
	if idx >= len(f.screens) {
		idx = len(f.screens) - 1
	}
	return f.screens[idx], nil
}

func (f *fakeSessionColorTmux) SendLiteral(pane, text string) error {
	f.sentLiteral = append(f.sentLiteral, text)
	return nil
}

func (f *fakeSessionColorTmux) SendEnter(pane string) error {
	f.sentEnterN++
	return nil
}

func (f *fakeSessionColorTmux) SendBackspace(pane string, n int) error {
	f.sentBackspace = append(f.sentBackspace, n)
	return nil
}

func (f *fakeSessionColorTmux) InCopyMode(pane string) (bool, error) {
	if len(f.inMode) == 0 {
		return false, nil
	}
	idx := f.inModeCalls
	f.inModeCalls++
	if idx >= len(f.inMode) {
		idx = len(f.inMode) - 1
	}
	return f.inMode[idx], nil
}

func (f *fakeSessionColorTmux) CurrentCommand(pane string) (string, error) {
	if len(f.command) == 0 {
		return "claude", nil
	}
	idx := f.cmdCalls
	f.cmdCalls++
	if idx >= len(f.command) {
		idx = len(f.command) - 1
	}
	return f.command[idx], nil
}

func idleEmptyScreen() string {
	return strings.Join([]string{
		"───────────────────── probe-session ─────────────────────",
		"❯                                                          ",
		"─────────────────────────────────────────────────────────",
		" statusline",
	}, "\n")
}

func inputScreen(text string) string {
	return strings.Join([]string{
		"───────────────────── probe-session ─────────────────────",
		"❯ " + text,
		"─────────────────────────────────────────────────────────",
		" statusline",
	}, "\n")
}

func noSleep(time.Duration) {}

// TestSessionColorRunAttemptEmptyInputAppliesAndConfirms covers the happy
// path: idle empty pane -> types "/color red" -> verifies it landed exactly
// -> presses Enter -> sees the confirmation text -> applied.
func TestSessionColorRunAttemptEmptyInputAppliesAndConfirms(t *testing.T) {
	home := t.TempDir()
	tmux := &fakeSessionColorTmux{
		screens: []string{
			idleEmptyScreen(),                               // loop-check
			inputScreen("/color red"),                       // verify after send
			inputScreen("") + "\nSession color set to: red", // after Enter
		},
	}

	outcome, _, finalize := sessionColorRunAttempt(tmux, home, "sess-happy", "red", "%1", noSleep)

	if outcome != sessionColorApplied {
		t.Fatalf("outcome = %q, want applied", outcome)
	}
	if !finalize {
		t.Error("expected finalize=true on success")
	}
	if len(tmux.sentLiteral) != 1 || tmux.sentLiteral[0] != "/color red" {
		t.Errorf("sentLiteral = %v, want exactly one \"/color red\"", tmux.sentLiteral)
	}
	if tmux.sentEnterN != 1 {
		t.Errorf("sentEnterN = %d, want 1", tmux.sentEnterN)
	}
	if len(tmux.sentBackspace) != 0 {
		t.Errorf("sentBackspace = %v, want none", tmux.sentBackspace)
	}
}

// TestSessionColorRunAttemptNonEmptyInputNeverSendsKeys verifies a pane whose
// input box never goes empty is left alone entirely — no literal, no Enter —
// and the attempt gives up after exhausting its tries. finalize must be
// false: a busy typist should get another launch attempt on a later prompt,
// not be marked permanently done off one unlucky 60s window.
func TestSessionColorRunAttemptNonEmptyInputNeverSendsKeys(t *testing.T) {
	home := t.TempDir()
	tmux := &fakeSessionColorTmux{screens: []string{inputScreen("hello")}}

	outcome, detail, finalize := sessionColorRunAttempt(tmux, home, "sess-busy-typing", "blue", "%1", noSleep)

	if outcome != sessionColorSkipped {
		t.Fatalf("outcome = %q, want skipped (detail: %q)", outcome, detail)
	}
	if finalize {
		t.Error("expected finalize=false — gave-up-on-time-out must not burn the retry-storm guard's launch cap")
	}
	if len(tmux.sentLiteral) != 0 {
		t.Errorf("sentLiteral = %v, want none — must never type over user's own text", tmux.sentLiteral)
	}
	if tmux.sentEnterN != 0 {
		t.Errorf("sentEnterN = %d, want 0", tmux.sentEnterN)
	}
	if tmux.captureCalls != sessionColorMaxTries {
		t.Errorf("captureCalls = %d, want %d (one capture per try, never empty)", tmux.captureCalls, sessionColorMaxTries)
	}
}

// TestSessionColorRunAttemptRestoresUserTextWithBackspace covers the
// "<userText>/color <c>" race: the user typed "hello" in the instant between
// our empty-check and our send. Using color "blue" makes the target
// "/color blue" (11 chars) match the task's own worked example.
func TestSessionColorRunAttemptRestoresUserTextWithBackspace(t *testing.T) {
	home := t.TempDir()
	tmux := &fakeSessionColorTmux{
		screens: []string{
			idleEmptyScreen(),               // loop-check: empty -> send
			inputScreen("hello/color blue"), // verify: user typed in the gap
			inputScreen("hello"),            // every retry after backspace: still non-empty, never resent
		},
	}

	outcome, _, finalize := sessionColorRunAttempt(tmux, home, "sess-race", "blue", "%1", noSleep)

	if outcome != sessionColorSkipped {
		t.Errorf("outcome = %q, want skipped (gave up after restoring text)", outcome)
	}
	if finalize {
		t.Error("expected finalize=false — this also ends by exhausting max tries")
	}
	if len(tmux.sentLiteral) != 1 || tmux.sentLiteral[0] != "/color blue" {
		t.Fatalf("sentLiteral = %v, want exactly one \"/color blue\" (never resent)", tmux.sentLiteral)
	}
	if len(tmux.sentBackspace) != 1 || tmux.sentBackspace[0] != len("/color blue") {
		t.Errorf("sentBackspace = %v, want exactly one call with n=%d", tmux.sentBackspace, len("/color blue"))
	}
	if tmux.sentEnterN != 0 {
		t.Errorf("sentEnterN = %d, want 0 — must never submit the user's restored text", tmux.sentEnterN)
	}
}

// TestSessionColorRunAttemptOtherMismatchNeverSendsEnter covers an
// unexplained mismatch after sending (neither exact nor a clean
// user-text-then-ours suffix): press nothing further, stop immediately.
func TestSessionColorRunAttemptOtherMismatchNeverSendsEnter(t *testing.T) {
	home := t.TempDir()
	tmux := &fakeSessionColorTmux{
		screens: []string{
			idleEmptyScreen(),      // loop-check: empty -> send
			inputScreen("garbled"), // verify: totally unrelated content
		},
	}

	outcome, detail, finalize := sessionColorRunAttempt(tmux, home, "sess-mismatch", "green", "%1", noSleep)

	if outcome != sessionColorSkipped {
		t.Errorf("outcome = %q, want skipped", outcome)
	}
	if !finalize {
		t.Error("expected finalize=true — an unexplained mismatch is a deliberate stop, not a timeout")
	}
	if detail == "" {
		t.Error("expected a non-empty detail explaining the mismatch")
	}
	if tmux.sentEnterN != 0 {
		t.Errorf("sentEnterN = %d, want 0", tmux.sentEnterN)
	}
	if len(tmux.sentBackspace) != 0 {
		t.Errorf("sentBackspace = %v, want none — mismatch is not the restore case", tmux.sentBackspace)
	}
	if tmux.captureCalls != 2 {
		t.Errorf("captureCalls = %d, want 2 (stops immediately on unexplained mismatch, no further retry)", tmux.captureCalls)
	}
}

// TestSessionColorRunAttemptNoConfirmationIsNotConfirmed verifies the exact
// three-state outcome: Enter was sent, but the confirmation text never
// appeared, must report "not confirmed" — not applied, not skipped.
func TestSessionColorRunAttemptNoConfirmationIsNotConfirmed(t *testing.T) {
	home := t.TempDir()
	tmux := &fakeSessionColorTmux{
		screens: []string{
			idleEmptyScreen(),         // loop-check
			inputScreen("/color red"), // verify: exact match
			idleEmptyScreen(),         // after Enter: no confirmation text visible
		},
	}

	outcome, _, finalize := sessionColorRunAttempt(tmux, home, "sess-noconfirm", "red", "%1", noSleep)

	if outcome != sessionColorNotConfirmed {
		t.Fatalf("outcome = %q, want %q", outcome, sessionColorNotConfirmed)
	}
	if !finalize {
		t.Error("expected finalize=true — not-confirmed must not blindly retry")
	}
	if tmux.sentEnterN != 1 {
		t.Errorf("sentEnterN = %d, want 1 (Enter is still sent on an exact match)", tmux.sentEnterN)
	}
}

// TestSessionColorRunAttemptTranscriptAlreadyColoredSkipsWithNoKeys verifies
// a session whose transcript already has an agent-color entry is left
// completely alone — zero tmux calls of any kind.
func TestSessionColorRunAttemptTranscriptAlreadyColoredSkipsWithNoKeys(t *testing.T) {
	home := t.TempDir()
	writeSessionColorTranscriptWithColor(t, home, "sess-already-colored")
	tmux := &fakeSessionColorTmux{screens: []string{idleEmptyScreen()}}

	outcome, _, finalize := sessionColorRunAttempt(tmux, home, "sess-already-colored", "red", "%1", noSleep)

	if outcome != sessionColorSkipped {
		t.Errorf("outcome = %q, want skipped", outcome)
	}
	if !finalize {
		t.Error("expected finalize=true — never override an existing color choice, don't retry it either")
	}
	if tmux.captureCalls != 0 {
		t.Errorf("captureCalls = %d, want 0 — must not touch the pane at all", tmux.captureCalls)
	}
	if len(tmux.sentLiteral) != 0 || tmux.sentEnterN != 0 || len(tmux.sentBackspace) != 0 {
		t.Error("expected zero Send* calls when the transcript already has a color")
	}
}

// writeSessionColorTranscriptWithColor seeds a minimal transcript under
// home/.claude/projects/ containing an agent-color entry for sessionID —
// same file-location convention sessionNamerFindTranscript's WalkDir walks.
func writeSessionColorTranscriptWithColor(t *testing.T, home, sessionID string) {
	t.Helper()
	dir := filepath.Join(home, ".claude", "projects", "proj")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir transcript dir: %v", err)
	}
	line, err := json.Marshal(map[string]any{
		"type":       "agent-color",
		"agentColor": "red",
		"sessionId":  sessionID,
	})
	if err != nil {
		t.Fatalf("marshal transcript line: %v", err)
	}
	path := filepath.Join(dir, sessionID+".jsonl")
	if err := os.WriteFile(path, append(line, '\n'), 0o644); err != nil {
		t.Fatalf("write transcript: %v", err)
	}
}

// TestSessionColorRunAttemptCopyModeNeverSendsKeys verifies a pane stuck in
// tmux copy-mode (scrollback search/selection) is treated as not-idle: no
// literal is ever sent (send-keys -l would become a copy-mode search, not
// program input), and the attempt gives up after exhausting its tries
// without ever finding a moment safe to type — finalize=false, same as any
// other timeout, since copy-mode can end on its own.
func TestSessionColorRunAttemptCopyModeNeverSendsKeys(t *testing.T) {
	home := t.TempDir()
	tmux := &fakeSessionColorTmux{
		screens: []string{idleEmptyScreen()},
		inMode:  []bool{true},
	}

	outcome, _, finalize := sessionColorRunAttempt(tmux, home, "sess-copy-mode", "red", "%1", noSleep)

	if outcome != sessionColorSkipped {
		t.Fatalf("outcome = %q, want skipped", outcome)
	}
	if finalize {
		t.Error("expected finalize=false — copy-mode is a transient condition, not a reason to give up permanently")
	}
	if len(tmux.sentLiteral) != 0 {
		t.Errorf("sentLiteral = %v, want none — must never type into copy-mode", tmux.sentLiteral)
	}
	if tmux.sentEnterN != 0 {
		t.Errorf("sentEnterN = %d, want 0", tmux.sentEnterN)
	}
	if tmux.captureCalls != sessionColorMaxTries {
		t.Errorf("captureCalls = %d, want %d (one capture per try, box looks idle+empty every time but copy-mode blocks the send)", tmux.captureCalls, sessionColorMaxTries)
	}
}

// TestSessionColorRunAttemptShellCommandSkipsImmediately verifies that once
// the pane's foreground process is a bare shell (claude has exited, and the
// tmux scrollback is just showing its last-rendered idle-empty frame), the
// attempt stops immediately without ever sending keys, and finalizes done —
// unlike a timeout, this is not going to resolve itself on a later prompt.
func TestSessionColorRunAttemptShellCommandSkipsImmediately(t *testing.T) {
	home := t.TempDir()
	tmux := &fakeSessionColorTmux{
		screens: []string{idleEmptyScreen()},
		command: []string{"-zsh"},
	}

	outcome, detail, finalize := sessionColorRunAttempt(tmux, home, "sess-claude-exited", "red", "%1", noSleep)

	if outcome != sessionColorSkipped {
		t.Fatalf("outcome = %q, want skipped", outcome)
	}
	if detail != "pane no longer running claude" {
		t.Errorf("detail = %q, want %q", detail, "pane no longer running claude")
	}
	if !finalize {
		t.Error("expected finalize=true — a dead claude process will not come back on this pane")
	}
	if len(tmux.sentLiteral) != 0 || tmux.sentEnterN != 0 || len(tmux.sentBackspace) != 0 {
		t.Error("expected zero Send* calls once the pane is no longer running claude")
	}
	if tmux.captureCalls != 1 {
		t.Errorf("captureCalls = %d, want 1 (stops on the first idle+empty read, no retry)", tmux.captureCalls)
	}
}

// TestSessionColorIsShellCommand pins the recognized shell names, including
// the login-shell leading-dash form (tmux's own #{pane_current_command}
// convention).
func TestSessionColorIsShellCommand(t *testing.T) {
	for _, cmd := range []string{"zsh", "-zsh", "bash", "-bash", "fish", "-fish", "sh", "-sh"} {
		if !sessionColorIsShellCommand(cmd) {
			t.Errorf("sessionColorIsShellCommand(%q) = false, want true", cmd)
		}
	}
	for _, cmd := range []string{"claude", "node", "vim", ""} {
		if sessionColorIsShellCommand(cmd) {
			t.Errorf("sessionColorIsShellCommand(%q) = true, want false", cmd)
		}
	}
}

// TestSessionColorRunnerGiveUpLeavesMarkerPendingForRelaunch is the
// end-to-end shape of fix #1: a runner that times out waiting for an idle
// box must leave the launch marker exactly as sessionColorMaybeLaunchRunner
// left it (pending, attempts unchanged) — never marked done — so the very
// next UserPromptSubmit is willing to launch another attempt, still bounded
// by sessionColorMaxLaunches. Calls sessionColorRunAttempt AND
// sessionColorFinishAttempt — the exact two calls SessionColorRunnerMain
// makes — rather than re-deriving the "if finalize" decision here, so a
// regression in SessionColorRunnerMain's own logic (not just
// sessionColorRunAttempt's) fails this test too.
func TestSessionColorRunnerGiveUpLeavesMarkerPendingForRelaunch(t *testing.T) {
	sessionID := "sess-giveup-relaunch"
	withSessionColorMarker(t, sessionID)

	// Mirror what sessionColorMaybeLaunchRunner does right before starting a
	// runner: bump attempts, mark pending.
	sessionColorWriteMarker(sessionID, sessionColorMarkerState{Attempts: 1, Status: "pending"})

	home := t.TempDir()
	tmux := &fakeSessionColorTmux{screens: []string{inputScreen("still typing")}}
	outcome, detail, finalize := sessionColorRunAttempt(tmux, home, sessionID, "red", "%1", noSleep)
	if outcome != sessionColorSkipped || finalize {
		t.Fatalf("outcome = %q, finalize = %v, want skipped/false (gave up)", outcome, finalize)
	}

	sessionColorFinishAttempt(sessionID, "%1", outcome, detail, finalize)

	marker := sessionColorLoadMarker(sessionID)
	if marker.Status != "pending" {
		t.Fatalf("marker.Status = %q, want pending after a gave-up attempt", marker.Status)
	}
	if marker.Attempts != 1 {
		t.Errorf("marker.Attempts = %d, want unchanged at 1", marker.Attempts)
	}

	orig := sessionColorStartFn
	launched := false
	sessionColorStartFn = func(cmd *exec.Cmd) { launched = true }
	t.Cleanup(func() { sessionColorStartFn = orig })

	sessionColorMaybeLaunchRunner(sessionID, "red", "%1")
	if !launched {
		t.Error("expected the handler to relaunch on the next call — a gave-up attempt must not exhaust the launch cap on its own")
	}
}

// TestSessionColorFinishAttemptMarksDoneOnlyWhenFinalized is a direct,
// narrow test of the seam SessionColorRunnerMain delegates to: finalize=true
// must mark the session done regardless of outcome; finalize=false must
// leave an existing marker completely untouched.
func TestSessionColorFinishAttemptMarksDoneOnlyWhenFinalized(t *testing.T) {
	t.Run("finalize true marks done", func(t *testing.T) {
		sessionID := "sess-finish-finalize"
		withSessionColorMarker(t, sessionID)
		sessionColorWriteMarker(sessionID, sessionColorMarkerState{Attempts: 2, Status: "pending"})

		sessionColorFinishAttempt(sessionID, "%1", sessionColorApplied, "", true)

		marker := sessionColorLoadMarker(sessionID)
		if marker.Status != "done" {
			t.Errorf("marker.Status = %q, want done", marker.Status)
		}
		if marker.Attempts != 2 {
			t.Errorf("marker.Attempts = %d, want unchanged at 2", marker.Attempts)
		}
	})

	t.Run("finalize false leaves marker untouched", func(t *testing.T) {
		sessionID := "sess-finish-no-finalize"
		withSessionColorMarker(t, sessionID)
		sessionColorWriteMarker(sessionID, sessionColorMarkerState{Attempts: 1, Status: "pending"})

		sessionColorFinishAttempt(sessionID, "%1", sessionColorSkipped, "gave up after max tries — input never became idle/empty", false)

		marker := sessionColorLoadMarker(sessionID)
		if marker.Status != "pending" {
			t.Errorf("marker.Status = %q, want unchanged at pending", marker.Status)
		}
		if marker.Attempts != 1 {
			t.Errorf("marker.Attempts = %d, want unchanged at 1", marker.Attempts)
		}
	})
}

// ---------------------------------------------------------------------------
// Handler wiring
// ---------------------------------------------------------------------------

// withSessionColorMarker returns a marker path for a unique-per-test
// sessionID and registers cleanup — same convention session_namer_test.go
// uses for its own /tmp marker files.
func withSessionColorMarker(t *testing.T, sessionID string) {
	t.Helper()
	t.Cleanup(func() { os.Remove(sessionColorMarkerPath(sessionID)) })
}

func TestSessionColorAssignLaunchesRunnerWhenPaneSet(t *testing.T) {
	withSessionNamerHome(t)
	withSessionColorMarker(t, "sess-pane-set")
	t.Setenv("TMUX_PANE", "%3")
	t.Setenv("CLAUDE_SESSION_NAMER_COLOR", "")

	orig := sessionColorStartFn
	var captured *exec.Cmd
	sessionColorStartFn = func(cmd *exec.Cmd) { captured = cmd }
	t.Cleanup(func() { sessionColorStartFn = orig })

	text := sessionColorAssign("sess-pane-set", map[string]any{"color": "red"})

	if text != "" {
		t.Errorf("Text = %q, want empty — the runner does the work, not a model-relayed hint", text)
	}
	if captured == nil {
		t.Fatal("expected a runner command to be built and started")
	}
	want := []string{"--session-color-runner", "sess-pane-set", "red", "%3"}
	if len(captured.Args) < 5 {
		t.Fatalf("args = %v, want at least 5 elements", captured.Args)
	}
	for i, w := range want {
		if captured.Args[i+1] != w {
			t.Errorf("args[%d] = %q, want %q", i+1, captured.Args[i+1], w)
		}
	}
	if captured.SysProcAttr == nil || !captured.SysProcAttr.Setsid {
		t.Errorf("SysProcAttr = %+v, want Setsid=true", captured.SysProcAttr)
	}
}

func TestSessionColorAssignFallsBackToHintWhenPaneEmpty(t *testing.T) {
	withSessionNamerHome(t)
	withSessionColorMarker(t, "sess-no-pane")
	t.Setenv("TMUX_PANE", "")
	marker := "/tmp/.claude-color-hinted-sess-no-pane"
	t.Cleanup(func() { os.Remove(marker) })

	orig := sessionColorStartFn
	launched := false
	sessionColorStartFn = func(cmd *exec.Cmd) { launched = true }
	t.Cleanup(func() { sessionColorStartFn = orig })

	text := sessionColorAssign("sess-no-pane", map[string]any{"color": "blue"})

	if launched {
		t.Error("expected no runner launch when TMUX_PANE is empty")
	}
	if !strings.Contains(text, "/color blue") {
		t.Errorf("text = %q, want the one-time hint mentioning /color blue", text)
	}
}

func TestSessionColorAssignKillSwitchFallsBackToHint(t *testing.T) {
	withSessionNamerHome(t)
	withSessionColorMarker(t, "sess-killswitch")
	t.Setenv("TMUX_PANE", "%5")
	t.Setenv("CLAUDE_SESSION_NAMER_COLOR", "0")
	marker := "/tmp/.claude-color-hinted-sess-killswitch"
	t.Cleanup(func() { os.Remove(marker) })

	orig := sessionColorStartFn
	launched := false
	sessionColorStartFn = func(cmd *exec.Cmd) { launched = true }
	t.Cleanup(func() { sessionColorStartFn = orig })

	text := sessionColorAssign("sess-killswitch", map[string]any{"color": "purple"})

	if launched {
		t.Error("CLAUDE_SESSION_NAMER_COLOR=0 must disable the runner even with a pane present")
	}
	if !strings.Contains(text, "/color purple") {
		t.Errorf("text = %q, want the one-time hint as fallback", text)
	}
}

// TestSessionColorMaybeLaunchRunnerAttemptCap verifies exactly
// sessionColorMaxLaunches launches happen across repeated calls, then the
// marker settles to done and further calls launch nothing.
func TestSessionColorMaybeLaunchRunnerAttemptCap(t *testing.T) {
	withSessionColorMarker(t, "sess-attempt-cap")

	orig := sessionColorStartFn
	launches := 0
	sessionColorStartFn = func(cmd *exec.Cmd) { launches++ }
	t.Cleanup(func() { sessionColorStartFn = orig })

	for i := 0; i < sessionColorMaxLaunches+2; i++ {
		sessionColorMaybeLaunchRunner("sess-attempt-cap", "red", "%1")
	}

	if launches != sessionColorMaxLaunches {
		t.Errorf("launches = %d, want %d", launches, sessionColorMaxLaunches)
	}
	marker := sessionColorLoadMarker("sess-attempt-cap")
	if marker.Status != "done" {
		t.Errorf("marker.Status = %q, want done after exhausting the attempt cap", marker.Status)
	}
}
