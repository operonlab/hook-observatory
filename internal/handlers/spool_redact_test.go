package handlers

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testSpoolLine(t *testing.T, data any, fps map[string]string) string {
	t.Helper()
	raw, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	line, ok := spoolLine("PostToolUse", string(raw), fps, time.Date(2026, 10, 5, 12, 34, 56, 789, time.UTC))
	if !ok {
		t.Fatal("spoolLine rejected valid JSON")
	}
	return string(line)
}

func TestSpoolRedactsKnownValue(t *testing.T) {
	token := "Zq8vN3pLx7RtY2wKc9MfH4"
	sum := sha256.Sum256([]byte(token))
	line := testSpoolLine(t, map[string]any{"tool_response": token}, map[string]string{hex.EncodeToString(sum[:]): "MY_SERVICE_TOKEN"})
	if !strings.Contains(line, "[REDACTED:MY_SERVICE_TOKEN]") || strings.Contains(line, token) {
		t.Fatalf("known value leaked or marker absent: %s", line)
	}
}

func TestSpoolRedactsShapes(t *testing.T) {
	cases := []struct{ label, secret string }{
		{"anthropic", "sk-" + "ant-api03-" + strings.Repeat("a1B", 15)},
		{"openai", "sk-" + strings.Repeat("a1B", 15)},
		{"github", "ghp_" + strings.Repeat("a1B", 12)},
		{"github_pat", "github_" + "pat_" + strings.Repeat("a1B", 15)},
		{"pypi", "pypi-" + strings.Repeat("a1B", 8)},
		{"huggingface", "hf_" + strings.Repeat("a1B", 11)},
		{"aws", "AKIA" + strings.Repeat("A1", 8)},
		{"slack", "xoxb-" + strings.Repeat("a1B", 5)},
		{"private_key", "-----BEGIN " + "PRIVATE KEY-----\n" + strings.Repeat("a1B", 15) + "\n-----END PRIVATE KEY-----"},
		{"bearer", "Bearer " + strings.Repeat("a1B", 15)},
		{"url_password", "https://user:" + strings.Repeat("a1B", 8) + "@example.com"},
	}
	for _, tc := range cases {
		t.Run(tc.label, func(t *testing.T) {
			line := testSpoolLine(t, map[string]any{"nested": []any{tc.secret}}, nil)
			if !strings.Contains(line, "[REDACTED:"+tc.label+"]") || strings.Contains(line, tc.secret) {
				t.Fatalf("shape leaked or marker absent: %s", line)
			}
		})
	}
}

func TestSpoolRedactsBeforeCap(t *testing.T) {
	secret := "sk-" + "ant-api03-" + strings.Repeat("a1B", 15)
	line := testSpoolLine(t, map[string]any{"tool_response": strings.Repeat("x", 2040) + secret}, nil)
	if !strings.Contains(line, "[REDACTED:anthropic]") || strings.Contains(line, "sk-ant-") {
		t.Fatalf("secret at cap boundary leaked: %s", line[len(line)-120:])
	}
}

func TestSpoolPreservesMetadata(t *testing.T) {
	data := map[string]any{
		"session_id": "d7e661af-564b-4a83-a809-5c41a1831eed",
		"tool_name":  "Bash",
		"git_sha":    strings.Repeat("a", 40),
		"path":       "/Users/joneshong/workshop/stations/hook-observatory",
	}
	line := testSpoolLine(t, data, nil)
	for _, v := range data {
		if !strings.Contains(line, v.(string)) {
			t.Fatalf("metadata missing: %s", v)
		}
	}
	if !strings.Contains(line, `"ts":"2026-10-05T12:34:56.000Z"`) {
		t.Fatalf("timestamp changed: %s", line)
	}
}

func TestSpoolLeavesMapKeysUntouched(t *testing.T) {
	secret := "sk-" + strings.Repeat("a1B", 15)
	line := testSpoolLine(t, map[string]any{secret: secret}, nil)
	if !strings.Contains(line, `"`+secret+`"`) || !strings.Contains(line, "[REDACTED:openai]") {
		t.Fatalf("map key or value changed incorrectly: %s", line)
	}
}

func TestSpoolRejectsInvalidInput(t *testing.T) {
	for _, raw := range []string{"", "  ", "{"} {
		if _, ok := spoolLine("PostToolUse", raw, nil, time.Time{}); ok {
			t.Fatalf("accepted %q", raw)
		}
	}
}

func TestAppendSpoolLinePrivateAndAppend(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "spool")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "events.jsonl")
	if err := os.WriteFile(path, []byte("old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := appendSpoolLine(dir, []byte("new")); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]os.FileMode{dir: 0o700, path: 0o600} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != want {
			t.Errorf("%s mode = %04o, want %04o", path, got, want)
		}
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "old\nnew\n" {
		t.Fatalf("spool content = %q", got)
	}
}
