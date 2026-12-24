// Package handlers — revert_memory.go
// SessionStart handler — surfaces, at the start of a session in a git repo,
// any commit a prior session recorded in commit-claims.jsonl (M2) that has
// since been reverted, plus a count of unverified success claims logged by the
// confidence gate (M1) since the last session.
//
// This closes the loop: a session claims "done" and records the commit; if a
// later `git revert` undoes it, the next session is told instead of silently
// building on reverted work. No findings + no warnings → zero injection (a
// normal session sees no behaviour change). Fail-open throughout.
package handlers

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/joneshong/hook-observatory/internal/core"
)

func init() {
	core.Register("SessionStart", core.Entry{
		Matcher:    "",
		Handler:    revertMemoryHandle,
		Critical:   false,
		ModuleName: "briefing",
	})
}

// Package-level paths — overridable in tests so the suite never touches real
// ~/.claude/data files. Defaults line up with M1/M2 ledger locations.
var (
	rmStatePath    = cgDefaultDataPath("revert-memory-state.json")
	rmClaimsPath   = cgDefaultDataPath("commit-claims.jsonl")
	rmWarningsPath = cgDefaultDataPath("confidence-gate-warnings.jsonl")
)

const (
	rmClaimWindow  = 30 * 24 * time.Hour // ledger entries older than this are ignored
	rmFirstRunBack = 7 * 24 * time.Hour  // first run (no state) looks back this far
	rmMaxFindings  = 5
	rmLogMaxCount  = "500"
)

func revertMemoryHandle(eventType, _ string, _ map[string]any, rawInput string) core.HookResult {
	if eventType != "SessionStart" {
		return core.Allow()
	}
	var data map[string]any
	if strings.TrimSpace(rawInput) != "" {
		if err := json.Unmarshal([]byte(rawInput), &data); err != nil {
			return core.Allow()
		}
	}
	cwd, _ := data["cwd"].(string)
	if cwd == "" {
		return core.Allow()
	}
	repo := rmToplevel(cwd)
	if repo == "" {
		return core.Allow() // not a git repo → nothing to scan
	}

	lastSeen := rmReadLastSeen()
	// Always advance the watermark, findings or not (end-of-run = now).
	defer func() { rmWriteLastSeen(time.Now()) }()

	shas := rmTrackedShas(repo, time.Now().Add(-rmClaimWindow))
	warnCount := rmWarningsSince(lastSeen)

	var findings []rmFinding
	if len(shas) > 0 {
		findings = rmScanReverts(repo, lastSeen, shas)
	}

	if len(findings) == 0 && warnCount == 0 {
		return core.Allow() // zero injection, zero noise
	}

	// Two independent findings share one line because a handler returns one
	// result. Reverts lead when both fire: a revert already happened, an
	// unverified claim is only a warning about one.
	notice := core.Notice{Tag: "revert-memory", Level: core.LevelAlert}

	if len(findings) > 0 {
		limit := len(findings)
		if limit > rmMaxFindings {
			limit = rmMaxFindings
		}
		pairs := make([]string, 0, limit)
		for _, f := range findings[:limit] {
			pairs = append(pairs, f.reverted+" ← "+f.reverter)
		}
		notice.Head = fmt.Sprintf("%d 個已追蹤 commit 被 revert", len(findings))
		notice.Detail = strings.Join(pairs, ", ")
		notice.Action = fmt.Sprintf("git log --since=%s", lastSeen.UTC().Format(time.RFC3339))
	}

	if warnCount > 0 {
		claim := fmt.Sprintf("confidence-gate 另記到 %d 筆未驗證的完成宣稱", warnCount)
		if notice.Head == "" {
			notice.Head = strings.Replace(claim, "另記到", "記到", 1)
		} else {
			notice.Detail += "；" + claim
		}
	}
	return notice.Result()
}

// rmToplevel resolves cwd to a git repo top-level, empty if not a repo.
func rmToplevel(cwd string) string {
	res := core.RunCmd([]string{"git", "-C", cwd, "rev-parse", "--show-toplevel"}, "", 5*time.Second, "")
	if res == nil || res.ExitCode != 0 {
		return ""
	}
	return strings.TrimSpace(res.Stdout)
}

func rmReadLastSeen() time.Time {
	raw, err := os.ReadFile(rmStatePath)
	if err != nil {
		return time.Now().Add(-rmFirstRunBack)
	}
	var st struct {
		LastSeen int64 `json:"last_seen"`
	}
	if json.Unmarshal(raw, &st) != nil || st.LastSeen <= 0 {
		return time.Now().Add(-rmFirstRunBack)
	}
	return time.Unix(st.LastSeen, 0)
}

func rmWriteLastSeen(t time.Time) {
	b, err := json.Marshal(struct {
		LastSeen int64 `json:"last_seen"`
	}{LastSeen: t.Unix()})
	if err != nil {
		return
	}
	_ = os.WriteFile(rmStatePath, b, 0o644)
}

// rmTrackedShas reads the M2 ledger and returns the set of SHA prefixes
// (first 7 chars) for this repo's claims within the window. The map value is
// the full stored SHA (unused today, kept for a richer digest later).
func rmTrackedShas(repo string, since time.Time) map[string]string {
	f, err := os.Open(rmClaimsPath)
	if err != nil {
		return nil
	}
	defer f.Close()

	shas := map[string]string{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for sc.Scan() {
		var c clClaim
		if json.Unmarshal(sc.Bytes(), &c) != nil {
			continue
		}
		if c.Repo != repo {
			continue
		}
		ts, err := time.Parse(time.RFC3339, c.Ts)
		if err != nil || ts.Before(since) {
			continue
		}
		if len(c.Sha) >= 7 {
			shas[strings.ToLower(c.Sha[:7])] = c.Sha
		}
	}
	return shas
}

type rmFinding struct {
	reverted string // sha7 of the tracked commit that was reverted
	reverter string // sha7 of the revert commit
	subject  string
}

// rmScanReverts runs `git log` since lastSeen and returns commits whose
// subject starts with "revert" and which reference a tracked SHA. `git revert`
// writes the reverted SHA into the body ("This reverts commit <sha>."), so the
// body is scanned alongside the subject; %x1f/%x1e keep multi-line bodies
// intact for line-safe parsing.
// ponytail: 只認 revert 前綴的 commit message；rebase -i drop / force-push / squash 抹除不追
func rmScanReverts(repo string, since time.Time, shas map[string]string) []rmFinding {
	res := core.RunCmd([]string{
		"git", "-C", repo, "log",
		"--since=@" + strconv.FormatInt(since.Unix(), 10),
		"--max-count=" + rmLogMaxCount,
		"--format=%H%x1f%s%x1f%b%x1e",
	}, "", 10*time.Second, "")
	if res == nil || res.ExitCode != 0 {
		return nil
	}

	var findings []rmFinding
	for _, record := range strings.Split(res.Stdout, "\x1e") {
		record = strings.Trim(record, "\n")
		if strings.TrimSpace(record) == "" {
			continue
		}
		fields := strings.SplitN(record, "\x1f", 3)
		if len(fields) < 3 {
			continue
		}
		hash := strings.TrimSpace(fields[0])
		subject := strings.TrimSpace(fields[1])
		body := fields[2]
		if !strings.HasPrefix(strings.ToLower(subject), "revert") {
			continue
		}
		hay := strings.ToLower(subject + "\n" + body)
		for short := range shas {
			if strings.Contains(hay, short) {
				reverter := hash
				if len(reverter) >= 7 {
					reverter = reverter[:7]
				}
				findings = append(findings, rmFinding{
					reverted: short,
					reverter: reverter,
					subject:  cgRedactSecrets(subject),
				})
				break // one finding per revert commit
			}
		}
	}
	return findings
}

// rmWarningsSince counts confidence-gate warning lines with ts >= since.
func rmWarningsSince(since time.Time) int {
	f, err := os.Open(rmWarningsPath)
	if err != nil {
		return 0
	}
	defer f.Close()

	n := 0
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for sc.Scan() {
		var w struct {
			Ts string `json:"ts"`
		}
		if json.Unmarshal(sc.Bytes(), &w) != nil {
			continue
		}
		ts, err := time.Parse(time.RFC3339, w.Ts)
		if err != nil || ts.Before(since) {
			continue
		}
		n++
	}
	return n
}
