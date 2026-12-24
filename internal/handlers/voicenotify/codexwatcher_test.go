package voicenotify

import (
	"os"
	"path/filepath"
	"testing"
)

// Real rollout lines captured from
// ~/.codex/sessions/2026/07/06/rollout-...-019f37ef-beff-7873-b0b6-8bf8fd974418.jsonl.
const (
	realCodexTaskStarted  = `{"timestamp":"2026-07-06T14:58:07.028Z","type":"event_msg","payload":{"type":"task_started","turn_id":"019f37ef-c00b-79d2-8969-fbad10c958c9","started_at":1783349886,"model_context_window":258400,"collaboration_mode_kind":"default"}}`
	realCodexTaskComplete = `{"timestamp":"2026-07-06T14:58:12.825Z","type":"event_msg","payload":{"type":"task_complete","turn_id":"019f37ef-c00b-79d2-8969-fbad10c958c9","last_agent_message":"hi","completed_at":1783349892,"duration_ms":5829}}`
	realCodexUserMessage  = `{"timestamp":"2026-07-06T14:58:07.030Z","type":"event_msg","payload":{"type":"user_message","message":"hi"}}`
	realCodexResponseItem = `{"timestamp":"2026-07-06T14:58:11.000Z","type":"response_item","payload":{"type":"message","role":"assistant"}}`
	realCodexSessionMeta  = `{"timestamp":"2026-07-06T14:58:07.026Z","type":"session_meta","payload":{"session_id":"019f37ef-beff-7873-b0b6-8bf8fd974418"}}`

	realCodexUUID     = "019f37ef-beff-7873-b0b6-8bf8fd974418"
	realCodexFileName = "rollout-2026-07-06T22-58-06-019f37ef-beff-7873-b0b6-8bf8fd974418.jsonl"
)

func TestCodexUUIDFromPath(t *testing.T) {
	cases := map[string]string{
		"/x/y/" + realCodexFileName: realCodexUUID,
		realCodexFileName:           realCodexUUID,
		"rollout-broken.jsonl":      "",
		"not-a-rollout.txt":         "",
	}
	for in, want := range cases {
		if got := codexUUIDFromPath(in); got != want {
			t.Errorf("codexUUIDFromPath(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCodexBusyPath_NoDedupUsesLogKey(t *testing.T) {
	dir := withTempRegistry(t)
	got := codexBusyPath(realCodexUUID)
	want := filepath.Join(dir, "codex-log-"+tail8(realCodexUUID)+".json")
	if got != want {
		t.Errorf("codexBusyPath = %s, want %s", got, want)
	}
}

func TestCodexBusyPath_FoldsOntoHookEntry(t *testing.T) {
	dir := withTempRegistry(t)
	hookPath := filepath.Join(dir, "codex-019f37ef.json")
	if err := os.WriteFile(hookPath,
		[]byte(`{"v":1,"cli":"codex","state":"idle","session_id":"`+realCodexUUID+`"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := codexBusyPath(realCodexUUID); got != hookPath {
		t.Errorf("codexBusyPath should fold onto %s, got %s", hookPath, got)
	}
}

func TestHandleCodexLine(t *testing.T) {
	dir := withTempRegistry(t)
	busyPath := filepath.Join(dir, "codex-log-"+tail8(realCodexUUID)+".json")

	// Non-turn lines are inert.
	for _, inert := range []string{realCodexUserMessage, realCodexResponseItem, realCodexSessionMeta, "", "   ", "not json {"} {
		handleCodexLine(inert, realCodexUUID)
		if _, err := os.Stat(busyPath); !os.IsNotExist(err) {
			t.Fatalf("inert line %q wrote a busy entry", inert)
		}
	}

	// task_started opens the busy window.
	handleCodexLine(realCodexTaskStarted, realCodexUUID)
	rec := readRec(t, busyPath)
	if rec["state"] != "busy" || rec["cli"] != "codex" || rec["session_id"] != realCodexUUID {
		t.Fatalf("task_started produced wrong record: %v", rec)
	}

	// task_complete closes it (entry deleted, busy-window-only).
	handleCodexLine(realCodexTaskComplete, realCodexUUID)
	if _, err := os.Stat(busyPath); !os.IsNotExist(err) {
		t.Fatalf("task_complete should delete busy entry, stat err=%v", err)
	}
}

// TestScanCodexTail_ReplayNetsCorrect verifies a fresh file read from offset 0:
// a completed turn nets to no entry; a trailing unmatched task_started nets to
// busy; and a partial final line is not consumed.
func TestScanCodexTail_ReplayNetsCorrect(t *testing.T) {
	dir := withTempRegistry(t)
	busyPath := filepath.Join(dir, "codex-log-"+tail8(realCodexUUID)+".json")

	// Completed turn: started + complete → nets to deleted.
	content := realCodexSessionMeta + "\n" + realCodexTaskStarted + "\n" + realCodexUserMessage + "\n" + realCodexTaskComplete + "\n"
	p := filepath.Join(t.TempDir(), realCodexFileName)
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	tr := &codexTracked{offset: 0, uuid: codexUUIDFromPath(p)}
	scanCodexTail(p, tr)
	if _, err := os.Stat(busyPath); !os.IsNotExist(err) {
		t.Errorf("completed turn should net to no busy entry")
	}
	fi, _ := os.Stat(p)
	if tr.offset != fi.Size() {
		t.Errorf("offset should advance to EOF %d, got %d", fi.Size(), tr.offset)
	}

	// Append an in-flight turn WITH a partial (newline-less) trailing line.
	f, _ := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0o644)
	f.WriteString(realCodexTaskStarted + "\n" + `{"type":"event_msg","payload":{"type":"token_c`) // partial
	f.Close()
	scanCodexTail(p, tr)
	rec := readRec(t, busyPath) // unmatched task_started ⇒ busy
	if rec["state"] != "busy" {
		t.Errorf("in-flight turn should be busy, got %v", rec["state"])
	}
	// The partial trailing line must be left unconsumed for the next pass.
	fi2, _ := os.Stat(p)
	if tr.offset >= fi2.Size() {
		t.Errorf("partial trailing line must not be consumed: offset %d, size %d", tr.offset, fi2.Size())
	}
}

// stubPIDAlive swaps logPIDAlive for the duration of a test.
func stubPIDAlive(t *testing.T, alive bool) {
	t.Helper()
	prev := logPIDAlive
	logPIDAlive = func(int) bool { return alive }
	t.Cleanup(func() { logPIDAlive = prev })
}

// TestHandleCodexLine_DefersToLiveHookEntry reproduces the 2026-07-13
// double-count: codex hooks write a pid-keyed entry with an EMPTY session_id,
// so the session fold can't fire; task_started must then defer to the hook
// layer (write nothing) and clear any stale log record from before the gate.
func TestHandleCodexLine_DefersToLiveHookEntry(t *testing.T) {
	dir := withTempRegistry(t)
	hookPath := filepath.Join(dir, "codex-29420.json")
	if err := os.WriteFile(hookPath,
		[]byte(`{"v":1,"cli":"codex","state":"busy","pid":29420,"session_id":""}`), 0o644); err != nil {
		t.Fatal(err)
	}
	stubPIDAlive(t, true)
	busyPath := filepath.Join(dir, "codex-log-"+tail8(realCodexUUID)+".json")
	if err := os.WriteFile(busyPath, []byte(`{"v":1,"cli":"codex","state":"busy"}`), 0o644); err != nil {
		t.Fatal(err) // stale pre-gate record — task_started must clear it
	}

	handleCodexLine(realCodexTaskStarted, realCodexUUID)

	if _, err := os.Stat(busyPath); !os.IsNotExist(err) {
		t.Fatalf("live hook entry present: log layer must defer, stat err=%v", err)
	}
	if _, err := os.Stat(hookPath); err != nil {
		t.Fatalf("hook-owned entry must be untouched: %v", err)
	}
}

// TestHandleCodexLine_WritesWhenHookEntryDead: a dead hook entry (stale file,
// pid gone) must not suppress the log layer — hook-less setups and crashed
// hook writers still get busy tracking.
func TestHandleCodexLine_WritesWhenHookEntryDead(t *testing.T) {
	dir := withTempRegistry(t)
	if err := os.WriteFile(filepath.Join(dir, "codex-11111.json"),
		[]byte(`{"v":1,"cli":"codex","state":"busy","pid":11111,"session_id":""}`), 0o644); err != nil {
		t.Fatal(err)
	}
	stubPIDAlive(t, false)
	busyPath := filepath.Join(dir, "codex-log-"+tail8(realCodexUUID)+".json")

	handleCodexLine(realCodexTaskStarted, realCodexUUID)

	rec := readRec(t, busyPath)
	if rec["state"] != "busy" {
		t.Fatalf("dead hook entry must not suppress the log layer: %v", rec)
	}
}

// TestSweepDeadCodexSessions reproduces the 2026-07-10 phantom-busy incident:
// a tmux crash killed the codex CLI mid-turn, replay reconstructed "busy" from
// the unmatched task_started, and the entry never GC'd. With no live CLI the
// sweep must clear every tracked session's busy entry — and must not touch
// entries while a CLI is still alive.
func TestSweepDeadCodexSessions(t *testing.T) {
	dir := withTempRegistry(t)
	stubPIDResolver(t, 999) // a codex CLI is alive
	busyPath := filepath.Join(dir, "codex-log-"+tail8(realCodexUUID)+".json")
	writeLogBusy(busyPath, cliCodex, realCodexUUID)
	tracked := map[string]*codexTracked{"/x/" + realCodexFileName: {uuid: realCodexUUID}}

	sweepDeadCodexSessions(tracked)
	if _, err := os.Stat(busyPath); err != nil {
		t.Fatalf("sweep deleted a live CLI's busy entry: %v", err)
	}

	stubPIDResolver(t, 0) // every codex CLI is gone
	sweepDeadCodexSessions(tracked)
	if _, err := os.Stat(busyPath); !os.IsNotExist(err) {
		t.Fatalf("sweep should delete the phantom busy entry, stat err=%v", err)
	}
}
