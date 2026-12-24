// Package integration_test runs end-to-end smoke tests against a real built
// binary. Stage 1 validates the dispatcher contract (exit code, output shape,
// side effects) for the three golden sample handlers.
//
// Python-vs-Go byte-diff testing is deferred to Stage 3 shadow mode, where
// real production payloads from ~/.hook-observatory/spool/events.jsonl will be
// replayed against both binaries with identical environment.
package integration_test

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func buildBinary(t *testing.T) string {
	t.Helper()
	tmp, err := os.CreateTemp("", "hook-observatory-*")
	if err != nil {
		t.Fatalf("tempfile: %v", err)
	}
	tmp.Close()
	out := tmp.Name()

	cmd := exec.Command("go", "build", "-o", out, "../cmd/hook-observatory")
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("build failed: %v", err)
	}
	t.Cleanup(func() { os.Remove(out) })
	return out
}

func run(t *testing.T, bin, event string, stdin string, env ...string) string {
	t.Helper()
	return strings.TrimSpace(runRaw(t, bin, event, stdin, env...))
}

// runRaw returns stdout untouched, for checks about leading/trailing bytes.
func runRaw(t *testing.T, bin, event string, stdin string, env ...string) string {
	t.Helper()
	cmd := exec.Command(bin, event)
	cmd.Stdin = strings.NewReader(stdin)
	cmd.Stderr = io.Discard
	var out bytes.Buffer
	cmd.Stdout = &out
	// AI_AGENTS_DIR first so an explicit caller override still wins — without
	// it the exec'd binary's agent_registry handler writes fixture sids into
	// the REAL /tmp/ai-agents (2026-07-11: leaked abc123 entries inflated the
	// status-bar agent pill twice in one day).
	// The run inherits the Claude Code session it was started from: its notice
	// sink and its once-per-session record would take the fixtures' notices
	// into that real session's pane, and hide them from it afterwards.
	// GOALKEEP_DIR: SessionStart sweeps stale goals, and must not do it to the
	// owner's live ones.
	// CLAUDE_VOICE / CMUX_NO_NOTIFY: a Stop otherwise reaches voice notify and
	// the cmux relay, which announce the caller's real pane.
	cmd.Env = append(append(os.Environ(),
		"AI_AGENTS_DIR="+t.TempDir(),
		"HOOK_NOTICES_SINK=",
		"HOOK_NOTICE_ONCE="+t.TempDir(),
		"GOALKEEP_DIR="+t.TempDir(),
		"CLAUDE_VOICE=0",
		"CMUX_NO_NOTIFY=1"), env...)
	if err := cmd.Run(); err != nil {
		t.Fatalf("dispatcher failed: %v", err)
	}
	return out.String()
}

// setupIsolatedEnv points HOOK_OBSERVATORY_ROOT + home-derived paths at a
// temp dir so each test has a clean slate.
func setupIsolatedEnv(t *testing.T) (spoolDir, dataDir string, envVars []string) {
	t.Helper()
	tmp := t.TempDir()
	spoolDir = filepath.Join(tmp, "spool")
	dataDir = filepath.Join(tmp, "data")
	return spoolDir, dataDir, nil
}

// --- Contract tests ----------------------------------------------------------

func TestBinaryAlwaysExitsZero(t *testing.T) {
	bin := buildBinary(t)

	// Malformed JSON, missing event, empty input — must all exit 0.
	cases := []struct {
		name  string
		event string
		input string
	}{
		{"empty_input", "PreToolUse", ""},
		{"malformed_json", "PreToolUse", "{not-json"},
		{"missing_event", "", `{"tool_name":"Bash"}`},
		{"unknown_event", "MadeUpEvent", `{}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out := run(t, bin, c.event, c.input)
			if out == "" {
				return // empty stdout is acceptable
			}
			// Anything non-empty must be valid JSON (except UserPromptSubmit passthrough)
			var v any
			if err := json.Unmarshal([]byte(out), &v); err != nil {
				t.Errorf("output must be valid JSON, got %q (%v)", out, err)
			}
		})
	}
}

func TestBashSafetyBlocksDangerousCommand(t *testing.T) {
	bin := buildBinary(t)
	payload := `{"tool_name":"Bash","tool_input":{"command":"sudo rm -rf /"}}`
	out := run(t, bin, "PreToolUse", payload)
	if !strings.Contains(out, `"decision":"block"`) {
		t.Errorf("expected block, got %s", out)
	}
	if !strings.Contains(out, "Safety hook") {
		t.Errorf("expected Safety hook reason, got %s", out)
	}
}

func TestBashSafetyAllowsSafeCommand(t *testing.T) {
	bin := buildBinary(t)
	payload := `{"tool_name":"Bash","tool_input":{"command":"ls -la"}}`
	out := run(t, bin, "PreToolUse", payload)
	if strings.Contains(out, `"decision":"block"`) {
		t.Errorf("safe command should not be blocked, got %s", out)
	}
}

func TestObservabilityWritesSpoolLine(t *testing.T) {
	bin := buildBinary(t)
	tmp := t.TempDir()
	spoolDir := filepath.Join(tmp, "spool")

	// Craft a minimal config.yaml at a temp observatory root that points spool_dir
	// to our isolated path. Dispatcher reads HOOK_OBSERVATORY_ROOT env.
	observatoryRoot := filepath.Join(tmp, "observatory")
	if err := os.MkdirAll(observatoryRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	cfgBody := "spool_dir: " + spoolDir + "\nhandlers:\n  integrations:\n    telemetry: true\n"
	if err := os.WriteFile(filepath.Join(observatoryRoot, "config.yaml"), []byte(cfgBody), 0o644); err != nil {
		t.Fatal(err)
	}

	payload := `{"tool_name":"Bash","tool_input":{"command":"ls"}}`
	run(t, bin, "PreToolUse", payload, "HOOK_OBSERVATORY_ROOT="+observatoryRoot)

	spoolFile := filepath.Join(spoolDir, "events.jsonl")
	data, err := os.ReadFile(spoolFile)
	if err != nil {
		t.Fatalf("spool file not written: %v", err)
	}
	if len(data) == 0 {
		t.Fatal("spool file is empty")
	}
	var entry map[string]any
	line := strings.TrimSpace(string(data))
	if err := json.Unmarshal([]byte(line), &entry); err != nil {
		t.Fatalf("spool line not valid JSON: %v (line: %s)", err, line)
	}
	if entry["event_type"] != "PreToolUse" {
		t.Errorf("expected event_type=PreToolUse, got %v", entry["event_type"])
	}
	if _, ok := entry["ts"]; !ok {
		t.Error("spool line missing ts field")
	}
	if _, ok := entry["data"]; !ok {
		t.Error("spool line missing data field")
	}
}

func TestSessionCostWritesJSONL(t *testing.T) {
	bin := buildBinary(t)
	tmp := t.TempDir()

	observatoryRoot := filepath.Join(tmp, "observatory")
	if err := os.MkdirAll(observatoryRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	dataDir := filepath.Join(tmp, "claude-data")
	cfgBody := "handlers:\n  integrations:\n    telemetry: true\npaths:\n  data_dir: " + dataDir + "\n"
	if err := os.WriteFile(filepath.Join(observatoryRoot, "config.yaml"), []byte(cfgBody), 0o644); err != nil {
		t.Fatal(err)
	}

	payload := `{"session_id":"abc123","tool_name":"Task"}`
	run(t, bin, "Stop", payload, "HOOK_OBSERVATORY_ROOT="+observatoryRoot)

	sessionsFile := filepath.Join(dataDir, "session-cost", "sessions.jsonl")
	data, err := os.ReadFile(sessionsFile)
	if err != nil {
		t.Fatalf("sessions file not written: %v", err)
	}
	line := strings.TrimSpace(string(data))
	var entry map[string]any
	if err := json.Unmarshal([]byte(line), &entry); err != nil {
		t.Fatalf("invalid JSON: %v (line: %s)", err, line)
	}
	if entry["session_id"] != "abc123" {
		t.Errorf("expected session_id=abc123, got %v", entry["session_id"])
	}
	if entry["response_index"] != float64(1) {
		t.Errorf("expected response_index=1 (per-process reset), got %v", entry["response_index"])
	}
}

// The handler's unit tests call it directly; this proves SessionStart dispatch
// reaches it. --modules=stopgate keeps the other SessionStart handlers (gh
// calls, version cleanup) out of a test run.
func TestSessionStartSweepsAStaleGoal(t *testing.T) {
	// Same rule as withSweepCLI: the published repo has neither stations/goalkeep
	// nor libs/, so the handler has nothing to run. With libs/ present a missing
	// goalkeep is a broken monorepo and fails here rather than skipping green.
	_, gkErr := os.Stat(filepath.Join("..", "..", "goalkeep"))
	_, libsErr := os.Stat(filepath.Join("..", "..", "..", "libs"))
	if os.IsNotExist(gkErr) {
		if os.IsNotExist(libsErr) {
			t.Skip("not inside the upstream monorepo: no stations/goalkeep to sweep with")
		}
		t.Fatalf("inside the monorepo but stations/goalkeep is missing: %v", gkErr)
	}
	bin := buildBinary(t)
	gk := t.TempDir()
	path := filepath.Join(gk, "s-old.json")
	if err := os.WriteFile(path, []byte(`{"session_id":"s-old","status":"active","version":1,"gates":["false"]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-8 * 24 * time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command(bin, "SessionStart", "--modules=stopgate")
	cmd.Stdin = strings.NewReader(`{"hook_event_name":"SessionStart","session_id":"s-old","source":"resume"}`)
	cmd.Env = append(os.Environ(),
		"AI_AGENTS_DIR="+t.TempDir(),
		"HOOK_NOTICES_SINK=",
		"HOOK_NOTICE_ONCE="+t.TempDir(),
		"GOALKEEP_DIR="+gk)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("dispatcher failed: %v", err)
	}

	data, _ := os.ReadFile(path)
	if !strings.Contains(string(data), `"abandoned"`) {
		t.Fatalf("SessionStart did not sweep the stale goal; file now: %s\nstdout: %s", data, out)
	}
	if !strings.Contains(string(out), "goal 已撤下") {
		t.Fatalf("resumed session not told, stdout: %s", out)
	}
}

func TestUserPromptSubmitPassthroughHasNoWrapper(t *testing.T) {
	// Since 2026-12-07 the time anchor emits one plain-text line on every
	// prompt, so stdout is that line (or "", "{}", JSON) — but never the old
	// passthrough wrapper format "\nfoo".
	bin := buildBinary(t)
	raw := runRaw(t, bin, "UserPromptSubmit", `{"tool_input":{"prompt":"hello"}}`)
	if strings.HasPrefix(raw, "\n") {
		t.Errorf("UserPromptSubmit passthrough must not use the \"\\nfoo\" wrapper, got %q", raw)
	}
	out := strings.TrimSpace(raw)
	if out == "" || out == "{}" {
		return
	}
	var v any
	if json.Unmarshal([]byte(out), &v) == nil {
		return
	}
	if !strings.Contains(out, "現在時刻：") {
		t.Errorf("plain-text UserPromptSubmit output should come from a known handler (time anchor), got %q", out)
	}
}

// A Stop through the real binary must not reach voice notify: the run inherits
// the tmux pane of whoever started `make test`, so the Stop handler would read
// that pane's real task file aloud and post its cmux banner (2026-10-12: a test
// run announced "少爺，Pin edge-tts to PR491 fix的任務完成了").
func TestStopRunDoesNotNotify(t *testing.T) {
	bin := buildBinary(t)
	pane := "%itest" + strconv.FormatInt(time.Now().UnixNano(), 10)
	// The pane stands in for the caller's real one; volume 0 keeps a regression quiet.
	run(t, bin, "Stop", `{"session_id":"silent0001"}`, "TMUX_PANE="+pane, "CLAUDE_VOICE_VOLUME=0")

	data, _ := os.ReadFile("/tmp/voice-notify.log")
	if strings.Contains(string(data), "ident="+pane+" ") {
		t.Fatalf("voice notify handled the test's Stop for pane %s (see /tmp/voice-notify.log)", pane)
	}
}
