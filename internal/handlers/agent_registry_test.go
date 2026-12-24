package handlers

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/joneshong/hook-observatory/internal/core"
)

// withRegistryDir points agentRegistryDir at a fresh temp dir for the duration
// of a test and restores the original afterwards.
func withRegistryDir(t *testing.T) string {
	t.Helper()
	orig := agentRegistryDir
	dir := t.TempDir()
	agentRegistryDir = dir
	t.Cleanup(func() { agentRegistryDir = orig })
	return dir
}

// readRecord unmarshals the single expected registry file for a session_id.
func readRecord(t *testing.T, dir, cli, sid string) map[string]any {
	t.Helper()
	path := filepath.Join(dir, cli+"-"+agentRegistryKey(sid)+".json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("expected registry file %s: %v", path, err)
	}
	var rec map[string]any
	if err := json.Unmarshal(data, &rec); err != nil {
		t.Fatalf("registry file is not valid JSON: %v", err)
	}
	return rec
}

func TestAgentRegistryStateTransitions(t *testing.T) {
	cases := []struct {
		name      string
		event     string
		raw       string
		wantState string
	}{
		{"prompt->busy", "UserPromptSubmit",
			`{"hook_event_name":"UserPromptSubmit","session_id":"sess1234abcd","prompt":"hi"}`, "busy"},
		{"permission-request->waiting-approval", "PermissionRequest",
			`{"hook_event_name":"PermissionRequest","session_id":"sess1234abcd","tool_name":"Bash"}`, "waiting-approval"},
		{"permission-notification->waiting-approval", "Notification",
			`{"hook_event_name":"Notification","session_id":"sess1234abcd","message":"Claude needs your permission to use Bash"}`, "waiting-approval"},
		{"stop->idle", "Stop",
			`{"hook_event_name":"Stop","session_id":"sess1234abcd"}`, "idle"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := withRegistryDir(t)
			res := agentRegistryHandle(tc.event, "", nil, tc.raw)
			if res.IsBlock() {
				t.Fatalf("handler must never block, got: %q", res.Reason)
			}
			rec := readRecord(t, dir, "claude", "sess1234abcd")
			if rec["state"] != tc.wantState {
				t.Errorf("state = %v, want %v", rec["state"], tc.wantState)
			}
			if rec["cli"] != "claude" {
				t.Errorf("cli = %v, want claude", rec["cli"])
			}
			if rec["v"].(float64) != 1 {
				t.Errorf("v = %v, want 1", rec["v"])
			}
			if rec["session_id"] != "sess1234abcd" {
				t.Errorf("session_id = %v", rec["session_id"])
			}
			if rec["pid"].(float64) <= 0 {
				t.Errorf("pid = %v, want > 0", rec["pid"])
			}
			if rec["host"] == "" {
				t.Errorf("host must be non-empty")
			}
			if _, ok := rec["ts"].(float64); !ok {
				t.Errorf("ts missing/not a number: %v", rec["ts"])
			}
			if _, ok := rec["tmux_pane"]; !ok {
				t.Errorf("tmux_pane field must be present (empty string allowed)")
			}
		})
	}
}

func TestAgentRegistryIdleNotificationSkipped(t *testing.T) {
	// The idle "waiting for your input" reminder is not a permission block and
	// must not create/overwrite a registry entry.
	dir := withRegistryDir(t)
	agentRegistryHandle("Notification", "", nil,
		`{"hook_event_name":"Notification","session_id":"idle5678wxyz","message":"Claude is waiting for your input"}`)
	path := filepath.Join(dir, "claude-"+agentRegistryKey("idle5678wxyz")+".json")
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("idle waiting Notification must not write a file, but %s exists", path)
	}
}

func TestAgentRegistrySessionEndDeletes(t *testing.T) {
	// Through the dispatcher: Claude Code's SessionEnd must reach the registry
	// (and delete) rather than write idle.
	dir := withRegistryDir(t)
	core.Reset()
	t.Cleanup(core.Reset)
	RegisterAgentRegistry()
	sid := "endme123def456"

	// Seed a live entry.
	agentRegistryHandle("UserPromptSubmit", "", nil,
		`{"hook_event_name":"UserPromptSubmit","session_id":"`+sid+`"}`)
	path := filepath.Join(dir, "claude-"+agentRegistryKey(sid)+".json")
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("seed entry should exist: %v", err)
	}

	core.Dispatch("SessionEnd", `{"hook_event_name":"SessionEnd","session_id":"`+sid+`"}`)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("SessionEnd must delete %s", path)
	}
}

func TestAgentRegistrySessionEndKeepsLiveForeignOwner(t *testing.T) {
	// A duplicate process exiting must not delete an entry owned by another
	// LIVE process (2026-07-11 orphan-clone incident: watchdog clone-restore
	// spawned same-sid orphans; their SessionEnd erased the live agents'
	// entries). pid 1 (launchd) is always alive and never equals our PPID.
	dir := withRegistryDir(t)
	sid := "dupinc12345678"
	path := filepath.Join(dir, "claude-"+agentRegistryKey(sid)+".json")
	seed := `{"v":1,"cli":"claude","state":"busy","pid":1,"tmux_pane":"%9","session_id":"` + sid + `","host":"h","ts":1}`
	if err := os.WriteFile(path, []byte(seed), 0o644); err != nil {
		t.Fatal(err)
	}
	agentRegistryHandle("SessionEnd", "", nil,
		`{"hook_event_name":"SessionEnd","session_id":"`+sid+`"}`)
	if _, err := os.Stat(path); err != nil {
		t.Errorf("SessionEnd from a non-owner must keep the live owner's entry: %v", err)
	}
}

func TestAgentRegistrySessionEndDeletesDeadForeignOwner(t *testing.T) {
	// An entry whose recorded pid is dead is wreckage — SessionEnd may clean it
	// up even though the pid differs from ours.
	dir := withRegistryDir(t)
	sid := "deadown1234567"
	cmd := exec.Command("true")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	deadPid := cmd.Process.Pid
	path := filepath.Join(dir, "claude-"+agentRegistryKey(sid)+".json")
	seed := fmt.Sprintf(`{"v":1,"cli":"claude","state":"idle","pid":%d,"tmux_pane":"","session_id":"%s","host":"h","ts":1}`, deadPid, sid)
	if err := os.WriteFile(path, []byte(seed), 0o644); err != nil {
		t.Fatal(err)
	}
	agentRegistryHandle("SessionEnd", "", nil,
		`{"hook_event_name":"SessionEnd","session_id":"`+sid+`"}`)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("SessionEnd must delete an entry owned by a dead pid, but %s survives", path)
	}
}

func TestAgentRegistryKeyDerivation(t *testing.T) {
	ppid := "pid" + strconv.Itoa(os.Getppid())
	cases := []struct {
		sid  string
		want string
	}{
		{"0123456789abcdef", "01234567"}, // first 8 of a long session_id
		{"abcd", "abcd"},                 // short session_id used whole
		{"", ppid},                       // no session_id → PPID
	}
	for _, tc := range cases {
		if got := agentRegistryKey(tc.sid); got != tc.want {
			t.Errorf("agentRegistryKey(%q) = %q, want %q", tc.sid, got, tc.want)
		}
	}
}

func TestAgentRegistryAtomicNoTempLeak(t *testing.T) {
	// The atomic tmp+rename write must leave exactly one .json and no .tmp-* leak.
	dir := withRegistryDir(t)
	agentRegistryHandle("Stop", "", nil,
		`{"hook_event_name":"Stop","session_id":"leakcheck9999"}`)

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("readdir: %v", err)
	}
	var jsons, temps int
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".json") {
			jsons++
		}
		if strings.HasPrefix(e.Name(), ".tmp-") {
			temps++
		}
	}
	if jsons != 1 {
		t.Errorf("expected exactly 1 .json file, got %d", jsons)
	}
	if temps != 0 {
		t.Errorf("expected no leaked temp files, got %d", temps)
	}
}

func TestAgentRegistryNeverBlocks(t *testing.T) {
	withRegistryDir(t)
	for _, ev := range []string{"UserPromptSubmit", "PermissionRequest", "PostToolUse", "Notification", "Stop"} {
		res := agentRegistryHandle(ev, "", nil,
			`{"hook_event_name":"`+ev+`","session_id":"noblock00001"}`)
		if res.IsBlock() {
			t.Errorf("event %s must never block, got: %q", ev, res.Reason)
		}
	}
}

func TestAgentRegistryCLIDefaultsClaude(t *testing.T) {
	// With no --dialect flag in os.Args (test binary), CLI resolves to claude.
	if got := agentRegistryCLI(); got != "claude" {
		t.Errorf("agentRegistryCLI() = %q, want claude (no --dialect flag)", got)
	}
}

func TestAgentRegistryTmuxPanePreserved(t *testing.T) {
	// B1: a later event whose env lacks TMUX_PANE must not stomp the pane recorded
	// by an earlier event of the SAME session (headless_env strips TMUX_PANE for
	// `claude -p` children; a non-tmux spawn simply never had it).
	dir := withRegistryDir(t)
	sid := "panekeep123456"

	t.Setenv("TMUX_PANE", "%7")
	agentRegistryHandle("UserPromptSubmit", "", nil,
		`{"hook_event_name":"UserPromptSubmit","session_id":"`+sid+`"}`)
	if got := readRecord(t, dir, "claude", sid)["tmux_pane"]; got != "%7" {
		t.Fatalf("seed tmux_pane = %v, want %%7", got)
	}

	t.Setenv("TMUX_PANE", "")
	agentRegistryHandle("Stop", "", nil,
		`{"hook_event_name":"Stop","session_id":"`+sid+`"}`)
	rec := readRecord(t, dir, "claude", sid)
	if rec["tmux_pane"] != "%7" {
		t.Errorf("tmux_pane = %v, want %%7 preserved", rec["tmux_pane"])
	}
	if rec["state"] != "idle" {
		t.Errorf("state = %v, want idle (the update still applies)", rec["state"])
	}
}

func TestAgentRegistryTmuxPaneCurrentWins(t *testing.T) {
	// Preservation must not clobber a valid current pane: when the event supplies a
	// non-empty TMUX_PANE, that value wins over the prior file's (pane can move).
	dir := withRegistryDir(t)
	sid := "panemove123456"

	t.Setenv("TMUX_PANE", "%7")
	agentRegistryHandle("UserPromptSubmit", "", nil,
		`{"hook_event_name":"UserPromptSubmit","session_id":"`+sid+`"}`)
	t.Setenv("TMUX_PANE", "%8")
	agentRegistryHandle("Stop", "", nil,
		`{"hook_event_name":"Stop","session_id":"`+sid+`"}`)
	if got := readRecord(t, dir, "claude", sid)["tmux_pane"]; got != "%8" {
		t.Errorf("tmux_pane = %v, want %%8 (current event wins)", got)
	}
}

func TestAgentRegistryCwdWritten(t *testing.T) {
	// B2: every event records the hook process cwd for restore-side cd binding.
	dir := withRegistryDir(t)
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	agentRegistryHandle("UserPromptSubmit", "", nil,
		`{"hook_event_name":"UserPromptSubmit","session_id":"cwdwrite123456"}`)
	rec := readRecord(t, dir, "claude", "cwdwrite123456")
	if rec["cwd"] != wd {
		t.Errorf("cwd = %v, want %v", rec["cwd"], wd)
	}
}

func TestAgentRegistryCwdPreservedWhenGetwdFails(t *testing.T) {
	// B2 preservation: when the cwd can't be resolved (os.Getwd fails → ""), a
	// prior non-empty cwd on the same sid file must be reused, not overwritten
	// with "". Stub the getwd seam to force the failure deterministically.
	dir := withRegistryDir(t)
	t.Setenv("TMUX_PANE", "") // keep the pane assertion below deterministic
	origGetwd := agentRegistryGetwd
	agentRegistryGetwd = func() (string, error) { return "", os.ErrNotExist }
	t.Cleanup(func() { agentRegistryGetwd = origGetwd })

	sid := "cwdkeep1234567"
	path := filepath.Join(dir, "claude-"+agentRegistryKey(sid)+".json")
	seed := `{"v":1,"cli":"claude","state":"busy","pid":1,"tmux_pane":"%3","cwd":"/prior/work/dir","session_id":"` + sid + `","host":"h","ts":1}`
	if err := os.WriteFile(path, []byte(seed), 0o644); err != nil {
		t.Fatal(err)
	}

	agentRegistryHandle("Stop", "", nil,
		`{"hook_event_name":"Stop","session_id":"`+sid+`"}`)

	rec := readRecord(t, dir, "claude", sid)
	if rec["cwd"] != "/prior/work/dir" {
		t.Errorf("cwd = %v, want /prior/work/dir preserved", rec["cwd"])
	}
	if rec["tmux_pane"] != "%3" {
		t.Errorf("tmux_pane = %v, want %%3 preserved", rec["tmux_pane"])
	}
	if rec["state"] != "idle" {
		t.Errorf("state = %v, want idle (the update still applies)", rec["state"])
	}
}

func TestAgentRegistryCwdEmptyWhenNoPrior(t *testing.T) {
	// Fail-open: if the cwd can't be resolved and there is no prior file, the cwd
	// field is simply "" (the original overwrite behavior), never a hard failure.
	dir := withRegistryDir(t)
	origGetwd := agentRegistryGetwd
	agentRegistryGetwd = func() (string, error) { return "", os.ErrNotExist }
	t.Cleanup(func() { agentRegistryGetwd = origGetwd })

	agentRegistryHandle("UserPromptSubmit", "", nil,
		`{"hook_event_name":"UserPromptSubmit","session_id":"cwdnone1234567"}`)
	rec := readRecord(t, dir, "claude", "cwdnone1234567")
	if rec["cwd"] != "" {
		t.Errorf("cwd = %v, want empty string with no prior file", rec["cwd"])
	}
}

func TestAgentRegistryHeadlessMarkerSkipsAllEvents(t *testing.T) {
	// A headless `claude -p` child carries CLAUDE_HEADLESS_NO_REGISTRY=1
	// (llmsandbox.SilenceChildEnv). No event may create a registry file — a pane-less
	// entry the daemon can't dedup would be a phantom agent per spawn.
	dir := withRegistryDir(t)
	t.Setenv("CLAUDE_HEADLESS_NO_REGISTRY", "1")
	for _, ev := range []string{"UserPromptSubmit", "PermissionRequest", "PostToolUse", "Notification", "Stop"} {
		res := agentRegistryHandle(ev, "", nil,
			`{"hook_event_name":"`+ev+`","session_id":"headless00001"}`)
		if res.IsBlock() {
			t.Fatalf("event %s must never block, got: %q", ev, res.Reason)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("readdir: %v", err)
	}
	if len(entries) != 0 {
		t.Errorf("headless marker must suppress all registry writes, got %d entries", len(entries))
	}
}

func TestAgentRegistryMarkerNotOneStillRegisters(t *testing.T) {
	// Only the exact value "1" gates. Any other value behaves like an unmarked
	// (normal) agent and registers as usual — proving the guard did not alter the
	// baseline path.
	dir := withRegistryDir(t)
	t.Setenv("CLAUDE_HEADLESS_NO_REGISTRY", "0")
	agentRegistryHandle("UserPromptSubmit", "", nil,
		`{"hook_event_name":"UserPromptSubmit","session_id":"marked0notone"}`)
	rec := readRecord(t, dir, "claude", "marked0notone")
	if rec["state"] != "busy" {
		t.Errorf("state = %v, want busy (marker!=\"1\" must register normally)", rec["state"])
	}
}

func TestAgentRegistryPostToolUseClearsWaitingApproval(t *testing.T) {
	// PostToolUse is the clear-on-approval edge: it promotes waiting-approval →
	// busy (the tool ran ⇒ the human approved), and does nothing otherwise so a
	// per-tool-call PostToolUse doesn't churn the file or its ts.
	sid := "posttool123456"

	t.Run("waiting-approval->busy", func(t *testing.T) {
		dir := withRegistryDir(t)
		agentRegistryHandle("PermissionRequest", "", nil,
			`{"hook_event_name":"PermissionRequest","session_id":"`+sid+`","tool_name":"Bash"}`)
		if got := readRecord(t, dir, "claude", sid)["state"]; got != "waiting-approval" {
			t.Fatalf("seed state = %v, want waiting-approval", got)
		}
		agentRegistryHandle("PostToolUse", "", nil,
			`{"hook_event_name":"PostToolUse","session_id":"`+sid+`","tool_name":"Bash"}`)
		if got := readRecord(t, dir, "claude", sid)["state"]; got != "busy" {
			t.Errorf("state = %v, want busy (PostToolUse clears waiting-approval)", got)
		}
	})

	t.Run("busy stays busy without churn", func(t *testing.T) {
		dir := withRegistryDir(t)
		agentRegistryHandle("UserPromptSubmit", "", nil,
			`{"hook_event_name":"UserPromptSubmit","session_id":"`+sid+`"}`)
		path := filepath.Join(dir, "claude-"+agentRegistryKey(sid)+".json")
		before, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		// A PostToolUse while already busy must not rewrite the file (no ts churn).
		agentRegistryHandle("PostToolUse", "", nil,
			`{"hook_event_name":"PostToolUse","session_id":"`+sid+`","tool_name":"Bash"}`)
		rec := readRecord(t, dir, "claude", sid)
		if rec["state"] != "busy" {
			t.Errorf("state = %v, want busy (unchanged)", rec["state"])
		}
		if after, err := os.Stat(path); err == nil && !after.ModTime().Equal(before.ModTime()) {
			t.Errorf("PostToolUse rewrote the file while already busy (ts churn) — mtime moved")
		}
	})

	t.Run("no prior file -> no phantom entry", func(t *testing.T) {
		dir := withRegistryDir(t)
		agentRegistryHandle("PostToolUse", "", nil,
			`{"hook_event_name":"PostToolUse","session_id":"phantomtool99"}`)
		path := filepath.Join(dir, "claude-"+agentRegistryKey("phantomtool99")+".json")
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("PostToolUse with no prior file must not create %s", path)
		}
	})
}

func TestAgentRegistryNotificationOtherTypeIgnored(t *testing.T) {
	// Non-permission, non-idle notifications (auth_success / elicitation / …) are
	// not a coarse-state signal and must not overwrite the current state or create
	// a file. Here the agent is busy; an auth notification leaves it busy.
	dir := withRegistryDir(t)
	sid := "notifother1234"
	agentRegistryHandle("UserPromptSubmit", "", nil,
		`{"hook_event_name":"UserPromptSubmit","session_id":"`+sid+`"}`)
	agentRegistryHandle("Notification", "", nil,
		`{"hook_event_name":"Notification","session_id":"`+sid+`","message":"Authentication successful"}`)
	if got := readRecord(t, dir, "claude", sid)["state"]; got != "busy" {
		t.Errorf("state = %v, want busy (non-permission notification must not stomp)", got)
	}

	// And a non-permission notification with no prior file creates nothing.
	// (distinct 8-char key from sid above: "zzzother" vs "notifoth")
	agentRegistryHandle("Notification", "", nil,
		`{"hook_event_name":"Notification","session_id":"zzzother5678","message":"Authentication successful"}`)
	path := filepath.Join(dir, "claude-"+agentRegistryKey("zzzother5678")+".json")
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("non-permission notification must not create %s", path)
	}
}

func TestAgentRegistryWaitingApprovalSchemaCompat(t *testing.T) {
	// Old-reader compatibility: the waiting-approval record must still be a valid
	// schema-v1 file (all fields present, parseable JSON) so any consumer keyed on
	// the schema — including ones that only know busy/blocked/idle — can read it
	// without error. The only novelty is the state STRING value; the shape is
	// unchanged.
	dir := withRegistryDir(t)
	sid := "waitcompat1234"
	agentRegistryHandle("PermissionRequest", "", nil,
		`{"hook_event_name":"PermissionRequest","session_id":"`+sid+`","tool_name":"Bash"}`)
	rec := readRecord(t, dir, "claude", sid)

	if rec["state"] != "waiting-approval" {
		t.Fatalf("state = %v, want waiting-approval", rec["state"])
	}
	for _, f := range []string{"v", "cli", "state", "pid", "tmux_pane", "session_id", "host", "ts"} {
		if _, ok := rec[f]; !ok {
			t.Errorf("schema-v1 field %q missing from waiting-approval record", f)
		}
	}

	// A reader using the OLD state vocabulary folds an unrecognized value to
	// "unknown" (never a crash) — mirrors tmux-webui external.go mapExternalState.
	oldReaderFold := func(state string) string {
		switch state {
		case "busy":
			return "working"
		case "blocked":
			return "waiting"
		case "idle":
			return "idle"
		default:
			return "unknown"
		}
	}
	if got := oldReaderFold(rec["state"].(string)); got != "unknown" {
		t.Errorf("old-reader fold of waiting-approval = %q, want unknown (graceful degrade)", got)
	}
	if oldReaderFold("busy") != "working" || oldReaderFold("idle") != "idle" {
		t.Errorf("old-reader fold must still map the known states correctly")
	}
}
