package handlers

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/joneshong/hook-observatory/internal/core"
)

// notInMonorepo is true only when every witness directory is absent.
func notInMonorepo(witnesses ...string) bool {
	for _, w := range witnesses {
		if _, err := os.Stat(w); !os.IsNotExist(err) {
			return false
		}
	}
	return true
}

// withSweepCLI runs the real goalkeep CLI from this checkout against a temp
// goalkeep dir, so the tests exercise the rule the handler delegates to.
func withSweepCLI(t *testing.T) string {
	t.Helper()
	home, _ := os.UserHomeDir()
	py := filepath.Join(home, ".local", "bin", "python3")
	cli, _ := filepath.Abs(filepath.Join("..", "..", "..", "goalkeep", "cli.py"))
	// The goalkeep CLI lives beside this station in the upstream monorepo; the
	// published repo has no stations/goalkeep at all, so there is nothing to run.
	// libs/ is the second witness: with it present a missing goalkeep is a
	// broken monorepo, and that must fail rather than skip.
	if notInMonorepo(filepath.Dir(cli), filepath.Join("..", "..", "..", "..", "libs")) {
		t.Skip("not inside the upstream monorepo: no stations/goalkeep to sweep with")
	}
	// Inside the monorepo: Fatal, not Skip. A skipped run would report green
	// without having exercised the stale check or the write-back at all.
	for _, p := range []string{py, cli} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("goalkeep CLI not runnable here: %v", err)
		}
	}
	withSweepCmd(t, []string{py, cli, "sweep", "--json"})
	// A decoy in the inherited env: if the handler stopped passing its own
	// goalKeepDir, the CLI would sweep this dir (never the live one) and the
	// stale goal under test would stay active.
	t.Setenv("GOALKEEP_DIR", t.TempDir())
	return withGoalKeepDir(t)
}

func withSweepCmd(t *testing.T, argv []string) {
	t.Helper()
	orig := goalSweepCmd
	goalSweepCmd = func() []string { return argv }
	t.Cleanup(func() { goalSweepCmd = orig })
}

func writeStaleGoal(t *testing.T, dir, session string, age time.Duration) string {
	t.Helper()
	path := filepath.Join(dir, session+".json")
	body := `{"session_id":"` + session + `","status":"active","version":1,"gates":["false"]}`
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-age)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	return path
}

func goalStatus(t *testing.T, path string) string {
	t.Helper()
	var st struct {
		Status string `json:"status"`
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &st); err != nil {
		t.Fatal(err)
	}
	return st.Status
}

func sessionStart(session string) string {
	return `{"hook_event_name":"SessionStart","session_id":"` + session + `","source":"resume"}`
}

func TestGoalSweepStandsDownTheResumedSessionsStaleGoal(t *testing.T) {
	dir := withSweepCLI(t)
	path := writeStaleGoal(t, dir, "s-old", 8*24*time.Hour)

	r := goalSweepHandle("SessionStart", "", nil, sessionStart("s-old"))

	if goalStatus(t, path) != "abandoned" {
		t.Fatalf("stale goal still %q", goalStatus(t, path))
	}
	if !strings.Contains(r.Message, "這個 session 的 goal 已撤下") || !strings.Contains(r.Message, "閒置 8 天") {
		t.Fatalf("resumed session not told its gate is gone: %q", r.Message)
	}
}

func TestGoalSweepIsSilentAboutOtherSessions(t *testing.T) {
	dir := withSweepCLI(t)
	old := writeStaleGoal(t, dir, "s-old", 8*24*time.Hour)
	recent := writeStaleGoal(t, dir, "s-recent", time.Hour)

	r := goalSweepHandle("SessionStart", "", nil, sessionStart("s-new"))

	if r.Message != "" {
		t.Fatalf("housekeeping reported to an unrelated session: %q", r.Message)
	}
	if goalStatus(t, old) != "abandoned" || goalStatus(t, recent) != "active" {
		t.Fatalf("sweep did not run as goalkeep defines it: old=%q recent=%q",
			goalStatus(t, old), goalStatus(t, recent))
	}
}

func TestGoalSweepReportsARunThatFailed(t *testing.T) {
	withGoalKeepDir(t)
	stub := filepath.Join(t.TempDir(), "cli.sh")
	if err := os.WriteFile(stub, []byte("exit 3\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	withSweepCmd(t, []string{"/bin/sh", stub})

	r := goalSweepHandle("SessionStart", "", nil, sessionStart("s1"))

	if r.MessageLevel != core.LevelAlert || !strings.Contains(r.Message, "exit 3") {
		t.Fatalf("failed sweep not surfaced as an alert: level=%v %q", r.MessageLevel, r.Message)
	}
}

func TestGoalSweepStaysQuietWhereGoalkeepIsAbsent(t *testing.T) {
	withGoalKeepDir(t)
	withSweepCmd(t, []string{"/bin/sh", filepath.Join(t.TempDir(), "missing-cli.py")})

	if r := goalSweepHandle("SessionStart", "", nil, sessionStart("s1")); r.Message != "" {
		t.Fatalf("absent goalkeep reported as a problem: %q", r.Message)
	}
}
