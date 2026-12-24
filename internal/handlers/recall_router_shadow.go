package handlers

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"github.com/joneshong/hook-observatory/internal/core"
)

func init() {
	core.Register("UserPromptSubmit", core.Entry{Matcher: "", Handler: recallRouterShadow, Critical: false, ModuleName: "external"})
}

// recallRouterDefaultPython is the owner's interpreter; elsewhere set
// RECALL_ROUTER_SHADOW_PYTHON, or the spawn fails and is logged as an error.
const recallRouterDefaultPython = "/Users/joneshong/.local/bin/python3"

func recallRouterShadow(_, _ string, _ map[string]any, rawInput string) core.HookResult {
	started := time.Now()
	var payload struct {
		Prompt    string `json:"prompt"`
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal([]byte(rawInput), &payload); err != nil {
		// Keep the raw payload available to the child, while logging launch failures below.
		fmt.Fprintf(os.Stderr, "recall_router_shadow: payload decode: %v\n", err)
	}
	head := []rune(payload.Prompt)
	if len(head) > 120 {
		head = head[:120]
	}
	script := os.Getenv("RECALL_ROUTER_SHADOW_SCRIPT")
	if script == "" {
		if home, err := os.UserHomeDir(); err == nil {
			script = filepath.Join(home, "workshop", "mcp", "memvault", "recall_router", "router.py")
		} else {
			fmt.Fprintf(os.Stderr, "recall_router_shadow: home: %v\n", err)
		}
	}
	logPath := os.Getenv("RECALL_ROUTER_SHADOW_LOG")
	if logPath == "" {
		if home, err := os.UserHomeDir(); err == nil {
			logPath = filepath.Join(home, "Claude", "memvault", "logs", "recall-router-shadow.log")
		} else {
			fmt.Fprintf(os.Stderr, "recall_router_shadow: log home: %v\n", err)
		}
	}
	python := os.Getenv("RECALL_ROUTER_SHADOW_PYTHON")
	if python == "" {
		python = recallRouterDefaultPython
	}
	cmd := exec.Command(python, "-I", script, "--shadow-log", logPath)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	null, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		logRecallShadowError(logPath, payload.SessionID, string(head), started, err)
		return core.Allow()
	}
	cmd.Stdout, cmd.Stderr = null, null
	stdin, err := cmd.StdinPipe()
	if err != nil {
		_ = null.Close()
		logRecallShadowError(logPath, payload.SessionID, string(head), started, err)
		return core.Allow()
	}
	if err = cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = null.Close()
		logRecallShadowError(logPath, payload.SessionID, string(head), started, err)
		return core.Allow()
	}
	// Write the payload synchronously: this hook process exits as soon as we
	// return, and a goroutine dies with it (the old PreCompact extractor never
	// completed for that reason). The child reads stdin at startup, so even a
	// payload larger than the pipe buffer only blocks for its startup time.
	// The child is not waited on; with Setsid it outlives us and launchd reaps it.
	if _, err := stdin.Write([]byte(rawInput)); err != nil {
		logRecallShadowError(logPath, payload.SessionID, string(head), started, err)
	}
	if err := stdin.Close(); err != nil {
		logRecallShadowError(logPath, payload.SessionID, string(head), started, err)
	}
	_ = null.Close()
	return core.Allow()
}

func logRecallShadowError(path, sessionID, head string, started time.Time, cause error) {
	record := map[string]any{"ts": time.Now().UTC().Format(time.RFC3339Nano), "session_id": sessionID, "prompt_head": head, "outcome": "error", "ms": time.Since(started).Milliseconds(), "items": []any{}, "error_type": fmt.Sprintf("%T", cause)}
	data, err := json.Marshal(record)
	if err != nil {
		fmt.Fprintf(os.Stderr, "recall_router_shadow: marshal log: %v\n", err)
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		fmt.Fprintf(os.Stderr, "recall_router_shadow: mkdir log: %v\n", err)
		return
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		fmt.Fprintf(os.Stderr, "recall_router_shadow: open log: %v\n", err)
		return
	}
	if _, err := file.Write(append(data, '\n')); err != nil {
		fmt.Fprintf(os.Stderr, "recall_router_shadow: write log: %v\n", err)
	}
	if err := file.Close(); err != nil {
		fmt.Fprintf(os.Stderr, "recall_router_shadow: close log: %v\n", err)
	}
}
