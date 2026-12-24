package handlers

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/joneshong/hook-observatory/internal/clients"
	"github.com/joneshong/hook-observatory/internal/core"
)

func init() {
	entry := core.Entry{
		Handler:    pmAutopilotHandle,
		ModuleName: "pm_autopilot",
	}
	core.Register("SessionStart", entry)
	core.Register("PostToolUse", core.Entry{
		Matcher:    "Bash",
		Handler:    pmAutopilotHandle,
		ModuleName: "pm_autopilot",
	})
	core.Register("Stop", entry)
}

const pmMaxSyncIssues = 3

// pmStateMaxAge bounds how long a kept list may still name a candidate: a list
// kept through failed listings can hold an issue closed since.
const pmStateMaxAge = 24 * time.Hour

// Replaced in tests.
var (
	pmStateFile       = "/tmp/pm-autopilot-state.json"
	pmRunGH           = clients.RunGH
	pmRunGHBackground = clients.RunGHBackground
)

const pmAIDisclosure = "\n\n> *本留言由 AI 於自動 triage/sync 產生。*"

var (
	pmIssueRe       = regexp.MustCompile(`(?:Closes|Fixes|Refs|Part of)\s+#(\d+)|(?:^|[^\w])#(\d+)\b`)
	pmBranchIssueRe = regexp.MustCompile(`#(\d+)`)
	pmGitCommitRe   = regexp.MustCompile(`\bgit(?:\s+-[Cc]\s+(?:"[^"]+"|'[^']+'|\S+))*\s+commit\b`)
	pmGitDashCRe    = regexp.MustCompile(`\bgit\s+-C\s+(?:"([^"]+)"|'([^']+)'|(\S+))`)
	pmLeadingCdRe   = regexp.MustCompile(`^\s*cd\s+(?:"([^"]+)"|'([^']+)'|([^;&\s]+))\s*(?:&&|;)`)
)

func pmRepo() string {
	// Prefer env var (easy override in tests)
	if r := os.Getenv("PM_AUTOPILOT_REPO"); r != "" {
		return r
	}
	// Read from config YAML directly — github.repo is a top-level key
	// that core.Config doesn't expose, so we read config files ourselves.
	// HOOK_OBSERVATORY_ROOT (preferred) / HOOK_DISPATCHER_ROOT (backward-compat) override default.
	root := os.Getenv("HOOK_OBSERVATORY_ROOT")
	if root == "" {
		root = os.Getenv("HOOK_DISPATCHER_ROOT")
	}
	if root == "" {
		home, _ := os.UserHomeDir()
		root = filepath.Join(home, "workshop", "stations", "hook-observatory")
	}
	for _, name := range []string{"config.yaml", "config.example.yaml"} {
		data, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			continue
		}
		// Simple extraction: github:\n  repo: "owner/repo"
		lines := strings.Split(string(data), "\n")
		inGithub := false
		for _, line := range lines {
			trimmed := strings.TrimSpace(line)
			if trimmed == "github:" {
				inGithub = true
				continue
			}
			if inGithub {
				if strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") {
					if strings.HasPrefix(trimmed, "repo:") {
						val := strings.TrimSpace(strings.TrimPrefix(trimmed, "repo:"))
						val = strings.Trim(val, `"'`)
						if val != "" {
							return val
						}
					}
				} else {
					inGithub = false
				}
			}
		}
	}
	return ""
}

func pmAutopilotHandle(eventType, toolName string, toolInput map[string]any, rawInput string) core.HookResult {
	repo := pmRepo()
	if repo == "" {
		return core.Allow()
	}
	switch eventType {
	case "SessionStart":
		return pmSessionStart(repo)
	case "PostToolUse":
		if toolName == "Bash" {
			return pmPostBash(toolInput, repo, rawInput)
		}
	case "Stop":
		return pmOnStop(pmLoadState(), noticeSessionID(rawInput))
	}
	return core.Allow()
}

// ---------------------------------------------------------------------------
// A. SessionStart
// ---------------------------------------------------------------------------

func pmSessionStart(repo string) core.HookResult {
	out, err := pmRunGH([]string{
		"issue", "list", "--state", "open",
		"--json", "number,title,labels",
		"--limit", "20", "--repo", repo,
	})
	// A failed or unreadable listing says nothing about the issues: keep the last
	// state, and say so. Writing it as empty told every session's Stop there was
	// no candidate, and each named it again once the listing came back.
	var issues []map[string]any
	if err == nil {
		err = json.Unmarshal([]byte(out), &issues)
	}
	if err != nil {
		return pmListingFailedNotice(pmLoadState(), time.Now())
	}
	if len(issues) == 0 {
		pmSaveState(map[string]any{"issues": []any{}, "in_progress": []any{}, "ready": []any{}})
		return core.Allow()
	}

	var inProgress, blocked, ready []map[string]any
	for _, issue := range issues {
		labels := pmLabelNames(issue)
		switch {
		case pmHasLabel(labels, "in-progress"):
			inProgress = append(inProgress, issue)
		case pmHasLabel(labels, "blocked"):
			blocked = append(blocked, issue)
		default:
			ready = append(ready, issue)
		}
	}

	// Save state
	inProgressNums := pmNumbers(inProgress)
	readyNums := pmNumbers(ready)
	blockedNums := pmNumbers(blocked)
	pmSaveState(map[string]any{
		"issues":      issues,
		"in_progress": inProgressNums,
		"ready":       readyNums,
		"blocked":     blockedNums,
	})

	// Build markdown
	var parts []string
	parts = append(parts, "## GitHub PM Status")

	if len(inProgress) > 0 {
		parts = append(parts, "### In Progress")
		for _, i := range inProgress {
			num, _ := i["number"].(float64)
			title, _ := i["title"].(string)
			labels := pmLabelNames(i)
			var extra []string
			for _, l := range labels {
				if l != "in-progress" {
					extra = append(extra, l)
				}
			}
			suffix := ""
			if len(extra) > 0 {
				suffix = fmt.Sprintf(" (%s)", strings.Join(extra, ", "))
			}
			parts = append(parts, fmt.Sprintf("- #%d %s%s", int(num), title, suffix))
		}
	}

	if len(blocked) > 0 {
		parts = append(parts, "### Blocked")
		for _, i := range blocked {
			num, _ := i["number"].(float64)
			title, _ := i["title"].(string)
			parts = append(parts, fmt.Sprintf("- #%d %s", int(num), title))
		}
	}

	if len(ready) > 0 {
		parts = append(parts, "### Ready")
		limit := ready
		if len(limit) > 5 {
			limit = limit[:5]
		}
		for _, i := range limit {
			num, _ := i["number"].(float64)
			title, _ := i["title"].(string)
			labels := pmLabelNames(i)
			suffix := ""
			if len(labels) > 0 {
				suffix = fmt.Sprintf(" (%s)", strings.Join(labels, ", "))
			}
			parts = append(parts, fmt.Sprintf("- #%d %s%s", int(num), title, suffix))
		}
		if len(ready) > 5 {
			parts = append(parts, fmt.Sprintf("  ... and %d more", len(ready)-5))
		}
	}

	parts = append(parts, fmt.Sprintf(
		"**Total**: %d open (%d in-progress, %d blocked, %d ready)",
		len(issues), len(inProgress), len(blocked), len(ready),
	))

	// Branch context
	branchCtx := pmBranchContext(repo)
	if branchCtx != "" {
		parts = append(parts, "", branchCtx)
	}

	return core.Message(strings.Join(parts, "\n"))
}

func pmBranchContext(repo string) string {
	r := core.RunCmd([]string{"git", "branch", "--show-current"}, "", 3*time.Second, "")
	if r == nil || r.ExitCode != 0 {
		return ""
	}
	branch := strings.TrimSpace(r.Stdout)
	m := pmBranchIssueRe.FindStringSubmatch(branch)
	if m == nil {
		return ""
	}
	issueNum := m[1]

	out, err := clients.RunGH([]string{
		"issue", "view", issueNum, "--repo", repo, "--json", "title,body,state",
	})
	if err != nil {
		return fmt.Sprintf("### Current: #%s\nOn branch `%s`, commits auto-sync to #%s.", issueNum, branch, issueNum)
	}

	var data map[string]any
	if err := json.Unmarshal([]byte(out), &data); err != nil {
		return fmt.Sprintf("### Current: #%s\nOn branch `%s`, commits auto-sync to #%s.", issueNum, branch, issueNum)
	}

	title, _ := data["title"].(string)
	body, _ := data["body"].(string)

	var criteria []string
	for _, line := range strings.Split(body, "\n") {
		if regexp.MustCompile(`^\s*-\s*\[[ xX]\]`).MatchString(line) {
			criteria = append(criteria, strings.TrimSpace(line))
		}
	}

	lines := []string{fmt.Sprintf("### Current: #%s %s", issueNum, title)}
	lines = append(lines, fmt.Sprintf("On branch `%s`, commits auto-sync to #%s.", branch, issueNum))
	if len(criteria) > 0 {
		lines = append(lines, "Acceptance criteria:")
		if len(criteria) > 10 {
			criteria = criteria[:10]
		}
		lines = append(lines, criteria...)
	}
	return strings.Join(lines, "\n")
}

// ---------------------------------------------------------------------------
// B. PostToolUse/Bash
// ---------------------------------------------------------------------------

func pmPostBash(toolInput map[string]any, repo, rawInput string) core.HookResult {
	command, _ := toolInput["command"].(string)
	if strings.Contains(command, "git commit") || pmGitCommitRe.MatchString(command) {
		return pmHandleCommit(repo, pmCommitDir(command, rawInput))
	}
	if strings.Contains(command, "git merge") {
		return pmHandleMerge(command, repo)
	}
	if strings.Contains(command, "git worktree remove") {
		return pmHandleWorktreeRemove(command, repo)
	}
	return core.Allow()
}

func pmCommitDir(command string, rawInput string) string {
	// Only a -C on the commit invocation itself counts: in
	// `git -C a status && git commit`, the commit does not run in a.
	scope := command
	if loc := pmGitCommitRe.FindStringIndex(command); loc != nil {
		scope = command[loc[0]:loc[1]]
	}
	if m := pmGitDashCRe.FindStringSubmatch(scope); m != nil {
		for _, g := range m[1:] {
			if g != "" {
				return g
			}
		}
	}
	if m := pmLeadingCdRe.FindStringSubmatch(command); m != nil {
		for _, g := range m[1:] {
			if g != "" {
				return g
			}
		}
	}
	if rawInput != "" {
		var payload struct {
			Cwd string `json:"cwd"`
		}
		if json.Unmarshal([]byte(rawInput), &payload) == nil && payload.Cwd != "" {
			return payload.Cwd
		}
	}
	return ""
}

func pmParseGitHubRepo(url string) string {
	u := strings.TrimSpace(url)
	var rest string
	switch {
	case strings.HasPrefix(u, "https://github.com/"):
		rest = strings.TrimPrefix(u, "https://github.com/")
	case strings.HasPrefix(u, "git@github.com:"):
		rest = strings.TrimPrefix(u, "git@github.com:")
	case strings.HasPrefix(u, "ssh://git@github.com/"):
		rest = strings.TrimPrefix(u, "ssh://git@github.com/")
	default:
		return ""
	}
	rest = strings.TrimSuffix(rest, ".git")
	if strings.ContainsAny(rest, " \t\r\n") {
		return ""
	}
	parts := strings.Split(rest, "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return ""
	}
	return parts[0] + "/" + parts[1]
}

// Per git call. pmHandleCommit makes up to five in sequence and a running
// deferrable handler is not cut off by the dispatcher budget, so this is the
// latency bound; it stays short, and a call that hits it is reported instead.
var pmGitTimeout = 3 * time.Second

// pmRemoteRepo returns dir's origin as owner/repo, and whether git ran out of
// time answering: a timeout must not read as "no origin".
func pmRemoteRepo(dir string) (string, bool) {
	if dir == "" {
		return "", false
	}
	r := core.RunCmd([]string{"git", "-C", dir, "remote", "get-url", "origin"}, "", pmGitTimeout, "")
	if r == nil || r.ExitCode != 0 {
		return "", r != nil && r.TimedOut
	}
	return pmParseGitHubRepo(strings.TrimSpace(r.Stdout)), false
}

func pmHandleCommit(repo, dir string) core.HookResult {
	// git steps that ran out of time. Without this a stalled host skips the
	// sync with the same silent Allow as a repo PM does not track.
	var slow []string
	timedOut := func(step string, r *core.CmdResult) {
		if r != nil && r.TimedOut {
			slow = append(slow, step)
		}
	}
	// An alert only where a sync was certainly due and did not happen. Where a
	// timeout hid whether one was due at all, say that it could not tell.
	report := func(level core.Level, head string) core.HookResult {
		if len(slow) == 0 {
			return core.Allow()
		}
		return core.Notice{
			Tag:    "pm-autopilot",
			Level:  level,
			Head:   head,
			Detail: "git 逾時：" + strings.Join(slow, ", "),
		}.Result()
	}

	remote, remoteSlow := pmRemoteRepo(dir)
	if remoteSlow {
		// Could be any repo; most commits are not in the one PM tracks.
		slow = append(slow, "remote get-url")
		return report(core.LevelInfo, "查不到這個 repo 的 origin，沒做 issue 同步")
	}
	if remote == "" || !strings.EqualFold(remote, repo) {
		return core.Allow()
	}

	logR := core.RunCmd([]string{"git", "log", "-1", "--format=%h%n%s"}, "", pmGitTimeout, dir)
	timedOut("log", logR)
	if logR == nil || logR.ExitCode != 0 {
		return report(core.LevelAlert, "commit 沒同步到 issue")
	}
	logLines := strings.SplitN(strings.TrimSpace(logR.Stdout), "\n", 2)
	if len(logLines) < 2 {
		return core.Allow()
	}
	commitHash := logLines[0]
	commitSubject := logLines[1]

	fullMsgR := core.RunCmd([]string{"git", "log", "-1", "--format=%s%n%b"}, "", pmGitTimeout, dir)
	timedOut("log body", fullMsgR)
	fullMsg := commitSubject
	if fullMsgR != nil && fullMsgR.ExitCode == 0 {
		fullMsg = strings.TrimSpace(fullMsgR.Stdout)
	}

	branchR := core.RunCmd([]string{"git", "branch", "--show-current"}, "", pmGitTimeout, dir)
	timedOut("branch", branchR)
	branch := ""
	if branchR != nil && branchR.ExitCode == 0 {
		branch = strings.TrimSpace(branchR.Stdout)
	}

	issueNums := pmExtractIssues(fullMsg, branch)
	if len(issueNums) == 0 {
		// Usually a commit that names no issue; a timeout only means a
		// reference in the body or branch may have been missed.
		return report(core.LevelInfo, "讀不到完整的 commit 訊息或分支，可能漏同步 issue")
	}

	// Cap to MAX_SYNC_ISSUES
	capped := pmSortedCapped(issueNums, pmMaxSyncIssues)

	// Diff stat for comment body
	diffStat := ""
	diffR := core.RunCmd([]string{"git", "diff", "--stat", "HEAD~1..HEAD"}, "", pmGitTimeout, dir)
	timedOut("diff --stat", diffR)
	if diffR != nil && diffR.ExitCode == 0 {
		statLines := strings.Split(strings.TrimSpace(diffR.Stdout), "\n")
		if len(statLines) > 0 {
			fileLines := statLines
			summaryLine := ""
			if len(statLines) > 1 {
				fileLines = statLines[:len(statLines)-1]
				summaryLine = statLines[len(statLines)-1]
			}
			if len(fileLines) > 8 {
				extra := len(fileLines) - 8
				fileLines = fileLines[:8]
				diffStat = "\n```\n" + strings.Join(fileLines, "\n") +
					fmt.Sprintf("\n  ... and %d more files", extra)
			} else {
				diffStat = "\n```\n" + strings.Join(fileLines, "\n")
			}
			if summaryLine != "" {
				diffStat += "\n" + summaryLine
			}
			diffStat += "\n```"
		}
	}

	for _, num := range capped {
		body := fmt.Sprintf("Commit `%s`: %s", commitHash, commitSubject)
		if diffStat != "" {
			body += "\n" + diffStat
		}
		body += pmAIDisclosure
		pmRunGHBackground([]string{
			"issue", "comment", num, "--repo", repo, "--body", body,
		})
	}

	labels := make([]string, len(capped))
	for i, n := range capped {
		labels[i] = "#" + n
	}
	extra := ""
	if len(issueNums) > pmMaxSyncIssues {
		extra = fmt.Sprintf(" (+%d skipped)", len(issueNums)-pmMaxSyncIssues)
	}
	if len(slow) > 0 {
		// Synced, but from less than git would have said: a body or branch
		// reference may be missing, or the comment lacks its diff stat.
		extra += " git 逾時：" + strings.Join(slow, ", ")
	}
	return core.Notice{
		Tag:    "pm-autopilot",
		Level:  core.LevelInfo,
		Scope:  commitHash,
		Head:   "同步到 " + strings.Join(labels, ", "),
		Detail: strings.TrimSpace(extra),
	}.Result()
}

func pmHandleMerge(command, repo string) core.HookResult {
	parts := strings.Fields(command)
	branchName := ""
	for i, p := range parts {
		if p == "merge" {
			for j := i + 1; j < len(parts); j++ {
				if !strings.HasPrefix(parts[j], "-") {
					branchName = parts[j]
					break
				}
			}
			break
		}
	}
	if branchName == "" {
		return core.Allow()
	}
	m := pmBranchIssueRe.FindStringSubmatch(branchName)
	if m == nil {
		return core.Allow()
	}
	issueNum := m[1]

	out, err := clients.RunGH([]string{
		"issue", "view", issueNum, "--repo", repo, "--json", "state,title",
	})
	if err != nil {
		return core.Allow()
	}
	var data map[string]any
	if err := json.Unmarshal([]byte(out), &data); err != nil {
		return core.Allow()
	}
	if data["state"] == "OPEN" {
		title, _ := data["title"].(string)
		return core.Notice{
			Tag:    "pm-autopilot",
			Level:  core.LevelInfo,
			Scope:  "#" + issueNum,
			Head:   "已 merge 但 issue 仍 OPEN",
			Detail: title,
			Action: fmt.Sprintf("gh issue close %s --repo %s", issueNum, repo),
		}.Result()
	}
	return core.Allow()
}

func pmHandleWorktreeRemove(command, repo string) core.HookResult {
	m := pmBranchIssueRe.FindStringSubmatch(command)
	if m == nil {
		return core.Allow()
	}
	issueNum := m[1]

	out, err := clients.RunGH([]string{
		"issue", "view", issueNum, "--repo", repo, "--json", "state",
	})
	if err != nil {
		return core.Allow()
	}
	var data map[string]any
	if err := json.Unmarshal([]byte(out), &data); err != nil {
		return core.Allow()
	}
	if data["state"] == "OPEN" {
		return core.Notice{
			Tag:   "pm-autopilot",
			Level: core.LevelInfo,
			Scope: "#" + issueNum,
			Head:  "worktree 已移除但 issue 仍 OPEN",
		}.Result()
	}
	return core.Allow()
}

// ---------------------------------------------------------------------------
// C. Stop
// ---------------------------------------------------------------------------

// pmOnStop names the next ready issue while none is in progress. Stop fires every
// turn, so the line is shown once per session and again only when the candidate
// changes.
func pmOnStop(state map[string]any, session string) core.HookResult {
	if state == nil || pmStateStale(state, time.Now()) {
		// Unreadable or too old is not "no candidate": any session's SessionStart
		// rewrites the file, and a read caught mid-write cleared the record, so
		// the next turn named the same issue again.
		return core.Allow()
	}
	notice, ok := pmNextIssueNotice(state)
	if !ok {
		// Recorded as cleared, so the same candidate coming back is named again.
		core.FirstInSession("pm-autopilot-next", session, "")
		return core.Allow()
	}
	if !core.FirstInSession("pm-autopilot-next", session, notice.Render()) {
		return core.Allow()
	}
	return notice.Result()
}

func pmNextIssueNotice(state map[string]any) (core.Notice, bool) {
	if state == nil {
		return core.Notice{}, false
	}
	inProgress, _ := state["in_progress"].([]any)
	ready, _ := state["ready"].([]any)
	if len(inProgress) == 0 && len(ready) > 0 {
		issues, _ := state["issues"].([]any)
		issueMap := map[float64]map[string]any{}
		for _, raw := range issues {
			if issue, ok := raw.(map[string]any); ok {
				if num, ok := issue["number"].(float64); ok {
					issueMap[num] = issue
				}
			}
		}
		nextNum, _ := ready[0].(float64)
		if issue, ok := issueMap[nextNum]; ok {
			title, _ := issue["title"].(string)
			return core.Notice{
				Tag:    "pm-autopilot",
				Level:  core.LevelInfo,
				Head:   "沒有進行中的 issue",
				Detail: fmt.Sprintf("下一個候選：#%d %s", int(nextNum), title),
			}, true
		}
	}
	return core.Notice{}, false
}

// ---------------------------------------------------------------------------
// Utilities
// ---------------------------------------------------------------------------

func pmExtractIssues(text, branch string) []string {
	seen := map[string]bool{}
	// Closes/Fixes/Refs/Part of #N
	re1 := regexp.MustCompile(`(?:Closes|Fixes|Refs|Part of)\s+#(\d+)`)
	for _, m := range re1.FindAllStringSubmatch(text, -1) {
		seen[m[1]] = true
	}
	// Standalone #N
	re2 := regexp.MustCompile(`(?:^|[^\w])#(\d+)\b`)
	for _, m := range re2.FindAllStringSubmatch(text, -1) {
		seen[m[1]] = true
	}
	// Branch
	if branch != "" {
		if m := pmBranchIssueRe.FindStringSubmatch(branch); m != nil {
			seen[m[1]] = true
		}
	}
	result := make([]string, 0, len(seen))
	for k := range seen {
		result = append(result, k)
	}
	return result
}

func pmSortedCapped(nums []string, max int) []string {
	// Simple insertion sort (small N)
	sorted := make([]string, len(nums))
	copy(sorted, nums)
	for i := 1; i < len(sorted); i++ {
		for j := i; j > 0 && sorted[j] < sorted[j-1]; j-- {
			sorted[j], sorted[j-1] = sorted[j-1], sorted[j]
		}
	}
	if len(sorted) > max {
		return sorted[:max]
	}
	return sorted
}

func pmLabelNames(issue map[string]any) []string {
	labels, _ := issue["labels"].([]any)
	names := make([]string, 0, len(labels))
	for _, l := range labels {
		if lb, ok := l.(map[string]any); ok {
			if name, ok := lb["name"].(string); ok {
				names = append(names, name)
			}
		}
	}
	return names
}

func pmHasLabel(labels []string, target string) bool {
	for _, l := range labels {
		if l == target {
			return true
		}
	}
	return false
}

func pmNumbers(issues []map[string]any) []float64 {
	nums := make([]float64, 0, len(issues))
	for _, i := range issues {
		if n, ok := i["number"].(float64); ok {
			nums = append(nums, n)
		}
	}
	return nums
}

func pmLoadState() map[string]any {
	data, err := os.ReadFile(pmStateFile)
	if err != nil {
		return nil
	}
	var state map[string]any
	if err := json.Unmarshal(data, &state); err != nil {
		return nil
	}
	return state
}

func pmSaveState(data map[string]any) {
	data["updated_at"] = time.Now().UTC().Format(time.RFC3339)
	b, err := json.Marshal(data)
	if err != nil {
		return
	}
	// Renamed over rather than rewritten in place: a Stop reading the file mid-
	// write saw half a document.
	tmp := fmt.Sprintf("%s.%d.tmp", pmStateFile, os.Getpid())
	if os.WriteFile(tmp, b, 0o644) == nil && os.Rename(tmp, pmStateFile) != nil {
		_ = os.Remove(tmp)
	}
}

// pmStateStale reports whether the list is too old to name a candidate from,
// or of unknown age.
func pmStateStale(state map[string]any, now time.Time) bool {
	raw, _ := state["updated_at"].(string)
	at, err := time.Parse(time.RFC3339, raw)
	return err != nil || now.Sub(at) > pmStateMaxAge
}

// pmListingFailedNotice says the issue list could not be read, and what the
// Stop nudge is going on instead.
func pmListingFailedNotice(state map[string]any, now time.Time) core.HookResult {
	notice := core.Notice{Tag: "pm-autopilot", Level: core.LevelInfo, Head: "GitHub issue 清單查不到（gh 失敗）"}
	switch {
	case state == nil:
		notice.Detail = "沒有先前的清單，Stop 不提示候選"
	case pmStateStale(state, now):
		notice.Detail = "先前的清單太舊，Stop 不提示候選"
	default:
		at, _ := time.Parse(time.RFC3339, state["updated_at"].(string))
		notice.Detail = "沿用 " + at.Local().Format("01-02 15:04") + " 的清單"
	}
	return notice.Result()
}
