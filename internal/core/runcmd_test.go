package core

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A gate command's grandchild inherits the stdout pipe. Killing only the direct
// child leaves Wait blocked on that pipe until the grandchild exits, so the
// timeout is not honoured (2026-09-24: a 10s goal gate held the Stop hook until
// Claude Code killed it at 20s). The timeout must return promptly and take the
// whole process tree down with it.
func TestRunCmdTimeoutKillsGrandchildren(t *testing.T) {
	runners := map[string]func(args []string, timeout time.Duration) *CmdResult{
		"RunCmd": func(args []string, timeout time.Duration) *CmdResult {
			return RunCmd(args, "", timeout, "")
		},
		"RunCmdWithEnv": func(args []string, timeout time.Duration) *CmdResult {
			return RunCmdWithEnv(args, "", timeout, "", nil)
		},
	}
	for name, run := range runners {
		t.Run(name, func(t *testing.T) {
			pidFile := filepath.Join(t.TempDir(), "grandchild.pid")
			script := "sleep 8 & echo $! > " + pidFile + "; wait"

			start := time.Now()
			res := run([]string{"/bin/sh", "-c", script}, 300*time.Millisecond)
			elapsed := time.Since(start)

			if res == nil || !res.TimedOut {
				t.Fatalf("want TimedOut result, got %+v", res)
			}
			if elapsed > 3*time.Second {
				t.Errorf("returned after %v; a 300ms timeout must not wait for the grandchild", elapsed)
			}

			data, err := os.ReadFile(pidFile)
			if err != nil {
				t.Fatalf("grandchild pid not recorded: %v", err)
			}
			pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
			if err != nil {
				t.Fatalf("bad pid %q: %v", data, err)
			}
			deadline := time.Now().Add(2 * time.Second)
			for syscall.Kill(pid, 0) == nil && time.Now().Before(deadline) {
				time.Sleep(50 * time.Millisecond)
			}
			if syscall.Kill(pid, 0) == nil {
				_ = syscall.Kill(pid, syscall.SIGKILL)
				t.Errorf("grandchild %d survived the timeout", pid)
			}
		})
	}
}
