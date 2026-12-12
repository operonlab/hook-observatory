package voicenotify

// codexwatcher.go — tails Codex CLI rollout logs
// (~/.codex/sessions/YYYY/MM/DD/rollout-*.jsonl) and maintains the busy-window
// log dimension of the global AI-agent registry. One rollout file = one codex
// session. Each line is a JSON event; the busy window is bracketed by
// event_msg payloads:
//
//	task_started  → write a "busy" registry entry for this session
//	task_complete → delete it
//
// De-dup, two layers. (1) Session fold: before writing/deleting we look for an
// existing /tmp/ai-agents/codex-*.json whose session_id matches this rollout's
// uuid and reuse that file; only if none exists do we open
// codex-log-<uuid tail 8>.json. (2) Hook-ownership gate: codex hooks DO write
// registry entries now (ai-agent-report.sh), but pid-keyed with an EMPTY
// session_id — the session fold can never fire against them. So while any live
// hook-written codex entry exists, this log layer defers entirely (writes
// nothing); it only covers hook-less setups. Without the gate one CLI turn is
// counted twice (2026-07-13 incident).

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const (
	codexPollInterval = 1 * time.Second // tail cadence (matches agy)
	codexRescanEvery  = 5 * time.Second // re-discover newest rollout files
	codexTrackFiles   = 3               // how many newest rollouts to follow

	// cliCodex is the registry "cli" tag. Codex isn't a recognized hook dialect
	// (its turns are observed only via rollout logs, not hooks), so this is a
	// plain literal rather than a core.Dialect* constant.
	cliCodex = "codex"
)

// codexUUIDRe matches the trailing session UUID in a rollout filename:
// rollout-<iso-ts>-<uuid>.jsonl. Anchored to the .jsonl suffix so the ISO
// timestamp's own dashes can't be mistaken for the uuid.
var codexUUIDRe = regexp.MustCompile(`([0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12})\.jsonl$`)

// codexSessionsGlob resolves ~/.codex/sessions/*/*/*/rollout-*.jsonl.
func codexSessionsGlob() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".codex", "sessions", "*", "*", "*", "rollout-*.jsonl")
}

// codexFileMod pairs a rollout path with its mtime for newest-first ordering.
type codexFileMod struct {
	path string
	mod  time.Time
}

// newestCodexRollouts returns up to n most-recently-modified rollout files.
func newestCodexRollouts(n int) []string {
	pat := codexSessionsGlob()
	if pat == "" {
		return nil
	}
	matches, err := filepath.Glob(pat)
	if err != nil || len(matches) == 0 {
		return nil
	}
	fms := make([]codexFileMod, 0, len(matches))
	for _, m := range matches {
		fi, err := os.Stat(m)
		if err != nil {
			continue
		}
		fms = append(fms, codexFileMod{m, fi.ModTime()})
	}
	// Insertion sort newest-first — rollout counts here are small.
	for i := 1; i < len(fms); i++ {
		for j := i; j > 0 && fms[j].mod.After(fms[j-1].mod); j-- {
			fms[j], fms[j-1] = fms[j-1], fms[j]
		}
	}
	out := make([]string, 0, n)
	for i := 0; i < len(fms) && i < n; i++ {
		out = append(out, fms[i].path)
	}
	return out
}

// codexUUIDFromPath extracts the session UUID from a rollout filename, or "".
func codexUUIDFromPath(path string) string {
	m := codexUUIDRe.FindStringSubmatch(filepath.Base(path))
	if len(m) < 2 {
		return ""
	}
	return m[1]
}

// codexBusyPath resolves where a session's busy entry lives: an existing
// codex-*.json for the same session_id (de-dup), else codex-log-<uuid8>.json.
func codexBusyPath(uuid string) string {
	if p := findRegistryFileBySession(cliCodex, uuid); p != "" {
		return p
	}
	return filepath.Join(logRegistryDir, cliCodex+"-log-"+tail8(uuid)+".json")
}

// codexTracked is a followed rollout file's tail state.
type codexTracked struct {
	offset int64
	uuid   string
}

// sweepDeadCodexSessions clears every tracked session's busy entry when no
// live codex CLI process exists. Replay reconstructs "busy" from an unmatched
// task_started, but a crash-killed CLI (e.g. its tmux server died) never
// writes task_complete — without this sweep that phantom entry outlives the
// session forever, pid-bound to whatever pgrep matched at write time.
// No live CLI ⇒ no session can truthfully be busy.
// ponytail: all-or-nothing on the CLI's existence; per-session pid binding if
// one live CLI ever masks another session's stale entry in practice.
func sweepDeadCodexSessions(tracked map[string]*codexTracked) {
	if logCLIPIDResolver(cliCodex) > 0 {
		return
	}
	for _, t := range tracked {
		deleteLogBusy(codexBusyPath(t.uuid))
	}
}

// codexWatchLoop follows the newest rollout files, reacting to task_started /
// task_complete. New files are read from offset 0 so the current busy state is
// reconstructed accurately (an unmatched task_started ⇒ genuinely busy); this
// nets out to the correct final state for any rollout whose CLI is still
// alive, and sweepDeadCodexSessions covers the crash case where the closing
// task_complete never arrives.
func codexWatchLoop() {
	tracked := map[string]*codexTracked{}
	var lastScan time.Time

	for {
		now := time.Now()

		if len(tracked) == 0 || now.Sub(lastScan) >= codexRescanEvery {
			lastScan = now
			newest := newestCodexRollouts(codexTrackFiles)
			keep := make(map[string]bool, len(newest))
			for _, p := range newest {
				keep[p] = true
				if _, ok := tracked[p]; !ok {
					tracked[p] = &codexTracked{offset: 0, uuid: codexUUIDFromPath(p)}
				}
			}
			// Drop rollouts that fell out of the newest set (or vanished): their
			// turn can no longer be followed, so clear any busy entry we own.
			for p, t := range tracked {
				if !keep[p] {
					deleteLogBusy(codexBusyPath(t.uuid))
					delete(tracked, p)
				}
			}
			sweepDeadCodexSessions(tracked)
		}

		for p, t := range tracked {
			fi, err := os.Stat(p)
			if err != nil {
				continue
			}
			size := fi.Size()
			if size < t.offset {
				t.offset = 0 // truncated / rotated
			}
			if size > t.offset {
				scanCodexTail(p, t)
			}
		}
		sleep(codexPollInterval)
	}
}

// scanCodexTail reads complete JSON lines from t.offset to EOF, advancing
// t.offset past only complete lines (a partial trailing line is left for the
// next pass). Each task_started/task_complete event toggles the session's busy
// entry.
func scanCodexTail(path string, t *codexTracked) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	if _, err := f.Seek(t.offset, 0); err != nil {
		return
	}

	r := bufio.NewReader(f)
	var consumed int64
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			// EOF or read error: stop before a partial/failed line (not consumed).
			break
		}
		consumed += int64(len(line))
		handleCodexLine(strings.TrimSpace(line), t.uuid)
	}
	t.offset += consumed
}

// handleCodexLine reacts to one rollout JSON line for the given session uuid.
func handleCodexLine(line, uuid string) {
	if line == "" || !strings.Contains(line, `"event_msg"`) {
		return
	}
	var ev struct {
		Type    string `json:"type"`
		Payload struct {
			Type string `json:"type"`
		} `json:"payload"`
	}
	if json.Unmarshal([]byte(line), &ev) != nil || ev.Type != "event_msg" {
		return
	}
	switch ev.Payload.Type {
	case "task_started":
		path := codexBusyPath(uuid)
		if strings.HasPrefix(filepath.Base(path), cliCodex+"-log-") && hookOwnsLiveCodex() {
			// The hook layer already tracks a live codex CLI; a second,
			// session-keyed record can't fold into its pid-keyed entry
			// (empty session_id) and would double-count the agent. Deleting
			// also self-heals a stale record left from before this gate.
			deleteLogBusy(path)
			return
		}
		writeLogBusy(path, cliCodex, uuid)
	case "task_complete":
		deleteLogBusy(codexBusyPath(uuid))
	}
}
