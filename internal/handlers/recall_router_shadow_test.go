package handlers

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRecallRouterShadowReturnsImmediately(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "router.py")
	content := "import os, sys, time\nfrom pathlib import Path\nassert os.getsid(0) == os.getpid()\nPath(sys.argv[sys.argv.index('--shadow-log')+1]).write_text('argv-ok')\ntime.sleep(3)\n"
	if err := os.WriteFile(script, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RECALL_ROUTER_SHADOW_SCRIPT", script)
	logPath := filepath.Join(dir, "shadow.jsonl")
	t.Setenv("RECALL_ROUTER_SHADOW_LOG", logPath)
	start := time.Now()
	got := recallRouterShadow("UserPromptSubmit", "", nil, `{"prompt":"test","session_id":"full-session-id"}`)
	elapsed := time.Since(start)
	t.Logf("handler return: %s", elapsed)
	if got.Text != "" {
		t.Fatalf("shadow injected %q", got.Text)
	}
	if elapsed >= 50*time.Millisecond {
		t.Fatalf("handler blocked for %s", elapsed)
	}
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		b, err := os.ReadFile(logPath)
		if err == nil && strings.Contains(string(b), "argv-ok") {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("router did not receive --shadow-log")
}

func TestRecallRouterShadowStartError(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("RECALL_ROUTER_SHADOW_PYTHON", filepath.Join(dir, "missing-python"))
	t.Setenv("RECALL_ROUTER_SHADOW_SCRIPT", filepath.Join(dir, "router.py"))
	logPath := filepath.Join(dir, "shadow.jsonl")
	t.Setenv("RECALL_ROUTER_SHADOW_LOG", logPath)
	recallRouterShadow("UserPromptSubmit", "", nil, `{"prompt":"test","session_id":"full-session-id"}`)
	lines := readRecallLog(t, logPath)
	if len(lines) != 1 || lines[0]["outcome"] != "error" || lines[0]["session_id"] != "full-session-id" {
		t.Fatalf("log: %#v", lines)
	}
}
