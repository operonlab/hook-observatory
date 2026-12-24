// Package handlers — codex_trial.go
// PostToolUse (Bash) handler — short-lived telemetry and review nudge for the
// 2026-09 Codex dispatch trial. It is deliberately advisory: every unexpected
// input or filesystem failure returns Allow without recording a new event.
package handlers

import (
	"bufio"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/joneshong/hook-observatory/internal/core"
)

func init() {
	core.Register("PostToolUse", core.Entry{
		Matcher:    "Bash",
		Handler:    codexTrialHandle,
		Critical:   false,
		ModuleName: "telemetry",
	})
}

var (
	ctLedgerPath = cgDefaultDataPath("codex-trial/ledger.jsonl")
	ctNow        = time.Now
	ctTrialEnd   = time.Date(2026, time.September, 24, 0, 0, 0, 0, time.UTC)
	ctSandboxRe  = regexp.MustCompile(`--sandbox\s+(\S+)`)
	ctPathRes    = []*regexp.Regexp{
		regexp.MustCompile(`(?:^|\s)-C\s+(\S+)`),
		regexp.MustCompile(`--cd\s+(\S+)`),
		regexp.MustCompile(`--worktree-path\s+(\S+)`),
	}
)

type ctRecord struct {
	Ts          string `json:"ts"`
	Event       string `json:"event"`
	Kind        string `json:"kind,omitempty"`
	Sandbox     string `json:"sandbox,omitempty"`
	Path        string `json:"path,omitempty"`
	Repo        string `json:"repo,omitempty"`
	Sha         string `json:"sha,omitempty"`
	Files       int    `json:"files,omitempty"`
	Lines       int    `json:"lines,omitempty"`
	CodexImpl   bool   `json:"codex_impl,omitempty"`
	CodexReview bool   `json:"codex_review,omitempty"`
	StatError   bool   `json:"stat_error,omitempty"`
}

func codexTrialHandle(eventType, toolName string, toolInput map[string]any, rawInput string) core.HookResult {
	if eventType != "PostToolUse" || toolName != "Bash" || !ctNow().Before(ctTrialEnd) {
		return core.Allow()
	}

	var data map[string]any
	if json.Unmarshal([]byte(rawInput), &data) != nil {
		return core.Allow()
	}
	command, _ := toolInput["command"].(string)
	if command == "" {
		if input, ok := data["tool_input"].(map[string]any); ok {
			command, _ = input["command"].(string)
		}
	}
	if command == "" {
		return core.Allow()
	}

	cwd, _ := data["cwd"].(string)
	if ctIsDispatch(command) {
		path, err := ctDispatchPath(command, cwd)
		if err != nil || ctAppend(ctDispatch(command, path)) != nil {
			return core.Allow()
		}
	}
	if !clCommitRe.MatchString(command) {
		return core.Allow()
	}
	sha := clExtractSHA(clStdout(data["tool_response"]))
	if sha == "" {
		return core.Allow()
	}
	repo := clResolveRepo(command, cwd)
	if repo == "" {
		return core.Allow()
	}
	previous, err := ctReadLedger()
	if err != nil {
		return core.Allow()
	}
	files, lines, statError := ctStat(repo, sha)
	impl, review, err := ctCorrelate(previous, repo)
	if err != nil {
		return core.Allow()
	}
	record := map[string]any{
		"ts": ctNow().UTC().Format(time.RFC3339), "event": "commit", "repo": repo,
		"sha": sha, "files": files, "lines": lines, "codex_impl": impl,
		"codex_review": review,
	}
	if statError {
		record["stat_error"] = true
	}
	if ctAppend(record) != nil {
		return core.Allow()
	}
	if !impl && !review && (files >= 3 || lines >= 150) {
		return core.MessageToModel("這次 commit 變更了 " + strconv.Itoa(files) + " 個檔案、" + strconv.Itoa(lines) + " 行；~/.claude/rules/agents.md 的 trial 規則要求此規模先做唯讀 Codex review，可用 codex-drive.sh 或 codex-dispatcher 取得。")
	}
	return core.Allow()
}

func ctIsDispatch(command string) bool {
	return strings.Contains(command, "prodex run") || strings.Contains(command, "codex-drive.sh start") || strings.Contains(command, "codex-drive.sh ask")
}

func ctDispatch(command, path string) map[string]any {
	sandbox := ""
	if m := ctSandboxRe.FindStringSubmatch(command); m != nil {
		sandbox = strings.Trim(m[1], "\"'")
	}
	kind := "unknown"
	switch sandbox {
	case "read-only":
		kind = "review"
	case "workspace-write", "danger-full-access":
		kind = "impl"
	}
	return map[string]any{"ts": ctNow().UTC().Format(time.RFC3339), "event": "dispatch", "kind": kind, "sandbox": sandbox, "path": path}
}

func ctDispatchPath(command, cwd string) (string, error) {
	for _, re := range ctPathRes {
		if m := re.FindStringSubmatch(command); m != nil {
			path := strings.Trim(m[1], "\"'")
			if !filepath.IsAbs(path) && cwd != "" {
				path = filepath.Join(cwd, path)
			}
			return filepath.Abs(path)
		}
	}
	return "", nil
}

func ctReadLedger() ([]ctRecord, error) {
	f, err := os.Open(ctLedgerPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var records []ctRecord
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		var record ctRecord
		if json.Unmarshal(scanner.Bytes(), &record) != nil {
			return nil, errors.New("invalid trial ledger")
		}
		records = append(records, record)
	}
	return records, scanner.Err()
}

func ctAppend(record any) error {
	b, err := json.Marshal(record)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(ctLedgerPath), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(ctLedgerPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(append(b, '\n'))
	return err
}

func ctStat(repo, sha string) (files, lines int, statError bool) {
	result := core.RunCmd([]string{"git", "-C", repo, "show", "--numstat", "--format=", sha}, "", 2*time.Second, "")
	if result == nil || result.ExitCode != 0 || result.TimedOut {
		return 0, 0, true
	}
	for _, line := range strings.Split(strings.TrimSpace(result.Stdout), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		files++
		if added, err := strconv.Atoi(fields[0]); err == nil {
			lines += added
		}
		if deleted, err := strconv.Atoi(fields[1]); err == nil {
			lines += deleted
		}
	}
	return files, lines, false
}

func ctCorrelate(records []ctRecord, repo string) (impl, review bool, err error) {
	cutoff := ctNow().Add(-24 * time.Hour)
	hasPreviousCommit := false
	for i := len(records) - 1; i >= 0; i-- {
		record := records[i]
		if record.Event == "commit" && record.Repo == repo {
			ts, parseErr := time.Parse(time.RFC3339, record.Ts)
			if parseErr != nil {
				return false, false, parseErr
			}
			cutoff, hasPreviousCommit = ts, true
			break
		}
	}
	for _, record := range records {
		if record.Event != "dispatch" || (record.Kind != "impl" && record.Kind != "review") {
			continue
		}
		ts, parseErr := time.Parse(time.RFC3339, record.Ts)
		if parseErr != nil {
			return false, false, parseErr
		}
		if (hasPreviousCommit && !ts.After(cutoff)) || (!hasPreviousCommit && ts.Before(cutoff)) || !ctPathInside(record.Path, repo) {
			continue
		}
		if record.Kind == "impl" {
			impl = true
		} else {
			review = true
		}
	}
	return impl, review, nil
}

func ctPathInside(path, repo string) bool {
	if path == "" {
		return false
	}
	rel, err := filepath.Rel(repo, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
