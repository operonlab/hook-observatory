package handlers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAnvilIsTest(t *testing.T) {
	cases := []struct {
		name   string
		input  string
		expect bool
	}{
		{"prefix underscore", "_debug", true},
		{"prefix test-", "test-skill", true},
		{"exact general-purpose", "general-purpose", true},
		{"digit pattern", "skill-42", true},
		{"normal skill", "research", false},
		{"prompt-router", "prompt-router", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := anvilIsTest(c.input); got != c.expect {
				t.Errorf("anvilIsTest(%q) = %v, want %v", c.input, got, c.expect)
			}
		})
	}
}

func TestAnvilHandleIntent(t *testing.T) {
	var received []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		received = append(received, body)
		w.WriteHeader(201)
	}))
	defer srv.Close()
	t.Setenv("ANVIL_API", srv.URL)

	rawInput := `{"data":{"session_id":"sess-1"}}` +
		"\n<command-name>/research</command-name>" +
		"<command-name>/general-purpose</command-name>"

	result := anvilHandleIntent(rawInput)
	if result.Decision != "" {
		t.Errorf("expected Allow, got %q", result.Decision)
	}

	// Should have posted 1 intent (general-purpose is test-exact, skipped)
	if len(received) != 1 {
		t.Errorf("expected 1 intent POST, got %d", len(received))
	}
	if name, _ := received[0]["skill_name"].(string); name != "research" {
		t.Errorf("expected skill_name=research, got %q", name)
	}
}

func TestAnvilHandleSkillSpool(t *testing.T) {
	// Point to bad URL → spool fallback
	t.Setenv("ANVIL_API", "http://127.0.0.1:1") // unreachable

	dir := t.TempDir()
	t.Setenv("ANVIL_SPOOL_DIR", dir)

	// Invoke handler
	toolInput := map[string]any{"skill": "my-skill", "args": "foo"}
	raw := `{"data":{"session_id":"s1","cwd":"/tmp"}}`
	result := anvilHandleSkill(toolInput, raw)
	if result.Decision != "" {
		t.Errorf("expected Allow, got decision=%q", result.Decision)
	}

	spoolFile := filepath.Join(dir, "pending.jsonl")
	data, err := os.ReadFile(spoolFile)
	if err != nil {
		t.Fatalf("spool file not written to redirected dir: %v", err)
	}
	if !strings.Contains(string(data), "my-skill") {
		t.Errorf("spool does not contain skill name: %q", string(data))
	}
}

func TestAnvilSessionStartNoSpool(t *testing.T) {
	// If spool file doesn't exist, SessionStart returns Allow
	t.Setenv("ANVIL_API", "http://127.0.0.1:1")
	// Use a non-existent spool by clearing env
	result := anvilSyncPending()
	if result.Decision != "" {
		t.Errorf("expected Allow, got %q", result.Decision)
	}
}

func TestAnvilHandleMCPUnknownServer(t *testing.T) {
	toolInput := map[string]any{"name": "unknown-server:some_tool"}
	result := anvilHandleMCP(toolInput, "{}")
	if result.Decision != "" {
		t.Errorf("expected Allow for unknown server, got %q", result.Decision)
	}
}

func TestAnvilHandleCLIUnknown(t *testing.T) {
	toolInput := map[string]any{"command": "somerandombinary --help"}
	result := anvilHandleCLI(toolInput, "{}")
	if result.Decision != "" {
		t.Errorf("expected Allow for unknown CLI, got %q", result.Decision)
	}
}

func TestAnvilHandleIntent_Builtin(t *testing.T) {
	// Builtins should be silently skipped
	var posted int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		posted++
		w.WriteHeader(201)
	}))
	defer srv.Close()
	t.Setenv("ANVIL_API", srv.URL)

	raw := `{}` + "<command-name>/clear</command-name><command-name>/exit</command-name>"
	anvilHandleIntent(raw)
	if posted != 0 {
		t.Errorf("builtins should not be posted, got %d posts", posted)
	}
}

// anvilCaptureServer spins up an httptest server that records every JSON body
// POSTed to it, so tests can assert on the invocation payload anvilSend builds.
func anvilCaptureServer(t *testing.T, received *[]map[string]any) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		*received = append(*received, body)
		w.WriteHeader(201)
	}))
	t.Setenv("ANVIL_API", srv.URL)
	return srv
}

// MCP failure shape: tool_response is a bare string → success=false + error_message.
func TestAnvilHandleMCP_ErrorString(t *testing.T) {
	var received []map[string]any
	srv := anvilCaptureServer(t, &received)
	defer srv.Close()

	toolInput := map[string]any{"name": "memvault:recall"}
	raw := `{"data":{"session_id":"s-mcp-err","tool_response":"Server 'memvault' is not connected (state: Error) - use 'upstream_servers' tool to check server configuration"}}`
	if result := anvilHandleMCP(toolInput, raw); result.Decision != "" {
		t.Errorf("expected Allow, got %q", result.Decision)
	}
	if len(received) != 1 {
		t.Fatalf("expected 1 invocation POST, got %d", len(received))
	}
	if s, _ := received[0]["success"].(bool); s {
		t.Errorf("expected success=false for MCP string error, got true")
	}
	em, _ := received[0]["error_message"].(string)
	if em == "" {
		t.Errorf("expected non-empty error_message for MCP failure")
	}
	if !strings.Contains(em, "not connected") {
		t.Errorf("error_message should carry the error text, got %q", em)
	}
}

// MCP success shape: tool_response is a list of content blocks → success=true.
func TestAnvilHandleMCP_SuccessList(t *testing.T) {
	var received []map[string]any
	srv := anvilCaptureServer(t, &received)
	defer srv.Close()

	toolInput := map[string]any{"name": "memvault:recall"}
	raw := `{"data":{"session_id":"s-mcp-ok","tool_response":[{"type":"text","text":"{\"ok\":true}"}]}}`
	if result := anvilHandleMCP(toolInput, raw); result.Decision != "" {
		t.Errorf("expected Allow, got %q", result.Decision)
	}
	if len(received) != 1 {
		t.Fatalf("expected 1 invocation POST, got %d", len(received))
	}
	if s, ok := received[0]["success"].(bool); !ok || !s {
		t.Errorf("expected success=true for MCP list response, got %v", received[0]["success"])
	}
	if em := received[0]["error_message"]; em != nil && em != "" {
		t.Errorf("expected no error_message on success, got %v", em)
	}
}

// MCP error_message must be truncated to 200 chars.
func TestAnvilHandleMCP_ErrorTruncated(t *testing.T) {
	var received []map[string]any
	srv := anvilCaptureServer(t, &received)
	defer srv.Close()

	long := strings.Repeat("x", 500)
	toolInput := map[string]any{"name": "memvault:store"}
	raw := `{"data":{"session_id":"s-mcp-long","tool_response":"` + long + `"}}`
	anvilHandleMCP(toolInput, raw)
	if len(received) != 1 {
		t.Fatalf("expected 1 POST, got %d", len(received))
	}
	if em, _ := received[0]["error_message"].(string); len(em) != 200 {
		t.Errorf("expected error_message truncated to 200, got len=%d", len(em))
	}
}

// CLI failure: transcript-form string "Error: Exit code N" → success=false.
func TestAnvilHandleCLI_FailureStringForm(t *testing.T) {
	var received []map[string]any
	srv := anvilCaptureServer(t, &received)
	defer srv.Close()

	toolInput := map[string]any{"command": "relay dispatch foo"}
	raw := `{"data":{"session_id":"s-cli-fail","tool_response":"Error: Exit code 5\nfailure output"}}`
	if result := anvilHandleCLI(toolInput, raw); result.Decision != "" {
		t.Errorf("expected Allow, got %q", result.Decision)
	}
	if len(received) != 1 {
		t.Fatalf("expected 1 POST, got %d", len(received))
	}
	if s, _ := received[0]["success"].(bool); s {
		t.Errorf("expected success=false for CLI Error string form, got true")
	}
	if em, _ := received[0]["error_message"].(string); em == "" {
		t.Errorf("expected non-empty error_message for CLI failure")
	}
}

// CLI dict (success) shape carries no authoritative exit signal → keep true, tag signal=none.
func TestAnvilHandleCLI_NoSignal(t *testing.T) {
	var received []map[string]any
	srv := anvilCaptureServer(t, &received)
	defer srv.Close()

	toolInput := map[string]any{"command": "relay dispatch foo"}
	raw := `{"data":{"session_id":"s-cli-ok","tool_response":{"stdout":"ok","stderr":"","interrupted":false,"isImage":false,"noOutputExpected":false}}}`
	if result := anvilHandleCLI(toolInput, raw); result.Decision != "" {
		t.Errorf("expected Allow, got %q", result.Decision)
	}
	if len(received) != 1 {
		t.Fatalf("expected 1 POST, got %d", len(received))
	}
	if s, ok := received[0]["success"].(bool); !ok || !s {
		t.Errorf("expected success=true for CLI dict (no signal), got %v", received[0]["success"])
	}
	payload, _ := received[0]["payload"].(map[string]any)
	if payload == nil {
		t.Fatalf("expected payload map in CLI invocation")
	}
	if sig, _ := payload["signal"].(string); sig != "none" {
		t.Errorf("expected payload.signal=none for CLI dict, got %q", sig)
	}
}

// Skill path behavior is unchanged: success is read from tool_response.success,
// and the error is carried through. Regression guard for the comment-only edit.
func TestAnvilHandleSkill_SignalRegression(t *testing.T) {
	var received []map[string]any
	srv := anvilCaptureServer(t, &received)
	defer srv.Close()

	toolInput := map[string]any{"skill": "research", "args": "q"}
	anvilHandleSkill(toolInput, `{"data":{"session_id":"s-skill-fail","tool_response":{"success":false,"error":"boom"}}}`)
	anvilHandleSkill(toolInput, `{"data":{"session_id":"s-skill-ok","tool_response":{"success":true}}}`)

	if len(received) != 2 {
		t.Fatalf("expected 2 POSTs, got %d", len(received))
	}
	if s, _ := received[0]["success"].(bool); s {
		t.Errorf("skill: expected success=false honored from tool_response, got true")
	}
	if em, _ := received[0]["error_message"].(string); em != "boom" {
		t.Errorf("skill: expected error_message=boom, got %q", em)
	}
	if s, ok := received[1]["success"].(bool); !ok || !s {
		t.Errorf("skill: expected success=true, got %v", received[1]["success"])
	}
}

// Regression: anvilSyncPendingInProc must forward the category + tool_use_id the
// spool captured. Dropping them made the API re-run classify() (→ "unknown" for
// plugin/built-in skills) and lose dedup, which leaked category=unknown rows.
func TestAnvilSyncPending_ForwardsCategoryAndToolUseID(t *testing.T) {
	var received []map[string]any
	srv := anvilCaptureServer(t, &received)
	defer srv.Close()

	dir := t.TempDir()
	t.Setenv("ANVIL_SPOOL_DIR", dir)

	// A spooled entry that carries category + tool_use_id (as anvilWriteSpool stores).
	entry := `{"skill_name":"update-config","session_id":"sess-x","category":"skill",` +
		`"tool_use_id":"tu-123","success":true,"tool_calls_count":1,"synced":false,` +
		`"payload":{"args":"foo","cwd":"/tmp"}}`
	if err := os.WriteFile(filepath.Join(dir, "pending.jsonl"), []byte(entry+"\n"), 0o644); err != nil {
		t.Fatalf("write spool: %v", err)
	}

	anvilSyncPendingInProc()

	if len(received) != 1 {
		t.Fatalf("expected 1 sync POST, got %d", len(received))
	}
	if cat, _ := received[0]["category"].(string); cat != "skill" {
		t.Errorf("sync must forward category, got %q", cat)
	}
	if tu, _ := received[0]["tool_use_id"].(string); tu != "tu-123" {
		t.Errorf("sync must forward tool_use_id, got %q", tu)
	}
}
