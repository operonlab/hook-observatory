package voicenotify

// hermeswatcher.go — polls hermes's SQLite state.db (~/.hermes/state.db) and
// maintains the busy-window log dimension of the global AI-agent registry.
// hermes emits no hook-based turn signals (its presence dimension is only
// on/off), so its busy/idle turns are reconstructed from the messages table.
//
// Turn state machine, applied to each new message row in ascending id order:
//
//	role=user                          → turn START for that session → writeLogBusy
//	role=assistant, finish_reason=stop → turn END   for that session → deleteLogBusy
//	otherwise (role=tool, or assistant with tool_calls / NULL finish_reason)
//	                                   → mid-turn → writeLogBusy (refresh ts)
//
// Cold start: the poller first reads MAX(id) as a baseline and NEVER replays
// history — state.db holds weeks-old turns whose replay would fire phantom busy
// entries. Only rows appended after startup are followed.
//
// DB access is a read-only sqlite3 CLI shell-out (`/usr/bin/sqlite3 -readonly`),
// not a Go SQLite driver: the query is trivial and read-only, and hermes's WAL
// mode lets a -readonly reader run concurrently with hermes's writes without
// contending for the write lock. Kept out of go.mod on purpose (no cgo/driver).

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	hermesPollInterval = 2 * time.Second // tail cadence — turn granularity, not sub-second
	cliHermes          = "hermes"        // registry "cli" tag; hermes is not a hook dialect
)

// hermesDBPath resolves ~/.hermes/state.db (or "" if the home dir is unknown).
func hermesDBPath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".hermes", "state.db")
}

// hermesBusyPath returns the registry path for a hermes session's busy entry:
// hermes-<tail8(session_id)>.json, one entry per session.
//
// tail8 (not the first 8 chars) is deliberate: a hermes CLI session id is
// "YYYYMMDD_HHMMSS_<hash>", whose first 8 chars are just the date — same-day
// sessions would collide onto one file and cross-contaminate their busy/idle
// signals. The entropy lives in the tail for both the CLI form and the UUID
// (acp) form, matching the codex/agy tail8 convention.
func hermesBusyPath(sessionID string) string {
	return filepath.Join(logRegistryDir, cliHermes+"-"+tail8(sessionID)+".json")
}

// hermesSQLite runs a read-only query against state.db and returns stdout. A var
// so tests stub it instead of shelling out. Returns ("", err) on any failure.
var hermesSQLite = func(dbPath, query string) (string, error) {
	out, err := exec.Command("/usr/bin/sqlite3", "-readonly", dbPath, query).Output()
	if err != nil {
		return "", err
	}
	return string(out), nil
}

// hermesMaxID reads the current MAX(messages.id) — the cold-start baseline.
// Returns an error (not a silent 0) so the caller can distinguish "empty table"
// (0, nil) from "query failed" (0, err) and never take a bogus baseline.
func hermesMaxID(dbPath string) (int64, error) {
	out, err := hermesSQLite(dbPath, "SELECT COALESCE(MAX(id),0) FROM messages")
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(strings.TrimSpace(out), 10, 64)
}

// hermesRow is one message row relevant to the turn state machine.
type hermesRow struct {
	id           int64
	sessionID    string
	role         string
	finishReason string
}

// hermesFetchRows returns messages with id > afterID in ascending id order.
// afterID is a strconv-formatted int, so the query is injection-safe.
func hermesFetchRows(dbPath string, afterID int64) []hermesRow {
	q := "SELECT id, session_id, role, IFNULL(finish_reason,'') FROM messages WHERE id > " +
		strconv.FormatInt(afterID, 10) + " ORDER BY id"
	out, err := hermesSQLite(dbPath, q)
	if err != nil {
		return nil
	}
	return parseHermesRows(out)
}

// parseHermesRows parses sqlite3's default pipe-separated output (one row per
// line, fields id|session_id|role|finish_reason) into rows, skipping malformed
// lines. The selected columns are simple tokens with no embedded pipe/newline.
func parseHermesRows(out string) []hermesRow {
	var rows []hermesRow
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimRight(line, "\r")
		if line == "" {
			continue
		}
		f := strings.SplitN(line, "|", 4)
		if len(f) < 4 {
			continue
		}
		id, err := strconv.ParseInt(f[0], 10, 64)
		if err != nil {
			continue
		}
		rows = append(rows, hermesRow{id: id, sessionID: f[1], role: f[2], finishReason: f[3]})
	}
	return rows
}

// applyHermesRow advances the turn state machine for one message row.
func applyHermesRow(r hermesRow) {
	if r.sessionID == "" {
		return
	}
	path := hermesBusyPath(r.sessionID)
	switch {
	case r.role == "user":
		writeLogBusy(path, cliHermes, r.sessionID) // turn start
	case r.role == "assistant" && r.finishReason == "stop":
		deleteLogBusy(path) // turn end
	default:
		// role=tool, or assistant mid-stream (tool_calls / NULL): still in the
		// turn — keep the busy entry and refresh its timestamp.
		writeLogBusy(path, cliHermes, r.sessionID)
	}
}

// hermesPoller holds the tail state across poll cycles. Extracted from the loop
// so a single poll step is unit-testable without running the infinite loop.
type hermesPoller struct {
	dbPath string
	lastID int64 // -1 until the cold-start baseline is taken
}

// step runs one poll cycle. Fail-open throughout: any error path leaves state
// untouched and simply retries next cycle, so a transient sqlite3 failure never
// replays history or emits a false signal.
func (p *hermesPoller) step() {
	if _, err := os.Stat(p.dbPath); err != nil {
		// DB absent (hermes not installed / not yet initialized). Drop the
		// baseline so a later fresh DB re-baselines instead of replaying it.
		p.lastID = -1
		return
	}
	if p.lastID < 0 {
		base, err := hermesMaxID(p.dbPath)
		if err != nil {
			return // baseline not taken yet — never replay
		}
		p.lastID = base
		return
	}
	for _, r := range hermesFetchRows(p.dbPath, p.lastID) {
		applyHermesRow(r)
		if r.id > p.lastID {
			p.lastID = r.id
		}
	}
}

// hermesWatchLoop polls state.db forever, driving the turn state machine off
// newly-appended rows. Silently no-ops when the home dir is unknown.
func hermesWatchLoop() {
	p := &hermesPoller{dbPath: hermesDBPath(), lastID: -1}
	if p.dbPath == "" {
		return
	}
	for {
		p.step()
		sleep(hermesPollInterval)
	}
}
