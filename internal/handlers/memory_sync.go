package handlers

// memory_sync.go — PostToolUse+Edit/Write: detect writes to files the
// memvault doc-sync mirror cares about and hand them off to the Python CLI
// tool that does the actual sync.
//
// Native files (CLAUDE.md, rules/, references/, memory topic files) stay the
// source of truth; memvault is a mirror kept in sync by:
//
//	~/.local/bin/python3 ~/workshop/schedules/runners/ws_memvault_doc_sync.py --file <abs path>
//
// exit 0 = synced, 1 = some sections failed, 2 = could not tell. That tool
// owns sectioning, idempotency, block types, and frontmatter — this handler
// only detects scope and spawns it. It does NOT POST to memvault itself.
//
// Detachment: the spawned process must survive this hook process exiting
// (hook-observatory returns almost immediately after each event). An
// in-process goroutine does not survive that — the parent's exit can kill it
// mid-flight before a slow call completes (the same failure mode fixed for
// session naming, see session_namer.go's in-proc worker for the pattern this
// deliberately avoids). So the tool is spawned as a real child in its own
// session (SysProcAttr.Setsid) with stdio detached from this process, and we
// return Allow() without waiting on it.
import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/joneshong/hook-observatory/internal/core"
)

// memorySyncDocSyncPyEnv overrides the python interpreter used to launch the
// doc-sync tool. Production always uses pythonBin(); the live probe points
// this at a stand-in script so it can observe detachment without needing the
// real doc-sync tool or its dependencies installed.
const memorySyncDocSyncPyEnv = "HOOKOBS_DOC_SYNC_PY"

func init() {
	core.Register("PostToolUse", core.Entry{
		Matcher:    "Edit|Write",
		Handler:    memorySyncHandle,
		Critical:   false,
		ModuleName: "distill",
	})
}

func memorySyncHandle(_, toolName string, toolInput map[string]any, _ string) core.HookResult {
	if toolName != "Edit" && toolName != "Write" {
		return core.Allow()
	}
	filePath, _ := toolInput["file_path"].(string)
	if filePath == "" {
		return core.Allow()
	}
	if !memorySyncIsSyncedFile(filePath) {
		return core.Allow()
	}

	realPath, err := filepath.EvalSymlinks(filePath)
	if err != nil {
		realPath = filePath
	}

	memorySyncSpawn(memorySyncPythonBin(), memorySyncToolPath(), realPath)
	fmt.Fprintf(os.Stderr, "[memory-sync] spawned detached sync: %s\n", filepath.Base(filePath))
	return core.Allow()
}

// memorySyncIsSyncedFile reports whether path is in the doc-sync mirror
// scope: the global CLAUDE.md, top-level rules/references files, or an
// existing memory topic file. Symlinks are resolved before matching.
func memorySyncIsSyncedFile(path string) bool {
	home, err := os.UserHomeDir()
	if err != nil {
		return false
	}
	claudeDir := filepath.Join(home, ".claude")

	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		real = path
	}
	if !strings.HasSuffix(real, ".md") {
		return false
	}

	if real == filepath.Join(claudeDir, "CLAUDE.md") {
		return true
	}
	if filepath.Dir(real) == filepath.Join(claudeDir, "rules") {
		return true
	}
	if filepath.Dir(real) == filepath.Join(claudeDir, "references") {
		return true
	}

	return memorySyncIsMemoryFile(path)
}

// memorySyncIsMemoryFile reports whether path is a per-session memory topic
// file (~/.claude/projects/*/memory/*.md), excluding the MEMORY.md index.
func memorySyncIsMemoryFile(path string) bool {
	home, _ := os.UserHomeDir()
	projectsDir := filepath.Join(home, ".claude", "projects")

	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		real = path
	}
	if !strings.HasPrefix(real, projectsDir) {
		return false
	}
	if !strings.Contains(real, "/memory/") {
		return false
	}
	base := filepath.Base(real)
	return strings.HasSuffix(base, ".md") && base != "MEMORY.md"
}

// memorySyncPythonBin returns the python3 interpreter to launch the doc-sync
// tool with, honouring memorySyncDocSyncPyEnv for the live probe.
func memorySyncPythonBin() string {
	if v := os.Getenv(memorySyncDocSyncPyEnv); v != "" {
		return v
	}
	return pythonBin()
}

// memorySyncToolPath returns the doc-sync CLI entry point.
func memorySyncToolPath() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, "workshop", "schedules", "runners", "ws_memvault_doc_sync.py")
}

// memorySyncSpawn launches the doc-sync tool detached from this hook process
// and returns without waiting. Replaced in tests to assert on the arguments
// without spawning a real process.
var memorySyncSpawn = func(pythonPath, toolPath, filePath string) {
	logFile, logErr := memorySyncOpenLog()
	var logWriter io.Writer
	if logErr == nil {
		logWriter = logFile
	}

	cmd := memorySyncBuildCmd(pythonPath, toolPath, filePath, logWriter)
	startErr := cmd.Start()
	if logFile != nil {
		logFile.Close()
	}
	if startErr != nil {
		fmt.Fprintf(os.Stderr, "[memory-sync] spawn failed: %v\n", startErr)
		return
	}
	_ = cmd.Process.Release()
}

// memorySyncBuildCmd assembles the detached doc-sync subprocess command:
// `<pythonPath> <toolPath> --file <filePath>`, running in its own session
// (Setsid) so it survives this process exiting. logWriter receives
// stdout/stderr; nil discards them (exec.Cmd's zero value connects to
// /dev/null). Kept separate from memorySyncSpawn so tests can inspect the
// built command without touching the filesystem or spawning anything.
func memorySyncBuildCmd(pythonPath, toolPath, filePath string, logWriter io.Writer) *exec.Cmd {
	cmd := exec.Command(pythonPath, toolPath, "--file", filePath)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Stdin = nil
	if logWriter != nil {
		cmd.Stdout = logWriter
		cmd.Stderr = logWriter
	}
	return cmd
}

// memorySyncOpenLog opens (creating if needed) the memory-sync log file
// under ~/.claude/logs/.
func memorySyncOpenLog() (*os.File, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	logDir := filepath.Join(home, ".claude", "logs")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		return nil, err
	}
	return os.OpenFile(filepath.Join(logDir, "memory-sync.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
}
