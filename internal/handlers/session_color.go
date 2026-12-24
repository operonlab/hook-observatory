// Package handlers — session_color.go
//
// Applies the session_namer-assigned prompt-bar color for real, instead of
// only hinting it. Claude Code's hook output schema has no color field
// (verified against the 2.1.272 UserPromptSubmit schema: additionalContext /
// sessionTitle / suppressOriginalPrompt, no color) — the only way to set it
// is typing `/color <name>` into the session's own tmux pane, the same
// technique tmux_relay.py already uses for a launch-time `/color`.
//
// Entry point: sessionColorAssign (called from session_namer.go's
// UserPromptSubmit handler) decides between this file's detached runner
// (TMUX_PANE known) and the pre-existing one-time hint text (no pane — e.g.
// a non-interactive or relay-less session). The runner is a real OS-level
// detached process (SessionColorRunnerMain, self-exec + Setsid), mirroring
// the session-namer runner in the same file for the same reason: the hook
// process exits right after returning, which would kill an in-process
// goroutine mid-poll.
//
// Fail-open throughout: any tmux error, pane-shape mismatch, or missing
// confirmation text stops the attempt without ever submitting text the user
// did not write — see sessionColorRunAttempt's three-state outcome
// (applied / not confirmed / skipped), logged to session-namer.log.
package handlers

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/joneshong/hook-observatory/internal/core"
)

// sessionColorMaxLaunches caps how many separate UserPromptSubmit turns may
// each spawn a fresh runner attempt for one session — distinct from
// sessionColorMaxTries below, which bounds the polling loop *inside* a single
// runner invocation. A runner can fail to ever see an idle pane (user typing
// continuously) and give up; this cap stops that from re-spawning forever
// across turns.
const sessionColorMaxLaunches = 3

// sessionColorMaxTries and sessionColorTryInterval bound one runner
// invocation's wait for an idle, empty input box: 12 * 5s = 60s, generous
// enough to outlast a long tool call without running forever.
const (
	sessionColorMaxTries    = 12
	sessionColorTryInterval = 5 * time.Second
)

// sessionColorOutcome is the three-state result of one runner attempt.
// "not confirmed" must never be folded into applied or skipped — the command
// was submitted but the pane never showed the confirmation text, which is a
// distinct, actionable state from either success or a deliberate no-op.
type sessionColorOutcome string

const (
	sessionColorApplied      sessionColorOutcome = "applied"
	sessionColorSkipped      sessionColorOutcome = "skipped"
	sessionColorNotConfirmed sessionColorOutcome = "not confirmed"
)

// sessionColorAssign is sessionNamerHandleColorHint's entry point for
// delivering an assigned color. Exactly one of two things happens: with a
// known pane it launches the tmux-typing runner (no Text returned — the
// runner does the work, not the model); with no pane, or the color-specific
// kill switch set, it falls back to sessionNamerColorHint's original
// one-time hint text unchanged.
func sessionColorAssign(sessionID string, entryMap map[string]any) string {
	pane := strings.TrimSpace(os.Getenv("TMUX_PANE"))
	if pane == "" || os.Getenv("CLAUDE_SESSION_NAMER_COLOR") == "0" {
		return sessionNamerColorHint(sessionID, entryMap)
	}

	color := sessionColorValidColorOf(entryMap)
	if color == "" {
		return ""
	}

	sessionColorMaybeLaunchRunner(sessionID, color, pane)
	return ""
}

// sessionColorValidColorOf extracts entryMap's color field, or "" if there is
// no entry or the color is not one of sessionNamerValidColors.
func sessionColorValidColorOf(entryMap map[string]any) string {
	if entryMap == nil {
		return ""
	}
	color, _ := entryMap["color"].(string)
	if _, valid := sessionNamerValidColors[color]; !valid {
		return ""
	}
	return color
}

// sessionColorMarkerState is the on-disk shape of
// /tmp/.claude-color-applied-<sessionID>: how many runner launches this
// session has used, and whether the color question is fully settled.
type sessionColorMarkerState struct {
	Attempts int    `json:"attempts"`
	Status   string `json:"status"` // "pending" | "done"
}

func sessionColorMarkerPath(sessionID string) string {
	return fmt.Sprintf("/tmp/.claude-color-applied-%s", sessionID)
}

// sessionColorLoadMarker reads the marker, defaulting to a fresh
// {Attempts:0, Status:""} on any read/parse error — including a corrupt file,
// which must never cause an infinite relaunch storm, so it is instead treated
// as already done (fail toward "stop trying", not "retry forever").
func sessionColorLoadMarker(sessionID string) sessionColorMarkerState {
	data, err := os.ReadFile(sessionColorMarkerPath(sessionID))
	if err != nil {
		return sessionColorMarkerState{}
	}
	var m sessionColorMarkerState
	if err := json.Unmarshal(data, &m); err != nil {
		return sessionColorMarkerState{Status: "done"}
	}
	return m
}

func sessionColorWriteMarker(sessionID string, m sessionColorMarkerState) {
	data, err := json.Marshal(m)
	if err != nil {
		return
	}
	_ = os.WriteFile(sessionColorMarkerPath(sessionID), data, 0o644)
}

// sessionColorMaybeLaunchRunner spawns a new detached runner for sessionID
// unless the marker says the session is already done, or this would be the
// (sessionColorMaxLaunches+1)th launch — the retry-storm guard, mirroring
// sessionNamerMaxAttempts in session_namer.go.
func sessionColorMaybeLaunchRunner(sessionID, color, pane string) {
	marker := sessionColorLoadMarker(sessionID)
	if marker.Status == "done" {
		return
	}
	if marker.Attempts >= sessionColorMaxLaunches {
		sessionColorWriteMarker(sessionID, sessionColorMarkerState{Attempts: marker.Attempts, Status: "done"})
		return
	}
	marker.Attempts++
	marker.Status = "pending"
	sessionColorWriteMarker(sessionID, marker)
	sessionColorLaunchRunner(sessionID, color, pane)
}

// sessionColorBuildRunnerCmd builds (but does not start) the detached
// self-exec runner command for sessionID — same self-exec + Setsid pattern as
// sessionNamerBuildRunnerCmd, with color and pane appended as argv.
func sessionColorBuildRunnerCmd(sessionID, color, pane string) *exec.Cmd {
	self, err := os.Executable()
	if err != nil {
		return nil
	}
	if resolved, err := filepath.EvalSymlinks(self); err == nil {
		self = resolved
	}
	cmd := exec.Command(self, "--session-color-runner", sessionID, color, pane)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return cmd
}

// sessionColorStartFn starts a built runner command, detached from the
// parent. A separate seam from sessionNamerStartFn (not shared) so tests can
// override each runner's launch independently. Overridable in tests to
// capture the command instead of actually spawning a process.
var sessionColorStartFn = func(cmd *exec.Cmd) {
	cmd.Stdin = nil
	cmd.Stdout = nil
	cmd.Stderr = nil
	if err := cmd.Start(); err != nil {
		fmt.Fprintf(os.Stderr, "[session-color] spawn runner failed: %v\n", err)
		return
	}
	_ = cmd.Process.Release()
}

func sessionColorLaunchRunner(sessionID, color, pane string) {
	cmd := sessionColorBuildRunnerCmd(sessionID, color, pane)
	if cmd == nil {
		return
	}
	sessionColorStartFn(cmd)
}

// sessionColorDashRunRe matches a run of 4+ box-drawing horizontal dashes —
// the signature of a prompt-bar rule line (top/bottom border), whether plain
// or with an embedded session-name title centered inside it.
var sessionColorDashRunRe = regexp.MustCompile(`─{4,}`)

// sessionColorPromptRe matches the "❯" input-line marker and captures
// whatever follows it on that line, separator included — the separator is
// trimmed by sessionColorParsePane with strings.TrimSpace, not here.
//
// Verified live (Claude Code 2.1.272): an idle EMPTY box renders as "❯" +
// exactly one U+00A0 (NON-BREAKING SPACE), not the ASCII space used once
// real text follows. Go's regexp \s is ASCII-only (RE2), so a literal " "
// here would leave that NBSP uncaptured as "loose" trailing content and the
// box would read as permanently non-empty — every capture would then always
// find "not empty", the runner would poll all sessionColorMaxTries times and
// give up without ever typing anything (reproduced live before this fix:
// the very first probe run against a real idle pane logged "gave up after
// max tries — input never became idle/empty"). strings.TrimSpace uses
// unicode.IsSpace, which special-cases U+00A0 for the Latin-1 range, so
// doing the trim there instead of in this regex handles it correctly.
var sessionColorPromptRe = regexp.MustCompile(`^\s*❯(.*)$`)

// sessionColorInputState is the parsed input-box region of a captured pane.
type sessionColorInputState struct {
	Found bool   // the two-rule input-box structure was located
	Empty bool   // Found && the input text is blank
	Text  string // Found's best-effort concatenation of the input text
}

// sessionColorParsePane locates the prompt-bar input box in a tmux
// capture-pane -p screen and extracts its current text.
//
// Structure (verified live, Claude Code 2.1.272): a spinner line may sit
// above everything while busy; then a rule line (may embed the session name
// as a title); then one or more input lines, the first starting with "❯ ";
// then a plain rule line; then statusline text. Scanning from the BOTTOM
// finds the input box even with unrelated rule-like noise higher on screen —
// the bottom rule is the last rule line, and the top rule is the nearest
// rule line above it.
func sessionColorParsePane(screen string) sessionColorInputState {
	lines := strings.Split(screen, "\n")

	bottomIdx := -1
	for i := len(lines) - 1; i >= 0; i-- {
		if sessionColorDashRunRe.MatchString(lines[i]) {
			bottomIdx = i
			break
		}
	}
	if bottomIdx <= 0 {
		return sessionColorInputState{}
	}

	topIdx := -1
	for i := bottomIdx - 1; i >= 0; i-- {
		if sessionColorDashRunRe.MatchString(lines[i]) {
			topIdx = i
			break
		}
	}
	if topIdx == -1 {
		return sessionColorInputState{}
	}

	contentLines := lines[topIdx+1 : bottomIdx]
	if len(contentLines) == 0 {
		return sessionColorInputState{}
	}

	m := sessionColorPromptRe.FindStringSubmatch(contentLines[0])
	if m == nil {
		return sessionColorInputState{}
	}

	var b strings.Builder
	b.WriteString(strings.TrimSpace(m[1]))
	for _, l := range contentLines[1:] {
		b.WriteString(strings.TrimSpace(l))
	}

	text := b.String()
	return sessionColorInputState{Found: true, Empty: text == "", Text: text}
}

// sessionColorTmux abstracts the tmux operations the runner needs, so unit
// tests can drive it against a fake pane instead of a real tmux server.
type sessionColorTmux interface {
	CapturePane(pane string) (string, error)
	SendLiteral(pane, text string) error
	SendEnter(pane string) error
	SendBackspace(pane string, n int) error
	// InCopyMode reports tmux's own #{pane_in_mode} — true while the pane is
	// in copy-mode (scrollback search/selection), where send-keys -l becomes
	// a copy-mode search instead of program input.
	InCopyMode(pane string) (bool, error)
	// CurrentCommand reports tmux's own #{pane_current_command} — the
	// foreground process attached to the pane right now.
	CurrentCommand(pane string) (string, error)
}

var (
	sessionColorDimRunRe = regexp.MustCompile(`\x1b\[(?:0;)?2m[^\x1b]*`)
	sessionColorSGRRe    = regexp.MustCompile(`\x1b\[[0-9;:]*m`)
)

// sessionColorPlainScreen strips styling from a capture-pane -e screen, along
// with the dim ghost text Claude Code suggests in an empty input box — kept,
// it reads as something the user is typing. Rule lines can be dim too and
// locate the box, so they keep their text.
func sessionColorPlainScreen(screen string) string {
	lines := strings.Split(screen, "\n")
	for i, line := range lines {
		if !strings.Contains(line, "────") {
			line = sessionColorDimRunRe.ReplaceAllString(line, "")
		}
		lines[i] = sessionColorSGRRe.ReplaceAllString(line, "")
	}
	return strings.Join(lines, "\n")
}

// sessionColorRealTmux is the production sessionColorTmux, shelling out via
// core.RunCmd — same tmuxBin constant cmux_notify.go already defines.
type sessionColorRealTmux struct{}

func (sessionColorRealTmux) CapturePane(pane string) (string, error) {
	r := core.RunCmd([]string{tmuxBin, "capture-pane", "-ep", "-t", pane}, "", 5*time.Second, "")
	if r == nil {
		return "", fmt.Errorf("tmux capture-pane failed")
	}
	return sessionColorPlainScreen(r.Stdout), nil
}

func (sessionColorRealTmux) SendLiteral(pane, text string) error {
	r := core.RunCmd([]string{tmuxBin, "send-keys", "-l", "-t", pane, text}, "", 5*time.Second, "")
	if r == nil || r.ExitCode != 0 {
		return fmt.Errorf("tmux send-keys -l failed")
	}
	return nil
}

func (sessionColorRealTmux) SendEnter(pane string) error {
	r := core.RunCmd([]string{tmuxBin, "send-keys", "-t", pane, "Enter"}, "", 5*time.Second, "")
	if r == nil || r.ExitCode != 0 {
		return fmt.Errorf("tmux send-keys Enter failed")
	}
	return nil
}

func (sessionColorRealTmux) SendBackspace(pane string, n int) error {
	if n <= 0 {
		return nil
	}
	args := []string{tmuxBin, "send-keys", "-t", pane}
	for i := 0; i < n; i++ {
		args = append(args, "BSpace")
	}
	r := core.RunCmd(args, "", 5*time.Second, "")
	if r == nil || r.ExitCode != 0 {
		return fmt.Errorf("tmux send-keys BSpace failed")
	}
	return nil
}

func (sessionColorRealTmux) InCopyMode(pane string) (bool, error) {
	r := core.RunCmd([]string{tmuxBin, "display-message", "-p", "-t", pane, "#{pane_in_mode}"}, "", 5*time.Second, "")
	if r == nil {
		return false, fmt.Errorf("tmux display-message pane_in_mode failed")
	}
	return strings.TrimSpace(r.Stdout) == "1", nil
}

func (sessionColorRealTmux) CurrentCommand(pane string) (string, error) {
	r := core.RunCmd([]string{tmuxBin, "display-message", "-p", "-t", pane, "#{pane_current_command}"}, "", 5*time.Second, "")
	if r == nil {
		return "", fmt.Errorf("tmux display-message pane_current_command failed")
	}
	return strings.TrimSpace(r.Stdout), nil
}

// sessionColorShellCommands are #{pane_current_command} values that mean
// "the pane is no longer running claude" — a login shell shows with a
// leading dash (e.g. "-zsh"), which is why each name is also listed with it.
var sessionColorShellCommands = map[string]bool{
	"zsh": true, "-zsh": true,
	"bash": true, "-bash": true,
	"fish": true, "-fish": true,
	"sh": true, "-sh": true,
}

// sessionColorIsShellCommand reports whether cmd (a #{pane_current_command}
// value) looks like a bare shell rather than claude — the signal that claude
// has exited and the tmux scrollback is just showing its last-rendered frame
// underneath a fresh shell prompt.
func sessionColorIsShellCommand(cmd string) bool {
	return sessionColorShellCommands[strings.TrimSpace(cmd)]
}

// sessionColorSleepFn is overridable so tests don't wait real wall-clock time
// through sessionColorMaxTries * sessionColorTryInterval.
var sessionColorSleepFn = time.Sleep

// SessionColorRunnerMain is the entry for
// `hook-observatory --session-color-runner <sessionID> <color> <pane>`. Runs
// detached (Setsid) so it outlives the parent hook invocation.
func SessionColorRunnerMain(sessionID, color, pane string) {
	home := sessionNamerHome()
	outcome, detail, finalize := sessionColorRunAttempt(sessionColorRealTmux{}, home, sessionID, color, pane, sessionColorSleepFn)
	sessionColorFinishAttempt(sessionID, pane, outcome, detail, finalize)
}

// sessionColorFinishAttempt applies sessionColorRunAttempt's result: log it,
// and mark the launch marker done only when finalize says so. Split out from
// SessionColorRunnerMain so this decision is unit-testable without a real
// tmux — sessionColorRunAttempt already takes a fake sessionColorTmux, but
// SessionColorRunnerMain hardcodes sessionColorRealTmux, so this is the seam.
//
// finalize=false is exactly the "gave up after max tries" case: the marker
// stays "pending" (set by sessionColorMaybeLaunchRunner before this runner
// was launched) so the next UserPromptSubmit relaunches it — still bounded
// by sessionColorMaxLaunches. Marking every outcome done made that cap dead
// code: a user who was simply typing through the whole 60s window would
// never get a color, ever, from just one busy window (caught in review, not
// live — no probe evidence for this one).
func sessionColorFinishAttempt(sessionID, pane string, outcome sessionColorOutcome, detail string, finalize bool) {
	if finalize {
		sessionColorMarkDone(sessionID)
	}
	sessionColorLog(sessionID, pane, outcome, detail)
}

func sessionColorMarkDone(sessionID string) {
	existing := sessionColorLoadMarker(sessionID)
	sessionColorWriteMarker(sessionID, sessionColorMarkerState{Attempts: existing.Attempts, Status: "done"})
}

// sessionColorRunAttempt is one runner invocation's full attempt: skip if the
// transcript already carries a color, then poll for an idle empty input box,
// type "/color <color>", verify it landed unmolested, and press Enter — never
// submitting text the user did not write.
//
// Returns a three-state outcome, a detail string for the log line, and
// finalize — whether the caller should mark the session's launch marker
// "done" (stop trying) or leave it "pending" (the polling loop merely ran
// out of tries this time; the next UserPromptSubmit should relaunch, still
// bounded by sessionColorMaxLaunches). Every terminal path finalizes except
// exhausting sessionColorMaxTries — a session that happened to be typing
// through this entire window is not "done", just unlucky this one time.
func sessionColorRunAttempt(tmux sessionColorTmux, home, sessionID, color, pane string, sleep func(time.Duration)) (outcome sessionColorOutcome, detail string, finalize bool) {
	sleep(1500 * time.Millisecond)

	if sessionColorTranscriptHasColor(home, sessionID) {
		return sessionColorSkipped, "transcript already has agent-color", true
	}

	return sessionPaneSubmit(tmux, pane, "/color "+color, nil, func() bool {
		screen, _ := tmux.CapturePane(pane)
		return strings.Contains(screen, "Session color set to: "+color)
	}, sleep)
}

// sessionPaneSquash drops whitespace: a long command wraps in a narrow pane
// and loses the space at the break.
func sessionPaneSquash(s string) string {
	return strings.Join(strings.Fields(s), "")
}

// sessionPaneSubmit types one slash command into pane once its input box is
// idle and empty. ownsPane (nil = skip) is asked right before typing, because
// the wait is long enough for the pane to be handed to another session.
func sessionPaneSubmit(tmux sessionColorTmux, pane, target string, ownsPane, confirmed func() bool, sleep func(time.Duration)) (outcome sessionColorOutcome, detail string, finalize bool) {
	want := sessionPaneSquash(target)
	for try := 0; try < sessionColorMaxTries; try++ {
		screen, err := tmux.CapturePane(pane)
		if err != nil {
			sleep(sessionColorTryInterval)
			continue
		}
		state := sessionColorParsePane(screen)
		if !state.Found || !state.Empty {
			sleep(sessionColorTryInterval)
			continue
		}

		// The box looks idle and empty. Before typing into it, rule out two
		// ways that appearance lies: claude itself has exited (the tmux
		// scrollback still shows its last-rendered empty box, with a shell
		// prompt now running underneath it), or the pane is in copy-mode
		// (send-keys -l would become a scrollback search, not program
		// input). Any error from either check is treated the same as an
		// unreadable capture — retry rather than guess.
		cmd, err := tmux.CurrentCommand(pane)
		if err != nil {
			sleep(sessionColorTryInterval)
			continue
		}
		if sessionColorIsShellCommand(cmd) {
			return sessionColorSkipped, "pane no longer running claude", true
		}

		inMode, err := tmux.InCopyMode(pane)
		if err != nil {
			sleep(sessionColorTryInterval)
			continue
		}
		if inMode {
			sleep(sessionColorTryInterval)
			continue
		}

		if ownsPane != nil && !ownsPane() {
			return sessionColorSkipped, "pane belongs to another session now", true
		}

		if err := tmux.SendLiteral(pane, target); err != nil {
			sleep(sessionColorTryInterval)
			continue
		}
		sleep(150 * time.Millisecond)

		verifyScreen, err := tmux.CapturePane(pane)
		if err != nil {
			_ = tmux.SendBackspace(pane, utf8.RuneCountInString(target))
			sleep(sessionColorTryInterval)
			continue
		}
		after := sessionColorParsePane(verifyScreen)
		got := sessionPaneSquash(after.Text)

		switch {
		case after.Found && got == want:
			if err := tmux.SendEnter(pane); err != nil {
				return sessionColorNotConfirmed, "send Enter failed: " + err.Error(), true
			}
			sleep(500 * time.Millisecond)
			if confirmed() {
				return sessionColorApplied, "", true
			}
			return sessionColorNotConfirmed, "no confirmation after Enter", true

		case after.Found && len(got) > len(want) && strings.HasSuffix(got, want):
			// The user typed something just before we sent — restore their
			// text and retry later rather than losing it.
			_ = tmux.SendBackspace(pane, utf8.RuneCountInString(target))
			sleep(sessionColorTryInterval)
			continue

		default:
			// Anything else is unexplained: never press Enter on it.
			return sessionColorSkipped, fmt.Sprintf("unexpected input after send: %q", after.Text), true
		}
	}
	return sessionColorSkipped, "gave up after max tries — input never became idle/empty", false
}

// sessionColorTranscriptHasColor reports whether sessionID's transcript
// already carries an agent-color entry — set by a manual /color, a prior
// runner success, or a relay/fleet launch. Never override an existing choice.
func sessionColorTranscriptHasColor(home, sessionID string) bool {
	path := sessionNamerFindTranscript(home, sessionID)
	if path == "" {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 1024*1024), 1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			continue
		}
		if t, _ := entry["type"].(string); t == "agent-color" {
			return true
		}
	}
	return false
}

// sessionColorLogPath resolves the log file the session-namer runner already
// writes to; sessionNamerHome's HOOKOBS_SESSION_NAMER_HOME override redirects
// it the same way it redirects the transcript glob and title registry.
func sessionColorLogPath() string {
	return filepath.Join(sessionNamerHome(), ".claude", "logs", "session-namer.log")
}

// sessionColorLog appends one line per outcome: sid + pane + outcome (+
// detail when non-empty). Best-effort — a log write failure must not affect
// the runner's own exit.
func sessionColorLog(sessionID, pane string, outcome sessionColorOutcome, detail string) {
	path := sessionColorLogPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()

	line := fmt.Sprintf("%s sid=%s pane=%s outcome=%s", time.Now().UTC().Format(time.RFC3339), sessionID, pane, outcome)
	if detail != "" {
		line += " detail=" + strconv.Quote(detail)
	}
	fmt.Fprintln(f, line)
}
