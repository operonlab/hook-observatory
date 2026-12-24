package handlers

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestVerifyCompletionParallelWall(t *testing.T) {
	commands := []string{"sleep 0.3; echo first", "sleep 0.3; echo second", "sleep 0.3; echo third"}
	dir := t.TempDir()
	start := time.Now()
	parallel := vcRunVerify(commands, dir, true)
	parallelWall := time.Since(start)
	start = time.Now()
	sequential := vcRunVerify(commands, dir)
	seqWall := time.Since(start)
	t.Logf("verify_parallel_s=%.3f verify_seq_s=%.3f", parallelWall.Seconds(), seqWall.Seconds())
	if parallelWall >= 800*time.Millisecond || seqWall < 900*time.Millisecond {
		t.Fatalf("unexpected walls: parallel=%v sequential=%v", parallelWall, seqWall)
	}
	for i, result := range parallel {
		if result.cmd != commands[i] || !result.passed || result.output != "" || !sequential[i].passed {
			t.Fatalf("index %d: parallel=%+v sequential=%+v", i, result, sequential[i])
		}
	}
}

func TestVerifyCompletionParallelFailureMatchesSequential(t *testing.T) {
	commands := []string{"echo first", "echo broken; exit 1", "echo third"}
	parallel := vcRunVerify(commands, t.TempDir(), true)
	sequential := vcRunVerify(commands, t.TempDir())
	for i := range commands {
		if parallel[i] != sequential[i] {
			t.Fatalf("index %d parallel=%+v sequential=%+v", i, parallel[i], sequential[i])
		}
	}
	if parallel[1].passed || !strings.Contains(parallel[1].output, "broken") {
		t.Fatalf("failure lost: %+v", parallel[1])
	}
}

func TestVerifyCompletionParallelMaxThree(t *testing.T) {
	commands := []string{"sleep 0.3", "sleep 0.3", "sleep 0.3", "sleep 0.3"}
	start := time.Now()
	results := vcRunVerify(commands, t.TempDir(), true)
	wall := time.Since(start)
	if len(results) != 4 || wall < 600*time.Millisecond || wall >= 1100*time.Millisecond {
		t.Fatalf("bounded parallelism: wall=%v results=%d", wall, len(results))
	}
}

// Auto-detected checks run in parallel only once SubagentStop is switched to
// tree mode: verify_completion gates a code agent's stop, and three checks
// competing for CPU can push a slow one past vcCmdTimeout and fail the gate.
func TestVerifyCompletionAutoDetectParallelFollowsSwitch(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "pyproject.toml"), []byte("[tool.ruff]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOOK_OBS_TREE_EVENTS", "")
	if p, _ := vcFindVerifyConfig(dir, dir)["parallel"].(bool); p {
		t.Fatal("auto-detected checks parallel while SubagentStop tree mode is off")
	}
	t.Setenv("HOOK_OBS_TREE_EVENTS", "SubagentStop")
	if p, _ := vcFindVerifyConfig(dir, dir)["parallel"].(bool); !p {
		t.Fatal("auto-detected checks not parallel with SubagentStop tree mode on")
	}
}
