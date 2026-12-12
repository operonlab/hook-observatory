package voicenotify

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

// withTempRegistry points logRegistryDir at a fresh temp dir for the duration of
// a test and restores it afterward. It also stubs the pid resolver by default
// (spec: "fixture 不跑真 pgrep") so registry-writing tests are deterministic and
// never shell out. The default returns a resolvable pid (the test process's own)
// so writeLogBusy proceeds; tests exercising the "no resolvable pid" skip path
// call stubPIDResolver(t, 0) to override.
func withTempRegistry(t *testing.T) string {
	t.Helper()
	prevDir := logRegistryDir
	prevPID := logCLIPIDResolver
	dir := t.TempDir()
	logRegistryDir = dir
	logCLIPIDResolver = func(string) int { return os.Getpid() } // resolvable → writes proceed
	t.Cleanup(func() {
		logRegistryDir = prevDir
		logCLIPIDResolver = prevPID
	})
	return dir
}

// captureRegistryWarn swaps logRegistryWarn for the duration of a test and
// returns a pointer to the slice of cli tags it was called with.
func captureRegistryWarn(t *testing.T) *[]string {
	t.Helper()
	prev := logRegistryWarn
	var got []string
	logRegistryWarn = func(cli string) { got = append(got, cli) }
	t.Cleanup(func() { logRegistryWarn = prev })
	return &got
}

func readRec(t *testing.T, path string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var rec map[string]any
	if err := json.Unmarshal(b, &rec); err != nil {
		t.Fatalf("unmarshal %s: %v", path, err)
	}
	return rec
}

// stubPIDResolver swaps logCLIPIDResolver for the duration of a test.
func stubPIDResolver(t *testing.T, pid int) {
	t.Helper()
	prev := logCLIPIDResolver
	logCLIPIDResolver = func(string) int { return pid }
	t.Cleanup(func() { logCLIPIDResolver = prev })
}

func TestWriteLogBusy_RealCLIPID(t *testing.T) {
	dir := withTempRegistry(t)
	stubPIDResolver(t, 4242)
	p := filepath.Join(dir, "agy-log-424242.json")

	writeLogBusy(p, "agy", "uuid-real-pid")

	rec := readRec(t, p)
	// resolvable CLI pid → record binds to the REAL agent process, so the
	// presence overlay's pid-dedup folds the ps card into this record.
	if int(rec["pid"].(float64)) != 4242 {
		t.Errorf("pid = %v, want resolved CLI pid 4242", rec["pid"])
	}
}

func TestWriteLogBusy_Schema(t *testing.T) {
	dir := withTempRegistry(t)
	stubPIDResolver(t, 7788) // a resolvable CLI pid → record is written
	p := filepath.Join(dir, "agy-log-212800.json")

	writeLogBusy(p, "agy", "e657e6ba-78f6-4289-8071-2000849fca17")

	rec := readRec(t, p)
	if rec["state"] != "busy" {
		t.Errorf("state = %v, want busy", rec["state"])
	}
	if rec["cli"] != "agy" {
		t.Errorf("cli = %v, want agy", rec["cli"])
	}
	if rec["session_id"] != "e657e6ba-78f6-4289-8071-2000849fca17" {
		t.Errorf("session_id = %v", rec["session_id"])
	}
	if int(rec["pid"].(float64)) != 7788 {
		t.Errorf("pid = %v, want resolved CLI pid 7788", rec["pid"])
	}
	// tmux_pane is unresolvable from the log layer → must be empty.
	if rec["tmux_pane"] != "" {
		t.Errorf("tmux_pane = %q, want empty", rec["tmux_pane"])
	}
	if int(rec["v"].(float64)) != 1 {
		t.Errorf("v = %v, want 1", rec["v"])
	}
}

func TestWriteLogBusy_SkipsWhenNoPID(t *testing.T) {
	// An unresolvable CLI pid must NOT fall back to the watcher's own pid: the
	// KeepAlive watcher never dies, so kill-0 GC could never reap the record and
	// it would become a permanent ghost (hermes-3_bc728d.json pid 29098). The
	// write is skipped entirely and a warn is emitted. Both 0 and negative
	// sentinels count as unresolvable.
	for _, badPID := range []int{0, -1} {
		t.Run(strconv.Itoa(badPID), func(t *testing.T) {
			dir := withTempRegistry(t)
			stubPIDResolver(t, badPID)
			warns := captureRegistryWarn(t)
			p := filepath.Join(dir, "hermes-3_bc728d.json")

			writeLogBusy(p, "hermes", "20260706_212800_3_bc728d")

			if _, err := os.Stat(p); !os.IsNotExist(err) {
				t.Errorf("no-pid write must not create a file, but %s exists (err=%v)", p, err)
			}
			if entries, _ := os.ReadDir(dir); len(entries) != 0 {
				t.Errorf("no-pid write left %d files behind, want 0", len(entries))
			}
			if len(*warns) != 1 || (*warns)[0] != "hermes" {
				t.Errorf("expected one warn for cli=hermes, got %v", *warns)
			}
		})
	}
}

func TestDeleteLogBusy_RemovesAndIdempotent(t *testing.T) {
	dir := withTempRegistry(t)
	p := filepath.Join(dir, "codex-log-fd974418.json")
	writeLogBusy(p, "codex", "uuid")
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("entry should exist after write: %v", err)
	}
	deleteLogBusy(p)
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Errorf("entry should be gone after delete, stat err=%v", err)
	}
	// Deleting an absent entry must not panic / error (turn-end may race).
	deleteLogBusy(p)
}

func TestFindRegistryFileBySession_DedupFold(t *testing.T) {
	dir := withTempRegistry(t)
	uuid := "019f37ef-beff-7873-b0b6-8bf8fd974418"

	// Simulate a hook-written entry keyed by the FIRST 8 chars (agent_registry
	// convention) carrying the full session_id.
	hookPath := filepath.Join(dir, "codex-019f37ef.json")
	if err := os.WriteFile(hookPath,
		[]byte(`{"v":1,"cli":"codex","state":"idle","session_id":"`+uuid+`"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	got := findRegistryFileBySession("codex", uuid)
	if got != hookPath {
		t.Errorf("dedup should fold onto existing hook file %s, got %s", hookPath, got)
	}

	// No match for a different session, and empty sid never matches.
	if p := findRegistryFileBySession("codex", "no-such-uuid"); p != "" {
		t.Errorf("unexpected match: %s", p)
	}
	if p := findRegistryFileBySession("codex", ""); p != "" {
		t.Errorf("empty sid must not match, got %s", p)
	}
}

func TestTail8(t *testing.T) {
	cases := map[string]string{
		"019f37ef-beff-7873-b0b6-8bf8fd974418": "fd974418",
		"cli-20260706_212800":                  "6_212800",
		"short":                                "short",
		"":                                     "",
	}
	for in, want := range cases {
		if got := tail8(in); got != want {
			t.Errorf("tail8(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestLogCLIPIDResolver_CodexSkipsAppServer: Codex.app's resident GUI
// app-server shares comm "codex"; the resolver must never pick it, even when
// it is the only survivor (the 2026-07-10 phantom-busy incident bound a dead
// session's entry to the GUI pid, defeating kill-0 GC).
func TestLogCLIPIDResolver_CodexSkipsAppServer(t *testing.T) {
	prev := listCodexProcs
	t.Cleanup(func() { listCodexProcs = prev })

	// A real CLI alongside the app-server → pick the newest true CLI.
	listCodexProcs = func() map[int]string {
		return map[int]string{
			42778: "/Applications/Codex.app/Contents/Resources/codex app-server --analytics-default-enabled",
			50000: "codex exec do-thing",
			51000: "codex",
		}
	}
	if got := logCLIPIDResolver("codex"); got != 51000 {
		t.Errorf("resolver = %d, want newest true CLI 51000", got)
	}

	// Only the app-server left → its pid must never be returned.
	listCodexProcs = func() map[int]string {
		return map[int]string{
			42778: "/Applications/Codex.app/Contents/Resources/codex app-server",
		}
	}
	if got := logCLIPIDResolver("codex"); got == 42778 {
		t.Errorf("resolver returned the GUI app-server pid %d", got)
	}
}

// TestLogCLIPIDResolver_CodexSkipsGUISandbox: ChatGPT.app's `codex sandbox`
// helper has comm "codex" but no "app-server" in argv; being long-lived its
// pid can exceed the real CLI's, so the newest-pid pick would land on it
// (2026-07-13 incident bound a busy record to the sandbox pid). Any
// .app-bundle argv must be skipped.
func TestLogCLIPIDResolver_CodexSkipsGUISandbox(t *testing.T) {
	prev := listCodexProcs
	t.Cleanup(func() { listCodexProcs = prev })

	listCodexProcs = func() map[int]string {
		return map[int]string{
			85632: `/Applications/ChatGPT.app/Contents/Resources/codex sandbox -c default_permissions="node_repl"`,
			29420: "codex --yolo",
		}
	}
	if got := logCLIPIDResolver("codex"); got != 29420 {
		t.Errorf("resolver = %d, want the real CLI 29420 (GUI sandbox excluded)", got)
	}
}
