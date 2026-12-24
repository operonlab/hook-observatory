package handlers

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMuwNormalize(t *testing.T) {
	cases := []struct {
		in        string
		wantMajor string
		wantMinor string
		wantOK    bool
	}{
		{"claude-opus-4-7", "4", "7", true},
		{"claude-opus-4-7.1", "4", "7", true},
		{"claude-opus-4-8", "4", "8", true},
		{"claude-haiku-5-0", "5", "0", true},
		{"claude-opus-4-7[1m]", "4", "7", true},
		{"opus-foobar", "", "", false},
		{"", "", "", false},
		{"claude-4", "", "", false},
	}
	for _, c := range cases {
		gotM, gotN, gotOK := muwNormalize(c.in)
		if gotM != c.wantMajor || gotN != c.wantMinor || gotOK != c.wantOK {
			t.Errorf("muwNormalize(%q) = (%q, %q, %v), want (%q, %q, %v)",
				c.in, gotM, gotN, gotOK, c.wantMajor, c.wantMinor, c.wantOK)
		}
	}
}

func TestMuwIsMajorMinorBump(t *testing.T) {
	cases := []struct {
		old, new string
		want     bool
	}{
		{"claude-opus-4-7", "claude-opus-4-8", true},      // minor bump
		{"claude-opus-4-7", "claude-opus-5-0", true},      // major bump
		{"claude-opus-4-7", "claude-opus-4-7.1", false},   // patch only
		{"claude-opus-4-7.1", "claude-opus-4-7.2", false}, // patch only
		{"claude-opus-4-7", "claude-opus-4-7", false},     // same
		{"opus-foobar", "claude-opus-4-7", false},         // unparseable old
		{"", "claude-opus-4-7", false},                    // empty old
	}
	for _, c := range cases {
		got := muwIsMajorMinorBump(c.old, c.new)
		if got != c.want {
			t.Errorf("muwIsMajorMinorBump(%q, %q) = %v, want %v", c.old, c.new, got, c.want)
		}
	}
}

func TestMuwDetectBumps_NoChange(t *testing.T) {
	prev := map[string]string{"state:opus": "claude-opus-4-7"}
	curr := map[string]string{"state:opus": "claude-opus-4-7"}
	if got := muwDetectBumps(prev, curr); len(got) != 0 {
		t.Errorf("expected empty, got %v", got)
	}
}

func TestMuwDetectBumps_PatchBumpIgnored(t *testing.T) {
	prev := map[string]string{"state:opus": "claude-opus-4-7"}
	curr := map[string]string{"state:opus": "claude-opus-4-7.1"}
	if got := muwDetectBumps(prev, curr); len(got) != 0 {
		t.Errorf("patch bump should be ignored, got %v", got)
	}
}

func TestMuwDetectBumps_MinorBumpTriggers(t *testing.T) {
	prev := map[string]string{"state:opus": "claude-opus-4-7"}
	curr := map[string]string{"state:opus": "claude-opus-4-8"}
	got := muwDetectBumps(prev, curr)
	if len(got) != 1 {
		t.Fatalf("expected 1 bump, got %d", len(got))
	}
	if got[0][0] != "state:opus" || got[0][1] != "claude-opus-4-7" || got[0][2] != "claude-opus-4-8" {
		t.Errorf("bump payload wrong: %v", got[0])
	}
}

func TestMuwDetectBumps_NewKeySkipped(t *testing.T) {
	// New key not in prev — should NOT trigger (next session will track it).
	prev := map[string]string{"state:opus": "claude-opus-4-7"}
	curr := map[string]string{
		"state:opus":  "claude-opus-4-7",
		"state:haiku": "claude-haiku-5-0", // new key
	}
	if got := muwDetectBumps(prev, curr); len(got) != 0 {
		t.Errorf("new key should be skipped, got %v", got)
	}
}

func TestMuwReadOriginalModels_MissingFile(t *testing.T) {
	got := muwReadOriginalModels("/nonexistent/path/state.json")
	if got != nil {
		t.Errorf("expected nil on missing file, got %v", got)
	}
}

func TestMuwReadOriginalModels_MalformedJSON(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "state.json")
	if err := os.WriteFile(p, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := muwReadOriginalModels(p); got != nil {
		t.Errorf("expected nil on malformed JSON, got %v", got)
	}
}

func TestMuwReadOriginalModels_Valid(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "state.json")
	body := `{"original_models": {"opus": "claude-opus-4-7", "haiku": "claude-haiku-5-0"}}`
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	got := muwReadOriginalModels(p)
	if got["state:opus"] != "claude-opus-4-7" || got["state:haiku"] != "claude-haiku-5-0" {
		t.Errorf("unexpected models: %v", got)
	}
}

func TestMuwSessionStart_NoSnapshot(t *testing.T) {
	// First run scenario: state.json exists, snapshot missing.
	// Handler must NOT warn; let the daily watcher initialize the snapshot.
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	if err := os.MkdirAll(filepath.Join(tmp, ".claude/data/model-policy"), 0o755); err != nil {
		t.Fatal(err)
	}
	statePath := filepath.Join(tmp, ".claude/data/model-policy/state.json")
	if err := os.WriteFile(statePath,
		[]byte(`{"original_models": {"opus": "claude-opus-4-7"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	res := muwSessionStart()
	if res.Message != "" {
		t.Errorf("first-run should not surface message, got: %q", res.Message)
	}
}

func TestMuwSessionStart_BumpDetected(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	if err := os.MkdirAll(filepath.Join(tmp, ".claude/data/model-policy"), 0o755); err != nil {
		t.Fatal(err)
	}
	statePath := filepath.Join(tmp, ".claude/data/model-policy/state.json")
	if err := os.WriteFile(statePath,
		[]byte(`{"original_models": {"opus": "claude-opus-4-8"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	snapPath := filepath.Join(tmp, ".claude/data/model-policy/last-audited-snapshot.json")
	if err := os.WriteFile(snapPath,
		[]byte(`{"models": {"state:opus": "claude-opus-4-7"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	res := muwSessionStart()
	if !strings.Contains(res.Message, "claude-opus-4-7 → claude-opus-4-8") {
		t.Errorf("expected upgrade message, got: %q", res.Message)
	}
	if !strings.Contains(res.Message, "ws_model_upgrade_watcher.py") {
		t.Errorf("message should hint manual run, got: %q", res.Message)
	}
}

func TestMuwSessionStart_PatchBumpNoMessage(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	if err := os.MkdirAll(filepath.Join(tmp, ".claude/data/model-policy"), 0o755); err != nil {
		t.Fatal(err)
	}
	statePath := filepath.Join(tmp, ".claude/data/model-policy/state.json")
	if err := os.WriteFile(statePath,
		[]byte(`{"original_models": {"opus": "claude-opus-4-7.1"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	snapPath := filepath.Join(tmp, ".claude/data/model-policy/last-audited-snapshot.json")
	if err := os.WriteFile(snapPath,
		[]byte(`{"models": {"state:opus": "claude-opus-4-7"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	res := muwSessionStart()
	if res.Message != "" {
		t.Errorf("patch bump should not surface message, got: %q", res.Message)
	}
}
