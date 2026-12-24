// Package handlers — session_native.go
//
// CLAUDE_SESSION_NAMER=native: use Claude Code's own generated session title
// instead of asking Haiku for one. Claude Code draws only a deliberately
// assigned name on the prompt border; its own title (nameSource "auto")
// reaches just the terminal title and /resume. So once a turn ends, a detached
// runner types `/rename <that title>` and `/color <x>` into the session's pane.
package handlers

import (
	"bufio"
	"bytes"
	"encoding/json"
	"hash/fnv"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/joneshong/hook-observatory/internal/core"
)

// sessionNativeMaxTitleRunes keeps a long title from filling a narrow pane's
// border.
const sessionNativeMaxTitleRunes = 40

// Ordered (unlike sessionNamerValidColors) so a session always maps to the
// same color.
var sessionNativeColors = []string{
	"red", "blue", "green", "yellow", "purple", "orange", "pink", "cyan",
}

type sessionNativeRecord struct {
	PID        int    `json:"pid"`
	SessionID  string `json:"sessionId"`
	Kind       string `json:"kind"`
	Entrypoint string `json:"entrypoint"`
	Tmux       string `json:"tmux"` // "<session>:@<window>.%<pane>"
	Name       string `json:"name"`
	NameSource string `json:"nameSource"`
	StartedAt  int64  `json:"startedAt"`
}

func sessionNativeEnabled() bool {
	return os.Getenv("CLAUDE_SESSION_NAMER") == "native"
}

// sessionNativeHandle covers UserPromptSubmit: the hook field renames without
// typing, so it is the path for a session outside tmux, and the second chance
// for one whose user kept typing through the Stop runner's wait.
func sessionNativeHandle(sessionID string) core.HookResult {
	res := core.Allow()
	if rec, found := sessionNativeRecordFor(sessionID); found && rec.NameSource == "auto" {
		res.SessionTitle = sessionNativeCleanTitle(rec.Name)
	}
	sessionNativeMaybeLaunch(sessionID)
	return res
}

// sessionNativeDonePath marks a session whose title and color are settled.
// Claude Code's title replaces an earlier name once; a /rename after that is
// the user's and stays.
func sessionNativeDonePath(sessionID string) string {
	return filepath.Join(sessionNamerHome(), ".claude", "data", "session-native", filepath.Base(sessionID))
}

func sessionNativeMaybeLaunch(sessionID string) {
	pane := strings.TrimSpace(os.Getenv("TMUX_PANE"))
	if pane == "" {
		return
	}
	if _, err := os.Stat(sessionNativeDonePath(sessionID)); err == nil {
		return
	}
	if !sessionNativeOwnsPane(sessionID, pane) {
		return
	}
	self, err := os.Executable()
	if err != nil {
		return
	}
	if resolved, err := filepath.EvalSymlinks(self); err == nil {
		self = resolved
	}
	cmd := exec.Command(self, "--session-native-runner", sessionID, pane)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	sessionNamerStartFn(cmd)
}

// sessionNativeOwnsPane reports whether sessionID is the live interactive
// session in pane. A `claude -p` child inherits its parent's TMUX_PANE, so the
// variable alone does not prove it.
func sessionNativeOwnsPane(sessionID, pane string) bool {
	rec, found := sessionNativeRecordFor(sessionID)
	return found && rec.Kind == "interactive" && rec.Entrypoint == "cli" &&
		strings.HasSuffix(rec.Tmux, "."+pane) && sessionNativeAliveFn(rec.PID)
}

var sessionNativeAliveFn = func(pid int) bool {
	return pid > 0 && syscall.Kill(pid, 0) == nil
}

// SessionNativeRunnerMain is the entry for
// `hook-observatory --session-native-runner <sessionID> <pane>`, detached so it
// outlives the hook.
func SessionNativeRunnerMain(sessionID, pane string) {
	sessionNativeRun(sessionColorRealTmux{}, sessionID, pane, sessionColorSleepFn)
}

func sessionNativeRun(tmux sessionColorTmux, sessionID, pane string, sleep func(time.Duration)) {
	done := sessionNativeDonePath(sessionID)
	if err := os.MkdirAll(filepath.Dir(done), 0o755); err != nil {
		return
	}
	// Stop and UserPromptSubmit can both launch one; two typing at once would
	// garble the box.
	lock, err := os.OpenFile(done+".lock", os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return
	}
	defer lock.Close()
	if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return
	}
	if _, err := os.Stat(done); err == nil {
		return
	}

	// A one-line answer can finish before the title request does.
	var facts sessionNativeFacts
	for try := 0; try < 10; try++ {
		sleep(1500 * time.Millisecond)
		facts = sessionNativeTranscriptFacts(sessionID)
		if facts.title != "" {
			break
		}
	}
	title := sessionNativeCleanTitle(facts.title)
	if title == "" {
		return // e.g. started with -n: Claude Code has not named it, look again next turn
	}
	ownsPane := func() bool { return sessionNativeOwnsPane(sessionID, pane) }
	named := func() bool {
		rec, found := sessionNativeRecordFor(sessionID)
		return found && rec.NameSource != "auto" && rec.Name == title
	}

	// Recorded apart from done: if only the color is left to retry, a name the
	// user has picked meanwhile must survive.
	renamed := done + ".named"
	if _, err := os.Stat(renamed); err != nil {
		if !named() {
			outcome, detail, _ := sessionPaneSubmit(tmux, pane, "/rename "+title, ownsPane, named, sleep)
			sessionColorLog(sessionID, pane, outcome, strings.TrimSpace("rename "+detail))
			if outcome == sessionColorSkipped {
				return
			}
		}
		_ = os.WriteFile(renamed, []byte(title), 0o644)
	}
	settled := true
	if !facts.colored && os.Getenv("CLAUDE_SESSION_NAMER_COLOR") != "0" {
		color := sessionNativeColorFor(sessionID)
		outcome, detail, finalize := sessionPaneSubmit(tmux, pane, "/color "+color, ownsPane, func() bool {
			return sessionNativeTranscriptFacts(sessionID).colored
		}, sleep)
		sessionColorLog(sessionID, pane, outcome, strings.TrimSpace("color "+detail))
		settled = finalize
	}
	if settled {
		_ = os.WriteFile(done, []byte(title), 0o644)
	}
}

type sessionNativeFacts struct {
	title   string // Claude Code's own latest title
	colored bool
}

func sessionNativeTranscriptFacts(sessionID string) (facts sessionNativeFacts) {
	f, err := os.Open(sessionNamerFindTranscript(sessionNamerHome(), sessionID))
	if err != nil {
		return facts
	}
	defer f.Close()
	// Not bufio.Scanner: it stops for good at a line over its buffer, and
	// transcripts carry multi-megabyte images.
	r := bufio.NewReader(f)
	for {
		line, err := r.ReadBytes('\n')
		if bytes.HasPrefix(line, []byte(`{"type":"ai-title"`)) {
			var entry struct {
				AITitle string `json:"aiTitle"`
			}
			if json.Unmarshal(line, &entry) == nil && entry.AITitle != "" {
				facts.title = entry.AITitle
			}
		} else if bytes.HasPrefix(line, []byte(`{"type":"agent-color"`)) {
			facts.colored = true
		}
		if err != nil {
			return facts
		}
	}
}

// sessionNativeRecordFor picks the newest match: a crashed process leaves its
// record behind, and resuming that session adds a second one.
func sessionNativeRecordFor(sessionID string) (newest sessionNativeRecord, found bool) {
	paths, _ := filepath.Glob(filepath.Join(sessionNamerSessionsDir(), "*.json"))
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var rec sessionNativeRecord
		if json.Unmarshal(data, &rec) == nil && rec.SessionID == sessionID &&
			(!found || rec.StartedAt > newest.StartedAt) {
			newest, found = rec, true
		}
	}
	return newest, found
}

// sessionNativeCleanTitle keeps the title's own language (unlike the kebab
// sanitizer) and drops only what could break a one-line border.
func sessionNativeCleanTitle(title string) string {
	title = strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return ' '
		}
		if !unicode.IsPrint(r) {
			return -1
		}
		return r
	}, title)
	runes := []rune(strings.Join(strings.Fields(title), " "))
	if len(runes) > sessionNativeMaxTitleRunes {
		return strings.TrimSpace(string(runes[:sessionNativeMaxTitleRunes-1])) + "…"
	}
	return string(runes)
}

// ponytail: hash pick, so two open sessions can share a color; choose the
// least-used one from the live registry if that gets confusing.
func sessionNativeColorFor(sessionID string) string {
	h := fnv.New32a()
	_, _ = h.Write([]byte(sessionID))
	return sessionNativeColors[h.Sum32()%uint32(len(sessionNativeColors))]
}
