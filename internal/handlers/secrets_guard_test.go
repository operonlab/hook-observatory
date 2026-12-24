package handlers

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// withSecretsFiles overrides the fingerprint source files for the test.
func withSecretsFiles(t *testing.T, files []string) {
	t.Helper()
	orig := secretsGuardFilesFn
	secretsGuardFilesFn = func() []string { return files }
	t.Cleanup(func() { secretsGuardFilesFn = orig })
}

// withWarnLog redirects the warn log to a temp path so tests never touch the
// real ~/.hook-observatory/secrets-guard-warnlog.jsonl.
func withWarnLog(t *testing.T, path string) {
	t.Helper()
	orig := secretsGuardWarnLogFn
	secretsGuardWarnLogFn = func() string { return path }
	t.Cleanup(func() { secretsGuardWarnLogFn = orig })
}

// (a) fingerprint hit — a known fake secret value in Bash blocks.
func TestSecretsGuardFingerprintHit(t *testing.T) {
	dir := t.TempDir()
	secFile := filepath.Join(dir, ".secrets.zsh")
	fakeVal := "sk-FAKE1234567890abcdefFAKEnottreal" // len>=16, all [A-Za-z0-9_.-]
	if err := os.WriteFile(secFile, []byte("export DEEPSEEK_API_KEY="+fakeVal+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	warnLog := filepath.Join(dir, "warnlog.jsonl")
	withSecretsFiles(t, []string{secFile})
	withWarnLog(t, warnLog)

	res := secretsGuardHandle("PreToolUse", "Bash",
		map[string]any{"command": "curl -H 'Authorization: Bearer " + fakeVal + "' https://x"}, "")

	if !res.IsBlock() || !strings.Contains(res.Reason, "DEEPSEEK_API_KEY") || !strings.Contains(res.Reason, "[secrets-guard-block]") {
		t.Fatalf("Bash fingerprint must block and name the key, got %#v", res)
	}
	if strings.Contains(res.Reason, fakeVal) {
		t.Errorf("reason must NEVER contain the secret value, got %q", res.Reason)
	}

	data, err := os.ReadFile(warnLog)
	if err != nil {
		t.Fatalf("warn log should have been written: %v", err)
	}
	if !strings.Contains(string(data), "DEEPSEEK_API_KEY") {
		t.Errorf("warn log should record the KEY name, got %q", string(data))
	}
	if !strings.Contains(string(data), `"hit_type":"fingerprint-block"`) {
		t.Errorf("warn log should record the hit type, got %q", string(data))
	}
	if strings.Contains(string(data), fakeVal) {
		t.Errorf("warn log must NEVER contain the secret value, got %q", string(data))
	}
}

func TestSecretsGuardBashExemptAndMixed(t *testing.T) {
	dir := t.TempDir()
	secFile := filepath.Join(dir, ".secrets.zsh")
	values := []struct{ key, value string }{
		{"LITELLM_MASTER_KEY", "sk-litellm1234567890123456"},
		{"CLOUDFLARE_ACCOUNT_ID", "abcdef0123456789abcdef01"},
		{"CORE_OAUTH_REDIRECT_BASE", "redirectbase1234567890"},
		{"MY_SERVICE_TOKEN", "sk-service1234567890abcdef"},
	}
	var lines strings.Builder
	for _, v := range values {
		fmt.Fprintf(&lines, "%s=%s\n", v.key, v.value)
	}
	if err := os.WriteFile(secFile, []byte(lines.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	warnLog := filepath.Join(dir, "warnlog.jsonl")
	withSecretsFiles(t, []string{secFile})
	withWarnLog(t, warnLog)

	exemptCommand := values[0].value + " " + values[1].value + " " + values[2].value
	res := secretsGuardHandle("PreToolUse", "Bash", map[string]any{"command": exemptCommand}, "")
	if res.IsBlock() || res.Message == "" {
		t.Fatalf("exempt-only Bash must warn, got %#v", res)
	}
	res = secretsGuardHandle("PreToolUse", "Bash", map[string]any{"command": values[0].value + " " + values[3].value + " " + values[3].value}, "")
	if !res.IsBlock() || !strings.Contains(res.Reason, "MY_SERVICE_TOKEN") || strings.Contains(res.Reason, "LITELLM_MASTER_KEY") {
		t.Fatalf("mixed Bash must block with only non-exempt key, got %#v", res)
	}
	for _, v := range values {
		if strings.Contains(res.Reason, v.value) {
			t.Errorf("reason contains secret value for %s", v.key)
		}
	}
	data, err := os.ReadFile(warnLog)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"hit_type":"fingerprint-block"`) || !strings.Contains(string(data), `"detail":"MY_SERVICE_TOKEN"`) {
		t.Errorf("missing value-free block record: %s", data)
	}
	for _, v := range values {
		if strings.Contains(string(data), v.value) {
			t.Errorf("warnlog contains secret value for %s", v.key)
		}
	}
}

func TestSecretsGuardWriteFingerprintWarns(t *testing.T) {
	dir := t.TempDir()
	value := "sk-write1234567890abcdef"
	secFile := filepath.Join(dir, ".secrets.zsh")
	if err := os.WriteFile(secFile, []byte("MY_SERVICE_TOKEN="+value+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	withSecretsFiles(t, []string{secFile})
	withWarnLog(t, filepath.Join(dir, "warnlog.jsonl"))
	res := secretsGuardHandle("PreToolUse", "Write", map[string]any{"file_path": "/tmp/ordinary.txt", "content": value}, "")
	if res.IsBlock() || !strings.Contains(res.Message, "MY_SERVICE_TOKEN") || strings.Contains(res.Message, value) {
		t.Fatalf("Write fingerprint must warn without value, got %#v", res)
	}
}

// (b) sensitive-path edit — editing credential files warns with a reroute hint.
func TestSecretsGuardSensitivePathEdit(t *testing.T) {
	dir := t.TempDir()
	withSecretsFiles(t, []string{filepath.Join(dir, "no-such.zsh")}) // no fingerprints
	withWarnLog(t, filepath.Join(dir, "warnlog.jsonl"))

	home, _ := os.UserHomeDir()
	cases := []struct{ tool, path string }{
		{"Edit", filepath.Join(home, ".secrets.zsh")},
		{"Write", filepath.Join(home, "workshop", "core", ".env")},
		{"Edit", "/proj/config/.env.local"},
		{"MultiEdit", "/proj/config/credentials/db.json"},
		{"Write", "/proj/secrets/token.txt"},
		{"Edit", filepath.Join(home, ".ssh", "id_rsa")},
		{"Write", filepath.Join(home, ".aws", "credentials")},
		{"Edit", "/x/server.pem"},
		{"Write", "/x/tls.key"},
	}
	for _, c := range cases {
		res := secretsGuardHandle("PreToolUse", c.tool, map[string]any{"file_path": c.path}, "")
		if res.IsBlock() {
			t.Errorf("%s %s: must not block", c.tool, c.path)
		}
		if res.Message == "" {
			t.Errorf("%s %s: expected a warn message", c.tool, c.path)
			continue
		}
		if !strings.Contains(res.Message, "腳本") {
			t.Errorf("%s %s: expected reroute suggestion, got %q", c.tool, c.path, res.Message)
		}
	}
}

// (c) normal tool_input — zero triggers, output equivalent to no handler (Allow,
// no message).
func TestSecretsGuardNormalInputNoTrigger(t *testing.T) {
	dir := t.TempDir()
	secFile := filepath.Join(dir, ".secrets.zsh")
	if err := os.WriteFile(secFile, []byte("export DEEPSEEK_API_KEY=sk-REALLONGvalue1234567890xyz\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	warnLog := filepath.Join(dir, "warnlog.jsonl")
	withSecretsFiles(t, []string{secFile})
	withWarnLog(t, warnLog)

	samples := []struct {
		tool string
		in   map[string]any
	}{
		{"Bash", map[string]any{"command": "ls -la ~/workshop && git status"}},
		{"Read", map[string]any{"file_path": "/Users/joneshong/workshop/README.md"}},
		{"Edit", map[string]any{
			"file_path":  "/Users/joneshong/workshop/core/src/main.py",
			"old_string": "def foo():", "new_string": "def bar():",
		}},
		{"Write", map[string]any{
			"file_path": "/tmp/out.txt",
			"content":   "hello world this is perfectly normal content 12345678",
		}},
	}
	for _, s := range samples {
		res := secretsGuardHandle("PreToolUse", s.tool, s.in, "")
		if res.IsBlock() {
			t.Errorf("%s: must not block", s.tool)
		}
		if res.Message != "" {
			t.Errorf("%s: expected no message (equivalent to no handler), got %q", s.tool, res.Message)
		}
	}
	if _, err := os.Stat(warnLog); err == nil {
		t.Error("no warn should have been logged for normal input")
	}
}

// (d) secrets file missing / unreadable — graceful degradation, no trigger, no
// crash.
func TestSecretsGuardMissingOrUnreadableSecrets(t *testing.T) {
	dir := t.TempDir()
	withWarnLog(t, filepath.Join(dir, "warnlog.jsonl"))

	// Missing files.
	withSecretsFiles(t, []string{
		filepath.Join(dir, "does-not-exist.zsh"),
		filepath.Join(dir, "also-missing.env"),
	})
	res := secretsGuardHandle("PreToolUse", "Bash",
		map[string]any{"command": "echo sk-anything1234567890abcdef"}, "")
	if res.IsBlock() {
		t.Error("missing secrets files must not block")
	}
	if res.Message != "" {
		t.Errorf("missing secrets files → empty DB → no trigger, got %q", res.Message)
	}

	// Unreadable: a directory path makes os.ReadFile error.
	withSecretsFiles(t, []string{dir})
	res2 := secretsGuardHandle("PreToolUse", "Bash", map[string]any{"command": "x"}, "")
	if res2.IsBlock() || res2.Message != "" {
		t.Errorf("unreadable secrets path must degrade gracefully, got block=%v msg=%q", res2.IsBlock(), res2.Message)
	}
}

// Short secrets (<16 chars) are not fingerprinted.
func TestSecretsGuardShortValueNotFingerprinted(t *testing.T) {
	dir := t.TempDir()
	secFile := filepath.Join(dir, ".secrets.zsh")
	if err := os.WriteFile(secFile, []byte("export TINY=shortvalue\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	withSecretsFiles(t, []string{secFile})
	withWarnLog(t, filepath.Join(dir, "warnlog.jsonl"))

	res := secretsGuardHandle("PreToolUse", "Bash",
		map[string]any{"command": "echo shortvalue"}, "")
	if res.Message != "" {
		t.Errorf("value <16 chars must not be fingerprinted, got %q", res.Message)
	}
}

// Performance — single processing (2 file reads + hashing) stays under 50ms,
// measured against realistic secrets-file-sized inputs.
func TestSecretsGuardPerformance(t *testing.T) {
	dir := t.TempDir()
	build := func(name string, n int) string {
		p := filepath.Join(dir, name)
		var sb strings.Builder
		for i := 0; i < n; i++ {
			sb.WriteString(fmt.Sprintf("export KEY_%03d=abcdefghij0123456789ABCDEFGHIJ_%08d\n", i, i))
		}
		if err := os.WriteFile(p, []byte(sb.String()), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	f1 := build(".secrets.zsh", 60)
	f2 := build("core.env", 40)
	withSecretsFiles(t, []string{f1, f2})
	withWarnLog(t, filepath.Join(dir, "warnlog.jsonl"))

	in := map[string]any{"command": strings.Repeat("some normal command args --flag value ", 40)}
	var worst time.Duration
	for i := 0; i < 20; i++ {
		start := time.Now()
		secretsGuardHandle("PreToolUse", "Bash", in, "")
		if d := time.Since(start); d > worst {
			worst = d
		}
	}
	t.Logf("secrets-guard worst single-call latency (temp files): %v", worst)
	if worst > 50*time.Millisecond {
		t.Errorf("single processing exceeded 50ms: %v", worst)
	}
}

// Performance against the REAL default secrets files (~/.secrets.zsh,
// ~/workshop/core/.env). Times only — never prints file content; the warn log is
// redirected to temp and the benign input triggers nothing.
func TestSecretsGuardPerformanceRealFiles(t *testing.T) {
	for _, f := range defaultSecretsGuardFiles() {
		if _, err := os.Stat(f); err != nil {
			t.Skipf("real secrets file missing (%s) — skipping real-file perf check", f)
		}
	}
	dir := t.TempDir()
	withWarnLog(t, filepath.Join(dir, "warnlog.jsonl"))

	in := map[string]any{"command": "echo hello world normal args --x 123"}
	var worst time.Duration
	for i := 0; i < 20; i++ {
		start := time.Now()
		secretsGuardHandle("PreToolUse", "Bash", in, "")
		if d := time.Since(start); d > worst {
			worst = d
		}
	}
	t.Logf("secrets-guard worst single-call latency (REAL files): %v", worst)
	if worst > 50*time.Millisecond {
		t.Errorf("real-file single processing exceeded 50ms: %v", worst)
	}
}
