// hook-observatory: Go drop-in replacement for ~/.claude/hooks/dispatcher.py.
//
// Reads event_type from argv[1] and JSON payload from stdin, delegates to
// internal/core.Dispatch, writes the response to stdout.
//
// Contract (must match Python version byte-for-byte):
//   - Always exit 0
//   - Always output valid JSON (or passthrough text for UserPromptSubmit)
//   - Fail-open: any panic or error returns "{}"
package main

import (
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/joneshong/hook-observatory/internal/workshoplog"

	"github.com/joneshong/hook-observatory/internal/core"

	// Handler packages self-register via init().
	"github.com/joneshong/hook-observatory/internal/handlers"

	"github.com/joneshong/hook-observatory/internal/handlers/voicenotify"
)

// gitSHA is injected at build time via -ldflags.
var gitSHA = "dev"

// version is injected at release time via -ldflags.
var version = "dev"

// detachedEnv marks the re-exec'd detached child (agy fire-and-forget path) so
// it runs the dispatch instead of detaching again.
const detachedEnv = "HOOKOBS_DETACHED"

func main() {
	_ = workshoplog.Init("hook-observatory")

	// Sub-modes: self-exec for detached background workers.
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "--version":
			fmt.Printf("hook-observatory %s (%s)\n", version, gitSHA)
			return
		case "--handoff-card":
			if len(os.Args) != 4 {
				fmt.Fprintln(os.Stderr, "usage: --handoff-card <session_id> <transcript_path>")
				os.Exit(1)
			}
			os.Exit(handlers.HandoffCardMain(os.Args[2], os.Args[3]))
		case "--verify-mark":
			repo := ""
			if len(os.Args) > 2 {
				repo = os.Args[2]
			} else {
				var err error
				repo, err = os.Getwd()
				if err != nil {
					fmt.Fprintln(os.Stderr, "verify-mark:", err)
					os.Exit(1)
				}
			}
			_, toplevel, head, key, err := handlers.VerifyMark(repo)
			if err != nil {
				fmt.Fprintln(os.Stderr, "verify-mark:", err)
				os.Exit(1)
			}
			fmt.Printf("verified %s @ %s → receipt %s\n", toplevel, head, key)
			return
		case "--tts-consumer":
			voicenotify.ConsumerMain()
			return
		case "--tts-checker":
			ident := ""
			if len(os.Args) > 2 {
				ident = os.Args[2]
			}
			voicenotify.CheckerMain(ident)
			return
		case "--tts-summarize":
			jobPath := ""
			if len(os.Args) > 2 {
				jobPath = os.Args[2]
			}
			voicenotify.TTSSummarizeMain(jobPath)
			return
		case "--session-namer-runner":
			sessionID := ""
			if len(os.Args) > 2 {
				sessionID = os.Args[2]
			}
			handlers.SessionNamerRunnerMain(sessionID)
			return
		case "--session-native-runner":
			if len(os.Args) > 3 {
				handlers.SessionNativeRunnerMain(os.Args[2], os.Args[3])
			}
			return
		case "--session-color-runner":
			sessionID, color, pane := "", "", ""
			if len(os.Args) > 2 {
				sessionID = os.Args[2]
			}
			if len(os.Args) > 3 {
				color = os.Args[3]
			}
			if len(os.Args) > 4 {
				pane = os.Args[4]
			}
			handlers.SessionColorRunnerMain(sessionID, color, pane)
			return
		case "--agy-log-watcher":
			voicenotify.AgyWatcherMain()
			return
		}
	}

	eventType := ""
	if len(os.Args) > 1 {
		eventType = os.Args[1]
	}

	// Cross-CLI dialect: argv "--dialect=<cli>" selects the hook protocol
	// (claude, gemini, qwen, agy, copilot, opencode, grok, codex, kimi, hermes).
	// (claude|gemini|qwen|agy|copilot|opencode). Absent → claude (back-compat).
	dialect := core.DialectClaude
	for _, a := range os.Args[2:] {
		if v, ok := strings.CutPrefix(a, "--dialect="); ok {
			dialect = v
		}
		if v, ok := strings.CutPrefix(a, "--modules="); ok {
			var names []string
			for _, n := range strings.Split(v, ",") {
				if n = strings.TrimSpace(n); n != "" {
					names = append(names, n)
				}
			}
			core.SetModuleAllowlist(names)
		}
	}

	// agy/Antigravity fires Stop-type hooks fire-and-forget and KILLS the child
	// ~sub-second — long before our ~1.6s startup+dispatch reaches voice_notify,
	// so TTS never runs (Claude works only because it waits for the hook). Fix:
	// re-exec ourselves detached (setsid) and return immediately. agy's kill hits
	// the already-exited parent; the detached child completes dispatch + TTS spawn
	// on its own. Guarded by an env flag so the child doesn't re-detach.
	if core.NormalizeDialect(dialect) == core.DialectAgy &&
		fireAndForgetEvents[eventType] && os.Getenv(detachedEnv) != "1" {
		child := exec.Command(os.Args[0], os.Args[1:]...)
		child.Env = append(os.Environ(), detachedEnv+"=1")
		child.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		_ = child.Start()
		os.Stdout.Write([]byte("{}\n"))
		return
	}

	raw, readErr := readStdinForEvent(eventType, dialect)
	if readErr != nil {
		captureExchange(eventType, dialect, nil, "stdin read error: "+readErr.Error())
		os.Stdout.Write([]byte("{}\n"))
		return
	}

	// Outer recovery: on any uncaught panic, fail open with valid JSON. The panic
	// is logged to stderr (fail loud to the log), but stdout stays a clean "{}" so
	// the hook contract (valid JSON + exit 0 on every path) holds.
	defer func() {
		if r := recover(); r != nil {
			slog.Error("hook-observatory main panic",
				"event", eventType,
				"panic", fmt.Sprint(r))
			os.Stdout.Write([]byte("{}\n"))
		}
	}()

	output := core.DispatchDialect(eventType, dialect, string(raw))
	captureExchange(eventType, dialect, raw, output)
	if output != "" {
		os.Stdout.Write([]byte(output))
		if output[len(output)-1] != '\n' {
			os.Stdout.Write([]byte("\n"))
		}
	}

	// A block is always in the stdout JSON. Dialects whose CLIs gate on the exit
	// code (2 = block, stderr = reason) also get it here; claude/agy/opencode
	// stay exit 0. The list lives in core.DialectExit.
	if code, stderr := core.DialectExit(dialect, output); code != 0 {
		if stderr != "" {
			fmt.Fprintln(os.Stderr, stderr)
		}
		os.Exit(code)
	}
}

// fireAndForgetEvents are hook events agy spawns without waiting for output and
// kills early. For those we must not block on stdin.
var fireAndForgetEvents = map[string]bool{
	"Stop": true, "SubagentStop": true, "SubagentStart": true, "SessionEnd": true,
}

// readStdinForEvent decides how to read stdin based on dialect + event. For agy
// fire-and-forget events it returns immediately with no payload (the hook gets
// no useful stdin anyway), so handlers run before agy kills the child. Everything
// else uses a bounded read (covers Claude's payload+EOF and any wedged stdin).
func readStdinForEvent(eventType, dialect string) ([]byte, error) {
	if core.NormalizeDialect(dialect) == core.DialectAgy && fireAndForgetEvents[eventType] {
		return nil, nil
	}
	return readStdinWithTimeout(2 * time.Second)
}

// readStdinWithTimeout reads all of stdin but gives up after d if the writer
// never sends EOF (fire-and-forget hooks). Returns whatever arrived so far on
// timeout. The leaked goroutine dies when the short-lived process exits.
func readStdinWithTimeout(d time.Duration) ([]byte, error) {
	type res struct {
		b   []byte
		err error
	}
	ch := make(chan res, 1)
	go func() {
		b, err := io.ReadAll(os.Stdin)
		ch <- res{b, err}
	}()
	select {
	case r := <-ch:
		return r.b, r.err
	case <-time.After(d):
		return nil, nil
	}
}

// captureExchange appends the raw payload and the rendered decision to
// $HOOK_OBSERVATORY_CAPTURE_DIR/<event>.jsonl when that variable is set, and
// does nothing otherwise. It exists to learn what a CLI actually sends: Codex
// documents tool_name "Bash" for shell calls, yet a code-mode exec_command
// matching a block rule ran unblocked (2026-09-27), and only the wire payload
// can say which side is wrong. Opt-in per invocation, so live hooks are untouched.
func captureExchange(eventType, dialect string, raw []byte, output string) {
	dir := os.Getenv("HOOK_OBSERVATORY_CAPTURE_DIR")
	if dir == "" {
		// Some CLIs do not pass the caller's environment to hooks (Codex via
		// prodex did not), so a file under the spool root switches it on too.
		home, _ := os.UserHomeDir()
		b, err := os.ReadFile(home + "/.hook-observatory/capture-dir")
		if err != nil {
			return
		}
		dir = strings.TrimSpace(string(b))
	}
	if dir == "" {
		return
	}
	f, err := os.OpenFile(dir+"/"+eventType+".jsonl", os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		slog.Error("hook capture open failed", "dir", dir, "err", err)
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "{\"dialect\":%q,\"ppid\":%d,\"args\":%q,\"raw\":%q,\"output\":%q}\n",
		dialect, os.Getppid(), strings.Join(os.Args, " "), string(raw), output)
}
