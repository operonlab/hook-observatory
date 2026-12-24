// agent_registry.go — maintains a global AI-agent presence registry under
// /tmp/ai-agents/, one JSON file per agent, so any consumer (pane scanner,
// dashboard, orchestrator) can enumerate live agents and their coarse state
// without walking tmux or parsing transcripts.
//
// File layout: /tmp/ai-agents/<cli>-<key>.json
//
//	key = session_id[:8]  (stable across a session's events)
//	    | "pid<PPID>"     (headless / no session_id)
//
// State machine (coarse, best-effort — a downstream consumer treats a stale
// file as "unknown"):
//
//	UserPromptSubmit / turn start              → busy
//	PermissionRequest (permission dialog open) → waiting-approval (authoritative)
//	Notification ("needs your permission")     → waiting-approval (fallback for
//	                                              versions that don't fire
//	                                              PermissionRequest)
//	PostToolUse (only when waiting-approval)   → busy   (tool ran ⇒ the human
//	                                              approved; clear the badge without
//	                                              stamping busy on every tool call)
//	Stop / turn end                            → idle (before the Stop gates run;
//	                                              back to busy if a gate blocks)
//	SessionEnd / exit                          → file deleted (owner-guarded:
//	                                              kept if another live pid owns it)
//	SubagentStart                             → subagents/<cli>-<key>/<id>.json
//	SubagentStop                              → that subagent file deleted
//	Stop with background_tasks                → subagents/<cli>-<key>/_bg.json
//	                                              snapshot and old-file prune
//
// State-name note: the precise "waiting-approval" replaces the older "blocked"
// on the claude/agy hook path (issue #77). The shared registry contract and some
// sibling reporters still say "blocked"; old readers fold the new value to
// "unknown" (never a crash). See stateWaitingApproval below.
//
// Stop and SessionEnd are both observers: Stop writes idle, SessionEnd deletes.
//
// Writes are atomic: a temp file in the same directory + os.Rename. All failures
// are swallowed — this is a downstream observer and must never break the hook
// chain (Critical:false, always returns core.Allow()).
package handlers

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/joneshong/hook-observatory/internal/core"
)

// agentRegistryDir is a var (not const) so tests can redirect writes to a
// temp dir without racing on the real /tmp/ai-agents. AI_AGENTS_DIR honors the
// registry contract's override knob (dotfiles shell/ai-agents/README.md) —
// without it, integration tests exec'ing the real binary leak fixture entries
// (sid abc123) into the live registry and inflate the status-bar pill.
var agentRegistryDir = func() string {
	if d := os.Getenv("AI_AGENTS_DIR"); d != "" {
		return d
	}
	return "/tmp/ai-agents"
}()

// agentRegistryGetwd resolves the hook process working directory. A var (not a
// direct os.Getwd call) so tests can force the empty-cwd preservation path —
// mirrors the agentRegistryDir seam above.
var agentRegistryGetwd = os.Getwd

// stateWaitingApproval is the coarse state written when the agent is parked on a
// permission dialog (issue #77 — the precise successor to the old "blocked").
//
// Schema drift is intentional and scoped: the shared registry contract
// (dotfiles/shell/ai-agents/README.md, schema v1) still enumerates the
// permission state as "blocked", and the sibling reporters (opencode/pi/kimi/
// codex via ai-agent-report.sh) plus the tmux-webui deck and ai-agents-count.sh
// consumers still key on "blocked". Those live outside this station's territory;
// old readers fold "waiting-approval" to "unknown" (graceful — never a crash).
// Fully closing the loop (contract enum + those two consumers + sibling
// reporters) is the follow-up tracked on issue #77.
const stateWaitingApproval = "waiting-approval"

func init() { RegisterAgentRegistry() }

// RegisterAgentRegistry wires the registry into the dispatcher. Exported so
// tests can re-register the production wiring after core.Reset().
func RegisterAgentRegistry() {
	e := core.Entry{
		Handler:    agentRegistryHandle,
		Critical:   false,
		ModuleName: "telemetry",
	}
	core.Register("UserPromptSubmit", e)
	core.Register("PermissionRequest", e)
	core.Register("PostToolUse", e)
	core.Register("Notification", e)
	core.Register("SubagentStart", e)
	core.Register("SubagentStop", e)
	// Stop is an observer, not a handler. As a deferrable handler it ran after
	// every Stop gate and inside the 5s budget, so a slow gate — or Claude Code
	// killing the hook at its timeout — skipped the idle write and left the agent
	// "busy" for good. Idle now lands before any gate runs; if a gate blocks, the
	// agent keeps working and After puts it back to busy. A killed hook never
	// blocks, so the early idle is the right final answer in that case too.
	core.RegisterObserver("Stop", core.Observer{
		ModuleName: "telemetry",
		Before: func(eventType, raw string) {
			agentRegistryHandle(eventType, "", nil, raw)
		},
		After: agentRegistryStopAfter,
	})
	// SessionEnd runs after Stop on CLIs that fold it, so the delete lands last.
	core.RegisterObserver("SessionEnd", core.Observer{
		ModuleName: "telemetry",
		Before: func(eventType, raw string) {
			agentRegistryHandle(eventType, "", nil, raw)
		},
	})
}

// agentRegistryStopAfter restores busy when a Stop gate blocked: the agent was
// told to keep going, so the idle written before the gates ran no longer holds.
func agentRegistryStopAfter(_, raw string, blocked bool) {
	if !blocked || os.Getenv("CLAUDE_HEADLESS_NO_REGISTRY") == "1" {
		return
	}
	var hook map[string]any
	_ = json.Unmarshal([]byte(raw), &hook)
	if strField(hook, "hook_event_name") == "SessionEnd" {
		return
	}
	sid := strField(hook, "session_id")
	cli := agentRegistryCLI()
	agentRegistryWrite(filepath.Join(agentRegistryDir, cli+"-"+agentRegistryKey(sid)+".json"), cli, "busy", sid)
}

func agentRegistryHandle(eventType, _ string, _ map[string]any, raw string) core.HookResult {
	// Headless `claude -p` children (session-namer) are marked by
	// llmsandbox.SilenceChildEnv with CLAUDE_HEADLESS_NO_REGISTRY=1. They drop TMUX_PANE
	// too, so any entry they wrote would be pane-less and undedupable — a phantom
	// agent per spawn. Skip both write and delete paths (skipping delete is
	// harmless: they never created an entry to remove).
	if os.Getenv("CLAUDE_HEADLESS_NO_REGISTRY") == "1" {
		return core.Allow()
	}

	var hook map[string]any
	_ = json.Unmarshal([]byte(raw), &hook)

	sid := strField(hook, "session_id")
	cli := agentRegistryCLI()
	path := filepath.Join(agentRegistryDir, cli+"-"+agentRegistryKey(sid)+".json")
	subdir := filepath.Join(agentRegistryDir, "subagents", cli+"-"+agentRegistryKey(sid))

	switch eventType {
	case "UserPromptSubmit":
		agentRegistryWrite(path, cli, "busy", sid)
	case "PermissionRequest":
		// Authoritative permission signal: Claude Code fires PermissionRequest
		// the moment a permission dialog appears — the precise "waiting for the
		// human to approve" state, stronger than the tmux-content scan that used
		// to carry it. We only OBSERVE: the empty Allow() result never emits an
		// allow/deny decision, so the user's permission prompt is left untouched.
		agentRegistryWrite(path, cli, stateWaitingApproval, sid)
	case "PostToolUse":
		// A tool completed ⇒ the human approved (or no approval was needed) and
		// the agent is working again. We clear a waiting-approval badge here so it
		// doesn't linger until the next turn boundary. We do NOT stamp busy on
		// every tool call: PreToolUse/PostToolUse fire per-tool and unconditional
		// writes would be the churn this registry deliberately avoids AND would
		// break the "ts stamped only at turn-start/block/turn-end" invariant the
		// deck's stale-detection relies on (tmux-webui external.go
		// staleExternalState). So write only on the waiting-approval → busy edge.
		if agentRegistryState(path) == stateWaitingApproval {
			agentRegistryWrite(path, cli, "busy", sid)
		}
	case "Notification":
		// Fallback permission signal for versions/wirings that don't deliver
		// PermissionRequest. Claude Code's Notification carries a human-readable
		// "message"; classify on it:
		//   "…waiting for your input" → idle reminder, re-fires every few minutes;
		//                               NOT a permission wait — skip (never stomp).
		//   "…needs your permission…" → waiting-approval.
		//   anything else (auth_success / elicitation / …) → not a coarse-state
		//                               signal; leave the current state untouched.
		msg := strField(hook, "message")
		if strings.Contains(msg, "waiting for your input") {
			return core.Allow()
		}
		if isPermissionNotification(msg) {
			agentRegistryWrite(path, cli, stateWaitingApproval, sid)
		}
	case "Stop":
		agentRegistryWrite(path, cli, "idle", sid)
		agentRegistryReconcile(subdir, hook)
	case "SubagentStart":
		id := strField(hook, "agent_id")
		if agentRegistryValidSubagentID(id) {
			agentRegistryAtomicWrite(filepath.Join(subdir, id+".json"), map[string]any{
				"v": 1, "agent_id": id, "agent_type": strField(hook, "agent_type"),
				"session_id": sid, "tmux_pane": os.Getenv("TMUX_PANE"),
				"pid": os.Getppid(), "started": time.Now().Unix(),
			})
		}
	case "SubagentStop":
		id := strField(hook, "agent_id")
		if agentRegistryValidSubagentID(id) {
			_ = os.Remove(filepath.Join(subdir, id+".json"))
		}
	case "SessionEnd":
		agentRegistryRemoveIfOwner(path)
		agentRegistryRemoveOwnSubagents(subdir)
	}
	return core.Allow()
}

// isPermissionNotification reports whether a Notification message is the
// permission prompt ("Claude needs your permission to use <tool>"). Matched
// case-insensitively on "permission"; the idle reminder ("waiting for your
// input") and other notification types never contain it.
func isPermissionNotification(msg string) bool {
	return strings.Contains(strings.ToLower(msg), "permission")
}

// agentRegistryState returns the coarse state recorded in an existing registry
// file, or "" when the file is missing/unreadable/unparseable. Used by the
// PostToolUse clear-on-approval edge to avoid per-tool-call writes.
func agentRegistryState(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	var rec struct {
		State string `json:"state"`
	}
	if json.Unmarshal(data, &rec) != nil {
		return ""
	}
	return rec.State
}

// agentRegistryRemoveIfOwner deletes the registry file only when the exiting
// agent owns it (file pid == our PPID) or the recorded pid is dead. Two
// processes can share a sid-keyed file when the same session is resumed twice
// (2026-07-11: a watchdog clone-restore spawned orphan duplicates; the orphans'
// SessionEnd then deleted the LIVE agents' entries). Unreadable/legacy files
// fall back to unconditional delete.
func agentRegistryRemoveIfOwner(path string) {
	if agentRegistryOwnedByOther(path) {
		return // another live process owns this entry — not ours to delete
	}
	_ = os.Remove(path)
}

// agentRegistryOwnedByOther reports whether the record at path names a live pid
// other than ours. Unreadable/legacy records count as not owned (deletable).
func agentRegistryOwnedByOther(path string) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	var rec struct {
		Pid int `json:"pid"`
	}
	if json.Unmarshal(data, &rec) != nil || rec.Pid <= 0 || rec.Pid == os.Getppid() {
		return false
	}
	// kill(pid,0): nil=alive; EPERM=alive but other-uid. Only ESRCH means dead.
	err = syscall.Kill(rec.Pid, 0)
	return err == nil || err == syscall.EPERM
}

// agentRegistryRemoveOwnSubagents drops this process's subagent files, and any
// whose pid is dead, on SessionEnd. The dir is shared by every process resumed
// under the same session id, so it goes only once no live sibling's file is left.
func agentRegistryRemoveOwnSubagents(dir string) {
	files, _ := filepath.Glob(filepath.Join(dir, "*.json"))
	siblings := 0
	for _, file := range files {
		if filepath.Base(file) == "_bg.json" {
			continue
		}
		if agentRegistryOwnedByOther(file) {
			siblings++
			continue
		}
		_ = os.Remove(file)
	}
	if siblings == 0 {
		_ = os.RemoveAll(dir)
	}
}

func agentRegistryValidSubagentID(id string) bool {
	if len(id) == 0 || len(id) > 64 {
		return false
	}
	for _, c := range id {
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-') {
			return false
		}
	}
	return true
}

func agentRegistryAtomicWrite(path string, rec any) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	data, err := json.Marshal(rec)
	if err != nil {
		return
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return
	}
	name := tmp.Name()
	if _, err = tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(name)
		return
	}
	if err = tmp.Close(); err != nil {
		_ = os.Remove(name)
		return
	}
	if err = os.Chmod(name, 0o644); err != nil {
		_ = os.Remove(name)
		return
	}
	if err = os.Rename(name, path); err != nil {
		_ = os.Remove(name)
	}
}

func agentRegistryReconcile(dir string, hook map[string]any) {
	raw, ok := hook["background_tasks"].([]any)
	if !ok {
		return
	}
	running := make(map[string]bool)
	tasks := make([]map[string]string, 0)
	for _, item := range raw {
		task, ok := item.(map[string]any)
		if !ok {
			continue
		}
		id, _ := task["id"].(string)
		status, _ := task["status"].(string)
		typeName, _ := task["type"].(string)
		description, _ := task["description"].(string)
		if status == "running" {
			running[id] = true
		}
		if typeName == "subagent" || typeName == "teammate" {
			tasks = append(tasks, map[string]string{"id": id, "type": typeName, "description": description, "status": status})
		}
	}
	if _, err := os.Stat(dir); os.IsNotExist(err) && len(tasks) == 0 {
		return
	}
	now := time.Now().Unix()
	agentRegistryAtomicWrite(filepath.Join(dir, "_bg.json"), map[string]any{"v": 1, "ts": now, "tasks": tasks})
	files, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		return
	}
	for _, file := range files {
		if filepath.Base(file) == "_bg.json" {
			continue
		}
		data, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		var rec struct {
			AgentID string `json:"agent_id"`
			Started int64  `json:"started"`
		}
		if json.Unmarshal(data, &rec) != nil || rec.AgentID == "" || rec.Started == 0 {
			continue
		}
		if rec.Started <= now-5 && !running[rec.AgentID] {
			_ = os.Remove(file)
		}
	}
}

// agentRegistryKey derives the per-agent file key: first 8 chars of session_id,
// or "pid<PPID>" when there is no session_id (headless children). PPID is the
// agent process itself (the hook runs as its child), stable across a session.
func agentRegistryKey(sid string) string {
	if len(sid) >= 8 {
		return sid[:8]
	}
	if sid != "" {
		return sid
	}
	return "pid" + strconv.Itoa(os.Getppid())
}

// agentRegistryCLI resolves the calling CLI from the same "--dialect=<cli>" argv
// flag main.go parses. Absent → claude (back-compat default). Returns the
// normalized dialect constant (claude|gemini|qwen|agy|copilot|opencode|grok).
func agentRegistryCLI() string {
	for _, a := range os.Args {
		if v, ok := strings.CutPrefix(a, "--dialect="); ok {
			return core.NormalizeDialect(v)
		}
	}
	return core.DialectClaude
}

// agentRegistryWrite atomically writes the registry record. Best-effort: any
// error aborts silently (never breaks the hook chain).
func agentRegistryWrite(path, cli, state, sid string) {
	if err := os.MkdirAll(agentRegistryDir, 0o755); err != nil {
		return
	}

	host, _ := os.Hostname()
	if i := strings.IndexByte(host, '.'); i > 0 {
		host = host[:i] // hostname -s: strip domain suffix
	}

	// Preserve pane/cwd across events. A single event's env may not carry them
	// (headless_env strips TMUX_PANE for `claude -p` children; Getwd can fail),
	// but an earlier write of the SAME sid file may already hold the real value.
	// Reusing the prior non-empty value keeps the pane↔session binding intact for
	// restore instead of stomping it. Fail-open: any read/parse error falls back
	// to the current (possibly empty) value — the original overwrite behavior.
	pane := os.Getenv("TMUX_PANE")
	cwd, _ := agentRegistryGetwd()
	if pane == "" || cwd == "" {
		if data, err := os.ReadFile(path); err == nil {
			var prev struct {
				TmuxPane string `json:"tmux_pane"`
				Cwd      string `json:"cwd"`
			}
			if json.Unmarshal(data, &prev) == nil {
				if pane == "" {
					pane = prev.TmuxPane
				}
				if cwd == "" {
					cwd = prev.Cwd
				}
			}
		}
	}

	rec := map[string]any{
		"v":          1,
		"cli":        cli,
		"state":      state,
		"pid":        os.Getppid(),
		"tmux_pane":  pane,
		"cwd":        cwd,
		"session_id": sid,
		"host":       host,
		"ts":         time.Now().Unix(),
	}
	data, err := json.Marshal(rec)
	if err != nil {
		return
	}

	tmp, err := os.CreateTemp(agentRegistryDir, ".tmp-*")
	if err != nil {
		return
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return
	}
	tmp.Close()
	_ = os.Chmod(tmpName, 0o644) // CreateTemp defaults to 0600; spec wants 0644
	if err := os.Rename(tmpName, path); err != nil {
		os.Remove(tmpName)
	}
}
