package voicenotify

// logregistry.go — the busy-window log dimension of the global AI-agent
// registry under /tmp/ai-agents/. It mirrors internal/handlers/agent_registry.go's
// file layout and atomic tmp+rename write, but the log dimension is
// busy-window-ONLY: an entry exists solely while a turn is in flight and is
// DELETED (never set to "idle") when the turn ends. The record's pid is the
// REAL CLI process when resolvable (pgrep -n): that lets the presence
// overlay's pid-dedup fold the ps card into this record (no double shadow)
// and binds the record's GC lifetime to the actual agent. When the CLI pid is
// unresolvable there is NO fallback — the record is skipped (a warn is logged)
// rather than bound to the watcher's own pid. The hermes watcher runs under a
// launchd KeepAlive supervisor that never dies, so a watcher-pid record could
// never be reaped by kill-0 GC and would linger as a permanent ghost
// (hermes-3_bc728d.json pid 29098). Prefer a missing entry over a fabricated one.
//
// This code duplicates ~15 lines of agent_registry.go's atomic writer rather
// than calling it: internal/handlers imports this package (voicenotify), so
// importing handlers back here would be a cycle. The write shape is kept
// identical on purpose (same /tmp/ai-agents record schema).

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// logRegistryDir is a var (not const) so tests redirect writes to a temp dir.
var logRegistryDir = "/tmp/ai-agents"

// listCodexProcs maps pid→argv for every comm=="codex" process. A var so
// tests inject fixtures instead of shelling out.
var listCodexProcs = func() map[int]string {
	out, err := exec.Command("pgrep", "-x", "codex").Output()
	if err != nil {
		return nil
	}
	procs := map[int]string{}
	for f := range strings.FieldsSeq(string(out)) {
		pid, err := strconv.Atoi(f)
		if err != nil || pid <= 0 {
			continue
		}
		argv, err := exec.Command("ps", "-o", "command=", "-p", f).Output()
		if err != nil {
			continue
		}
		procs[pid] = strings.TrimSpace(string(argv))
	}
	return procs
}

// logCLIPIDResolver resolves the live pid of the CLI a busy record describes.
// pgrep -n = newest matching process. A var so tests inject a stub instead of
// shelling out. Returns 0 when unresolvable.
var logCLIPIDResolver = func(cli string) int {
	var argsets [][]string
	switch cli {
	case "agy":
		argsets = [][]string{{"-n", "-x", "agy"}}
	case "codex":
		// GUI app bundles ship helpers sharing comm "codex" (argv
		// "…/Resources/codex app-server", "…/ChatGPT.app/…/codex sandbox").
		// They are long-lived, so both failure modes bind the record to an
		// always-alive GUI pid: with no real CLI left kill-0 GC never fires
		// (2026-07-10), and with a real CLI present the "newest≈highest pid"
		// pick can still land on the GUI helper (2026-07-13, sandbox pid won).
		// Filter any .app-bundle argv — same denylist as ai-agent-report.sh's
		// write gate — and pick the newest true CLI.
		best := 0
		for pid, argv := range listCodexProcs() {
			if strings.Contains(argv, "app-server") || strings.Contains(argv, ".app/Contents/") {
				continue
			}
			if pid > best { // ponytail: newest≈highest pid; revisit if pid wrap-around ever bites
				best = pid
			}
		}
		if best > 0 {
			return best
		}
		// versioned binary (codex-aarch64-…) via -f fallback
		argsets = [][]string{{"-n", "-f", "codex-aarch64-"}}
	case "hermes":
		// hermes's main entry is run_agent.py; match the full argv via -f.
		argsets = [][]string{{"-n", "-f", "run_agent.py"}}
	default:
		return 0
	}
	for _, args := range argsets {
		out, err := exec.Command("pgrep", args...).Output()
		if err != nil {
			continue
		}
		if pid, err := strconv.Atoi(strings.TrimSpace(string(out))); err == nil && pid > 0 {
			return pid
		}
	}
	return 0
}

// logPIDAlive reports pid liveness with kill-0 semantics (EPERM = alive but
// not ours). A var so tests stub liveness without real processes.
var logPIDAlive = func(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// hookOwnsLiveCodex reports whether the hook layer already tracks a live codex
// CLI: any codex-*.json NOT written by this log layer (codex-log-* prefix)
// whose pid is alive. Codex hook entries (ai-agent-report.sh) are pid-keyed
// with an EMPTY session_id — the hook layer never learns the rollout uuid —
// so codexBusyPath's session fold can never fire against them; without a gate
// the same CLI turn gets a second, session-keyed busy record and the deck
// double-counts one agent (2026-07-13: codex-29420.json + codex-log-c25d8867).
func hookOwnsLiveCodex() bool {
	matches, err := filepath.Glob(filepath.Join(logRegistryDir, cliCodex+"-*.json"))
	if err != nil {
		return false
	}
	for _, m := range matches {
		if strings.HasPrefix(filepath.Base(m), cliCodex+"-log-") {
			continue
		}
		b, err := os.ReadFile(m)
		if err != nil {
			continue
		}
		var rec struct {
			PID int `json:"pid"`
		}
		if json.Unmarshal(b, &rec) != nil {
			continue
		}
		if logPIDAlive(rec.PID) {
			return true
		}
	}
	return false
}

// logRegistryWarn records that a busy write was skipped for lack of a resolvable
// CLI pid. A var so tests observe the skip without touching the debug log file;
// production routes it to the gated debug log.
var logRegistryWarn = func(cli string) {
	debugLog("logbusy", cli, "skip-no-pid",
		"unresolvable CLI pid; skipped busy write (watcher-pid fallback would leave a permanent ghost)", "")
}

// writeLogBusy atomically writes a "busy" registry record at path. Best-effort:
// any error aborts silently (this is a downstream observer, never load-bearing).
func writeLogBusy(path, cli, sessionID string) {
	pid := logCLIPIDResolver(cli)
	if pid <= 0 {
		// No resolvable CLI pid: skip rather than bind to the watcher's own pid.
		// A KeepAlive watcher never dies, so a watcher-pid record could never be
		// kill-0-GC'd and would become a permanent ghost — prefer a missing entry.
		logRegistryWarn(cli)
		return
	}

	if err := os.MkdirAll(logRegistryDir, 0o755); err != nil {
		return
	}

	host, _ := os.Hostname()
	if i := strings.IndexByte(host, '.'); i > 0 {
		host = host[:i] // hostname -s: strip domain suffix
	}

	rec := map[string]any{
		"v":          1,
		"cli":        cli,
		"state":      "busy",
		"pid":        pid,
		"tmux_pane":  "", // log layer can't resolve the pane
		"session_id": sessionID,
		"host":       host,
		"ts":         time.Now().Unix(),
	}
	data, err := json.Marshal(rec)
	if err != nil {
		return
	}

	tmp, err := os.CreateTemp(logRegistryDir, ".tmp-*")
	if err != nil {
		return
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return
	}
	tmp.Close()
	_ = os.Chmod(tmpName, 0o644) // CreateTemp defaults to 0600; registry wants 0644
	if err := os.Rename(tmpName, path); err != nil {
		os.Remove(tmpName)
	}
}

// deleteLogBusy removes a busy record (turn ended). Absent file is not an error.
func deleteLogBusy(path string) {
	_ = os.Remove(path)
}

// tail8 returns the last 8 chars of s (or all of s if shorter). Used to derive
// short, stable registry keys from log-file stems and session UUIDs.
func tail8(s string) string {
	if len(s) <= 8 {
		return s
	}
	return s[len(s)-8:]
}

// findRegistryFileBySession scans /tmp/ai-agents/<cli>-*.json for a record whose
// "session_id" equals sid, returning its path (or "" if none). Used by the codex
// tailer to fold a log entry into an existing hook-written entry for the same
// session instead of double-counting it under a separate codex-log-* file.
func findRegistryFileBySession(cli, sid string) string {
	if sid == "" {
		return ""
	}
	matches, err := filepath.Glob(filepath.Join(logRegistryDir, cli+"-*.json"))
	if err != nil {
		return ""
	}
	for _, m := range matches {
		b, err := os.ReadFile(m)
		if err != nil {
			continue
		}
		var rec map[string]any
		if json.Unmarshal(b, &rec) != nil {
			continue
		}
		if s, _ := rec["session_id"].(string); s == sid {
			return m
		}
	}
	return ""
}
