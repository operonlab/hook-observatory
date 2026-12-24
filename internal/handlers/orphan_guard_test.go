package handlers

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/joneshong/hook-observatory/internal/core"
)

// orphanGuardStub replaces the interpreter and script with a shell script that
// prints a canned payload, so these tests exercise the handler's contract with
// the subprocess rather than the guard's own git logic (which has its own suite
// in ~/.claude/scripts/test_orphan_artifact_guard.py).
func orphanGuardStub(t *testing.T, stdout string, exitCode int) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)

	binDir := filepath.Join(home, ".local", "bin")
	scriptDir := filepath.Join(home, ".claude", "scripts")
	for _, d := range []string{binDir, scriptDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// The "interpreter" ignores its script argument and prints the payload.
	body := "#!/bin/sh\ncat <<'PAYLOAD'\n" + stdout + "\nPAYLOAD\n"
	if exitCode != 0 {
		body += "exit " + string(rune('0'+exitCode)) + "\n"
	}
	if err := os.WriteFile(filepath.Join(binDir, "python3"), []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(scriptDir, "orphan_artifact_guard.py"), []byte("#\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestOrphanGuardSurfacesSystemMessage(t *testing.T) {
	orphanGuardStub(t, `{"systemMessage":"⚠ workshop 2 檔未 commit","hookNoticeLevel":"alert"}`, 0)

	res := orphanGuardHandle("Stop", "", nil, `{"cwd":"/tmp"}`)
	if res.Message != "⚠ workshop 2 檔未 commit" {
		t.Errorf("Message = %q", res.Message)
	}
	if res.MessageLevel != core.LevelAlert {
		t.Errorf("MessageLevel = %v, want LevelAlert", res.MessageLevel)
	}
	if res.IsBlock() {
		t.Error("this handler must never block a turn")
	}
}

// The level has to survive the process boundary. Without it the message lands
// as info and sorts after every alert — silently, since the text is unchanged.
func TestOrphanGuardDefaultsToInfoWithoutALevel(t *testing.T) {
	orphanGuardStub(t, `{"systemMessage":"· 沒事"}`, 0)

	res := orphanGuardHandle("Stop", "", nil, "{}")
	if res.MessageLevel != core.LevelInfo {
		t.Errorf("MessageLevel = %v, want LevelInfo", res.MessageLevel)
	}
}

func TestOrphanGuardSilentWhenScriptSaysNothing(t *testing.T) {
	orphanGuardStub(t, `{}`, 0)

	if res := orphanGuardHandle("Stop", "", nil, "{}"); res.Message != "" {
		t.Errorf("an empty payload must produce no message, got %q", res.Message)
	}
}

// Fail-open, every way the subprocess can misbehave: a Stop handler that
// errored into a block would strand the session.
func TestOrphanGuardFailsOpen(t *testing.T) {
	tests := []struct {
		name   string
		stdout string
		exit   int
	}{
		{"malformed json", "not json at all", 0},
		{"non-zero exit", `{"systemMessage":"x"}`, 3},
		{"empty stdout", "", 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			orphanGuardStub(t, tc.stdout, tc.exit)
			res := orphanGuardHandle("Stop", "", nil, "{}")
			if res.IsBlock() || res.Message != "" {
				t.Errorf("expected a silent allow, got %+v", res)
			}
		})
	}
}

func TestOrphanGuardHonoursKillSwitch(t *testing.T) {
	orphanGuardStub(t, `{"systemMessage":"should not appear"}`, 0)
	t.Setenv("WORKSHOP_DISABLE_ORPHANGUARD", "1")

	if res := orphanGuardHandle("Stop", "", nil, "{}"); res.Message != "" {
		t.Errorf("kill-switch must silence the handler, got %q", res.Message)
	}
}

func TestOrphanGuardIgnoresOtherEvents(t *testing.T) {
	orphanGuardStub(t, `{"systemMessage":"should not appear"}`, 0)

	if res := orphanGuardHandle("SessionStart", "", nil, "{}"); res.Message != "" {
		t.Errorf("only Stop is handled, got %q", res.Message)
	}
}

// A missing interpreter or script is a machine without the guard installed,
// not an error worth reporting on every turn.
func TestOrphanGuardSilentWhenNotInstalled(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	if res := orphanGuardHandle("Stop", "", nil, "{}"); res.Message != "" || res.IsBlock() {
		t.Errorf("expected a silent allow, got %+v", res)
	}
}

// The merge itself is core's: the accumulator is unexported, so a test here
// could only reassemble the results by hand and assert on its own arithmetic.
// core's TestNoticeResultCarriesLevel covers the ordering against the real
// accumulator; what this file has to guarantee is the half core cannot see —
// that this handler puts a level on the result at all.
