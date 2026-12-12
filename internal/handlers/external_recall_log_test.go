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

// readRecallLog returns the decoded JSONL lines the recall hook wrote.
func readRecallLog(t *testing.T, path string) []map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("recall log not written: %v", err)
	}
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("bad log line %q: %v", line, err)
		}
		out = append(out, m)
	}
	return out
}

// Every fail-open branch must leave a record that tells "core is broken"
// apart from "nothing relevant to inject" — both inject nothing.
func TestExternalRecallRecordsEachOutcome(t *testing.T) {
	cases := []struct {
		name     string
		handler  http.HandlerFunc // nil = unreachable endpoint
		outcome  string
		kind     string
		injected bool
	}{
		{"connect error", nil, "error", "connect", false},
		{"http 500", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) }, "error", "http_status", false},
		{"empty body is low confidence", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("  \n")) }, "empty", "", false},
		{"ok", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("## memory\n- x")) }, "ok", "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			logPath := filepath.Join(t.TempDir(), "recall-hook.log")
			t.Setenv("MEMVAULT_RECALL_LOG", logPath)

			old := recallEndpoint
			defer func() { recallEndpoint = old }()
			if tc.handler == nil {
				recallEndpoint = "http://127.0.0.1:1/api/memvault/recall/text"
			} else {
				srv := httptest.NewServer(tc.handler)
				defer srv.Close()
				recallEndpoint = srv.URL + "/api/memvault/recall/text"
			}

			res := externalRecall("UserPromptSubmit", "", nil, `{"prompt":"probe","session_id":"t"}`)
			gotText := strings.Contains(res.Text, "memory")
			if gotText != tc.injected {
				t.Fatalf("injected=%v, want %v (text %q)", gotText, tc.injected, res.Text)
			}

			lines := readRecallLog(t, logPath)
			if len(lines) != 1 {
				t.Fatalf("want 1 log line, got %d: %v", len(lines), lines)
			}
			if lines[0]["outcome"] != tc.outcome {
				t.Fatalf("outcome=%v, want %s", lines[0]["outcome"], tc.outcome)
			}
			if tc.kind != "" && lines[0]["kind"] != tc.kind {
				t.Fatalf("kind=%v, want %s", lines[0]["kind"], tc.kind)
			}
		})
	}
}
