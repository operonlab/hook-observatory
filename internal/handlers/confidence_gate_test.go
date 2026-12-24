package handlers

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// --- fixtures ------------------------------------------------------------
//
// Reuses writeTranscript / userMsg / assistantText from grounding_gate_test.go
// (same package). Adds edit-tool + timestamped entries for the confidence gate.

func cgAssistantEdit(ts string) map[string]any {
	return map[string]any{
		"type":      "assistant",
		"timestamp": ts,
		"message": map[string]any{
			"content": []map[string]any{
				{"type": "tool_use", "name": "Edit", "input": map[string]any{"file_path": "/x.go"}},
			},
		},
	}
}

// cgSetup redirects the package-level paths at temp locations so no real
// /tmp/.claude-verified or ~/.claude/data file is ever touched. Returns the
// marker, warnings, and config paths for the test to manipulate. clClaimsPath
// is redirected too (at a temp file that starts absent) so the ledger-evidence
// path never reads the real commit-claims.jsonl; ledger tests write to it via
// the redirected clClaimsPath package var.
func cgSetup(t *testing.T) (marker, warnings, cfg string) {
	t.Helper()
	dir := t.TempDir()
	marker = filepath.Join(dir, "marker")
	warnings = filepath.Join(dir, "warnings.jsonl")
	cfg = filepath.Join(dir, "config.json")

	om, ow, oc, ol := cgMarkerPath, cgWarningsPath, cgConfigPath, clClaimsPath
	cgMarkerPath, cgWarningsPath, cgConfigPath = marker, warnings, cfg
	clClaimsPath = filepath.Join(dir, "commit-claims.jsonl")
	t.Cleanup(func() { cgMarkerPath, cgWarningsPath, cgConfigPath, clClaimsPath = om, ow, oc, ol })
	return
}

func cgStopInput(t *testing.T, transcript string, stopHookActive bool) string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"hook_event_name":  "Stop",
		"transcript_path":  transcript,
		"stop_hook_active": stopHookActive,
		"session_id":       "sess-abc",
		"cwd":              "/repo",
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func cgWarnCount(t *testing.T, warnings string) int {
	t.Helper()
	raw, err := os.ReadFile(warnings)
	if err != nil {
		if os.IsNotExist(err) {
			return 0
		}
		t.Fatal(err)
	}
	return len(nonEmptyLines(string(raw)))
}

func nonEmptyLines(s string) []string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if strings.TrimSpace(l) != "" {
			out = append(out, l)
		}
	}
	return out
}

const cgEditTs = "2026-07-17T10:00:00Z"

// --- unhedged-success lexicon --------------------------------------------

func TestCGIsUnhedgedSuccess(t *testing.T) {
	cases := []struct {
		name string
		text string
		want bool
	}{
		{"en fixed", "Fixed the bug, all tests pass.", true},
		{"en done", "Done — ready to merge.", true},
		{"zh xiuhao", "修好了，都過了。", true},
		{"zh wancheng", "完成了，已解決。", true},
		{"en should work hedge", "This should work now.", false},
		{"en untested", "Fixed it but untested.", false},
		{"zh yinggai hedge", "應該可以，還沒測。", false},
		{"zh weiyanzheng", "已修復，但待驗證。", false},
		{"no claim", "Here are three options to consider.", false},
		{"empty", "", false},
		// Negated success = honest failure report, not a success claim.
		{"en not working", "the tests are not working", false},
		{"en not done yet", "the fix is not done yet", false},
		{"en not resolved", "this is not resolved", false},
		{"en still not fixed", "still not fixed", false},
		{"en isnt working", "it isn't working", false},
		{"en doesnt work", "it doesn't work", false},
		{"en still working on it", "still working on it", false},
		{"zh mei xiuhao", "還沒修好", false},
		{"zh mei gaoding", "還沒搞定", false},
		{"zh wei huifu zhengchang", "系統還沒恢復正常", false},
		{"zh wufa jiejue", "這個問題無法解決", false},
		// Guard: negation guard is targeted — an unrelated "not" must NOT
		// cancel a genuine success claim.
		{"en not-unrelated still success", "Fixed it; this is not a regression.", true},
	}
	for _, c := range cases {
		if got := cgIsUnhedgedSuccess(c.text); got != c.want {
			t.Errorf("%s: want %v got %v (text=%q)", c.name, c.want, got, c.text)
		}
	}
}

// --- tail scan -----------------------------------------------------------

func TestCGScanTail(t *testing.T) {
	path := writeTranscript(t, []map[string]any{
		userMsg("please fix the parser"),
		cgAssistantEdit(cgEditTs),
		toolResultMsg(),
		assistantText("Fixed, all tests pass."),
	})
	finalText, hasEdits, lastEditTs, err := cgScanTail(path)
	if err != nil {
		t.Fatal(err)
	}
	if !hasEdits {
		t.Fatal("want hasEdits true")
	}
	if finalText != "Fixed, all tests pass." {
		t.Fatalf("finalText=%q", finalText)
	}
	want, _ := time.Parse(time.RFC3339, cgEditTs)
	if !lastEditTs.Equal(want) {
		t.Fatalf("lastEditTs=%v want %v", lastEditTs, want)
	}
}

func TestCGScanTailNoEdits(t *testing.T) {
	path := writeTranscript(t, []map[string]any{
		userMsg("explain this"),
		assistantToolUse(), // Bash, not an edit tool
		toolResultMsg(),
		assistantText("Here is the explanation."),
	})
	_, hasEdits, lastEditTs, err := cgScanTail(path)
	if err != nil {
		t.Fatal(err)
	}
	if hasEdits {
		t.Fatal("Bash tool_use must not count as an edit")
	}
	if !lastEditTs.IsZero() {
		t.Fatalf("no edit → lastEditTs must be zero, got %v", lastEditTs)
	}
}

func TestCGIsEditTool(t *testing.T) {
	for _, n := range []string{"Edit", "Write", "MultiEdit", "NotebookEdit"} {
		if !cgIsEditTool(n) {
			t.Errorf("%s should be an edit tool", n)
		}
	}
	for _, n := range []string{"Bash", "Read", "Grep", ""} {
		if cgIsEditTool(n) {
			t.Errorf("%s should not be an edit tool", n)
		}
	}
}

// --- handler decisions ---------------------------------------------------

func cgClaimWithEdits(t *testing.T, claim string) string {
	return writeTranscript(t, []map[string]any{
		userMsg("please fix the bug"),
		cgAssistantEdit(cgEditTs),
		assistantText(claim),
	})
}

func TestCGWarnsUnverifiedEnglish(t *testing.T) {
	_, warnings, _ := cgSetup(t)
	path := cgClaimWithEdits(t, "Fixed, all tests pass.")
	res := confidenceGateHandle("Stop", "", nil, cgStopInput(t, path, false))
	if res.Decision != "" {
		t.Fatalf("warn-only default must Allow, got %+v", res)
	}
	if n := cgWarnCount(t, warnings); n != 1 {
		t.Fatalf("want 1 warning logged, got %d", n)
	}
}

func TestCGWarnsUnverifiedChinese(t *testing.T) {
	_, warnings, _ := cgSetup(t)
	path := cgClaimWithEdits(t, "修好了，都過了。")
	res := confidenceGateHandle("Stop", "", nil, cgStopInput(t, path, false))
	if res.Decision != "" {
		t.Fatalf("warn-only default must Allow, got %+v", res)
	}
	if n := cgWarnCount(t, warnings); n != 1 {
		t.Fatalf("want 1 warning logged, got %d", n)
	}
}

func TestCGHedgeChineseNoWarn(t *testing.T) {
	_, warnings, _ := cgSetup(t)
	path := cgClaimWithEdits(t, "應該可以，還沒測。")
	res := confidenceGateHandle("Stop", "", nil, cgStopInput(t, path, false))
	if res.Decision != "" {
		t.Fatalf("hedged claim must Allow, got %+v", res)
	}
	if n := cgWarnCount(t, warnings); n != 0 {
		t.Fatalf("hedged claim must not warn, got %d", n)
	}
}

func TestCGHedgeShouldWorkNoWarn(t *testing.T) {
	_, warnings, _ := cgSetup(t)
	path := cgClaimWithEdits(t, "This should work now.")
	res := confidenceGateHandle("Stop", "", nil, cgStopInput(t, path, false))
	if res.Decision != "" {
		t.Fatalf(`"should work" must Allow, got %+v`, res)
	}
	if n := cgWarnCount(t, warnings); n != 0 {
		t.Fatalf(`"should work" must not warn, got %d`, n)
	}
}

func TestCGFreshMarkerNoWarn(t *testing.T) {
	marker, warnings, _ := cgSetup(t)
	if err := os.WriteFile(marker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Marker mtime set AFTER the edit timestamp → evidence fresh.
	fresh := time.Date(2026, 7, 17, 11, 0, 0, 0, time.UTC)
	if err := os.Chtimes(marker, fresh, fresh); err != nil {
		t.Fatal(err)
	}
	path := cgClaimWithEdits(t, "Fixed, all tests pass.")
	res := confidenceGateHandle("Stop", "", nil, cgStopInput(t, path, false))
	if res.Decision != "" {
		t.Fatalf("fresh marker must Allow, got %+v", res)
	}
	if n := cgWarnCount(t, warnings); n != 0 {
		t.Fatalf("fresh marker must not warn, got %d", n)
	}
}

func TestCGFreshReceiptNoWarn(t *testing.T) {
	_, warnings, _ := cgSetup(t)
	repo := vcReceiptRepo(t)
	top, _, _, err := vcReceiptKey(repo)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	old := vcReceiptDir
	vcReceiptDir = dir
	t.Cleanup(func() { vcReceiptDir = old })
	path := filepath.Join(dir, strings.Repeat("a", 64))
	if err := os.WriteFile(path, []byte(`{"toplevel":"`+top+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	fresh := time.Date(2026, 7, 17, 11, 0, 0, 0, time.UTC)
	if err := os.Chtimes(path, fresh, fresh); err != nil {
		t.Fatal(err)
	}
	transcript := cgClaimWithEdits(t, "Fixed, all tests pass.")
	raw := strings.Replace(cgStopInput(t, transcript, false), `"/repo"`, `"`+repo+`"`, 1)
	res := confidenceGateHandle("Stop", "", nil, raw)
	if res.Decision != "" || cgWarnCount(t, warnings) != 0 {
		t.Fatalf("fresh receipt must count as evidence: %+v warnings=%d", res, cgWarnCount(t, warnings))
	}
}

func TestCGFreshReceiptOtherRepoWarns(t *testing.T) {
	_, warnings, _ := cgSetup(t)
	repo, other := vcReceiptRepo(t), vcReceiptRepo(t)
	dir := t.TempDir()
	old := vcReceiptDir
	vcReceiptDir = dir
	t.Cleanup(func() { vcReceiptDir = old })
	path := filepath.Join(dir, strings.Repeat("b", 64))
	if err := os.WriteFile(path, []byte(`{"toplevel":"`+other+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	fresh := time.Date(2026, 7, 17, 11, 0, 0, 0, time.UTC)
	if err := os.Chtimes(path, fresh, fresh); err != nil {
		t.Fatal(err)
	}
	transcript := cgClaimWithEdits(t, "Fixed, all tests pass.")
	raw := strings.Replace(cgStopInput(t, transcript, false), `"/repo"`, `"`+repo+`"`, 1)
	res := confidenceGateHandle("Stop", "", nil, raw)
	if res.Decision != "" || cgWarnCount(t, warnings) != 1 {
		t.Fatalf("other repo receipt should warn: %+v warnings=%d", res, cgWarnCount(t, warnings))
	}
}

func TestCGStaleMarkerWarns(t *testing.T) {
	marker, warnings, _ := cgSetup(t)
	if err := os.WriteFile(marker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Marker mtime set BEFORE the edit timestamp → evidence stale.
	stale := time.Date(2026, 7, 17, 9, 0, 0, 0, time.UTC)
	if err := os.Chtimes(marker, stale, stale); err != nil {
		t.Fatal(err)
	}
	path := cgClaimWithEdits(t, "Fixed, all tests pass.")
	res := confidenceGateHandle("Stop", "", nil, cgStopInput(t, path, false))
	if res.Decision != "" {
		t.Fatalf("warn-only default must Allow, got %+v", res)
	}
	if n := cgWarnCount(t, warnings); n != 1 {
		t.Fatalf("stale marker must warn, got %d", n)
	}
}

func TestCGNegatedClaimNoWarn(t *testing.T) {
	// An honest failure report ("not working") after edits must not be logged
	// as an unverified success — and in strict mode must not be blocked.
	_, warnings, _ := cgSetup(t)
	path := cgClaimWithEdits(t, "The tests are still not working.")
	res := confidenceGateHandle("Stop", "", nil, cgStopInput(t, path, false))
	if res.Decision != "" {
		t.Fatalf("negated claim must Allow, got %+v", res)
	}
	if n := cgWarnCount(t, warnings); n != 0 {
		t.Fatalf("negated claim must not warn, got %d", n)
	}
}

func TestCGNoEditsAllows(t *testing.T) {
	_, warnings, _ := cgSetup(t)
	path := writeTranscript(t, []map[string]any{
		userMsg("is the parser correct?"),
		assistantText("Done, all resolved."),
	})
	res := confidenceGateHandle("Stop", "", nil, cgStopInput(t, path, false))
	if res.Decision != "" {
		t.Fatalf("no-edit session must Allow, got %+v", res)
	}
	if n := cgWarnCount(t, warnings); n != 0 {
		t.Fatalf("no-edit session must not warn, got %d", n)
	}
}

func TestCGStrictBlocks(t *testing.T) {
	_, _, cfg := cgSetup(t)
	if err := os.WriteFile(cfg, []byte(`{"strict":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	path := cgClaimWithEdits(t, "Fixed, all tests pass.")
	res := confidenceGateHandle("Stop", "", nil, cgStopInput(t, path, false))
	if res.Decision != "block" {
		t.Fatalf("strict mode must Block, got %+v", res)
	}
}

func TestCGDisabledAllows(t *testing.T) {
	_, warnings, cfg := cgSetup(t)
	if err := os.WriteFile(cfg, []byte(`{"enabled":false}`), 0o644); err != nil {
		t.Fatal(err)
	}
	path := cgClaimWithEdits(t, "Fixed, all tests pass.")
	res := confidenceGateHandle("Stop", "", nil, cgStopInput(t, path, false))
	if res.Decision != "" {
		t.Fatalf("disabled gate must Allow, got %+v", res)
	}
	if n := cgWarnCount(t, warnings); n != 0 {
		t.Fatalf("disabled gate must not warn, got %d", n)
	}
}

func TestCGStopHookActiveAllows(t *testing.T) {
	_, warnings, _ := cgSetup(t)
	path := cgClaimWithEdits(t, "Fixed, all tests pass.")
	res := confidenceGateHandle("Stop", "", nil, cgStopInput(t, path, true))
	if res.Decision != "" {
		t.Fatalf("stop_hook_active must Allow, got %+v", res)
	}
	if n := cgWarnCount(t, warnings); n != 0 {
		t.Fatalf("stop_hook_active must not warn, got %d", n)
	}
}

func TestCGNonStopEventAllows(t *testing.T) {
	cgSetup(t)
	path := cgClaimWithEdits(t, "Fixed, all tests pass.")
	res := confidenceGateHandle("PostToolUse", "", nil, cgStopInput(t, path, false))
	if res.Decision != "" {
		t.Fatalf("non-Stop event must Allow, got %+v", res)
	}
}

func TestCGBadInputAllows(t *testing.T) {
	cgSetup(t)
	res := confidenceGateHandle("Stop", "", nil, "{not json")
	if res.Decision != "" {
		t.Fatalf("bad JSON must Allow, got %+v", res)
	}
}

func TestCGMissingTranscriptAllows(t *testing.T) {
	cgSetup(t)
	raw, _ := json.Marshal(map[string]any{
		"hook_event_name": "Stop",
		"transcript_path": "/no/such/transcript.jsonl",
	})
	res := confidenceGateHandle("Stop", "", nil, string(raw))
	if res.Decision != "" {
		t.Fatalf("missing transcript must Allow, got %+v", res)
	}
}

func TestCGWarningFieldsComplete(t *testing.T) {
	_, warnings, _ := cgSetup(t)
	path := cgClaimWithEdits(t, "Fixed, all tests pass. token=ABCDEFGHIJKLMNOPQRSTUVWXYZ")
	res := confidenceGateHandle("Stop", "", nil, cgStopInput(t, path, false))
	if res.Decision != "" {
		t.Fatalf("want Allow, got %+v", res)
	}
	raw, err := os.ReadFile(warnings)
	if err != nil {
		t.Fatal(err)
	}
	lines := nonEmptyLines(string(raw))
	if len(lines) != 1 {
		t.Fatalf("want 1 warning line, got %d", len(lines))
	}
	var w cgWarning
	if err := json.Unmarshal([]byte(lines[0]), &w); err != nil {
		t.Fatalf("warning not valid JSON: %v", err)
	}
	if w.Ts == "" {
		t.Error("ts empty")
	}
	if w.SessionID != "sess-abc" {
		t.Errorf("session_id=%q", w.SessionID)
	}
	if w.Cwd != "/repo" {
		t.Errorf("cwd=%q", w.Cwd)
	}
	if w.Excerpt == "" {
		t.Error("excerpt empty")
	}
	if w.LastEditTs != cgEditTs {
		t.Errorf("last_edit_ts=%q want %q", w.LastEditTs, cgEditTs)
	}
	// Redaction: the 26-char token must not survive verbatim.
	if strings.Contains(w.Excerpt, "ABCDEFGHIJKLMNOPQRSTUVWXYZ") {
		t.Errorf("secret token leaked into excerpt: %q", w.Excerpt)
	}
	if !strings.Contains(w.Excerpt, "<redacted>") {
		t.Errorf("excerpt should carry <redacted>: %q", w.Excerpt)
	}
}

// --- commit-ledger evidence ----------------------------------------------
//
// A commit that printed a SHA passed verify_commit (which consumed the marker),
// so a session that edited, verified, committed, then wrapped up in Q&A has its
// proof in the ledger even though the marker is gone.

// cgWriteClaim appends one clClaim to the ledger at path (same wire shape as
// clAppendClaim), so a test can seed synthetic commit records.
func cgWriteClaim(t *testing.T, path string, c clClaim) {
	t.Helper()
	b, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.Write(append(b, '\n')); err != nil {
		t.Fatal(err)
	}
}

func TestCGLedgerEvidenceNoWarn(t *testing.T) {
	_, warnings, _ := cgSetup(t)
	// A commit this session recorded AFTER the edit → verified via commit.
	cgWriteClaim(t, clClaimsPath, clClaim{
		Ts:        "2026-07-17T10:05:00Z",
		Repo:      "/repo",
		Sha:       "abcdef0",
		Subject:   "fix: thing",
		SessionID: "sess-abc",
		Cwd:       "/repo",
	})
	path := cgClaimWithEdits(t, "Fixed, all tests pass.")
	res := confidenceGateHandle("Stop", "", nil, cgStopInput(t, path, false))
	if res.Decision != "" {
		t.Fatalf("session commit-ledger evidence must Allow, got %+v", res)
	}
	if n := cgWarnCount(t, warnings); n != 0 {
		t.Fatalf("ledger-corroborated claim must not warn, got %d", n)
	}
}

func TestCGLedgerOtherSessionWarns(t *testing.T) {
	_, warnings, _ := cgSetup(t)
	// Same repo, after the edit, but a DIFFERENT session → not our evidence.
	cgWriteClaim(t, clClaimsPath, clClaim{
		Ts:        "2026-07-17T10:05:00Z",
		Repo:      "/repo",
		Sha:       "abcdef0",
		SessionID: "sess-other",
	})
	path := cgClaimWithEdits(t, "Fixed, all tests pass.")
	res := confidenceGateHandle("Stop", "", nil, cgStopInput(t, path, false))
	if res.Decision != "" {
		t.Fatalf("warn-only default must Allow, got %+v", res)
	}
	if n := cgWarnCount(t, warnings); n != 1 {
		t.Fatalf("another session's commit is not evidence, want 1 warning, got %d", n)
	}
}

func TestCGLedgerStaleCommitWarns(t *testing.T) {
	_, warnings, _ := cgSetup(t)
	// This session, but the commit predates the edit → does not cover it.
	cgWriteClaim(t, clClaimsPath, clClaim{
		Ts:        "2026-07-17T09:00:00Z",
		Repo:      "/repo",
		Sha:       "abcdef0",
		SessionID: "sess-abc",
	})
	path := cgClaimWithEdits(t, "Fixed, all tests pass.")
	res := confidenceGateHandle("Stop", "", nil, cgStopInput(t, path, false))
	if res.Decision != "" {
		t.Fatalf("warn-only default must Allow, got %+v", res)
	}
	if n := cgWarnCount(t, warnings); n != 1 {
		t.Fatalf("a commit before the last edit is not evidence, want 1 warning, got %d", n)
	}
}

func TestCGLedgerAbsentWarns(t *testing.T) {
	_, warnings, _ := cgSetup(t)
	// clClaimsPath points at a temp file that was never created → no evidence,
	// so behaviour falls back to the pre-change warning path.
	path := cgClaimWithEdits(t, "Fixed, all tests pass.")
	res := confidenceGateHandle("Stop", "", nil, cgStopInput(t, path, false))
	if res.Decision != "" {
		t.Fatalf("warn-only default must Allow, got %+v", res)
	}
	if n := cgWarnCount(t, warnings); n != 1 {
		t.Fatalf("absent ledger must fall through to warn, got %d", n)
	}
}

func TestCGLedgerEvidence(t *testing.T) {
	dir := t.TempDir()
	ledger := filepath.Join(dir, "commit-claims.jsonl")
	old := clClaimsPath
	clClaimsPath = ledger
	t.Cleanup(func() { clClaimsPath = old })

	edit, _ := time.Parse(time.RFC3339, cgEditTs)

	if cgLedgerEvidence("", edit) {
		t.Error("empty sessionID must never be evidence")
	}
	if cgLedgerEvidence("sess-abc", edit) {
		t.Error("absent ledger must be false")
	}

	cgWriteClaim(t, ledger, clClaim{Ts: "2026-07-17T09:59:59Z", SessionID: "sess-abc"})
	if cgLedgerEvidence("sess-abc", edit) {
		t.Error("commit one second before the edit must not be evidence")
	}
	cgWriteClaim(t, ledger, clClaim{Ts: "2026-07-17T10:00:00Z", SessionID: "sess-abc"})
	if !cgLedgerEvidence("sess-abc", edit) {
		t.Error("commit at the edit instant must be evidence")
	}

	// Unknown last-edit time → 30-minute recency window (now-relative so the
	// test does not depend on the fixture date matching the wall clock).
	cgWriteClaim(t, ledger, clClaim{
		Ts:        time.Now().UTC().Format(time.RFC3339),
		SessionID: "sess-fresh",
	})
	if !cgLedgerEvidence("sess-fresh", time.Time{}) {
		t.Error("a commit within 30m must be evidence when the last edit is unknown")
	}
	cgWriteClaim(t, ledger, clClaim{
		Ts:        time.Now().Add(-45 * time.Minute).UTC().Format(time.RFC3339),
		SessionID: "sess-stale",
	})
	if cgLedgerEvidence("sess-stale", time.Time{}) {
		t.Error("a commit older than 30m must not be evidence when the last edit is unknown")
	}
}

// --- cgRedactSecrets (issue #72: over-redaction of non-secret identifiers) -

func TestCGRedactSecretsNarrowedShape(t *testing.T) {
	// A random-looking mixed-case+digit token (no KEY= prefix, no known
	// secret prefix) — the case rule (c) exists to still catch.
	randomToken := strings.Repeat("aA1", 7) // 21 chars, upper+lower+digit mixed.
	// A lowercase hex run — shaped like a git SHA, must survive untouched.
	hexHash := strings.Repeat("0123456789abcdef", 2) // 32 chars, no uppercase.

	cases := []struct {
		name         string
		in           string
		wantContains []string // substrings that must survive in the output
		wantRedacted []string // substrings that must NOT survive verbatim
	}{
		{
			name:         "all-caps env var name alone is preserved",
			in:           "how CORE_INTERNAL_API_KEY gets parsed",
			wantContains: []string{"CORE_INTERNAL_API_KEY"},
		},
		{
			name:         "another all-caps identifier alone is preserved",
			in:           "SESSION_CHANNEL_KEY drives the trust marker",
			wantContains: []string{"SESSION_CHANNEL_KEY"},
		},
		{
			name:         "KEY=value redacts only the value, keeps the key",
			in:           "CORE_INTERNAL_API_KEY=abc123XYZsecret",
			wantContains: []string{"CORE_INTERNAL_API_KEY="},
			wantRedacted: []string{"abc123XYZsecret"},
		},
		{
			name:         "sk- prefixed token is fully redacted",
			in:           "found sk-abcDEF1234567890ghijklmnop in the log",
			wantRedacted: []string{"sk-abcDEF1234567890ghijklmnop"},
		},
		{
			name:         "ghp_ prefixed token is fully redacted",
			in:           "leaked ghp_1234567890abcdefGHIJKLmnop token",
			wantRedacted: []string{"ghp_1234567890abcdefGHIJKLmnop"},
		},
		{
			name:         "general prose is untouched",
			in:           "This function handles the authentication flow correctly",
			wantContains: []string{"This function handles the authentication flow correctly"},
		},
		{
			name:         "lowercase hex commit hash is untouched",
			in:           "reverts " + hexHash,
			wantContains: []string{hexHash},
		},
		{
			name:         "standalone mixed-case+digit random token is redacted",
			in:           "token dump: " + randomToken,
			wantRedacted: []string{randomToken},
		},
		{
			// Regression: "type: subject" conventional-commit shape must not
			// be misread as a KEY: value secret assignment (issue #72 review
			// finding — the lowercase commit type was matching the KEY
			// pattern and the subject's first 8+ char word was redacted).
			name:         "conventional-commit subject 'merge:' is untouched",
			in:           "merge: memvault runner fail-loud exit codes",
			wantContains: []string{"merge: memvault runner fail-loud exit codes"},
		},
		{
			name:         "conventional-commit subject 'fix:' is untouched",
			in:           "fix: authentication middleware refactor",
			wantContains: []string{"fix: authentication middleware refactor"},
		},
		{
			name:         "conventional-commit subject 'refactor:' is untouched",
			in:           "refactor: consolidate database connection pooling",
			wantContains: []string{"refactor: consolidate database connection pooling"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := cgRedactSecrets(tc.in)
			for _, want := range tc.wantContains {
				if !strings.Contains(got, want) {
					t.Errorf("want %q preserved in output, got %q", want, got)
				}
			}
			for _, redacted := range tc.wantRedacted {
				if strings.Contains(got, redacted) {
					t.Errorf("want %q redacted, got %q", redacted, got)
				}
				if !strings.Contains(got, "<redacted>") {
					t.Errorf("want <redacted> marker in output, got %q", got)
				}
			}
		})
	}
}
