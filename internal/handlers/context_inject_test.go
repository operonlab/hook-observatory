package handlers

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeContextFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func subagentStartInput(t *testing.T, agentType, cwd string) string {
	t.Helper()
	b, _ := json.Marshal(map[string]any{"agent_type": agentType, "cwd": cwd})
	return string(b)
}

// A manifest is the opt-in path: what it names must reach the subagent model,
// and nothing it names may come from outside the project.
func TestContextInjectManifestReachesModelAndStaysInProject(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "proj")
	secret := filepath.Join(base, "secret.md")
	writeContextFile(t, secret, "OUTSIDE-SECRET")
	writeContextFile(t, filepath.Join(root, "notes.md"), "INSIDE-NOTES")
	writeContextFile(t, filepath.Join(root, "CLAUDE.md"), "PROJECT-CLAUDE")
	writeContextFile(t, filepath.Join(root, "docs", "a.md"), "INSIDE-DOC")
	if err := os.Symlink(secret, filepath.Join(root, "docs", "evil.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(root, "link.md")); err != nil {
		t.Fatal(err)
	}
	manifest := strings.Join([]string{
		`{"file": "notes.md"}`,
		`{"file": "../secret.md"}`,
		`{"file": "` + secret + `"}`,
		`{"file": "link.md"}`,
		`{"file": "CLAUDE.md"}`,
		`{"file": "docs", "type": "directory"}`,
	}, "\n")
	writeContextFile(t, filepath.Join(root, ".context", "Explore.jsonl"), manifest)

	res := contextInjectHandle("SubagentStart", "", nil, subagentStartInput(t, "Explore", root))

	for _, want := range []string{"INSIDE-NOTES", "INSIDE-DOC"} {
		if !strings.Contains(res.ModelContext, want) {
			t.Errorf("model context missing %s:\n%s", want, res.ModelContext)
		}
	}
	for _, leak := range []string{"OUTSIDE-SECRET", "PROJECT-CLAUDE"} {
		if strings.Contains(res.ModelContext, leak) || strings.Contains(res.Message, leak) {
			t.Errorf("%s must not be injected:\n%s", leak, res.ModelContext)
		}
	}
}

// Auto-detect has no opt-in, so it stays an operator notice.
func TestContextInjectAutoDetectIsNoticeOnly(t *testing.T) {
	root := t.TempDir()
	writeContextFile(t, filepath.Join(root, "docs", "a.md"), "AUTO-DOC")

	res := contextInjectHandle("SubagentStart", "", nil, subagentStartInput(t, "Explore", root))

	if !strings.Contains(res.Message, "AUTO-DOC") {
		t.Fatalf("auto-detect notice missing doc, got %+v", res)
	}
	if res.ModelContext != "" {
		t.Errorf("auto-detect must not reach the model, got %q", res.ModelContext)
	}
}
