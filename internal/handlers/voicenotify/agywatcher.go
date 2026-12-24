package voicenotify

import (
	"bufio"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/joneshong/hook-observatory/internal/core"
)

// agy (Antigravity CLI) fires its Stop-type hooks fire-and-forget but — as of
// agy 1.0.8 (verified 2026-06-14, dual-channel stderr+file probe) — never
// actually spawns the hook binary for them: the CLI logs
// `..._Stop_0_0": executing command` yet the binary is never exec'd (an agy
// bug, not something hook-observatory can fix from the hook side). agy's
// *synchronous* PreToolUse hooks DO spawn correctly, which is the control that
// pins the bug to agy's fire-and-forget path.
//
// Consequence: completion TTS for agy turns can't ride the normal hook path.
// This watcher works around it by tailing agy's own CLI log and firing TTS when
// it sees the turn-end marker agy writes. The marker only appears because the
// Stop hook is *configured* in ~/.gemini/.../hooks.json (agy logs the attempt
// even though the spawn never happens) — so keep that hook entry registered.
const (
	agyStopMarker = `_Stop_0_0": executing command` // leading "_" excludes SubagentStop_0_0

	// agyStartMarker is the turn-start line agy writes when a user prompt is
	// submitted: `server.go:...] Sending user message to conversation <uuid> (…)`.
	// Verified once-per-turn and always preceding PreToolUse/Stop (captured logs
	// cli-20260706_2128*.log). The <uuid> after it is the conversation id, used as
	// the registry session_id.
	agyStartMarker = "Sending user message to conversation "

	// agyPreToolMarker is a synchronous PreToolUse hook invocation — agy DOES
	// spawn these (unlike Stop), so it's a reliable "tool call in flight" beat we
	// use to refresh the busy record's timestamp mid-turn.
	agyPreToolMarker = `_PreToolUse_0_0": executing command`

	// agyStopFallback is used when we can't resolve which tmux pane the agy
	// process lives in (process gone, not under tmux, …). The located form is
	// "少爺，視窗X面板Y的 Antigravity CLI 完成了" — see agyStopMessageFor.
	agyStopFallback = "少爺，Antigravity CLI 完成了"

	agyPollInterval = 1 * time.Second // tail cadence
	agyRescanEvery  = 5 * time.Second // re-discover newest log (new agy session = new file)
	agyDebounce     = 3 * time.Second // coalesce a marker that straddles a read boundary

	// AgyWatcherPIDFile records the running watcher PID (launchd KeepAlive owns
	// the lifecycle; the PID file is for ad-hoc liveness checks).
	AgyWatcherPIDFile = "/tmp/hookobs-agy-watcher.pid"
)

// agyLogDir resolves ~/.gemini/antigravity-cli/log.
func agyLogDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".gemini", "antigravity-cli", "log")
}

// newestAgyLog returns the most-recently-modified cli-*.log path, or "".
func newestAgyLog() string {
	dir := agyLogDir()
	if dir == "" {
		return ""
	}
	matches, err := filepath.Glob(filepath.Join(dir, "cli-*.log"))
	if err != nil {
		return ""
	}
	var newest string
	var newestMod time.Time
	for _, m := range matches {
		fi, err := os.Stat(m)
		if err != nil {
			continue
		}
		if fi.ModTime().After(newestMod) {
			newestMod = fi.ModTime()
			newest = m
		}
	}
	return newest
}

// AgyWatcherMain runs the multi-CLI log-watcher daemon (self-exec sub-mode
// `hook-observatory --agy-log-watcher`; flag name kept for launchd plist
// compatibility). It supervises three independent tailers — agy, codex, and
// hermes — each feeding the busy-window log dimension of the global AI-agent
// registry, and the agy one additionally firing completion TTS. It never exits
// on transient errors: launchd KeepAlive restarts it if the process dies.
func AgyWatcherMain() {
	writePID(AgyWatcherPIDFile)
	defer removePID(AgyWatcherPIDFile)

	go codexWatchLoop()  // codex rollout tailer (busy-window registry only)
	go hermesWatchLoop() // hermes state.db tailer (busy-window registry only)
	agyWatchLoop()       // agy CLI-log tailer (TTS + busy-window registry)
}

// agyWatchLoop tails the newest agy CLI log, firing completion TTS on the
// turn-end marker and maintaining a busy-window registry entry across each turn.
// Fail-open throughout: a missing log dir or unreadable file just means "no agy
// running yet".
func agyWatchLoop() {
	var (
		curPath  string
		offset   int64
		lastScan time.Time
		lastFire time.Time
		curUUID  string // conversation id of the in-flight turn (best-effort)
	)

	// onLine dispatches each new log line to turn-start / tool-call / turn-end
	// handling. TTS on turn-end is gated by debounce + per-session silence, and
	// its message names the tmux location of the agy process so 少爺 can tell which
	// window/CLI finished (Claude Code panes share the same generic phrase).
	onLine := func(line string) {
		switch {
		case strings.Contains(line, agyStartMarker):
			curUUID = extractAgyConvUUID(line)
			writeLogBusy(agyLogBusyPath(curPath), core.DialectAgy, curUUID)
		case strings.Contains(line, agyPreToolMarker):
			// Tool call in flight — refresh the busy record's timestamp.
			writeLogBusy(agyLogBusyPath(curPath), core.DialectAgy, curUUID)
		case strings.Contains(line, agyStopMarker):
			deleteLogBusy(agyLogBusyPath(curPath))
			if time.Since(lastFire) >= agyDebounce && !NotifySilenced() {
				EnqueueTTS(agyStopMessageFor(curPath))
				lastFire = time.Now()
			}
		}
	}

	for {
		now := time.Now()

		// Periodically (re)discover the newest log — a fresh agy session opens a
		// new cli-<timestamp>.log, and we must follow it.
		if curPath == "" || now.Sub(lastScan) >= agyRescanEvery {
			lastScan = now
			if p := newestAgyLog(); p != "" && p != curPath {
				curPath = p
				curUUID = "" // new log = new session; forget the old turn's uuid
				// Start at end-of-file so we don't replay a session's history
				// (which would fire stale completions on startup / log switch).
				if fi, err := os.Stat(curPath); err == nil {
					offset = fi.Size()
				} else {
					offset = 0
				}
			}
		}

		if curPath == "" {
			sleep(agyPollInterval)
			continue
		}

		fi, err := os.Stat(curPath)
		if err != nil {
			sleep(agyPollInterval)
			continue
		}
		size := fi.Size()
		if size < offset {
			offset = 0 // truncated / rotated — restart from the beginning
		}
		if size > offset {
			scanAgyLines(curPath, &offset, onLine)
		}
		sleep(agyPollInterval)
	}
}

// agyLogBusyPath returns the registry path for an agy log file: the key is
// "log-<last 8 chars of the log stem>", one entry per agy session (one log file
// = one agy session). Yields /tmp/ai-agents/agy-log-<stem8>.json.
func agyLogBusyPath(logPath string) string {
	stem := strings.TrimSuffix(filepath.Base(logPath), ".log")
	return filepath.Join(logRegistryDir, core.DialectAgy+"-log-"+tail8(stem)+".json")
}

// extractAgyConvUUID pulls the conversation id out of an agyStartMarker line:
// "…Sending user message to conversation <uuid> (items=…)". Returns "" if the
// marker or a following token is absent.
func extractAgyConvUUID(line string) string {
	i := strings.Index(line, agyStartMarker)
	if i < 0 {
		return ""
	}
	rest := strings.TrimSpace(line[i+len(agyStartMarker):])
	if j := strings.IndexByte(rest, ' '); j >= 0 {
		rest = rest[:j]
	}
	return rest
}

// scanAgyLines reads complete lines from *offset to EOF, calls onLine for each,
// and advances *offset past only the complete lines consumed (a trailing partial
// line is left for the next pass, so a marker still being written is re-read
// whole once agy finishes it). Best-effort; any read error just returns and the
// next poll retries.
func scanAgyLines(path string, offset *int64, onLine func(line string)) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	if _, err := f.Seek(*offset, io.SeekStart); err != nil {
		return
	}

	r := bufio.NewReader(f)
	var consumed int64
	for {
		line, err := r.ReadString('\n')
		if err == io.EOF {
			// Partial trailing line (no newline yet) — don't consume it.
			break
		}
		if err != nil {
			break
		}
		consumed += int64(len(line))
		onLine(line)
	}
	*offset += consumed
}

// scanAgyTail is the turn-end-only shim over scanAgyLines: it fires onMarker once
// per Stop marker. Kept for the focused Stop-marker tests.
func scanAgyTail(path string, offset *int64, onMarker func()) {
	scanAgyLines(path, offset, func(line string) {
		if strings.Contains(line, agyStopMarker) {
			onMarker()
		}
	})
}

// agyStopMessageFor builds the completion announcement, naming the tmux window
// the agy process lives in: "少爺，視窗X面板Y的 Antigravity CLI 完成了". It finds
// the agy PID holding logPath open (lsof), reads that process's own TMUX socket
// + TMUX_PANE (so it works regardless of which tmux server agy runs under), and
// queries the pane's window/pane index. Falls back to a generic phrase if any
// step fails (agy already exited, not under tmux, …).
func agyStopMessageFor(logPath string) string {
	pid := pidHoldingFile(logPath)
	if pid == "" {
		return agyStopFallback
	}
	socket, pane := tmuxEnvOfPID(pid)
	if pane == "" {
		return agyStopFallback
	}
	loc := tmuxPaneCoord(socket, pane)
	if loc == "" {
		return agyStopFallback
	}
	return "少爺，" + loc + "的 Antigravity CLI 完成了"
}

// pidHoldingFile returns the PID with logPath open (via lsof -t), or "".
func pidHoldingFile(logPath string) string {
	out, err := exec.Command("/usr/sbin/lsof", "-t", logPath).Output()
	if err != nil {
		return ""
	}
	fields := strings.Fields(string(out))
	if len(fields) == 0 {
		return ""
	}
	return fields[len(fields)-1] // newest holder if more than one
}

// tmuxEnvOfPID reads TMUX (socket path) and TMUX_PANE from pid's environment via
// `ps eww`. Returns ("", "") if the process isn't under tmux.
func tmuxEnvOfPID(pid string) (socket, pane string) {
	out, err := exec.Command("/bin/ps", "eww", "-p", pid).Output()
	if err != nil {
		return "", ""
	}
	for _, tok := range strings.Fields(string(out)) {
		if v, ok := strings.CutPrefix(tok, "TMUX="); ok {
			// TMUX=/path/to/socket,<server-pid>,<session> → keep socket only.
			if i := strings.IndexByte(v, ','); i >= 0 {
				v = v[:i]
			}
			socket = v
		} else if v, ok := strings.CutPrefix(tok, "TMUX_PANE="); ok {
			pane = v
		}
	}
	return socket, pane
}

// tmuxPaneCoord asks the tmux server on socket for "視窗X面板Y" of pane. socket
// may be "" (default server). Returns "" on any error.
func tmuxPaneCoord(socket, pane string) string {
	args := []string{}
	if socket != "" {
		args = append(args, "-S", socket)
	}
	args = append(args, "display-message", "-t", pane, "-p", "視窗#{window_index}面板#{pane_index}")
	out, err := exec.Command("tmux", args...).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}
