package handlers

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/joneshong/hook-observatory/internal/core"
)

func TestPMCommitDir(t *testing.T) {
	tests := []struct {
		name     string
		command  string
		rawInput string
		want     string
	}{
		{
			name:     "-C on the commit invocation wins over an earlier git -C",
			command:  `git -C /a status && git -C /b commit -m x`,
			rawInput: `{"cwd":"/fallback"}`,
			want:     "/b",
		},
		{
			name:     "earlier git -C does not apply to a bare commit",
			command:  `git -C /a status && git commit -m x`,
			rawInput: `{"cwd":"/w"}`,
			want:     "/w",
		},
		{
			name:     "git -C unquoted path",
			command:  `git -C /a/b commit -m x`,
			rawInput: `{"cwd":"/fallback"}`,
			want:     "/a/b",
		},
		{
			name:     "git -C double-quoted path with space",
			command:  `git -C "/a b/c" commit`,
			rawInput: `{"cwd":"/fallback"}`,
			want:     "/a b/c",
		},
		{
			name:     "git -C single-quoted path with space",
			command:  `git -C '/a b/c' commit -m x`,
			rawInput: `{"cwd":"/fallback"}`,
			want:     "/a b/c",
		},
		{
			name:     "leading cd with &&",
			command:  `cd /x/y && git commit -m z`,
			rawInput: `{"cwd":"/fallback"}`,
			want:     "/x/y",
		},
		{
			name:     "leading cd with semicolon",
			command:  `cd /x/y; git commit -m z`,
			rawInput: `{"cwd":"/fallback"}`,
			want:     "/x/y",
		},
		{
			name:     "plain git commit falls back to rawInput cwd",
			command:  `git commit -m z`,
			rawInput: `{"cwd":"/w"}`,
			want:     "/w",
		},
		{
			name:     "plain git commit with no cwd returns empty",
			command:  `git commit -m z`,
			rawInput: `{}`,
			want:     "",
		},
		{
			name:     "plain git commit with empty rawInput returns empty",
			command:  `git commit -m z`,
			rawInput: ``,
			want:     "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := pmCommitDir(tc.command, tc.rawInput); got != tc.want {
				t.Errorf("pmCommitDir(%q, %q) = %q, want %q", tc.command, tc.rawInput, got, tc.want)
			}
		})
	}
}

func TestPMParseGitHubRepo(t *testing.T) {
	tests := []struct {
		name string
		url  string
		want string
	}{
		{
			name: "https without .git",
			url:  "https://github.com/owner/repo",
			want: "owner/repo",
		},
		{
			name: "https with .git",
			url:  "https://github.com/owner/repo.git",
			want: "owner/repo",
		},
		{
			name: "scp-style ssh without .git",
			url:  "git@github.com:owner/repo",
			want: "owner/repo",
		},
		{
			name: "scp-style ssh with .git",
			url:  "git@github.com:owner/repo.git",
			want: "owner/repo",
		},
		{
			name: "ssh url without .git",
			url:  "ssh://git@github.com/owner/repo",
			want: "owner/repo",
		},
		{
			name: "ssh url with .git",
			url:  "ssh://git@github.com/owner/repo.git",
			want: "owner/repo",
		},
		{
			name: "gitlab https url",
			url:  "https://gitlab.com/owner/repo.git",
			want: "",
		},
		{
			name: "gitlab ssh url",
			url:  "git@gitlab.com:owner/repo.git",
			want: "",
		},
		{
			name: "empty string",
			url:  "",
			want: "",
		},
		{
			name: "missing repo segment",
			url:  "https://github.com/owner",
			want: "",
		},
		{
			name: "extra path segment",
			url:  "https://github.com/owner/repo/extra",
			want: "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := pmParseGitHubRepo(tc.url); got != tc.want {
				t.Errorf("pmParseGitHubRepo(%q) = %q, want %q", tc.url, got, tc.want)
			}
		})
	}
}

func initTestGitRepo(t *testing.T, originURL, commitMsg string) (dir string, shortHash string) {
	t.Helper()
	dir = t.TempDir()

	runGit := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
		return strings.TrimSpace(string(out))
	}

	runGit("init")
	runGit("config", "user.name", "Test User")
	runGit("config", "user.email", "test@example.com")
	if originURL != "" {
		runGit("remote", "add", "origin", originURL)
	}
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatalf("write file: %v", err)
	}
	runGit("add", "README.md")
	runGit("-c", "commit.gpgsign=false", "-c", "core.hooksPath=/dev/null", "commit", "-m", commitMsg)
	shortHash = runGit("log", "-1", "--format=%h")
	return dir, shortHash
}

func TestPMHandleCommitSkipsDifferentOriginRepo(t *testing.T) {
	widenPMGitTimeout(t)
	origRunGHBg := pmRunGHBackground
	t.Cleanup(func() { pmRunGHBackground = origRunGHBg })

	var calls [][]string
	pmRunGHBackground = func(args []string) {
		copied := append([]string(nil), args...)
		calls = append(calls, copied)
	}

	dir, _ := initTestGitRepo(t, "https://github.com/someone/other.git", "fix #12")

	res := pmHandleCommit("JonesHong/workshop", dir)
	if len(calls) != 0 {
		t.Fatalf("expected zero gh calls for other repo, got %d: %v", len(calls), calls)
	}
	if res.Message != "" {
		t.Fatalf("expected Allow (empty message) for other repo, got %q", res.Message)
	}
}

// These tests are about what gets synced, not how fast git answers. On a host
// stalled by swap the full suite saw git take seconds per call, and the
// production timeout turned a correct sync into zero calls.
func widenPMGitTimeout(t *testing.T) {
	t.Helper()
	orig := pmGitTimeout
	pmGitTimeout = time.Minute
	t.Cleanup(func() { pmGitTimeout = orig })
}

// A git call that runs out of time skips the sync. That has to show, or it
// reads exactly like "this repo is not the one PM tracks".
func TestPMHandleCommitReportsGitTimeout(t *testing.T) {
	// The fake git answers "remote get-url" itself so the stalled step is the
	// one each case names, not whichever call a loaded host happens to slow.
	answerRemote := "if [ \"$3\" = remote ]; then echo https://github.com/JonesHong/workshop.git; exit 0; fi\n"
	cases := []struct {
		step, msg, script string
		level             core.Level
	}{
		// Whether this repo is tracked is unknown, so it cannot be an alert.
		{"remote get-url", "fix #12", "#!/bin/sh\nsleep 60\n", core.LevelInfo},
		// The tracked repo, and the sync did not happen.
		{"log", "fix #12", "#!/bin/sh\n" + answerRemote + "sleep 60\n", core.LevelAlert},
		// No issue in the message; the branch might have named one.
		{"branch", "chore: tidy", "#!/bin/sh\n" + answerRemote +
			"if [ \"$1\" = branch ]; then sleep 60; fi\nexec " + realGit(t) + " \"$@\"\n", core.LevelInfo},
	}
	for _, c := range cases {
		t.Run(c.step, func(t *testing.T) {
			origRunGHBg := pmRunGHBackground
			t.Cleanup(func() { pmRunGHBackground = origRunGHBg })
			var calls [][]string
			pmRunGHBackground = func(args []string) { calls = append(calls, args) }

			dir, _ := initTestGitRepo(t, "https://github.com/JonesHong/workshop.git", c.msg)

			bin := t.TempDir()
			if err := os.WriteFile(filepath.Join(bin, "git"), []byte(c.script), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			// Long enough that a loaded host still answers the steps the fake
			// does not stall, so the notice names the stalled one.
			orig := pmGitTimeout
			pmGitTimeout = 5 * time.Second
			t.Cleanup(func() { pmGitTimeout = orig })

			res := pmHandleCommit("JonesHong/workshop", dir)
			if len(calls) != 0 {
				t.Fatalf("no git answer, yet gh was called: %v", calls)
			}
			if res.MessageLevel != c.level || !strings.Contains(res.Message, "逾時") || !strings.Contains(res.Message, c.step) {
				t.Fatalf("a %s timeout must be reported by name at level %v, got %+v", c.step, c.level, res)
			}
		})
	}
}

func realGit(t *testing.T) string {
	t.Helper()
	p, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestPMHandleCommitCommentsOnMatchingRepo(t *testing.T) {
	widenPMGitTimeout(t)
	origRunGHBg := pmRunGHBackground
	t.Cleanup(func() { pmRunGHBackground = origRunGHBg })

	var calls [][]string
	pmRunGHBackground = func(args []string) {
		copied := append([]string(nil), args...)
		calls = append(calls, copied)
	}

	dir, shortHash := initTestGitRepo(t, "https://github.com/JonesHong/workshop.git", "fix #12")

	pmHandleCommit("JonesHong/workshop", dir)
	if len(calls) != 1 {
		t.Fatalf("expected exactly 1 gh call, got %d: %v", len(calls), calls)
	}

	args := calls[0]
	joined := strings.Join(args, " ")
	wantPrefix := "issue comment 12 --repo JonesHong/workshop"
	if !strings.Contains(joined, wantPrefix) {
		t.Fatalf("gh args %q missing %q", joined, wantPrefix)
	}

	body := ""
	for i := 0; i < len(args)-1; i++ {
		if args[i] == "--body" {
			body = args[i+1]
			break
		}
	}
	if body == "" {
		t.Fatalf("expected --body argument in gh args: %v", args)
	}
	if !strings.Contains(body, shortHash) {
		t.Errorf("comment body %q does not contain temp repo short hash %q", body, shortHash)
	}
	const wantDisclosure = "\n\n> *本留言由 AI 於自動 triage/sync 產生。*"
	if !strings.HasSuffix(body, wantDisclosure) {
		t.Errorf("comment body %q does not end with disclosure %q", body, wantDisclosure)
	}
}

func TestPMHandleCommitCaseInsensitiveOriginMatch(t *testing.T) {
	widenPMGitTimeout(t)
	origRunGHBg := pmRunGHBackground
	t.Cleanup(func() { pmRunGHBackground = origRunGHBg })

	var calls [][]string
	pmRunGHBackground = func(args []string) {
		copied := append([]string(nil), args...)
		calls = append(calls, copied)
	}

	dir, _ := initTestGitRepo(t, "git@github.com:joneshong/WORKSHOP.git", "fix #12")

	pmHandleCommit("JonesHong/workshop", dir)
	if len(calls) != 1 {
		t.Fatalf("expected case-insensitive match to trigger 1 gh call, got %d", len(calls))
	}
}
