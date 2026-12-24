package handlers

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// clInitRepo builds a real git repo with one commit and returns the repo
// top-level path, the commit's full SHA, and its 7-char short SHA. It skips
// the test if git is unavailable.
func clInitRepo(t *testing.T) (repo, full, short string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	dir := t.TempDir()
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run("init", "-q")
	run("config", "user.email", "t@t.co")
	run("config", "user.name", "tester")
	if err := os.WriteFile(filepath.Join(dir, "f.txt"), []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "f.txt")
	run("commit", "-q", "-m", "feat: add feature")
	full = run("rev-parse", "HEAD")
	// t.TempDir may sit under a symlinked /var → /private/var; rev-parse
	// --show-toplevel returns the resolved path, so resolve dir the same way.
	top := run("rev-parse", "--show-toplevel")
	return top, full, full[:7]
}

// clRunPost drives the handler with a fresh ledger path and returns the parsed
// ledger records (nil if the file was never created).
func clRunPost(t *testing.T, command string, toolResponse any, cwd string) []clClaim {
	t.Helper()
	ledger := filepath.Join(t.TempDir(), "commit-claims.jsonl")
	old := clClaimsPath
	clClaimsPath = ledger
	t.Cleanup(func() { clClaimsPath = old })

	raw, err := json.Marshal(map[string]any{
		"tool_name":     "Bash",
		"tool_input":    map[string]any{"command": command},
		"tool_response": toolResponse,
		"cwd":           cwd,
		"session_id":    "sess-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	res := commitLedgerHandle("PostToolUse", "Bash", map[string]any{"command": command}, string(raw))
	if res.Decision == "block" {
		t.Fatalf("commit_ledger must never block, got %+v", res)
	}
	return clReadLedger(t, ledger)
}

func clReadLedger(t *testing.T, path string) []clClaim {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var out []clClaim
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line == "" {
			continue
		}
		var c clClaim
		if err := json.Unmarshal([]byte(line), &c); err != nil {
			t.Fatalf("bad ledger line %q: %v", line, err)
		}
		out = append(out, c)
	}
	return out
}

// --- SHA extraction + rev-parse normalisation ----------------------------

func TestCommitLedgerFullShaViaRevParse(t *testing.T) {
	repo, full, short := clInitRepo(t)
	stdout := "[main " + short + "] feat: add feature\n 1 file changed"
	claims := clRunPost(t, "git -C "+repo+" commit -m x", stdout, "")
	if len(claims) != 1 {
		t.Fatalf("want 1 claim, got %d", len(claims))
	}
	if claims[0].Sha != full {
		t.Errorf("want full sha %s, got %s", full, claims[0].Sha)
	}
	if claims[0].Repo != repo {
		t.Errorf("want repo %s, got %s", repo, claims[0].Repo)
	}
	if claims[0].Subject != "feat: add feature" {
		t.Errorf("subject mismatch: %q", claims[0].Subject)
	}
}

func TestCommitLedgerRevParseFallbackKeepsShort(t *testing.T) {
	repo, _, _ := clInitRepo(t)
	// A short SHA that does not resolve in the repo → keep it verbatim.
	stdout := "[main deadbee] chore: nothing"
	claims := clRunPost(t, "git -C "+repo+" commit -m x", stdout, "")
	if len(claims) != 1 {
		t.Fatalf("want 1 claim, got %d", len(claims))
	}
	if claims[0].Sha != "deadbee" {
		t.Errorf("want short sha kept as deadbee, got %s", claims[0].Sha)
	}
}

func TestCommitLedgerNoShaNotRecorded(t *testing.T) {
	repo, _, _ := clInitRepo(t)
	// nothing-to-commit output carries no SHA line.
	claims := clRunPost(t, "git -C "+repo+" commit -m x", "nothing to commit, working tree clean", "")
	if claims != nil {
		t.Fatalf("no SHA → must not record, got %+v", claims)
	}
}

func TestCommitLedgerOutputSHAForms(t *testing.T) {
	repo, _, _ := clInitRepo(t)
	for _, tc := range []struct {
		name, command, stdout string
		want                  bool
	}{
		{"bracket", "git -C " + repo + " commit -m x", "[main 88df715] subject", true},
		{"rtk ok", "rtk git -C " + repo + " commit -m x", "ok 88df715", true},
		// -c sits between the repo flag and the verb, and repeats.
		{"identity flags", "rtk git -C " + repo + " -c user.name=trial -c user.email=t@l commit -m x", "ok 88df715", true},
		{"bare ok", "git -C " + repo + " commit -m x", "ok", false},
		{"prose ok", "git -C " + repo + " commit -m x", "looks ok 88df715 to me", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			claims := clRunPost(t, tc.command, tc.stdout, "")
			if (len(claims) == 1) != tc.want {
				t.Fatalf("claims = %+v, want recorded=%v", claims, tc.want)
			}
			if tc.want && claims[0].Repo != repo {
				t.Errorf("repo = %q, want %q", claims[0].Repo, repo)
			}
		})
	}
}

// --- repo resolution three-layer fallback --------------------------------

func TestCommitLedgerRepoViaGitDashC(t *testing.T) {
	repo, _, short := clInitRepo(t)
	claims := clRunPost(t, "git -C "+repo+" commit -m x", "[main "+short+"] feat: add feature", "")
	if len(claims) != 1 || claims[0].Repo != repo {
		t.Fatalf("git -C layer: want repo %s, got %+v", repo, claims)
	}
}

func TestCommitLedgerRepoViaCdPrefix(t *testing.T) {
	repo, _, short := clInitRepo(t)
	claims := clRunPost(t, "cd "+repo+" && git commit -m x", "[main "+short+"] feat: add feature", "")
	if len(claims) != 1 || claims[0].Repo != repo {
		t.Fatalf("cd && layer: want repo %s, got %+v", repo, claims)
	}
}

func TestCommitLedgerRepoViaInputCwd(t *testing.T) {
	repo, _, short := clInitRepo(t)
	claims := clRunPost(t, "git commit -m x", "[main "+short+"] feat: add feature", repo)
	if len(claims) != 1 || claims[0].Repo != repo {
		t.Fatalf("cwd layer: want repo %s, got %+v", repo, claims)
	}
	if claims[0].Cwd != repo {
		t.Errorf("want cwd %s, got %s", repo, claims[0].Cwd)
	}
}

func TestCommitLedgerNonRepoCwdNotRecorded(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	plain := t.TempDir() // not a git repo
	claims := clRunPost(t, "git commit -m x", "[main abc1234] feat: x", plain)
	if claims != nil {
		t.Fatalf("non-repo cwd → must not record, got %+v", claims)
	}
}

// --- tool_response shapes ------------------------------------------------

func TestCommitLedgerResponseMapShape(t *testing.T) {
	repo, full, short := clInitRepo(t)
	resp := map[string]any{"stdout": "[main " + short + "] feat: add feature", "stderr": ""}
	claims := clRunPost(t, "git -C "+repo+" commit -m x", resp, "")
	if len(claims) != 1 || claims[0].Sha != full {
		t.Fatalf("map response: want full sha %s, got %+v", full, claims)
	}
}

func TestCommitLedgerBadResponseNoPanic(t *testing.T) {
	repo, _, _ := clInitRepo(t)
	// numeric tool_response is neither string nor map → clStdout returns "".
	claims := clRunPost(t, "git -C "+repo+" commit -m x", 12345, "")
	if claims != nil {
		t.Fatalf("bad response → must not record, got %+v", claims)
	}
}

// --- redaction + non-commit ----------------------------------------------

func TestCommitLedgerRedactsLongTokens(t *testing.T) {
	repo, _, short := clInitRepo(t)
	stdout := "[main " + short + "] add key AKIAIOSFODNN7EXAMPLEDEADBEEF12345"
	claims := clRunPost(t, "git -C "+repo+" commit -m x", stdout, "")
	if len(claims) != 1 {
		t.Fatalf("want 1 claim, got %d", len(claims))
	}
	if strings.Contains(claims[0].Subject, "AKIAIOSFODNN7EXAMPLEDEADBEEF12345") {
		t.Errorf("long token must be redacted: %q", claims[0].Subject)
	}
	if !strings.Contains(claims[0].Subject, "<redacted>") {
		t.Errorf("want <redacted> marker, got %q", claims[0].Subject)
	}
}

func TestCommitLedgerNonCommitIgnored(t *testing.T) {
	claims := clRunPost(t, "git status", "[main abc1234] not a commit", "")
	if claims != nil {
		t.Fatalf("non-commit command → must not record, got %+v", claims)
	}
}

func TestCommitLedgerWrongEventIgnored(t *testing.T) {
	ledger := filepath.Join(t.TempDir(), "commit-claims.jsonl")
	old := clClaimsPath
	clClaimsPath = ledger
	t.Cleanup(func() { clClaimsPath = old })
	res := commitLedgerHandle("PreToolUse", "Bash", map[string]any{"command": "git commit -m x"}, "{}")
	if res.Decision != "" {
		t.Fatalf("wrong event must Allow, got %+v", res)
	}
	if _, err := os.Stat(ledger); err == nil {
		t.Fatalf("wrong event must not create ledger")
	}
}

// Compound commands print echo banners before git's output; the subject must
// come from the "[branch sha]" line, not stdout's first line (2026-07-17
// live-data bug: banners like "===== 1. 安裝 hook =====" stored as subjects).
func TestCommitLedgerSubjectSkipsBannerLines(t *testing.T) {
	repo, _, short := clInitRepo(t)
	stdout := "===== 1. 安裝 hook =====\nsome progress line\n[main " + short + "] feat(security): real subject\n 1 file changed"
	claims := clRunPost(t, "echo banner && git -C "+repo+" commit -m x", stdout, "")
	if len(claims) != 1 {
		t.Fatalf("want 1 claim, got %d", len(claims))
	}
	if claims[0].Subject != "feat(security): real subject" {
		t.Errorf("subject mismatch: %q", claims[0].Subject)
	}
}
