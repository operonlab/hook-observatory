package handlers

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/joneshong/hook-observatory/internal/core"
)

type subagentMemoryServer struct {
	*httptest.Server
	mu       sync.Mutex
	payloads []map[string]string
}

func newSubagentMemoryServer(t *testing.T, response string) *subagentMemoryServer {
	t.Helper()
	s := &subagentMemoryServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		payload := map[string]string{}
		_ = json.Unmarshal(body, &payload)
		s.mu.Lock()
		s.payloads = append(s.payloads, payload)
		s.mu.Unlock()
		_, _ = w.Write([]byte(response))
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *subagentMemoryServer) seen() (int, []map[string]string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	payloads := make([]map[string]string, len(s.payloads))
	for i, payload := range s.payloads {
		payloads[i] = make(map[string]string, len(payload))
		for key, value := range payload {
			payloads[i][key] = value
		}
	}
	return len(payloads), payloads
}

func withSubagentMemorySeams(t *testing.T, server *subagentMemoryServer) {
	t.Helper()
	origEndpoint := recallEndpoint
	recallEndpoint = server.URL
	t.Cleanup(func() { recallEndpoint = origEndpoint })
	origLogPath := subagentMemoryLogPath
	subagentMemoryLogPath = filepath.Join(t.TempDir(), "subagent-recall.log")
	t.Cleanup(func() { subagentMemoryLogPath = origLogPath })
	origPendingDir := subagentMemoryPendingDir
	subagentMemoryPendingDir = filepath.Join(t.TempDir(), "pending")
	t.Cleanup(func() { subagentMemoryPendingDir = origPendingDir })
}

func writeSubagentTranscript(t *testing.T, root, agentID, workflow, content string) string {
	t.Helper()
	transcript := filepath.Join(root, "main.jsonl")
	dir := filepath.Join(root, "main", "subagents")
	if workflow != "" {
		dir = filepath.Join(dir, "workflows", workflow)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "agent-"+agentID+".jsonl"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return transcript
}

func subagentMemoryTranscriptFile(transcript, agentID, workflow string) string {
	base := filepath.Join(filepath.Dir(transcript), "main", "subagents")
	if workflow != "" {
		base = filepath.Join(base, "workflows", workflow)
	}
	return filepath.Join(base, "agent-"+agentID+".jsonl")
}

func subagentMemoryHookInput(t *testing.T, agentID, transcript string) string {
	t.Helper()
	b, err := json.Marshal(map[string]string{
		"agent_id":        agentID,
		"agent_type":      "general-purpose",
		"transcript_path": transcript,
		"cwd":             "/worktree",
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func subagentMemoryStartThenPreTool(t *testing.T, agentID, transcript string) core.HookResult {
	t.Helper()
	raw := subagentMemoryHookInput(t, agentID, transcript)
	subagentMemoryMarkPending("SubagentStart", "", nil, raw)
	return subagentMemoryInjectOnFirstTool("PreToolUse", "", nil, raw)
}

func TestSubagentMemoryMainThreadPreToolUseSkipsWithoutLog(t *testing.T) {
	server := newSubagentMemoryServer(t, "should not be requested")
	withSubagentMemorySeams(t, server)

	// An existing, empty pending dir: joining it with an empty agent_id names the
	// dir itself, which os.Remove would happily delete.
	if err := os.MkdirAll(subagentMemoryPendingDir, 0o755); err != nil {
		t.Fatal(err)
	}
	subagentMemoryInjectOnFirstTool("PreToolUse", "", nil, `{"tool_name":"Bash","transcript_path":"/tmp/main.jsonl"}`)
	if hits, _ := server.seen(); hits != 0 {
		t.Fatalf("server saw %d requests", hits)
	}
	if _, err := os.Stat(subagentMemoryLogPath); !os.IsNotExist(err) {
		t.Fatalf("log exists or stat failed: %v", err)
	}
	if _, err := os.Stat(subagentMemoryPendingDir); err != nil {
		t.Fatalf("pending dir touched by a main-thread tool call: %v", err)
	}
}

func TestSubagentMemoryPreToolUseWithoutPendingMarkerSkipsRequest(t *testing.T) {
	server := newSubagentMemoryServer(t, "should not be requested")
	withSubagentMemorySeams(t, server)
	transcript := writeSubagentTranscript(t, t.TempDir(), "none", "", `{"type":"user","message":{"content":"task"}}`)

	subagentMemoryInjectOnFirstTool("PreToolUse", "", nil, subagentMemoryHookInput(t, "none", transcript))
	if hits, _ := server.seen(); hits != 0 {
		t.Fatalf("server saw %d requests", hits)
	}
}

func TestSubagentMemoryDirectTranscriptInjectsRecallOnce(t *testing.T) {
	server := newSubagentMemoryServer(t, "memory context")
	withSubagentMemorySeams(t, server)
	transcript := writeSubagentTranscript(t, t.TempDir(), "a1", "", `{"type":"user","message":{"content":"find prior tmux work"}}`)

	result := subagentMemoryStartThenPreTool(t, "a1", transcript)
	if result.ModelContext != "memory context" {
		t.Fatalf("ModelContext = %q", result.ModelContext)
	}
	raw := subagentMemoryHookInput(t, "a1", transcript)
	subagentMemoryInjectOnFirstTool("PreToolUse", "", nil, raw)
	hits, payloads := server.seen()
	if hits != 1 || payloads[0]["origin"] != "subagent" || payloads[0]["prompt"] != "find prior tmux work" {
		t.Fatalf("hits=%d payloads=%#v", hits, payloads)
	}
}

func TestSubagentMemoryFindsWorkflowTranscript(t *testing.T) {
	server := newSubagentMemoryServer(t, "workflow memory")
	withSubagentMemorySeams(t, server)
	transcript := writeSubagentTranscript(t, t.TempDir(), "w1", "run-1", `{"type":"user","message":{"content":"workflow task"}}`)

	result := subagentMemoryStartThenPreTool(t, "w1", transcript)
	if result.ModelContext != "workflow memory" {
		t.Fatalf("ModelContext = %q", result.ModelContext)
	}
	if hits, payloads := server.seen(); hits != 1 || payloads[0]["prompt"] != "workflow task" {
		t.Fatalf("hits=%d payloads=%#v", hits, payloads)
	}
}

func TestSubagentMemoryTeammateWakeUsesNewMessage(t *testing.T) {
	server := newSubagentMemoryServer(t, "teammate memory")
	withSubagentMemorySeams(t, server)
	content := `{"type":"user","message":{"content":"<teammate-message teammate_id=\"lead\">message one</teammate-message>"}}` + "\n"
	transcript := writeSubagentTranscript(t, t.TempDir(), "t1", "", content)

	subagentMemoryStartThenPreTool(t, "t1", transcript)
	path := subagentMemoryTranscriptFile(transcript, "t1", "")
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteString(`{"type":"user","message":{"content":"<teammate-message teammate_id=\"lead\">message two</teammate-message>"}}` + "\n")
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		t.Fatal(err)
	}
	subagentMemoryStartThenPreTool(t, "t1", transcript)

	if hits, payloads := server.seen(); hits != 2 || payloads[0]["prompt"] != "message one" || payloads[1]["prompt"] != "message two" {
		t.Fatalf("hits=%d payloads=%#v", hits, payloads)
	}
}

func TestSubagentMemoryStartNeverRequestsRecall(t *testing.T) {
	server := newSubagentMemoryServer(t, "should not be requested")
	withSubagentMemorySeams(t, server)
	transcript := writeSubagentTranscript(t, t.TempDir(), "start", "", `{"type":"user","message":{"content":"task"}}`)

	subagentMemoryMarkPending("SubagentStart", "", nil, subagentMemoryHookInput(t, "start", transcript))
	if hits, _ := server.seen(); hits != 0 {
		t.Fatalf("server saw %d requests", hits)
	}
}

func TestSubagentMemoryUsesOwnTranscriptPath(t *testing.T) {
	server := newSubagentMemoryServer(t, "own memory")
	withSubagentMemorySeams(t, server)
	transcript := writeSubagentTranscript(t, t.TempDir(), "own", "", `{"type":"user","message":{"content":"own task"}}`)
	ownTranscript := subagentMemoryTranscriptFile(transcript, "own", "")

	result := subagentMemoryStartThenPreTool(t, "own", ownTranscript)
	if result.ModelContext != "own memory" {
		t.Fatalf("ModelContext = %q", result.ModelContext)
	}
}

func TestSubagentMemoryUnsafeAgentIDSkipsMarkerAndRequest(t *testing.T) {
	server := newSubagentMemoryServer(t, "should not be requested")
	withSubagentMemorySeams(t, server)
	transcript := filepath.Join(t.TempDir(), "main.jsonl")
	raw := subagentMemoryHookInput(t, "../x", transcript)

	subagentMemoryMarkPending("SubagentStart", "", nil, raw)
	// Checked before PreToolUse, which would remove an escaped marker again.
	if _, err := os.Stat(filepath.Join(filepath.Dir(subagentMemoryPendingDir), "x")); !os.IsNotExist(err) {
		t.Fatalf("unsafe marker escaped pending dir: %v", err)
	}
	subagentMemoryInjectOnFirstTool("PreToolUse", "", nil, raw)
	if hits, _ := server.seen(); hits != 0 {
		t.Fatalf("server saw %d requests", hits)
	}
}

func TestSubagentMemoryNoMemorySkipsRequest(t *testing.T) {
	server := newSubagentMemoryServer(t, "should not be requested")
	withSubagentMemorySeams(t, server)
	transcript := writeSubagentTranscript(t, t.TempDir(), "n1", "", `{"type":"user","message":{"content":"[no-memory] do not recall"}}`)

	subagentMemoryStartThenPreTool(t, "n1", transcript)
	if hits, _ := server.seen(); hits != 0 {
		t.Fatalf("server saw %d requests", hits)
	}
}

func TestSubagentMemoryMissingTranscriptSkipsRequest(t *testing.T) {
	server := newSubagentMemoryServer(t, "should not be requested")
	withSubagentMemorySeams(t, server)
	transcript := filepath.Join(t.TempDir(), "main.jsonl")

	subagentMemoryStartThenPreTool(t, "missing", transcript)
	if hits, _ := server.seen(); hits != 0 {
		t.Fatalf("server saw %d requests", hits)
	}
}

func TestSubagentMemoryEmptyResponseSkipsInjection(t *testing.T) {
	server := newSubagentMemoryServer(t, "  \n")
	withSubagentMemorySeams(t, server)
	transcript := writeSubagentTranscript(t, t.TempDir(), "e1", "", `{"type":"user","message":{"content":"task"}}`)

	result := subagentMemoryStartThenPreTool(t, "e1", transcript)
	if result.ModelContext != "" {
		t.Fatalf("ModelContext = %q, want empty", result.ModelContext)
	}
	if hits, _ := server.seen(); hits != 1 {
		t.Fatalf("server saw %d requests", hits)
	}
}

func TestSubagentMemorySkipsHarnessMetaEntriesAfterThePrompt(t *testing.T) {
	server := newSubagentMemoryServer(t, "memory")
	withSubagentMemorySeams(t, server)
	// Live shape: the harness appends an isMeta system-reminder right after the task.
	content := `{"type":"user","message":{"content":"real task [no-memory]"}}` + "\n" +
		`{"type":"user","isMeta":true,"message":{"content":"<system-reminder>\nOther agents active</system-reminder>"}}` + "\n"
	transcript := writeSubagentTranscript(t, t.TempDir(), "m1", "", content)

	subagentMemoryStartThenPreTool(t, "m1", transcript)
	if hits, payloads := server.seen(); hits != 0 {
		t.Fatalf("meta entry was taken as the task: hits=%d payloads=%#v", hits, payloads)
	}
}

func TestSubagentMemoryColdTimeoutRetriesOnceOnNextTool(t *testing.T) {
	// Live: the first recall after a core restart took 8.8s against a 6s client
	// timeout. Core keeps loading the reranker after the client gives up, so the
	// agent's next tool call is the cheap moment to ask again — once.
	var slow atomic.Bool
	slow.Store(true)
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if slow.Load() {
			time.Sleep(300 * time.Millisecond)
		}
		_, _ = w.Write([]byte("warm memory"))
	}))
	t.Cleanup(srv.Close)
	withSubagentMemorySeams(t, &subagentMemoryServer{Server: srv})
	origTimeout := subagentMemoryRecallTimeout
	subagentMemoryRecallTimeout = 50 * time.Millisecond
	t.Cleanup(func() { subagentMemoryRecallTimeout = origTimeout })
	transcript := writeSubagentTranscript(t, t.TempDir(), "c1", "", `{"type":"user","message":{"content":"task"}}`)
	raw := subagentMemoryHookInput(t, "c1", transcript)

	if res := subagentMemoryStartThenPreTool(t, "c1", transcript); res.ModelContext != "" {
		t.Fatalf("timed-out call injected %q", res.ModelContext)
	}
	slow.Store(false)
	if res := subagentMemoryInjectOnFirstTool("PreToolUse", "", nil, raw); res.ModelContext != "warm memory" {
		t.Fatalf("retry ModelContext = %q", res.ModelContext)
	}
	subagentMemoryInjectOnFirstTool("PreToolUse", "", nil, raw)
	if got := hits.Load(); got != 2 {
		t.Fatalf("server hits = %d, want 2 (first + one retry, nothing after success)", got)
	}
}

func TestSubagentMemoryRetriesOnlyOnce(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		time.Sleep(300 * time.Millisecond)
	}))
	t.Cleanup(srv.Close)
	withSubagentMemorySeams(t, &subagentMemoryServer{Server: srv})
	origTimeout := subagentMemoryRecallTimeout
	subagentMemoryRecallTimeout = 50 * time.Millisecond
	t.Cleanup(func() { subagentMemoryRecallTimeout = origTimeout })
	transcript := writeSubagentTranscript(t, t.TempDir(), "c2", "", `{"type":"user","message":{"content":"task"}}`)
	raw := subagentMemoryHookInput(t, "c2", transcript)

	subagentMemoryStartThenPreTool(t, "c2", transcript)
	for i := 0; i < 3; i++ {
		subagentMemoryInjectOnFirstTool("PreToolUse", "", nil, raw)
	}
	if got := hits.Load(); got != 2 {
		t.Fatalf("server hits = %d, want 2 (first + exactly one retry)", got)
	}
}

func TestSubagentMemoryIgnoresListContentUserEntries(t *testing.T) {
	server := newSubagentMemoryServer(t, "should not be requested")
	withSubagentMemorySeams(t, server)
	transcript := writeSubagentTranscript(t, t.TempDir(), "l1", "", `{"type":"user","message":{"content":[{"type":"tool_result","content":"not a prompt"}]}}`)

	subagentMemoryStartThenPreTool(t, "l1", transcript)
	if hits, _ := server.seen(); hits != 0 {
		t.Fatalf("server saw %d requests", hits)
	}
}
