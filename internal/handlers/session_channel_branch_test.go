package handlers

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// writeHeadRepo builds a minimal `.git` directory under root with the given
// HEAD content and returns root.
func writeHeadRepo(t *testing.T, root, head string) string {
	t.Helper()
	gitDir := filepath.Join(root, ".git")
	if err := os.MkdirAll(gitDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gitDir, "HEAD"), []byte(head), 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestSessionChannelGitBranch_RepoRootSymbolicRef(t *testing.T) {
	root := writeHeadRepo(t, t.TempDir(), "ref: refs/heads/main\n")
	if got := sessionChannelGitBranch(root); got != "main" {
		t.Fatalf("got %q, want %q", got, "main")
	}
}

func TestSessionChannelGitBranch_WalksUpFromNestedSubdir(t *testing.T) {
	root := writeHeadRepo(t, t.TempDir(), "ref: refs/heads/develop\n")
	deep := filepath.Join(root, "a", "b", "c")
	if err := os.MkdirAll(deep, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := sessionChannelGitBranch(deep); got != "develop" {
		t.Fatalf("got %q, want %q", got, "develop")
	}
}

func TestSessionChannelGitBranch_WorktreeAbsoluteGitdir(t *testing.T) {
	gitDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(gitDir, "HEAD"), []byte("ref: refs/heads/wt-branch\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	dotGit := "gitdir: " + gitDir + "\n"
	if err := os.WriteFile(filepath.Join(work, ".git"), []byte(dotGit), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := sessionChannelGitBranch(work); got != "wt-branch" {
		t.Fatalf("got %q, want %q", got, "wt-branch")
	}
}

func TestSessionChannelGitBranch_WorktreeRelativeGitdir(t *testing.T) {
	// Layout: <root>/main-checkout/.git/worktrees/feat/HEAD and
	// <root>/feat-worktree/.git containing a relative gitdir pointer.
	root := t.TempDir()
	gitDir := filepath.Join(root, "main-checkout", ".git", "worktrees", "feat")
	if err := os.MkdirAll(gitDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gitDir, "HEAD"), []byte("ref: refs/heads/feat\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	work := filepath.Join(root, "feat-worktree")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	rel := "../main-checkout/.git/worktrees/feat\n"
	if err := os.WriteFile(filepath.Join(work, ".git"), []byte("gitdir: "+rel), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := sessionChannelGitBranch(work); got != "feat" {
		t.Fatalf("got %q, want %q", got, "feat")
	}
}

func TestSessionChannelGitBranch_DetachedSHA(t *testing.T) {
	root := writeHeadRepo(t, t.TempDir(), "0123456789abcdef0123456789abcdef01234567\n")
	if got := sessionChannelGitBranch(root); got != "detached" {
		t.Fatalf("got %q, want %q", got, "detached")
	}
}

func TestSessionChannelGitBranch_SlashedBranchName(t *testing.T) {
	root := writeHeadRepo(t, t.TempDir(), "ref: refs/heads/feature/x/y\n")
	if got := sessionChannelGitBranch(root); got != "feature/x/y" {
		t.Fatalf("got %q, want %q", got, "feature/x/y")
	}
}

func TestSessionChannelGitBranch_NonRefPrefixStripsRefs(t *testing.T) {
	root := writeHeadRepo(t, t.TempDir(), "ref: refs/remotes/origin/main\n")
	if got := sessionChannelGitBranch(root); got != "remotes/origin/main" {
		t.Fatalf("got %q, want %q", got, "remotes/origin/main")
	}
}

func TestSessionChannelGitBranch_NotAGitDirectory(t *testing.T) {
	dir := t.TempDir()
	if got := sessionChannelGitBranch(dir); got != "" {
		t.Fatalf("got %q, want empty", got)
	}
}

func TestSessionChannelGitBranch_EmptyCwd(t *testing.T) {
	if got := sessionChannelGitBranch(""); got != "" {
		t.Fatalf("got %q, want empty", got)
	}
}

// Control: the pure-Go parser must agree with the git binary for the checkout
// this test runs in. Skips when git is absent or the package is not inside a
// checkout.
func TestSessionChannelGitBranch_MatchesGitRevParse(t *testing.T) {
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not installed")
	}
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(gitPath, "-C", wd, "rev-parse", "--abbrev-ref", "HEAD")
	out, err := cmd.Output()
	if err != nil {
		t.Skip("test directory is not inside a git checkout")
	}
	want := strings.TrimSpace(string(out))
	if want == "HEAD" {
		want = "detached"
	}
	if got := sessionChannelGitBranch(wd); got != want {
		t.Fatalf("parser=%q, git rev-parse=%q", got, want)
	}
}
