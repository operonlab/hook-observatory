package handlers

import (
	"path/filepath"
	"strings"
	"testing"
)

type safetyCase struct {
	name     string
	command  string
	wantFrag string // non-empty means we expect a block containing this fragment
}

func TestBashSafety(t *testing.T) {
	cases := []safetyCase{
		// Allow cases
		{"plain ls", "ls -la", ""},
		{"git push no-force", "git push origin main", ""},
		{"git push force-with-lease", "git push --force-with-lease origin feature", ""},
		{"rm non-recursive", "rm file.txt", ""},
		{"rm recursive in subdir", "rm -rf ~/Documents/old-project", ""},

		// Block cases
		{"sudo", "sudo rm file", "privilege escalation"},
		{"chmod 777", "chmod 777 /etc/passwd", "chmod 777"},
		{"git force push", "git push --force origin main", "force push"},
		{"git -f push", "git push -f origin main", "force push"},
		{"git reset hard", "git reset --hard HEAD~5", "reset --hard"},
		{"mkfs", "mkfs.ext4 /dev/sda1", "mkfs"},
		{"fdisk", "fdisk /dev/sda", "fdisk"},
		{"dd zero", "dd if=/dev/zero of=/tmp/x bs=1M", "dd from /dev/zero"},
		{"dd device", "dd if=/tmp/x of=/dev/sda", "dd writing to device"},
		{"docker privileged", "docker run --privileged image", "privileged"},
		{"gh repo delete", "gh repo delete owner/repo", "gh repo delete"},
		{"npm publish", "npm publish --access public", "npm publish"},
		{"yarn publish", "yarn publish", "yarn publish"},
		{"rm rf slash", "rm -rf /", "critical path"},
		{"rm rf star", "rm -rf *", "critical path"},
		{"rm rf home wildcard", "rm -rf ~/*", "critical path"},
		{"rm rf home", "rm -rf ~", "home directory"},

		// $HOME reaches the shell as the same path `~` does, but the denylist
		// only expanded the tilde — so these were allowed while the shell went
		// on to expand them for real (measured 2026-08-21).
		{"rm rf HOME var", "rm -rf $HOME", "home directory"},
		{"rm rf HOME braced", "rm -rf ${HOME}", "home directory"},
		{"rm rf HOME quoted", `rm -rf "$HOME"`, "home directory"},
		{"rm rf HOME subdir", `rm -rf "$HOME/Documents"`, "home-level directory"},
		{"rm rf HOME deep subdir ok", "rm -rf $HOME/Documents/old-project", ""},

		{"sleep ssh poll", "sleep 60 && ssh host nvidia-smi", "sleep + ssh"},

		// tmux kill-server without an explicit socket targets the live default
		// server (2026-07-11 incident: test shim fell through, killed 4 sessions)
		{"bare tmux kill-server", "tmux kill-server", "bare tmux kill-server"},
		{"bare tmux kill-server abs path", "/opt/homebrew/bin/tmux kill-server 2>/dev/null", "bare tmux kill-server"},
		{"bare tmux kill-server env -u", "env -u TMUX tmux kill-server", "bare tmux kill-server"},
		{"bare tmux kill-server via shim path", `"$SHIMDIR/tmux" kill-server`, "bare tmux kill-server"},
		{"bare tmux kill-server compound", "tmux -L ok kill-server; tmux kill-server", "bare tmux kill-server"},
		{"tmux kill-server -L", "tmux -L llmu-smoke-123 kill-server", ""},
		{"tmux kill-server -L attached", "tmux -Lfoo kill-server", ""},
		{"tmux kill-server -S", "tmux -S /tmp/x/sock kill-server", ""},
		{"tmux kill-session untouched", "tmux kill-session -t main", ""},

		// Automation on the owner's own Chrome.app (2026-09-27). The second
		// block case is the command a session ran after reading the warn-only hook.
		{"pw browser=chrome", "playwright-cli open --browser=chrome", "chrome channel"},
		{"pw browser chrome after profile", "cd $SP/yt-work && playwright-cli -s=ytup open https://studio.youtube.com/ --profile $SP/yt-profile --browser chrome 2>&1 | head -12", "chrome channel"},
		{"pw env browser chrome", "PLAYWRIGHT_MCP_BROWSER=chrome playwright-cli open about:blank", "chrome channel"},
		{"npx pw cli chrome", "npx @playwright/cli open --browser=chrome", "chrome channel"},
		{"real chrome headless quoted", `"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome" --headless=new about:blank`, "Google Chrome.app"},
		{"real chrome cdp escaped", `/Applications/Google\ Chrome.app/Contents/MacOS/Google\ Chrome --remote-debugging-port=9222`, "Google Chrome.app"},
		{"pw env exported earlier", "export PLAYWRIGHT_MCP_BROWSER=chrome; playwright-cli open about:blank", "chrome channel"},
		{"real chrome via variable", `C="/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"; "$C" --headless=new about:blank`, "Google Chrome.app"},
		// Quote / paren before the CLI name: missed until 2026-09-27 (a Codex
		// probe `echo 'playwright-cli ... --browser=chrome'` sailed through).
		{"pw inside bash -c", `bash -c 'playwright-cli open --browser=chrome'`, "chrome channel"},
		{"pw in subshell parens", "(playwright-cli open --browser=chrome)", "chrome channel"},
		{"pw abs path", "/opt/homebrew/bin/playwright-cli open --browser=chrome", "chrome channel"},
		{"pw lookalike name", "my-playwright-cli open --browser=chrome", ""},
		{"pw default", "playwright-cli -s=x open about:blank", ""},
		{"pw chromium", "playwright-cli open --browser=chromium", ""},
		{"pw chrome-beta", "playwright-cli open --browser=chrome-beta", ""},
		{"pw webkit", "playwright-cli open --browser=webkit", ""},
		{"pw clone config", "PLAYWRIGHT_MCP_CONFIG=$HOME/.playwright-profiles/automation-chrome.config.json playwright-cli -s=x open https://studio.youtube.com/", ""},
		{"owner opens chrome", `open -a "Google Chrome"`, ""},
		{"real chrome version", `"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome" --version`, ""},
		{"clone headless", `"$AUTOMATION_CHROME" --headless=new about:blank`, ""},

		// Subshell
		{"subshell sudo", `echo $(sudo whoami)`, "sudo"},
		{"backtick mkfs", "echo `mkfs /dev/sda1`", "mkfs"},

		// Python regex does not distinguish quoted content — kept for parity
		{"quoted sudo still blocks (parity)", `echo "sudo is dangerous"`, "sudo"},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			res := bashSafetyHandle(
				"PreToolUse", "Bash",
				map[string]any{"command": c.command}, "",
			)
			if c.wantFrag == "" {
				if res.IsBlock() {
					t.Errorf("expected allow, got block: %q", res.Reason)
				}
				return
			}
			if !res.IsBlock() {
				t.Errorf("expected block containing %q, got allow", c.wantFrag)
				return
			}
			if !strings.Contains(res.Reason, c.wantFrag) {
				t.Errorf("expected reason to contain %q, got %q", c.wantFrag, res.Reason)
			}
		})
	}
}

// HOME is whatever the environment says, and nothing makes it canonical: a
// trailing slash or a doubled one (TMPDIR ends in "/", so "$TMPDIR/home" has
// one) must not let rm -rf through on the home directory or its children.
func TestBashSafetyUncleanHome(t *testing.T) {
	base := t.TempDir()
	for _, home := range []string{base + "/", filepath.Dir(base) + "//" + filepath.Base(base)} {
		t.Run(home, func(t *testing.T) {
			t.Setenv("HOME", home)
			for _, c := range []struct{ command, wantFrag string }{
				{"rm -rf ~", "home directory"},
				{"rm -rf $HOME", "home directory"},
				{"rm -rf ~/Documents", "home-level directory"},
				{`rm -rf "$HOME/Documents"`, "home-level directory"},
				// Removing a parent of HOME removes HOME.
				{"rm -rf ~/..", "parent of the home directory"},
				{"rm -rf $HOME/..", "parent of the home directory"},
				{"rm -rf " + base + "/..", "parent of the home directory"},
				{"rm -rf " + filepath.Dir(base), "parent of the home directory"},
			} {
				res := bashSafetyHandle("PreToolUse", "Bash", map[string]any{"command": c.command}, "")
				if !res.IsBlock() || !strings.Contains(res.Reason, c.wantFrag) {
					t.Errorf("%s: want block containing %q, got block=%v reason=%q", c.command, c.wantFrag, res.IsBlock(), res.Reason)
				}
			}
		})
	}

	// HOME=/ (root in a container): its children are the top-level dirs, and
	// cleaning must not open "//foo", which matched "home+/" before.
	t.Run("root home", func(t *testing.T) {
		t.Setenv("HOME", "/")
		for _, command := range []string{"rm -rf //foo", "rm -rf /foo"} {
			res := bashSafetyHandle("PreToolUse", "Bash", map[string]any{"command": command}, "")
			if !res.IsBlock() || !strings.Contains(res.Reason, "home-level directory") {
				t.Errorf("%s: want home-level block, got block=%v reason=%q", command, res.IsBlock(), res.Reason)
			}
		}
		if res := bashSafetyHandle("PreToolUse", "Bash", map[string]any{"command": "rm -rf /tmp/a/b"}, ""); res.IsBlock() {
			t.Errorf("rm -rf /tmp/a/b: want allow, got %q", res.Reason)
		}
	})
}

func TestBashSafetyNonBashTool(t *testing.T) {
	res := bashSafetyHandle("PreToolUse", "Write", map[string]any{"command": "sudo rm"}, "")
	if res.IsBlock() {
		t.Errorf("non-Bash tool should pass through, got block: %q", res.Reason)
	}
}

func TestSplitCommands(t *testing.T) {
	got := splitCommands(`echo "a;b" && ls | grep foo`)
	if len(got) != 3 {
		t.Fatalf("expected 3 segments, got %d: %v", len(got), got)
	}
	if !strings.Contains(got[0], `"a;b"`) {
		t.Errorf("quoted semicolon must be preserved, got %q", got[0])
	}
}
