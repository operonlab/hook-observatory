package handlers

import (
	"fmt"
	"os"
	"testing"
)

// stubSessionRedactSpawn swaps the sessionRedactSpawn seam to record calls
// instead of launching a real subprocess.
func stubSessionRedactSpawn() (*[][3]string, func()) {
	var calls [][3]string
	orig := sessionRedactSpawn
	sessionRedactSpawn = func(pythonPath, scriptPath, transcriptPath string) {
		calls = append(calls, [3]string{pythonPath, scriptPath, transcriptPath})
	}
	return &calls, func() { sessionRedactSpawn = orig }
}

func TestSessionRedactNonSubagentStop(t *testing.T) {
	calls, restore := stubSessionRedactSpawn()
	defer restore()

	f, err := os.CreateTemp(t.TempDir(), "transcript-*.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	f.Close()

	raw := fmt.Sprintf(`{"agent_transcript_path":%q}`, f.Name())
	sessionRedactHandle("Stop", "", nil, raw)

	if len(*calls) != 0 {
		t.Errorf("non-SubagentStop event must not spawn, got %d calls", len(*calls))
	}
}

func TestSessionRedactMissingTranscriptPath(t *testing.T) {
	calls, restore := stubSessionRedactSpawn()
	defer restore()

	sessionRedactHandle("SubagentStop", "", nil,
		`{"agent_id":"abc123","agent_type":"researcher","session_id":"s1"}`)

	if len(*calls) != 0 {
		t.Errorf("event without agent_transcript_path must not spawn, got %d calls", len(*calls))
	}
}

func TestSessionRedactEmptyRawInput(t *testing.T) {
	calls, restore := stubSessionRedactSpawn()
	defer restore()

	sessionRedactHandle("SubagentStop", "", nil, "")

	if len(*calls) != 0 {
		t.Errorf("empty rawInput must not spawn, got %d calls", len(*calls))
	}
}

func TestSessionRedactSkipsNonexistentFile(t *testing.T) {
	calls, restore := stubSessionRedactSpawn()
	defer restore()

	raw := `{"agent_transcript_path":"/tmp/does-not-exist-session-redact-test.jsonl"}`
	sessionRedactHandle("SubagentStop", "", nil, raw)

	if len(*calls) != 0 {
		t.Errorf("nonexistent transcript path must not spawn, got %d calls", len(*calls))
	}
}

func TestSessionRedactSpawnsForExistingFile(t *testing.T) {
	calls, restore := stubSessionRedactSpawn()
	defer restore()

	f, err := os.CreateTemp(t.TempDir(), "agent-*.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	f.Close()

	raw := fmt.Sprintf(`{"agent_id":"abc123","agent_type":"researcher","agent_transcript_path":%q}`, f.Name())
	res := sessionRedactHandle("SubagentStop", "", nil, raw)

	if res.IsBlock() {
		t.Errorf("handler must never block, got decision=%q", res.Decision)
	}
	if len(*calls) != 1 {
		t.Fatalf("expected exactly 1 spawn call, got %d", len(*calls))
	}
	got := (*calls)[0]
	if got[0] != pythonBin() {
		t.Errorf("arg[0] (python path) = %q, want %q", got[0], pythonBin())
	}
	if got[1] != sessionRedactScriptPath() {
		t.Errorf("arg[1] (script path) = %q, want %q", got[1], sessionRedactScriptPath())
	}
	if got[2] != f.Name() {
		t.Errorf("arg[2] (transcript path) = %q, want %q", got[2], f.Name())
	}
}
