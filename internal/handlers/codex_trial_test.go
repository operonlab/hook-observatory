package handlers

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func ctWithLedger(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "codex-trial", "ledger.jsonl")
	oldPath, oldNow := ctLedgerPath, ctNow
	ctLedgerPath = path
	ctNow = func() time.Time { return time.Date(2026, time.September, 16, 12, 0, 0, 0, time.UTC) }
	t.Cleanup(func() {
		ctLedgerPath, ctNow = oldPath, oldNow
	})
	return path
}

func ctPost(t *testing.T, command, stdout, cwd string) (string, []ctRecord) {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"tool_input":    map[string]any{"command": command},
		"tool_response": stdout,
		"cwd":           cwd,
	})
	if err != nil {
		t.Fatal(err)
	}
	result := codexTrialHandle("PostToolUse", "Bash", map[string]any{"command": command}, string(raw))
	if result.IsBlock() {
		t.Fatalf("codex trial must never block: %+v", result)
	}
	return result.Message, ctRecords(t, ctLedgerPath)
}

func ctRecords(t *testing.T, path string) []ctRecord {
	t.Helper()
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var records []ctRecord
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var record ctRecord
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("invalid ledger line %q: %v", line, err)
		}
		records = append(records, record)
	}
	return records
}

func ctCommitRepo(t *testing.T, files int) (repo, short string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	repo = t.TempDir()
	run := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run("init", "-q")
	run("config", "user.email", "t@t.co")
	run("config", "user.name", "tester")
	for i := 0; i < files; i++ {
		name := filepath.Join(repo, "f"+string(rune('a'+i))+".txt")
		if err := os.WriteFile(name, []byte("content\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	run("add", ".")
	run("commit", "-q", "-m", "test commit")
	return run("rev-parse", "--show-toplevel"), run("rev-parse", "--short", "HEAD")
}

func TestCodexTrialDispatchParsing(t *testing.T) {
	tests := []struct {
		name, command, kind, sandbox string
	}{
		{"prodex read only", "prodex run --sandbox read-only", "review", "read-only"},
		{"prodex writable", "prodex run exec --sandbox workspace-write", "impl", "workspace-write"},
		{"drive ask", "codex-drive.sh ask --sandbox danger-full-access", "impl", "danger-full-access"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctWithLedger(t)
			_, records := ctPost(t, tc.command, "", "")
			if len(records) != 1 || records[0].Event != "dispatch" || records[0].Kind != tc.kind || records[0].Sandbox != tc.sandbox {
				t.Fatalf("unexpected records: %+v", records)
			}
		})
	}
}

func TestCodexTrialDispatchPathExtraction(t *testing.T) {
	for _, flag := range []string{"-C", "--cd", "--worktree-path"} {
		t.Run(flag, func(t *testing.T) {
			ctWithLedger(t)
			path := t.TempDir()
			_, records := ctPost(t, "prodex run "+flag+" "+path+" --sandbox read-only", "", "")
			if len(records) != 1 || records[0].Path != path {
				t.Fatalf("path = %+v, want %s", records, path)
			}
		})
	}
}

func TestCodexTrialCommitCorrelatesImplDispatch(t *testing.T) {
	ctWithLedger(t)
	repo, short := ctCommitRepo(t, 1)
	ctPost(t, "prodex run -C "+repo+" --sandbox workspace-write", "", "")
	message, records := ctPost(t, "git -C "+repo+" commit -m x", "[main "+short+"] test commit", "")
	if message != "" || len(records) != 2 || !records[1].CodexImpl || records[1].CodexReview {
		t.Fatalf("unexpected message=%q records=%+v", message, records)
	}
}

func TestCodexTrialCommitNudgeThreshold(t *testing.T) {
	ctWithLedger(t)
	repo, short := ctCommitRepo(t, 3)
	message, records := ctPost(t, "git -C "+repo+" commit -m x", "[main "+short+"] test commit", "")
	if message == "" || len(records) != 1 || records[0].Files < 3 || records[0].CodexImpl || records[0].CodexReview {
		t.Fatalf("unexpected message=%q records=%+v", message, records)
	}
}

func TestCodexTrialCommitBelowThresholdDoesNotNudge(t *testing.T) {
	ctWithLedger(t)
	repo, short := ctCommitRepo(t, 1)
	message, records := ctPost(t, "git -C "+repo+" commit -m x", "[main "+short+"] test commit", "")
	if message != "" || len(records) != 1 || records[0].Files != 1 || records[0].Lines != 1 {
		t.Fatalf("unexpected message=%q records=%+v", message, records)
	}
}

func TestCodexTrialCommitOutputSHAForms(t *testing.T) {
	for _, tc := range []struct {
		name, stdout string
		want         bool
	}{
		{"bracket", "[main 88df715] subject", true},
		{"rtk ok", "ok 88df715", true},
		{"bare ok", "ok", false},
		{"prose ok", "looks ok 88df715 to me", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctWithLedger(t)
			repo, _ := ctCommitRepo(t, 1)
			_, records := ctPost(t, "rtk git -C "+repo+" commit -m x", tc.stdout, "")
			if (len(records) == 1) != tc.want {
				t.Fatalf("records = %+v, want recorded=%v", records, tc.want)
			}
			if tc.want && records[0].Repo != repo {
				t.Errorf("repo = %q, want %q", records[0].Repo, repo)
			}
		})
	}
}

func TestCodexTrialMalformedInputLeavesLedgerUntouched(t *testing.T) {
	ledger := ctWithLedger(t)
	if err := os.MkdirAll(filepath.Dir(ledger), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ledger, []byte("sentinel\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	result := codexTrialHandle("PostToolUse", "Bash", map[string]any{"command": "prodex run"}, "{")
	if result.IsBlock() {
		t.Fatalf("malformed input must Allow: %+v", result)
	}
	got, err := os.ReadFile(ledger)
	if err != nil || string(got) != "sentinel\n" {
		t.Fatalf("ledger changed: %q (%v)", got, err)
	}
}

func TestCodexTrialCommitStatFailureIsRecorded(t *testing.T) {
	ctWithLedger(t)
	repo, _ := ctCommitRepo(t, 1)
	_, records := ctPost(t, "git -C "+repo+" commit -m x", "[main deadbee] test commit", "")
	if len(records) != 1 || !records[0].StatError || records[0].Files != 0 || records[0].Lines != 0 {
		t.Fatalf("unexpected records: %+v", records)
	}
}
