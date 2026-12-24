package handlers

import (
	"strings"
	"testing"
)

func TestSecretScanNonBash(t *testing.T) {
	// Edge: non-Bash tool → always allow
	res := secretScanHandle("PreToolUse", "Write", map[string]any{"command": "git push"}, "")
	if res.IsBlock() {
		t.Errorf("non-Bash tool should allow, got block: %q", res.Reason)
	}
}

func TestSecretScanNoPush(t *testing.T) {
	// Happy path: Bash but not git push → allow
	res := secretScanHandle("PreToolUse", "Bash", map[string]any{"command": "ls -la"}, "")
	if res.IsBlock() {
		t.Errorf("non-push command should allow, got block: %q", res.Reason)
	}
}

func TestSecretScanDryRun(t *testing.T) {
	// Edge: git push --dry-run → allow
	res := secretScanHandle("PreToolUse", "Bash", map[string]any{"command": "git push --dry-run origin main"}, "")
	if res.IsBlock() {
		t.Errorf("dry-run push should allow, got block: %q", res.Reason)
	}
}

func TestSecretScanScanAddedLinesAWSKey(t *testing.T) {
	// AKIA + 16 A-Z/0-9 chars (AWS access key real format)
	diff := "+++ b/config.py\n+aws_key = \"AKIA1234567890ABCDEF\"\n"
	findings := ssScanAddedLines(diff)
	if len(findings) == 0 {
		t.Fatal("expected AWS key finding, got none")
	}
	if !strings.Contains(findings[0], "AWS") {
		t.Errorf("expected AWS in finding, got %q", findings[0])
	}
}

func TestSecretScanScanAddedLinesNosec(t *testing.T) {
	// Lines with # nosec should be skipped
	diff := "+++ b/config.py\n+AKIA1234567890ABCDEF # nosec\n"
	findings := ssScanAddedLines(diff)
	if len(findings) != 0 {
		t.Errorf("nosec line should be skipped, got %v", findings)
	}
}

func TestSecretScanScanAddedLinesFalsePositive(t *testing.T) {
	// Lines with false-positive tokens should be skipped
	diff := "+++ b/README.md\n+# example: api_key = \"your_fake_key_here\"\n"
	findings := ssScanAddedLines(diff)
	if len(findings) != 0 {
		t.Errorf("false-positive line should be skipped, got %v", findings)
	}
}

func TestSecretScanScanAddedLinesTestDir(t *testing.T) {
	// Files in test/ directory should be skipped
	diff := "+++ b/tests/fixtures/config.py\n+AKIA1234567890ABCDEF\n"
	findings := ssScanAddedLines(diff)
	if len(findings) != 0 {
		t.Errorf("test/ file should be skipped, got %v", findings)
	}
}

func TestSecretScanGitHubToken(t *testing.T) {
	diff := "+++ b/deploy.sh\n+GH_TOKEN=ghp_aBcDeFgHiJkLmNoPqRsTuVwXyZ1234567890\n"
	findings := ssScanAddedLines(diff)
	if len(findings) == 0 {
		t.Error("expected GitHub token finding, got none")
	}
}

// 間接引用語法不是秘密——字面值本身就是「去哪裡拿」的指令。
// 2026-08-06：一份 litellm config 有 37 個 os.environ/ 引用、零硬編，
// 卻因為每一行都命中 Generic Secret Assignment 而擋下 push（35 處誤報）。
// **對最正確的設定叫得最大聲的 guard，會被關掉。**
func TestSecretScanIndirectionRefsAreNotSecrets(t *testing.T) {
	diff := "+++ b/config.yaml\n" +
		`+  api_key: "os.environ/GLM_API_KEY"` + "\n" +
		`+  api_key: "${env:OPENAI_KEY}"` + "\n" +
		`+  password: "vault:secret/data/db#pass"` + "\n"
	if got := ssScanAddedLines(diff); len(got) != 0 {
		t.Errorf("間接引用不該被判為秘密，卻抓到 %d 筆：%v", len(got), got)
	}
}

// 反向斷言：放寬 allowlist 之後，真正硬編的秘密必須照樣擋。
// 少了這條，上面那條可以靠「整條檢查關掉」通過。
// 行尾的 `// nosec` 是給**掃描器自己**看的：這一行按設計就得長得像硬編秘密，
// 否則反向斷言證明不了東西。少了它，這個檔案一進版控就會擋住自己的推送。
func TestSecretScanStillCatchesHardcoded(t *testing.T) {
	diff := "+++ b/config.yaml\n" +
		`+  api_key: "sk-proj-RealLookingKey1234567890abcdef"` + "\n" // nosec
	if got := ssScanAddedLines(diff); len(got) == 0 {
		t.Error("硬編的 api_key 必須被抓到，卻放行了")
	}
}
