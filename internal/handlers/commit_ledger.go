// Package handlers — commit_ledger.go
// PostToolUse (Bash) handler — records real git commits to an append-only
// ledger so a later session (revert_memory.go) can tell whether a commit a
// prior session claimed as "done" was subsequently reverted.
//
// Only successful `git commit` commands that print a SHA are recorded; the
// SHA is normalised to its full 40-char form via rev-parse when possible. The
// handler never blocks and never guesses: any parse/resolution failure fails
// open (Allow, nothing recorded). Ledger: ~/.claude/data/commit-claims.jsonl.
package handlers

import (
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/joneshong/hook-observatory/internal/core"
)

func init() {
	core.Register("PostToolUse", core.Entry{
		Matcher:    "Bash",
		Handler:    commitLedgerHandle,
		Critical:   false,
		ModuleName: "telemetry",
	})
}

// Package-level path — overridable in tests so the suite never appends to the
// real ~/.claude/data/commit-claims.jsonl.
var clClaimsPath = cgDefaultDataPath("commit-claims.jsonl")

var (
	// Commit trigger: `git commit`, `git -C <path> commit`, or a `cd … && git
	// commit` compound. A bare Contains("git commit") misses the `-C` form
	// (the "-C <path>" splits the two words apart).
	// `-c key=value` may sit between the repo flag and the verb, and may repeat,
	// so the pattern matches verify_commit.go's rather than assuming one flag.
	clCommitRe = regexp.MustCompile(`git(\s+-[cC]\s+\S+)*\s+commit|cd .+&&.*git commit`)
	// Commit SHA line, e.g. "[main a1b2c3d] feat: subject".
	clShaRe = regexp.MustCompile(`\[[^\]\s]+ ([0-9a-f]{7,40})\]`)
	// rtk condenses successful commit output to a whole `ok <sha>` line.
	clOKShaRe = regexp.MustCompile(`(?m)^ok ([0-9a-f]{7,40})$`)
	// repo resolution layer 1: `git -C <path> …`.
	clGitCRe = regexp.MustCompile(`git\s+-C\s+(\S+)`)
	// repo resolution layer 2: `cd <path> && …`.
	clCdRe = regexp.MustCompile(`cd\s+(.+?)\s*&&`)
)

func commitLedgerHandle(eventType, toolName string, toolInput map[string]any, rawInput string) core.HookResult {
	if eventType != "PostToolUse" || toolName != "Bash" {
		return core.Allow()
	}

	var data map[string]any
	if err := json.Unmarshal([]byte(rawInput), &data); err != nil {
		return core.Allow()
	}

	command, _ := toolInput["command"].(string)
	if command == "" {
		// Fallback to root-level tool_input (some callers pass only rawInput).
		if ti, ok := data["tool_input"].(map[string]any); ok {
			command, _ = ti["command"].(string)
		}
	}
	if command == "" || !clCommitRe.MatchString(command) {
		return core.Allow()
	}

	stdout := clStdout(data["tool_response"])
	if stdout == "" {
		return core.Allow()
	}

	sha := clExtractSHA(stdout)
	if sha == "" {
		return core.Allow() // no SHA printed → don't record, don't guess
	}

	cwd, _ := data["cwd"].(string)
	repo := clResolveRepo(command, cwd)
	if repo == "" {
		return core.Allow() // repo could not be normalised → don't record
	}

	// Normalise sha7 → full 40 via rev-parse; on failure keep what we saw
	// (honest: store the actual known value, not a fabricated one).
	if full := clRevParse(repo, sha); full != "" {
		sha = full
	}

	sessionID, _ := data["session_id"].(string)
	_ = clAppendClaim(clClaim{
		Ts:        time.Now().UTC().Format(time.RFC3339),
		Repo:      repo,
		Sha:       sha,
		Subject:   clSubject(stdout),
		SessionID: sessionID,
		Cwd:       cwd,
	})
	return core.Allow()
}

// clExtractSHA recognises the normal git commit line and rtk's condensed
// success line. The latter is line-anchored so ordinary prose cannot count.
func clExtractSHA(stdout string) string {
	if m := clShaRe.FindStringSubmatch(stdout); m != nil {
		return m[1]
	}
	if m := clOKShaRe.FindStringSubmatch(stdout); m != nil {
		return m[1]
	}
	return ""
}

// clStdout extracts commit stdout from a tool_response in either shape:
// a bare string, or a map carrying "stdout"/"text".
func clStdout(tr any) string {
	switch v := tr.(type) {
	case string:
		return v
	case map[string]any:
		if s, ok := v["stdout"].(string); ok && s != "" {
			return s
		}
		if s, ok := v["text"].(string); ok {
			return s
		}
	}
	return ""
}

// clResolveRepo applies the three-layer fallback (git -C → cd X && → input
// cwd) then normalises the candidate to a repo top-level via rev-parse.
func clResolveRepo(command, cwd string) string {
	var candidate string
	switch {
	case clGitCRe.MatchString(command):
		candidate = clGitCRe.FindStringSubmatch(command)[1]
	case clCdRe.MatchString(command):
		candidate = strings.TrimSpace(clCdRe.FindStringSubmatch(command)[1])
	default:
		candidate = cwd
	}
	candidate = strings.Trim(candidate, `"'`)
	if candidate == "" {
		return ""
	}
	res := core.RunCmd([]string{"git", "-C", candidate, "rev-parse", "--show-toplevel"}, "", 5*time.Second, "")
	if res == nil || res.ExitCode != 0 {
		return ""
	}
	return strings.TrimSpace(res.Stdout)
}

// clRevParse resolves a short SHA to its full 40-char form. Empty on failure.
func clRevParse(repo, sha string) string {
	res := core.RunCmd([]string{"git", "-C", repo, "rev-parse", sha}, "", 5*time.Second, "")
	if res == nil || res.ExitCode != 0 {
		return ""
	}
	full := strings.TrimSpace(res.Stdout)
	if len(full) < 7 {
		return ""
	}
	return full
}

// clSubject pulls the commit subject: the text after "]" on the line that
// matches clShaRe. Compound commands put echo banners before git's output,
// so the first stdout line is not reliably the "[branch sha] subject" line
// (2026-07-17: banners got stored as subjects). Redacts secret-shaped
// substrings via cgRedactSecrets (same package, M1).
func clSubject(stdout string) string {
	for _, line := range strings.Split(stdout, "\n") {
		if !clShaRe.MatchString(line) {
			continue
		}
		if i := strings.IndexByte(line, ']'); i >= 0 {
			return cgRedactSecrets(strings.TrimSpace(line[i+1:]))
		}
	}
	return ""
}

type clClaim struct {
	Ts        string `json:"ts"`
	Repo      string `json:"repo"`
	Sha       string `json:"sha"`
	Subject   string `json:"subject"`
	SessionID string `json:"session_id"`
	Cwd       string `json:"cwd"`
}

// clAppendClaim appends one JSON line to the ledger in a single write
// (≤4KB records are atomic under O_APPEND).
func clAppendClaim(c clClaim) error {
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	f, err := os.OpenFile(clClaimsPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(b)
	return err
}
