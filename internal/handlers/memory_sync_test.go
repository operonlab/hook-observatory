package handlers

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// stubMemorySyncSpawn swaps the memorySyncSpawn seam to record calls instead
// of launching a real subprocess.
func stubMemorySyncSpawn() (*[][3]string, func()) {
	var calls [][3]string
	orig := memorySyncSpawn
	memorySyncSpawn = func(pythonPath, toolPath, filePath string) {
		calls = append(calls, [3]string{pythonPath, toolPath, filePath})
	}
	return &calls, func() { memorySyncSpawn = orig }
}

// setupMemorySyncHome builds a fake ~/.claude tree under t.TempDir() and
// points os.UserHomeDir() (which reads $HOME on darwin/linux) at it.
func setupMemorySyncHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	// macOS TempDir lives under /var/folders, itself a symlink to
	// /private/var/folders — resolve it now so it matches the
	// filepath.EvalSymlinks(...) the code under test does on the files it
	// writes; otherwise the unresolved $HOME prefix never matches the
	// resolved file path.
	if resolved, err := filepath.EvalSymlinks(home); err == nil {
		home = resolved
	}
	t.Setenv("HOME", home)
	for _, dir := range []string{
		filepath.Join(home, ".claude", "rules"),
		filepath.Join(home, ".claude", "references"),
		filepath.Join(home, ".claude", "skills", "x"),
		filepath.Join(home, ".claude", "projects", "proj1", "memory"),
	} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return home
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestMemorySyncIsMemoryFile(t *testing.T) {
	// Valid memory file
	cases := []struct {
		path string
		want bool
	}{
		{"/tmp/random.md", false},
		{"/nonexistent/path.md", false},
	}
	for _, c := range cases {
		if got := memorySyncIsMemoryFile(c.path); got != c.want {
			t.Errorf("%s: got %v, want %v", c.path, got, c.want)
		}
	}
}

func TestMemorySyncScopedPathsSpawnOnce(t *testing.T) {
	home := setupMemorySyncHome(t)
	pyPath := memorySyncPythonBin()
	toolPath := memorySyncToolPath()

	cases := map[string]string{
		"CLAUDE.md":  filepath.Join(home, ".claude", "CLAUDE.md"),
		"rules":      filepath.Join(home, ".claude", "rules", "coding-discipline.md"),
		"references": filepath.Join(home, ".claude", "references", "infra-registry.md"),
		"memory":     filepath.Join(home, ".claude", "projects", "proj1", "memory", "topic.md"),
	}

	for name, path := range cases {
		t.Run(name, func(t *testing.T) {
			writeFile(t, path, "# content\n")
			calls, restore := stubMemorySyncSpawn()
			defer restore()

			res := memorySyncHandle("PostToolUse", "Write", map[string]any{"file_path": path}, "")

			if res.IsBlock() {
				t.Errorf("handler must never block, got decision=%q", res.Decision)
			}
			if len(*calls) != 1 {
				t.Fatalf("expected exactly 1 spawn call, got %d: %v", len(*calls), *calls)
			}
			got := (*calls)[0]
			resolved, err := filepath.EvalSymlinks(path)
			if err != nil {
				resolved = path
			}
			want := [3]string{pyPath, toolPath, resolved}
			if got != want {
				t.Errorf("spawn args = %v, want %v", got, want)
			}
		})
	}
}

func TestMemorySyncUnscopedPathsDoNotSpawn(t *testing.T) {
	home := setupMemorySyncHome(t)

	memoryDir := filepath.Join(home, ".claude", "projects", "proj1", "memory")
	cases := map[string]string{
		"MEMORY.md index":   filepath.Join(memoryDir, "MEMORY.md"),
		"settings.json":     filepath.Join(home, ".claude", "settings.json"),
		"skill SKILL.md":    filepath.Join(home, ".claude", "skills", "x", "SKILL.md"),
		"nested rules file": filepath.Join(home, ".claude", "rules", "nested", "deep.md"),
	}

	for name, path := range cases {
		t.Run(name, func(t *testing.T) {
			writeFile(t, path, "content\n")
			calls, restore := stubMemorySyncSpawn()
			defer restore()

			memorySyncHandle("PostToolUse", "Write", map[string]any{"file_path": path}, "")

			if len(*calls) != 0 {
				t.Errorf("%s must not spawn, got %d calls: %v", name, len(*calls), *calls)
			}
		})
	}
}

func TestMemorySyncNonEditWriteToolDoesNotSpawn(t *testing.T) {
	home := setupMemorySyncHome(t)
	path := filepath.Join(home, ".claude", "CLAUDE.md")
	writeFile(t, path, "# content\n")

	calls, restore := stubMemorySyncSpawn()
	defer restore()

	memorySyncHandle("PostToolUse", "Read", map[string]any{"file_path": path}, "")

	if len(*calls) != 0 {
		t.Errorf("non-Edit/Write tool must not spawn, got %d calls", len(*calls))
	}
}

func TestMemorySyncSymlinkResolvedBeforeMatching(t *testing.T) {
	home := setupMemorySyncHome(t)
	realFile := filepath.Join(home, ".claude", "rules", "actual.md")
	writeFile(t, realFile, "# real\n")

	outside := t.TempDir()
	symlinkPath := filepath.Join(outside, "link.md")
	if err := os.Symlink(realFile, symlinkPath); err != nil {
		t.Fatal(err)
	}

	calls, restore := stubMemorySyncSpawn()
	defer restore()

	memorySyncHandle("PostToolUse", "Write", map[string]any{"file_path": symlinkPath}, "")

	if len(*calls) != 1 {
		t.Fatalf("expected exactly 1 spawn call for symlink resolving into scope, got %d", len(*calls))
	}
	got := (*calls)[0]
	resolvedReal, err := filepath.EvalSymlinks(realFile)
	if err != nil {
		resolvedReal = realFile
	}
	if got[2] != resolvedReal {
		t.Errorf("spawn filePath = %q, want resolved real path %q (not the symlink %q)", got[2], resolvedReal, symlinkPath)
	}
}

func TestMemorySyncBuildCmdArgsAndSetsid(t *testing.T) {
	var buf bytes.Buffer
	cmd := memorySyncBuildCmd("/usr/bin/python3", "/tool/doc_sync.py", "/abs/path/CLAUDE.md", &buf)

	want := []string{"/usr/bin/python3", "/tool/doc_sync.py", "--file", "/abs/path/CLAUDE.md"}
	if !reflect.DeepEqual(cmd.Args, want) {
		t.Errorf("Args = %v, want %v", cmd.Args, want)
	}
	if cmd.SysProcAttr == nil || !cmd.SysProcAttr.Setsid {
		t.Errorf("SysProcAttr.Setsid not set, got %+v", cmd.SysProcAttr)
	}
	if cmd.Stdin != nil {
		t.Errorf("Stdin should be nil, got %v", cmd.Stdin)
	}
	if cmd.Stdout != &buf || cmd.Stderr != &buf {
		t.Errorf("Stdout/Stderr not wired to the given logWriter")
	}
}

func TestMemorySyncBuildCmdNilLogWriter(t *testing.T) {
	cmd := memorySyncBuildCmd("/usr/bin/python3", "/tool/doc_sync.py", "/abs/path/CLAUDE.md", nil)
	if cmd.Stdout != nil || cmd.Stderr != nil {
		t.Errorf("nil logWriter must leave Stdout/Stderr nil, got stdout=%v stderr=%v", cmd.Stdout, cmd.Stderr)
	}
}
