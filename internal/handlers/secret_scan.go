package handlers

import (
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/joneshong/hook-observatory/internal/core"
	"github.com/joneshong/hook-observatory/internal/textutil"
)

func init() {
	core.Register("PreToolUse", core.Entry{
		Matcher:    "Bash",
		Handler:    secretScanHandle,
		Critical:   true,
		ModuleName: "safety",
	})
}

// secretScanHandle is the Go port of handlers/secret_scan.py.
//
// Scans the unpushed git diff for hardcoded secrets before a `git push`.
// Escape hatches: SECRET_SCAN_DISABLE=1 env var, or `# nosec` / `// nosec` line suffix.
// On timeout or diff-fetch failure, warns (message) rather than blocking.
func secretScanHandle(_, toolName string, toolInput map[string]any, rawInput string) core.HookResult {
	if toolName != "Bash" {
		return core.Allow()
	}
	if os.Getenv("SECRET_SCAN_DISABLE") == "1" {
		return core.Allow()
	}

	command, _ := toolInput["command"].(string)
	if command == "" {
		return core.Allow()
	}

	// Only fire on `git push` (not --dry-run)
	if !reGitPushCmd.MatchString(command) {
		return core.Allow()
	}
	if strings.Contains(command, "--dry-run") {
		return core.Allow()
	}

	diffText, ok := ssGetUnpushedDiff(ssResolveRepoDir(command, rawInput))
	if !ok {
		// A scan that could not run is neither clean nor dirty, and the
		// difference matters here: read as "clean", this line is the only
		// thing standing between an unscanned diff and a push.
		return core.Notice{
			Tag:    "secret-scan",
			Level:  core.LevelAlert,
			Head:   "掃描跳過 — 取不到 diff",
			Detail: "查不到，不等於乾淨",
		}.Result()
	}
	if strings.TrimSpace(diffText) == "" {
		return core.Allow()
	}

	findings := ssScanAddedLines(diffText)
	if len(findings) == 0 {
		return core.Allow()
	}

	var sb strings.Builder
	limit := len(findings)
	if limit > 5 {
		limit = 5
	}
	for _, f := range findings[:limit] {
		sb.WriteString("  - ")
		sb.WriteString(f)
		sb.WriteByte('\n')
	}
	if len(findings) > 5 {
		sb.WriteString("  ... and ")
		sb.WriteString(itoa(len(findings) - 5))
		sb.WriteString(" more\n")
	}

	return core.Block(
		"偵測到疑似 secret (" + itoa(len(findings)) + " 處):\n" +
			sb.String() +
			"若為誤報，在行尾加 # nosec 或設 SECRET_SCAN_DISABLE=1",
	)
}

// ---------------------------------------------------------------------------
// Secret patterns — mirrors Python _PATTERNS exactly
// ---------------------------------------------------------------------------

type ssPattern struct {
	re    *regexp.Regexp
	label string
}

var ssPatterns = []ssPattern{
	{regexp.MustCompile(`AKIA[0-9A-Z]{16}`), "AWS Access Key"},
	{regexp.MustCompile(`gh[ps]_[A-Za-z0-9_]{36,}`), "GitHub Token"},
	{regexp.MustCompile(`xox[baprs]-[A-Za-z0-9-]{10,}`), "Slack Token"},
	{regexp.MustCompile(`-----BEGIN .* PRIVATE KEY-----`), "Private Key"}, // nosec
	// Generic secret assignment — case-insensitive
	{regexp.MustCompile(`(?i)(?:api[_-]?key|secret[_-]?key|access[_-]?token|password)\s*[=:]\s*['"][^'"]{12,}`), "Generic Secret Assignment"},
}

// False-positive tokens — lines containing any of these are skipped
var ssFalsePositiveTokens = []string{
	"example", "placeholder", "changeme", "todo", "fixme",
	"your-", "your_", "xxx", "dummy", "fake", "mock", "test_", "sample", "template",
	// Indirection syntax — the literal IS the lookup instruction, so it can never
	// be the secret itself. Without these, a config that does everything right
	// (no hardcoded values, all env lookups) trips the guard on every single line:
	// 2026-08-06 a litellm config with 37 `os.environ/` refs and zero hardcoded
	// keys blocked a push with 35 detections. A guard that fires hardest on the
	// most correct configuration is a guard that gets disabled.
	"os.environ/", // litellm
	"${env:",      // vscode / docker-compose style
	"$env:",       // powershell
	"env(",        // various templating
	"vault:",      // hashicorp vault ref
	"secretref:",  // k8s external-secrets
	"throwaway",   // 演練/測試用的拋棄式憑證
}

// File path substrings that mean "skip this file"
var ssSkipPathPatterns = []string{
	"test/", "tests/", "fixtures/", "mocks/",
	"_archive/", "/archive/",
	".example", ".sample", ".template",
}

// Comment prefixes that mean "skip this line"
var ssCommentPrefixes = []string{"#", "//", "/*", "*", "<!--"}

var reGitPushCmd = regexp.MustCompile(`\bgit\s+push\b`)

// ---------------------------------------------------------------------------
// Diff fetching
// ---------------------------------------------------------------------------

var (
	reGitDashC  = regexp.MustCompile(`\bgit\s+-C\s+(\S+)`)
	reLeadingCd = regexp.MustCompile(`(?:^|&&|;)\s*cd\s+(\S+)`)
)

// ssResolveRepoDir works out **which repo is actually being pushed**.
//
// 2026-08-06: this used to pass "" and therefore inherited the hook process's
// own cwd. Pushing ~/dotfiles got scanned against ~/workshop's 280 unpushed
// commits — the scan was blind to what was really leaving the machine while
// loudly reporting an unrelated repo. A secret scan pointed at the wrong repo
// is wrong in both directions at once.
//
// Precedence: `git -C <dir>` > leading `cd <dir>` > the hook payload's cwd.
func ssResolveRepoDir(command, rawInput string) string {
	if m := reGitDashC.FindStringSubmatch(command); len(m) == 2 {
		return expandHome(m[1])
	}
	if m := reLeadingCd.FindStringSubmatch(command); len(m) == 2 {
		return expandHome(m[1])
	}
	var payload struct {
		Cwd string `json:"cwd"`
	}
	if json.Unmarshal([]byte(rawInput), &payload) == nil && payload.Cwd != "" {
		return payload.Cwd
	}
	return ""
}

func expandHome(p string) string {
	p = strings.Trim(p, `"'`)
	if strings.HasPrefix(p, "~/") {
		if h, err := os.UserHomeDir(); err == nil {
			return h + p[1:]
		}
	}
	return p
}

// ssGetUnpushedDiff returns (diffText, true) or ("", false) on failure.
func ssGetUnpushedDiff(repoDir string) (string, bool) {
	attempts := [][]string{
		{"git", "diff", "@{upstream}..HEAD"},
		{"git", "diff", "origin/main..HEAD"},
		{"git", "log", "-1", "-p", "--format="},
	}
	for _, args := range attempts {
		res := core.RunCmd(args, "", 3*time.Second, repoDir)
		if res != nil && res.ExitCode == 0 {
			return res.Stdout, true
		}
	}
	return "", false
}

// ---------------------------------------------------------------------------
// Line scanning
// ---------------------------------------------------------------------------

func ssScanAddedLines(diffText string) []string {
	var findings []string
	currentFile := ""

	for _, rawLine := range strings.Split(diffText, "\n") {
		// Track current file
		if strings.HasPrefix(rawLine, "+++ b/") {
			currentFile = rawLine[6:]
			continue
		}
		// Only added lines (not the +++ header itself)
		if !strings.HasPrefix(rawLine, "+") || strings.HasPrefix(rawLine, "+++") {
			continue
		}
		addedLine := rawLine[1:] // strip leading +

		// Skip files in skip-path patterns
		if ssMatchesSkipPath(currentFile) {
			continue
		}

		stripped := strings.TrimSpace(addedLine)

		// Skip comment lines
		if ssIsComment(stripped) {
			continue
		}

		// Skip nosec annotations
		if strings.Contains(addedLine, "# nosec") || strings.Contains(addedLine, "// nosec") {
			continue
		}

		// Skip false-positive tokens
		lower := strings.ToLower(addedLine)
		if ssHasFalsePositive(lower) {
			continue
		}

		// Check patterns
		for _, p := range ssPatterns {
			if p.re.MatchString(addedLine) {
				preview := strings.TrimSpace(addedLine)
				if len(preview) > 40 {
					preview = textutil.ClipBytes(preview, 40) + "..."
				}
				findings = append(findings, p.label+" in "+currentFile+": "+preview)
				break // one finding per line
			}
		}
	}
	return findings
}

func ssMatchesSkipPath(file string) bool {
	for _, pat := range ssSkipPathPatterns {
		if strings.Contains(file, pat) {
			return true
		}
	}
	return false
}

func ssIsComment(stripped string) bool {
	for _, pfx := range ssCommentPrefixes {
		if strings.HasPrefix(stripped, pfx) {
			return true
		}
	}
	return false
}

func ssHasFalsePositive(lower string) bool {
	for _, tok := range ssFalsePositiveTokens {
		if strings.Contains(lower, tok) {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// Tiny helpers
// ---------------------------------------------------------------------------

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	buf := [20]byte{}
	pos := len(buf)
	neg := n < 0
	if neg {
		n = -n
	}
	for n > 0 {
		pos--
		buf[pos] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		pos--
		buf[pos] = '-'
	}
	return string(buf[pos:])
}
