// Package core — notice.go
// One shape for every operator-facing hook message.
//
// Scope, and why it stops where it does: a Notice is a nudge the *human* reads
// between turns. Block reasons are excluded on purpose — their reader is the
// model, and a gate's reason carries the protocol for getting past it, so
// compressing one to a headline deletes the instructions. ModelContext is
// excluded for the same reason. Handlers keep writing prose for those two.
package core

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Level orders notices within a turn and picks the line prefix.
// Alert sorts ahead of Info: bad news goes first, whatever filename order the
// handlers happened to register in.
type Level int

const (
	// LevelInfo — worth knowing, not worth stopping for.
	LevelInfo Level = iota
	// LevelAlert — something is wrong now.
	LevelAlert
)

func (l Level) prefix() string {
	if l >= LevelAlert {
		return "⚠"
	}
	return "·"
}

// Notice is one line the operator can act on, plus an optional command that
// acts on it.
//
// The fields are separate rather than one preformatted string so the renderer
// owns the punctuation. Twenty handlers each writing their own "⚠ %d files
// (%s)" is exactly how the output drifted into twenty dialects.
type Notice struct {
	// Tag names the owning handler ("review-gate"). It keys the delta ledger
	// and never renders.
	Tag string

	Level Level

	// Scope is what the notice is about — a repo, a branch, a file set.
	Scope string

	// Head is the state, one clause, no leading punctuation.
	Head string

	// Detail is an optional tail on the same line: file names, ages, counts.
	Detail string

	// Action is the command that resolves this. It renders on its own
	// indented line so the eye can skip every action line at once.
	Action string

	// Delta is the change since this tag+scope last reported. Populate it via
	// NoticeDelta for anything that fires every turn.
	Delta *Delta
}

// Render returns the notice as one or two lines: the state, then the action.
//
// Long lines stay long — the harness wraps them at the terminal edge, wherever
// that falls. Owner decision 2026-08-27, taken against a measurement: choosing
// the break point here produced the same number of rendered lines as letting
// the harness choose it, so the only thing it bought was the break point.
func (n Notice) Render() string {
	var head strings.Builder
	head.WriteString(n.Level.prefix())
	head.WriteByte(' ')
	if n.Scope != "" {
		head.WriteString(n.Scope)
		head.WriteByte(' ')
	}
	head.WriteString(n.Head)
	if d := n.Delta.render(); d != "" {
		head.WriteString("（" + d + "）")
	}

	if n.Detail != "" {
		head.WriteString(" — " + n.Detail)
	}
	out := head.String()
	if n.Action != "" {
		out += "\n  → " + n.Action
	}
	return out
}

// Result wraps the notice as a HookResult carrying its level, so the
// accumulator can sort alerts ahead of info.
func (n Notice) Result() HookResult {
	return HookResult{Message: n.Render(), MessageLevel: n.Level}
}

// Delta is the change in a count since the last time this notice fired.
//
// A reminder repeated verbatim every turn stops being read. The absolute
// number is what a handler knows; the change is what tells the operator
// whether anything happened since they last ignored it — including "nothing
// did", which has to be said out loud rather than left to be inferred from a
// number that looks identical either way.
type Delta struct {
	Now   int
	Prev  int
	First bool // no prior reading existed
}

// deltaUnchanged is what a notice says when its count has not moved; the
// dispatcher reads it to tell a state repeated from a state that changed.
const deltaUnchanged = "與上次相同"

func (d *Delta) render() string {
	if d == nil {
		return ""
	}
	if d.First {
		return "首見"
	}
	switch diff := d.Now - d.Prev; {
	case diff > 0:
		return fmt.Sprintf("+%d 自上次", diff)
	case diff < 0:
		return fmt.Sprintf("%d 自上次", diff)
	default:
		return deltaUnchanged
	}
}

const noticeLedgerRel = "hook-notice-ledger.json"

var noticeLedgerMu sync.Mutex

// noticeLedgerEntry is one recorded reading.
//
// Value and Baseline are separate on purpose, and skipping the write when the
// session repeats is NOT enough on its own: the session's own first firing has
// already overwritten Value, so a second firing that reads Value back gets its
// own number and reports "unchanged". Baseline is what the previous session
// left behind, and it is what a delta is measured against for the whole of this
// session. Caught by probing the built binary — the unit tests passed, because
// their first call happened to pass the same number the ledger already held.
//
// Unmarshals from the legacy bare-int form too: a ledger written before the
// session guard existed must keep its baselines rather than read as "first
// sighting" and lose a real delta.
type noticeLedgerEntry struct {
	Value    int    `json:"value"`
	Baseline int    `json:"baseline"`
	Session  string `json:"session"`
}

func (e *noticeLedgerEntry) UnmarshalJSON(b []byte) error {
	var n int
	if err := json.Unmarshal(b, &n); err == nil {
		e.Value, e.Baseline, e.Session = n, n, ""
		return nil
	}
	type raw noticeLedgerEntry
	var r raw
	if err := json.Unmarshal(b, &r); err != nil {
		return err
	}
	*e = noticeLedgerEntry(r)
	return nil
}

// NoticeDelta records `now` under tag+scope and returns the change since the
// previous recording, or nil if the ledger is unreadable.
//
// Read and write are deliberately one call. A caller that read without writing
// would compare against the same stale reading forever and report a delta that
// only grows — the failure would look like a working feature.
//
// `session` guards the baseline against this handler's own repeat firings.
// SessionStart fires several times per session (startup / resume / compact)
// and Stop more than once; refreshing the baseline every time makes every
// firing after the first say "unchanged". Measured 2026-08-27: the CLAUDE.md
// backlog went 1480 → 1517 while the line on screen read 與上次相同.
//
// To the person reading it, "last time" means the last time they saw this
// notice — not the last time the program ran. An empty session falls back to
// the old advance-every-time behaviour rather than never recording.
//
// ponytail: in-process mutex only. Two CLIs hooking at the same instant can
// lose one reading (last write wins); move to an flock if delta accuracy ever
// has to survive concurrent harnesses.
func NoticeDelta(tag, scope, session string, now int) *Delta {
	noticeLedgerMu.Lock()
	defer noticeLedgerMu.Unlock()

	path, err := noticeLedgerPath()
	if err != nil {
		return nil
	}
	key := tag + "\x00" + scope

	ledger := map[string]noticeLedgerEntry{}
	if data, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(data, &ledger)
	}
	prevEntry, seen := ledger[key]

	// A new session (or no id at all) promotes the previous session's last
	// reading to the baseline; a repeat within the same session keeps it.
	// With nothing recorded yet there is no earlier reading to measure against,
	// so this one becomes the starting point — otherwise the second firing of a
	// brand-new ledger would report the whole count as growth.
	baseline := prevEntry.Baseline
	switch {
	case !seen:
		baseline = now
	case session == "" || session != prevEntry.Session:
		baseline = prevEntry.Value
	}

	ledger[key] = noticeLedgerEntry{Value: now, Baseline: baseline, Session: session}
	if data, err := json.Marshal(ledger); err == nil {
		_ = os.MkdirAll(filepath.Dir(path), 0o755)
		_ = os.WriteFile(path, data, 0o644)
	}

	return &Delta{Now: now, Prev: baseline, First: !seen}
}

const (
	noticeOnceRel = "hook-notice-once"
	// A session's record outlives its last notice by this long; one resumed
	// later than that shows its lines once more, which is all it costs.
	noticeOnceKeep = 7 * 24 * time.Hour
)

var noticeOnceMu sync.Mutex

// FirstInSession reports whether `text` is new for tag in this session, and
// records it as shown.
//
// For a notice whose content is not a count, where NoticeDelta has nothing to
// measure: a Stop notice fires every turn, and the same line every turn stops
// being read. One session's pane held 96 notices, 43 of them the same PM
// nudge (2026-10-09). The line comes back when its text changes or a new
// session starts. Without a usable session id there is nothing to key on, so
// the notice is shown.
//
// One file per session, so only that session's own hooks write it. A single
// shared file lost records whenever two of the seven open sessions hooked at
// once (each read, changed and wrote back the whole ledger), and the lost
// session showed its line again: three repeats in one session the same day.
//
// A caller records "" when its condition clears, so the same line returning
// later is new again rather than remembered from before.
func FirstInSession(tag, session, text string) bool {
	prev, known := SwapInSession(tag, session, text)
	return !known || prev != text
}

// SwapInSession records value under tag for this session and returns what was
// recorded there before, if anything. Without a usable session id nothing is
// recorded and nothing is returned.
func SwapInSession(tag, session, value string) (prev string, known bool) {
	if session == "" || strings.ContainsAny(session, `/\`) || strings.Contains(session, "..") {
		return "", false
	}
	noticeOnceMu.Lock()
	defer noticeOnceMu.Unlock()

	dir, err := noticeOnceDir()
	if err != nil {
		return "", false
	}
	path := filepath.Join(dir, session+".json")
	said := map[string]string{}
	data, readErr := os.ReadFile(path)
	if readErr == nil {
		_ = json.Unmarshal(data, &said)
	}
	prev, known = said[tag]
	if known && prev == value {
		return prev, known
	}
	said[tag] = value
	// Written beside and renamed over, so a process killed mid-write leaves the
	// previous record rather than a truncated one.
	if data, err := json.Marshal(said); err == nil {
		_ = os.MkdirAll(dir, 0o755)
		tmp := fmt.Sprintf("%s.%d.tmp", path, os.Getpid())
		if os.WriteFile(tmp, data, 0o644) == nil && os.Rename(tmp, path) != nil {
			_ = os.Remove(tmp)
		}
	}
	if readErr != nil {
		pruneNoticeOnce(dir, time.Now())
	}
	return prev, known
}

// pruneNoticeOnce drops records no session has touched for noticeOnceKeep.
// Run when a session writes its first record, so it costs one directory read
// per session rather than per notice.
func pruneNoticeOnce(dir string, now time.Time) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		if info, err := entry.Info(); err == nil && now.Sub(info.ModTime()) > noticeOnceKeep {
			_ = os.Remove(filepath.Join(dir, entry.Name()))
		}
	}
}

func noticeOnceDir() (string, error) {
	if override := os.Getenv("HOOK_NOTICE_ONCE"); override != "" {
		return override, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".claude", "data", noticeOnceRel), nil
}

func noticeLedgerPath() (string, error) {
	if override := os.Getenv("HOOK_NOTICE_LEDGER"); override != "" {
		return override, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".claude", "data", noticeLedgerRel), nil
}

// NoticeFileList renders at most max file names, basename only, with a "+N"
// tail for the rest.
//
// Full paths were the single biggest source of line noise: five nested paths
// wrap a terminal twice and bury the count that the line is actually about.
func NoticeFileList(paths []string, max int) string {
	if len(paths) == 0 {
		return ""
	}
	if max < 1 {
		max = 1
	}
	shown := paths
	rest := 0
	if len(paths) > max {
		shown, rest = paths[:max], len(paths)-max
	}
	names := make([]string, len(shown))
	for i, p := range shown {
		names[i] = filepath.Base(strings.ReplaceAll(p, "\\", "/"))
	}
	out := strings.Join(names, ", ")
	if rest > 0 {
		out += fmt.Sprintf(" +%d", rest)
	}
	return out
}

// noticeMsg is one accumulated message plus the level it sorts by.
type noticeMsg struct {
	Text  string
	Level Level
}

// sortMessages orders alerts ahead of info, stably — handlers registered under
// the same level keep their registration order.
func sortMessages(msgs []noticeMsg) []noticeMsg {
	out := make([]noticeMsg, len(msgs))
	copy(out, msgs)
	sort.SliceStable(out, func(i, j int) bool { return out[i].Level > out[j].Level })
	return out
}

// joinMessages renders accumulated messages for the operator.
//
// Newline, not "; ": a two-line notice joined by a semicolon runs its action
// line into the next notice's prefix, which is how three separate reminders
// came out looking like one paragraph.
func joinMessages(msgs []noticeMsg) string {
	sorted := sortMessages(msgs)
	parts := make([]string, len(sorted))
	for i, m := range sorted {
		parts[i] = m.Text
	}
	return strings.Join(parts, "\n")
}
