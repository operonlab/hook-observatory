package handlers

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/joneshong/hook-observatory/internal/core"
)

// secrets_guard is a PreToolUse handler that catches secret values leaking into
// tool I/O (the 2026-07-20 incident: an Edit diff echoed a live API key into the
// agent transcript). It turns the discipline "secrets are changed via scripts,
// their values never touch tool_input" from a rule into a mechanism.
//
// Bash fingerprint hits block when the key is secret; other hits still warn.
//
// Secrets files are re-read on every invocation on purpose: it is simple and
// always correct (no staleness across secret rotation), and the cost is measured
// under budget (see the performance test). A cache would be premature (YAGNI).
func init() {
	// Empty matcher → runs for every PreToolUse tool: check 2 (fingerprint scan)
	// must inspect every tool's input, not just editors. Critical so a secret
	// leak detector is never silently budget-skipped.
	core.Register("PreToolUse", core.Entry{
		Handler:    secretsGuardHandle,
		Critical:   true,
		ModuleName: "safety",
	})
}

func secretsGuardHandle(_, toolName string, toolInput map[string]any, _ string) core.HookResult {
	// Check 1 — direct edit of a sensitive file.
	if secretsGuardIsEditTool(toolName) {
		if fp, _ := toolInput["file_path"].(string); fp != "" {
			if secretsGuardSensitivePath(fp) {
				return secretsGuardWarn(toolName, "sensitive-path", fp)
			}
		}
	}

	// Check 2 — a known secret VALUE appears anywhere in tool_input.
	fps := secretsGuardLoadFingerprints()
	if len(fps) > 0 {
		keys := secretsGuardScanAllFingerprints(secretsGuardSerialize(toolInput), fps)
		if len(keys) > 0 {
			if toolName == "Bash" {
				var nonExemptKeys []string
				for _, key := range keys {
					if !secretsGuardNonSecretKey(key) {
						nonExemptKeys = append(nonExemptKeys, key)
					}
				}
				if len(nonExemptKeys) > 0 {
					detail := strings.Join(nonExemptKeys, ", ")
					secretsGuardAppendWarnLog(toolName, "fingerprint-block", detail)
					return core.Block("[secrets-guard-block] Bash 指令含 " + detail + " 的明文值。改用 $變數名（值在 ~/.secrets.zsh 或 ~/workshop/core/.env），不要把值寫進指令。")
				}
			}
			return secretsGuardWarn(toolName, "fingerprint", keys[0])
		}
	}

	return core.Allow()
}

// --- injectable paths (overridden in tests) ---------------------------------

var secretsGuardFilesFn = defaultSecretsGuardFiles

// defaultSecretsGuardFiles returns the files whose KEY=VALUE lines seed the
// fingerprint DB: the user's shell secrets and the workshop core .env.
func defaultSecretsGuardFiles() []string {
	home, _ := os.UserHomeDir()
	return []string{
		filepath.Join(home, ".secrets.zsh"),
		filepath.Join(home, "workshop", "core", ".env"),
	}
}

var secretsGuardWarnLogFn = defaultSecretsGuardWarnLog

func defaultSecretsGuardWarnLog() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".hook-observatory", "secrets-guard-warnlog.jsonl")
}

// --- fingerprint DB ---------------------------------------------------------

var reSecretsExportLine = regexp.MustCompile(`^\s*(?:export\s+)?([A-Za-z_][A-Za-z0-9_]*)\s*=\s*(.*)$`)

// secretsGuardLoadFingerprints reads each secrets file and returns a map of
// SHA256(value)→KEY name for every value of length >= 16. Plaintext values never
// leave this function's scope. Missing/unreadable files degrade silently to an
// empty (partial) DB.
func secretsGuardLoadFingerprints() map[string]string {
	fps := map[string]string{}
	for _, path := range secretsGuardFilesFn() {
		data, err := os.ReadFile(path)
		if err != nil {
			continue // missing / unreadable → graceful skip
		}
		for _, line := range strings.Split(string(data), "\n") {
			trimmed := strings.TrimSpace(line)
			if trimmed == "" || strings.HasPrefix(trimmed, "#") {
				continue
			}
			m := reSecretsExportLine.FindStringSubmatch(line)
			if m == nil {
				continue
			}
			key := m[1]
			val := secretsGuardUnquote(strings.TrimSpace(m[2]))
			if len(val) < 16 {
				continue
			}
			sum := sha256.Sum256([]byte(val))
			fps[hex.EncodeToString(sum[:])] = key
			// val goes out of scope here; it is never logged or returned.
		}
	}
	return fps
}

func secretsGuardUnquote(s string) string {
	if len(s) >= 2 {
		if (s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'') {
			return s[1 : len(s)-1]
		}
	}
	return s
}

// --- check 2: fingerprint scan ----------------------------------------------

// reSecretsCandidate matches contiguous [A-Za-z0-9_.-] runs of length >= 16 —
// the shape a leaked API key takes inside serialized tool_input.
var reSecretsCandidate = regexp.MustCompile(`[A-Za-z0-9_.-]{16,}`)

func secretsGuardSerialize(toolInput map[string]any) string {
	b, err := json.Marshal(toolInput)
	if err != nil {
		return ""
	}
	return string(b)
}

func secretsGuardScanForFingerprint(text string, fps map[string]string) string {
	for _, tok := range reSecretsCandidate.FindAllString(text, -1) {
		sum := sha256.Sum256([]byte(tok))
		if key, ok := fps[hex.EncodeToString(sum[:])]; ok {
			return key
		}
	}
	return ""
}

func secretsGuardScanAllFingerprints(text string, fps map[string]string) []string {
	var keys []string
	seen := make(map[string]bool)
	for _, tok := range reSecretsCandidate.FindAllString(text, -1) {
		sum := sha256.Sum256([]byte(tok))
		if key, ok := fps[hex.EncodeToString(sum[:])]; ok && !seen[key] {
			keys = append(keys, key)
			seen[key] = true
		}
	}
	return keys
}

var reSecretsKeyName = regexp.MustCompile(`(?i)(^|_)(KEY|SECRET|TOKEN|PASSWORD|PASSWD|PWD|CREDENTIALS?|PRIVATE|AUTH)(_|$)`)

// Keep this exemption in step with libs/sdk-client/sdk_client/session_redactor.py
// known-value redaction and the observability spool redaction in this package.
func secretsGuardNonSecretKey(name string) bool {
	return name == "LITELLM_MASTER_KEY" || strings.HasSuffix(name, "_ACCOUNT_ID") ||
		strings.HasSuffix(name, "_CLIENT_ID") || !reSecretsKeyName.MatchString(name)
}

// --- check 1: sensitive path ------------------------------------------------

func secretsGuardIsEditTool(tool string) bool {
	switch tool {
	case "Edit", "Write", "MultiEdit":
		return true
	}
	return false
}

// secretsGuardSensitivePath reports whether a file path is credential material
// that should be changed by a script, not through a diff-echoing tool.
func secretsGuardSensitivePath(p string) bool {
	base := filepath.Base(p)

	if base == ".secrets.zsh" {
		return true
	}
	// dotenv family: `.env`, `app.env`, `.env.local`, `.env.production`
	if base == ".env" || strings.HasSuffix(base, ".env") || strings.HasPrefix(base, ".env.") {
		return true
	}
	// key material
	if strings.HasSuffix(base, ".pem") || strings.HasSuffix(base, ".key") {
		return true
	}
	// secrets / credentials directories, or ~/.ssh, ~/.aws trees
	for _, seg := range strings.Split(p, "/") {
		switch seg {
		case "secrets", "credentials", ".ssh", ".aws":
			return true
		}
	}
	return false
}

// --- warn output + log ------------------------------------------------------

// secretsGuardWarn emits a non-blocking hint and records a value-free warn entry.
// Bash fingerprint hits with secret keys now block; everything else still warns.
func secretsGuardWarn(toolName, hitType, detail string) core.HookResult {
	secretsGuardAppendWarnLog(toolName, hitType, detail)

	var cause string
	switch hitType {
	case "fingerprint":
		cause = "tool_input 疑似含機密值（來自 " + detail + "）"
	case "sensitive-path":
		cause = "直接編輯敏感檔案：" + detail
	}
	return core.Notice{
		Tag:    "secrets-guard",
		Level:  core.LevelAlert,
		Head:   cause,
		Detail: "warn-only 觀察期",
		Action: "改用腳本讀寫該檔，值不經 tool I/O",
	}.Result()
}

// secretsGuardAppendWarnLog appends one JSONL record. It records the KEY name or
// path only — never a secret value. Write failures are ignored so the hot path
// is never affected.
func secretsGuardAppendWarnLog(toolName, hitType, detail string) {
	path := secretsGuardWarnLogFn()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return
	}
	rec := map[string]any{
		"ts":        time.Now().UTC().Format(time.RFC3339),
		"tool_name": toolName,
		"hit_type":  hitType,
		"detail":    detail, // KEY name or path — never the value
	}
	b, err := json.Marshal(rec)
	if err != nil {
		return
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.Write(append(b, '\n'))
}
