package handlers

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"github.com/joneshong/hook-observatory/internal/core"
)

func init() {
	core.Register("PreToolUse", core.Entry{
		Matcher:    "Bash",
		Handler:    bashSafetyHandle,
		Critical:   true,
		Parallel:   true, // audit2 2026-12-10: reads input; pnpm probe cached behind sync.Once
		ModuleName: "safety",
	})
}

// bashSafetyHandle is the Go port of handlers/bash_safety.py.
//
// Layer-2 defense for Bash tool. Blocks destructive / suspicious commands via
// regex on a segment-split command string. Sub-agents also pass through this.
func bashSafetyHandle(_, toolName string, toolInput map[string]any, _ string) core.HookResult {
	if toolName != "Bash" {
		return core.Allow()
	}
	cmd, _ := toolInput["command"].(string)
	if cmd == "" {
		return core.Allow()
	}
	if reason := checkCommand(cmd); reason != "" {
		return core.Block("Safety hook: " + reason)
	}
	return core.Allow()
}

// --- Core checking logic ----------------------------------------------------

var (
	// sleep N [;&|\n]+ ... ssh — anti-pattern for remote polling loops.
	reSleepSSH = regexp.MustCompile(`(?s)\bsleep\s+\S+\s*[;&|\n]+\s*.*\bssh(\s|$)`)

	reSubshellDollar = regexp.MustCompile(`\$\(([^)]+)\)`)
	reSubshellTick   = regexp.MustCompile("`([^`]+)`")

	reRm             = regexp.MustCompile(`\brm\b(.*)`)
	reShortFlagToken = regexp.MustCompile(`(?:^|\s)-([a-zA-Z]+)`)
	reLongFlag       = regexp.MustCompile(`--(\w[\w-]*)`)
	reSudo           = regexp.MustCompile(`\bsudo\b`)
	reMkfs           = regexp.MustCompile(`\bmkfs\b`)
	reFdisk          = regexp.MustCompile(`\bfdisk\b`)
	reDdFrom         = regexp.MustCompile(`\bdd\b.*\bif=/dev/(zero|urandom|random)\b`)
	reDdTo           = regexp.MustCompile(`\bdd\b.*\bof=/dev/`)
	reChmod777       = regexp.MustCompile(`\bchmod\b.*\b777\b`)
	reGitPush        = regexp.MustCompile(`\bgit\s+push\b`)
	reGitForce       = regexp.MustCompile(`--force(\b|$)`)
	reGitForceLease  = regexp.MustCompile(`--force-with-lease\b`)
	reDashF          = regexp.MustCompile(`(?:^|\s)-[a-zA-Z]*f`)
	reGitResetHard   = regexp.MustCompile(`\bgit\s+reset\b.*--hard\b`)
	reGitCleanForce  = regexp.MustCompile(`\bgit\s+clean\b.*-[a-zA-Z]*f`)
	reNpmPublish     = regexp.MustCompile(`\bnpm\s+publish\b`)
	reYarnPublish    = regexp.MustCompile(`\byarn\s+publish\b`)
	reNpmInstall     = regexp.MustCompile(`\bnpm\s+(install|i|add|ci)\b`)
	reYarnInstall    = regexp.MustCompile(`\byarn\s+(install|add)\b`)
	reBareYarn       = regexp.MustCompile(`^\s*yarn\s*$`)
	reDockerPriv     = regexp.MustCompile(`\bdocker\s+run\b.*--privileged\b`)
	reGhRepoDelete   = regexp.MustCompile(`\bgh\s+repo\s+delete\b`)

	// tmux kill-server without -L/-S resolves to the default socket (or the
	// inherited $TMUX, which in an agent pane IS the live server). PATH-shim
	// indirection is invisible here, so require the socket flag literally
	// (2026-07-11 incident: shim fallthrough killed the live server + 4 sessions).
	reTmuxKillServer = regexp.MustCompile(`\btmux\b([^\n]*?)\bkill-server\b`)
	reTmuxSocketFlag = regexp.MustCompile(`(?:^|\s)-[LS]\S*`)

	// Automation on the owner's own /Applications/Google Chrome.app registers
	// as com.google.Chrome; an orphaned headless copy then swallows every Dock
	// click and the owner's Chrome will not open (2026-09-27: three days, and a
	// warn-only hook was read and overridden the same evening). `chrome` only —
	// chromium / chrome-beta carry their own bundle ids.
	rePlaywrightCLI   = regexp.MustCompile(`(?:^|[^\w.-])(?:playwright-cli|@playwright/cli)(?:[^\w-]|$)`)
	reRealChromeFlag  = regexp.MustCompile(`(?:--browser[=\s]+|\bPLAYWRIGHT_MCP_BROWSER=)["']?chrome["']?(?:[\s;&|)]|$)`)
	reRealChromeBin   = regexp.MustCompile(`/Applications/Google(?:\\ | )Chrome\.app/Contents/MacOS/Google(?:\\ | )Chrome`)
	reAutomationFlags = regexp.MustCompile(`--(?:headless|remote-debugging-port|remote-debugging-pipe)\b`)
)

const realChromeHint = " — it runs the owner's own Google Chrome.app, which then will not open for them. " +
	"Need a real-Chrome identity (Google / YouTube login)? Use the independent clone: " +
	"PLAYWRIGHT_MCP_CONFIG=$HOME/.playwright-profiles/automation-chrome.config.json playwright-cli -s=<s> open <url> " +
	"(set on `open`; the env var overrides --config). Otherwise drop the flag — the default is Chrome for Testing."

func checkCommand(full string) string {
	if reSleepSSH.MatchString(full) {
		return "sleep + ssh polling — dispatch with `fleet dispatch` instead; fleet itself watches the task and `fleet status <id>` reports it"
	}

	// Whole-command, not per segment: `export PLAYWRIGHT_MCP_BROWSER=chrome;
	// playwright-cli open` and `C="/Applications/.../Google Chrome"; "$C"
	// --headless` put the two halves in different segments.
	if rePlaywrightCLI.MatchString(full) && reRealChromeFlag.MatchString(full) {
		return "playwright-cli with the chrome channel" + realChromeHint
	}
	if reRealChromeBin.MatchString(full) && reAutomationFlags.MatchString(full) {
		return "headless / remote-debugging launch of /Applications/Google Chrome.app" + realChromeHint +
			" For a raw launch use $AUTOMATION_CHROME."
	}

	for _, seg := range splitCommands(full) {
		if r := checkSegment(seg); r != "" {
			return r
		}
	}

	for _, m := range reSubshellDollar.FindAllStringSubmatch(full, -1) {
		for _, seg := range splitCommands(m[1]) {
			if r := checkSegment(seg); r != "" {
				return r + " (in subshell)"
			}
		}
	}

	for _, m := range reSubshellTick.FindAllStringSubmatch(full, -1) {
		for _, seg := range splitCommands(m[1]) {
			if r := checkSegment(seg); r != "" {
				return r + " (in subshell)"
			}
		}
	}

	return ""
}

func checkSegment(cmd string) string {
	cmd = strings.TrimSpace(cmd)
	if cmd == "" {
		return ""
	}

	if m := reRm.FindStringSubmatchIndex(cmd); m != nil {
		if r := checkRm(cmd[m[2]:m[3]]); r != "" {
			return r
		}
	}
	if reSudo.MatchString(cmd) {
		return "sudo (privilege escalation)"
	}
	if reMkfs.MatchString(cmd) {
		return "mkfs (format disk)"
	}
	if reFdisk.MatchString(cmd) {
		return "fdisk (partition disk)"
	}
	if reDdFrom.MatchString(cmd) {
		return "dd from /dev/zero or urandom"
	}
	if reDdTo.MatchString(cmd) {
		return "dd writing to device"
	}
	if reChmod777.MatchString(cmd) {
		return "chmod 777"
	}
	if reGitPush.MatchString(cmd) {
		if (reGitForce.MatchString(cmd) && !reGitForceLease.MatchString(cmd)) || reDashF.MatchString(cmd) {
			return "git force push"
		}
	}
	if reGitResetHard.MatchString(cmd) {
		return "git reset --hard"
	}
	if reGitCleanForce.MatchString(cmd) {
		return "git clean with force"
	}
	if reNpmPublish.MatchString(cmd) {
		return "npm publish"
	}
	if reYarnPublish.MatchString(cmd) {
		return "yarn publish"
	}
	if os.Getenv("PNPM_LOCK_DISABLE") != "1" && hasPnpmLock() {
		if reNpmInstall.MatchString(cmd) {
			return "npm install/add/ci blocked — use pnpm (set PNPM_LOCK_DISABLE=1 to override)"
		}
		if reYarnInstall.MatchString(cmd) {
			return "yarn install/add blocked — use pnpm (set PNPM_LOCK_DISABLE=1 to override)"
		}
		if reBareYarn.MatchString(cmd) {
			return "bare yarn blocked — use pnpm install (set PNPM_LOCK_DISABLE=1 to override)"
		}
	}
	if reDockerPriv.MatchString(cmd) {
		return "docker run --privileged"
	}
	if reGhRepoDelete.MatchString(cmd) {
		return "gh repo delete"
	}
	if m := reTmuxKillServer.FindStringSubmatch(cmd); m != nil {
		if !reTmuxSocketFlag.MatchString(m[1]) {
			return "bare tmux kill-server (no -L/-S) — targets the live default server; use tmux -L <test-socket> kill-server"
		}
	}
	return ""
}

func checkRm(args string) string {
	shortFlags := ""
	for _, m := range reShortFlagToken.FindAllStringSubmatch(args, -1) {
		if len(m) > 1 {
			shortFlags += m[1]
		}
	}
	longFlags := map[string]bool{}
	for _, m := range reLongFlag.FindAllStringSubmatch(args, -1) {
		if len(m) > 1 {
			longFlags[m[1]] = true
		}
	}
	hasR := strings.ContainsAny(shortFlags, "rR") || longFlags["recursive"]
	hasF := strings.Contains(shortFlags, "f") || longFlags["force"]
	if !(hasR && hasF) {
		return ""
	}

	// $HOME is taken as the environment gives it; a trailing or doubled slash
	// there would otherwise make every comparison below miss.
	home, _ := os.UserHomeDir()
	if home != "" {
		home = filepath.Clean(home)
	}
	projectRoot := expandUser(core.Cfg().GetPath("project_root"))
	if projectRoot != "" {
		projectRoot = filepath.Clean(projectRoot)
	}

	for _, tok := range strings.Fields(args) {
		if strings.HasPrefix(tok, "-") {
			continue
		}
		tok = strings.Trim(tok, `"'`)
		expanded := filepath.Clean(expandUser(tok))

		switch tok {
		case "/", "*", ".", "..", "/*", "~/*":
			return "rm recursive+force on critical path: " + tok
		}
		if expanded == home {
			return "rm recursive+force on home directory"
		}
		if projectRoot != "" && expanded == projectRoot {
			return "rm recursive+force on project root directory"
		}
		if filepath.IsAbs(expanded) && pathContains(expanded, home) {
			return "rm recursive+force on a parent of the home directory: " + expanded
		}
		if pathContains(home, expanded) {
			rel := strings.TrimPrefix(expanded[len(home):], "/")
			if !strings.Contains(rel, "/") {
				return "rm recursive+force on home-level directory: ~/" + rel
			}
		}
	}
	return ""
}

// pathContains reports whether p lies strictly inside dir. Both are cleaned
// paths; "/" contains every other absolute path, which "dir+/" would miss.
func pathContains(dir, p string) bool {
	if dir == p {
		return false
	}
	if dir == "/" {
		return strings.HasPrefix(p, "/")
	}
	return strings.HasPrefix(p, dir+"/")
}

// splitCommands splits on ;, &&, ||, | while respecting quoted strings.
func splitCommands(cmd string) []string {
	var segments []string
	var cur strings.Builder
	inSingle, inDouble, escaped := false, false, false

	for i := 0; i < len(cmd); i++ {
		c := cmd[i]
		if escaped {
			cur.WriteByte(c)
			escaped = false
			continue
		}
		if c == '\\' {
			escaped = true
			cur.WriteByte(c)
			continue
		}
		if c == '\'' && !inDouble {
			inSingle = !inSingle
			cur.WriteByte(c)
			continue
		}
		if c == '"' && !inSingle {
			inDouble = !inDouble
			cur.WriteByte(c)
			continue
		}
		if !inSingle && !inDouble {
			switch {
			case c == ';':
				segments = append(segments, cur.String())
				cur.Reset()
				continue
			case c == '&' && i+1 < len(cmd) && cmd[i+1] == '&':
				segments = append(segments, cur.String())
				cur.Reset()
				i++
				continue
			case c == '|' && i+1 < len(cmd) && cmd[i+1] == '|':
				segments = append(segments, cur.String())
				cur.Reset()
				i++
				continue
			case c == '|':
				segments = append(segments, cur.String())
				cur.Reset()
				continue
			}
		}
		cur.WriteByte(c)
	}
	if cur.Len() > 0 {
		segments = append(segments, cur.String())
	}
	return segments
}

// --- pnpm-lock caching ------------------------------------------------------

var (
	pnpmOnce sync.Once
	pnpmHas  bool
)

func hasPnpmLock() bool {
	pnpmOnce.Do(func() {
		cwd, err := os.Getwd()
		if err != nil {
			return
		}
		home, _ := os.UserHomeDir()
		for cwd != "/" && cwd != home {
			if _, err := os.Stat(filepath.Join(cwd, "pnpm-lock.yaml")); err == nil {
				pnpmHas = true
				return
			}
			parent := filepath.Dir(cwd)
			if parent == cwd {
				break
			}
			cwd = parent
		}
	})
	return pnpmHas
}

// expandUser resolves the forms of "home directory" that a shell would expand
// before rm ever sees them. Recognising only `~` left `rm -rf $HOME` reading as
// a literal path that matches nothing on the denylist, so it was allowed while
// the shell went on to expand it for real (measured 2026-08-21).
//
// ponytail: string-shape matching, upgrade to resolving the actual target
// before execution if indirect expansion (`D=$HOME; rm -rf $D`) ever shows up.
// A denylist over command text cannot follow a variable through an assignment.
func expandUser(p string) string {
	home, err := os.UserHomeDir()
	if err != nil {
		return p
	}

	// $HOME and ${HOME}, with or without a trailing path.
	for _, prefix := range []string{"${HOME}", "$HOME"} {
		if p == prefix {
			return home
		}
		if strings.HasPrefix(p, prefix+"/") {
			return filepath.Join(home, p[len(prefix)+1:])
		}
	}

	if !strings.HasPrefix(p, "~") {
		return p
	}
	if p == "~" {
		return home
	}
	if strings.HasPrefix(p, "~/") {
		return filepath.Join(home, p[2:])
	}
	return p
}
