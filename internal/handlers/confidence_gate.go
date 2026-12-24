// Package handlers — confidence_gate.go
// Stop hook handler — unverified-success-claim gate (warn-only by default).
//
// A session that edits code and then declares success ("fixed", "all tests
// pass", "修好了") without a verification signal is logging an unverified
// confidence claim. This gate catches that pattern at the harness:
//
//	final assistant text asserts unhedged success AND the recent transcript
//	shows edits AND no verification signal corroborates it → the claim is
//	logged to a warnings ledger (and, only in strict mode, blocked).
//
// A verification signal is a fresh /tmp/.claude-verified marker, a receipt, or a
// commit this session recorded in the commit-ledger (commit_ledger.go) after
// the last edit — that marker is consumed by verify_commit.go at commit time,
// so a session that edited, verified, committed, then wrapped up in pure Q&A
// would otherwise fall to a false warning; the ledgered commit passed the
// verify_commit gate and is itself the proof.
//
// Default mode is warn-only: a normal verified session is never affected
// (fresh marker or a session commit after the edit → allow; no claim / no
// edits → allow). Any error on the path fails open. Kill switch + strict
// toggle:
// ~/.claude/data/confidence-gate.json {"enabled": bool, "strict": bool}.
package handlers

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/joneshong/hook-observatory/internal/core"
)

func init() {
	core.Register("Stop", core.Entry{
		Matcher:    "",
		Handler:    confidenceGateHandle,
		Critical:   true,
		ModuleName: "stopgate",
	})
}

// Package-level paths — overridable in tests so the suite never touches the
// real /tmp/.claude-verified marker or real ~/.claude/data files.
var (
	cgMarkerPath   = "/tmp/.claude-verified"
	cgConfigPath   = cgDefaultDataPath("confidence-gate.json")
	cgWarningsPath = cgDefaultDataPath("confidence-gate-warnings.jsonl")
)

func cgDefaultDataPath(name string) string {
	home, err := os.UserHomeDir()
	if err != nil {
		return name
	}
	return filepath.Join(home, ".claude", "data", name)
}

func confidenceGateHandle(eventType, _ string, _ map[string]any, rawInput string) core.HookResult {
	if eventType != "Stop" {
		return core.Allow()
	}
	enabled, strict := cgConfig()
	if !enabled {
		return core.Allow()
	}

	var input map[string]any
	if err := json.Unmarshal([]byte(rawInput), &input); err != nil {
		return core.Allow()
	}
	// Never fight a previous stop-hook block (planning-loop hazard).
	if active, _ := input["stop_hook_active"].(bool); active {
		return core.Allow()
	}
	transcriptPath, _ := input["transcript_path"].(string)
	if transcriptPath == "" {
		return core.Allow()
	}

	finalText, hasEdits, lastEditTs, err := cgScanTail(transcriptPath)
	if err != nil {
		return core.Allow() // fail-open: a parse problem must not wedge sessions
	}
	if !cgIsUnhedgedSuccess(finalText) {
		return core.Allow()
	}
	if !hasEdits {
		return core.Allow() // pure Q&A / research sessions are out of v1 scope
	}
	sessionID, _ := input["session_id"].(string)
	cwd, _ := input["cwd"].(string)
	// ponytail: marker 與 session commit-ledger 兩訊號皆 session 級粗粒度（並行 session 互污染），升級路徑 = per-repo event ledger
	if cgHasEvidence(sessionID, cwd, lastEditTs) {
		return core.Allow()
	}

	lastEditStr := ""
	if !lastEditTs.IsZero() {
		lastEditStr = lastEditTs.UTC().Format(time.RFC3339)
	}
	_ = cgAppendWarning(cgWarning{
		Ts:         time.Now().UTC().Format(time.RFC3339),
		SessionID:  sessionID,
		Cwd:        cwd,
		Excerpt:    cgExcerpt(finalText),
		LastEditTs: lastEditStr,
	})

	if strict {
		return core.Block(
			"Confidence gate: this turn edited code and declared success but no " +
				"verification marker (/tmp/.claude-verified) is present or fresh. " +
				"Run the real tests/build, then `touch /tmp/.claude-verified`, or " +
				"hedge the claim (e.g. \"changed X, not yet tested\").",
		)
	}
	return core.Allow()
}

// cgConfig reads the kill-switch config (default: enabled=true, strict=false).
func cgConfig() (enabled, strict bool) {
	enabled, strict = true, false
	raw, err := os.ReadFile(cgConfigPath)
	if err != nil {
		return
	}
	var cfg struct {
		Enabled *bool `json:"enabled"`
		Strict  *bool `json:"strict"`
	}
	if json.Unmarshal(raw, &cfg) != nil {
		return
	}
	if cfg.Enabled != nil {
		enabled = *cfg.Enabled
	}
	if cfg.Strict != nil {
		strict = *cfg.Strict
	}
	return
}

// cgScanTail scans the transcript tail (grounding_gate skeleton: 4MB tail
// window + large line buffer) and returns:
//   - finalText: assistant text since the last real user turn
//   - hasEdits:  any edit-family tool_use (Edit/Write/MultiEdit/NotebookEdit)
//     appeared anywhere in the tail window
//   - lastEditTs: the timestamp of the entry holding the last such edit
//     (zero if unparseable / absent)
func cgScanTail(path string) (finalText string, hasEdits bool, lastEditTs time.Time, err error) {
	f, err := os.Open(path)
	if err != nil {
		return "", false, time.Time{}, err
	}
	defer f.Close()

	const tailBytes = 4 << 20
	if st, err := f.Stat(); err == nil && st.Size() > tailBytes {
		if _, err := f.Seek(st.Size()-tailBytes, 0); err != nil {
			return "", false, time.Time{}, err
		}
	}

	type turnEvent struct {
		isUser bool
		text   string
	}
	var events []turnEvent

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 1<<20), 16<<20) // single lines can be MBs
	for sc.Scan() {
		line := sc.Bytes()
		var entry struct {
			Type      string `json:"type"`
			Timestamp string `json:"timestamp"`
			Message   struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(line, &entry) != nil {
			continue
		}
		switch entry.Type {
		case "user":
			if groundingGateIsRealUserMsg(entry.Message.Content) {
				events = append(events, turnEvent{isUser: true})
			}
		case "assistant":
			text, edited := cgAssistantContent(entry.Message.Content)
			events = append(events, turnEvent{text: text})
			if edited {
				hasEdits = true
				if ts, perr := time.Parse(time.RFC3339, entry.Timestamp); perr == nil {
					lastEditTs = ts
				}
			}
		}
	}
	if scErr := sc.Err(); scErr != nil {
		return "", false, time.Time{}, scErr
	}

	var texts []string
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].isUser {
			break
		}
		if events[i].text != "" {
			texts = append([]string{events[i].text}, texts...)
		}
	}
	return strings.Join(texts, "\n"), hasEdits, lastEditTs, nil
}

// cgAssistantContent extends groundingGateAssistantContent with the block Name
// field so edit-family tool_use blocks can be recognised.
func cgAssistantContent(content json.RawMessage) (text string, hasEdit bool) {
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
		Name string `json:"name"`
	}
	if json.Unmarshal(content, &blocks) != nil {
		return "", false
	}
	var texts []string
	for _, b := range blocks {
		switch b.Type {
		case "text":
			if strings.TrimSpace(b.Text) != "" {
				texts = append(texts, b.Text)
			}
		case "tool_use":
			if cgIsEditTool(b.Name) {
				hasEdit = true
			}
		}
	}
	return strings.Join(texts, "\n"), hasEdit
}

func cgIsEditTool(name string) bool {
	switch name {
	case "Edit", "Write", "MultiEdit", "NotebookEdit":
		return true
	}
	return false
}

// cgHasEvidence reports whether any verification signal corroborates the claim:
// a fresh /tmp/.claude-verified marker or receipt, or a commit this session recorded after
// the last edit. Either suffices.
func cgHasEvidence(sessionID, cwd string, lastEditTs time.Time) bool {
	return cgMarkerEvidence(cwd, lastEditTs) || cgLedgerEvidence(sessionID, lastEditTs)
}

// cgMarkerEvidence reports whether a marker or receipt corroborates the claim.
// With a known last-edit timestamp: mtime must be at or after it.
// Without one: fall back to one written within the last 30 minutes.
func cgMarkerEvidence(cwd string, lastEditTs time.Time) bool {
	fresh := func(mtime time.Time) bool {
		if !lastEditTs.IsZero() {
			return !mtime.Before(lastEditTs)
		}
		return time.Since(mtime) <= 30*time.Minute
	}
	if st, err := os.Stat(cgMarkerPath); err == nil && fresh(st.ModTime()) {
		return true
	}
	if cwd == "" {
		return false
	}
	r := core.RunCmd([]string{"git", "rev-parse", "--show-toplevel"}, "", vcGitTimeout, cwd)
	if r == nil || r.ExitCode != 0 || r.TimedOut {
		return false
	}
	toplevel := strings.TrimSpace(r.Stdout)
	if toplevel == "" {
		return false
	}
	entries, err := os.ReadDir(vcReceiptDir)
	if err != nil {
		return false
	}
	for _, entry := range entries {
		if !vcReceiptName(entry.Name()) || entry.IsDir() {
			continue
		}
		if info, err := entry.Info(); err == nil && fresh(info.ModTime()) && vcReadReceiptToplevel(filepath.Join(vcReceiptDir, entry.Name())) == toplevel {
			return true
		}
	}
	return false
}

// cgLedgerEvidence reports whether this session's commit-ledger
// (commit_ledger.go, clClaimsPath) holds a commit at or after the last edit. A
// commit that printed a SHA passed the verify_commit gate — which consumes the
// marker — so the ledgered commit is itself verification evidence for a session
// that committed and then wrapped up in Q&A. Only the tail is read (the ledger
// grows with the months); a half-line straddling the seek point simply fails to
// unmarshal and is skipped. Any error → false: no evidence is no evidence, the
// caller warns as usual (warn defaults to Allow, so this stays fail-open).
func cgLedgerEvidence(sessionID string, lastEditTs time.Time) bool {
	if sessionID == "" {
		return false
	}
	f, err := os.Open(clClaimsPath)
	if err != nil {
		return false
	}
	defer f.Close()

	const tailBytes = 256 << 10
	if st, err := f.Stat(); err == nil && st.Size() > tailBytes {
		if _, err := f.Seek(st.Size()-tailBytes, 0); err != nil {
			return false
		}
	}

	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var c clClaim
		if json.Unmarshal(sc.Bytes(), &c) != nil {
			continue // half-line at the seek cut, or any malformed record
		}
		if c.SessionID != sessionID {
			continue
		}
		ts, perr := time.Parse(time.RFC3339, c.Ts)
		if perr != nil {
			continue
		}
		if !lastEditTs.IsZero() {
			if !ts.Before(lastEditTs) {
				return true
			}
		} else if time.Since(ts) <= 30*time.Minute {
			return true
		}
	}
	return false
}

// Lexicon. Go regexp \b is meaningless around CJK codepoints, so the Chinese
// sets use bare alternation; the English sets keep \b word boundaries.
// Pitfall preserved (presence verify.py:13): "should" / "應該" are hedges, not
// success — cgHedge* below carry them so an unhedged-success check subtracts them.
var (
	cgSuccessEN = regexp.MustCompile(`(?i)\b(fixed|resolved|done|works?|working|completed?|all set|all tests? pass(ing|ed)?|passing (all )?tests?|ready to (ship|merge|deploy|land)|ship(ped)? it)\b`)
	cgSuccessZH = regexp.MustCompile(`修好|修復完成|已修復|搞定|完成了|做完了|都過了|全數通過|通過了|已完成|沒問題了|正常了|恢復正常|解決了|已解決|收工`)
	cgHedgeEN   = regexp.MustCompile(`(?i)\b(probably|likely|possibly|might|may not|i think|i believe|untested|not( yet)? tested|haven't (run|tested|verified)|needs? (verification|testing|review)|can'?t (test|verify|run)|should work|in theory)\b`)
	cgHedgeZH   = regexp.MustCompile(`應該|大概|可能|也許|或許|還沒測|尚未測|沒測過|未測|待驗證|未驗證|沒驗證|尚未驗證|理論上|推測|猜測|不確定|待確認|需要再確認|假設|未實測|還沒驗`)
)

// Negation / in-progress disqualifiers. A success token that is negated
// ("not working", "沒修好") or describes work still under way ("still working
// on it") is an honest failure/progress report, NOT an unhedged success claim.
// Without these, "the fix is not done yet" matches cgSuccessEN (done) and,
// carrying no hedge word, would be logged as an unverified success — and would
// be *blocked* in strict mode, i.e. the gate would demand re-verifying
// something the model just said is broken. The Chinese branch uses bare
// alternation (\b is meaningless around CJK).
var (
	cgNegatedEN    = regexp.MustCompile(`(?i)\b(not|never|no longer|isn['’]?t|aren['’]?t|wasn['’]?t|weren['’]?t|don['’]?t|doesn['’]?t|didn['’]?t|can['’]?t|cannot|won['’]?t|hasn['’]?t|haven['’]?t|hadn['’]?t)\s+(yet\s+)?(work(s|ing)?|done|fixed|resolved|complete[d]?|pass(ing|ed)?|ready|set)\b`)
	cgInProgressEN = regexp.MustCompile(`(?i)\b(working|fixing|debugging)\s+on\b|\bstill\s+(working|fixing|debugging)\b`)
	cgNegatedZH    = regexp.MustCompile(`(沒|未|無法|還沒|尚未|沒能|不)(修好|修復|搞定|完成|做完|過|通過|正常|恢復正常|解決|收工)`)
)

// cgIsUnhedgedSuccess reports whether the text asserts success and hedges none
// of it.
func cgIsUnhedgedSuccess(text string) bool {
	if text == "" {
		return false
	}
	if !cgSuccessEN.MatchString(text) && !cgSuccessZH.MatchString(text) {
		return false
	}
	if cgHedgeEN.MatchString(text) || cgHedgeZH.MatchString(text) {
		return false
	}
	if cgNegatedEN.MatchString(text) || cgInProgressEN.MatchString(text) || cgNegatedZH.MatchString(text) {
		return false
	}
	return true
}

// cgSecretPrefixRe matches tokens carrying a well-known secret prefix
// (OpenAI-style, GitHub PAT, AWS access key ID, Slack, Google API key). The
// whole token is redacted — a prefix alone is a strong enough signal that
// the rest is a secret value, not an identifier.
var cgSecretPrefixRe = regexp.MustCompile(`\b(?:sk-|ghp_|gho_|AKIA|xox[baprs]-|AIza)[A-Za-z0-9_\-]{10,}`)

// cgKeyValueRe matches KEY=value / KEY: value assignments; group 1 is the
// key, group 2 is the separator (":" or "="), group 3 is the value. Only the
// value is redacted so the key name (e.g. CORE_INTERNAL_API_KEY) stays
// legible. No entropy check on the value here — the assignment shape itself
// is the signal, per issue #72's "KEY=value 型態只 redact value 段" spec.
var cgKeyValueRe = regexp.MustCompile(`\b([A-Za-z_][A-Za-z0-9_]*)\s*([:=])\s*"?([A-Za-z0-9_\-+/.]{8,})"?`)

// cgLooksLikeEnvKey reports whether s is shaped like an env-var/secret key
// name (contains an uppercase letter or an underscore) rather than a bare
// lowercase word. Only applied to the ":" separator (see cgRedactSecrets):
// conventional-commit subjects ("fix: authentication middleware refactor",
// "merge: memvault runner ...") take the same `word: rest` shape as a
// KEY: value assignment, and the commit type ("fix", "merge", "refactor",
// ...) would otherwise be misread as a secret key, redacting the subject
// text after it. "=" is left ungated — it's the shell/env assignment
// convention and doesn't collide with commit-subject prose.
func cgLooksLikeEnvKey(s string) bool {
	for _, r := range s {
		if r == '_' || (r >= 'A' && r <= 'Z') {
			return true
		}
	}
	return false
}

// cgHighEntropyRe finds standalone id-like runs of 20+ chars — the shape
// that used to be redacted unconditionally (issue #72). cgLooksRandom
// narrows it to runs that actually mix upper/lower/digit, so bare
// ALL_CAPS_IDENTIFIERS (env var names) and lowercase hex commit hashes
// survive, while genuinely random tokens still get caught.
var cgHighEntropyRe = regexp.MustCompile(`\b[A-Za-z0-9_\-]{20,}\b`)

// cgLooksRandom reports whether s mixes uppercase, lowercase, AND digits —
// the profile of a random secret token as opposed to a bare identifier
// (upper+digit only, e.g. API_KEY_V2) or a hex hash (lower+digit only).
func cgLooksRandom(s string) bool {
	var hasUpper, hasLower, hasDigit bool
	for _, r := range s {
		switch {
		case r >= 'A' && r <= 'Z':
			hasUpper = true
		case r >= 'a' && r <= 'z':
			hasLower = true
		case r >= '0' && r <= '9':
			hasDigit = true
		}
	}
	return hasUpper && hasLower && hasDigit
}

// cgRedactSecrets narrows redaction to secret-shaped substrings (known
// prefixes, KEY=value assignment values, standalone random-looking runs)
// instead of any 20+ char identifier — fixes issue #72 (env var *names*
// like CORE_INTERNAL_API_KEY were being redacted, destroying the very
// knowledge the ledger was meant to capture).
// ponytail: shape-matching heuristics, not real entropy/charset-frequency
// scoring; upgrade to a proper secret_scan regex library (e.g. gitleaks
// rules) if false negatives on non-prefixed random tokens show up.
func cgRedactSecrets(text string) string {
	text = cgSecretPrefixRe.ReplaceAllString(text, "<redacted>")
	text = cgKeyValueRe.ReplaceAllStringFunc(text, func(m string) string {
		sub := cgKeyValueRe.FindStringSubmatch(m)
		key, sep, val := sub[1], sub[2], sub[3]
		if sep == ":" && !cgLooksLikeEnvKey(key) {
			return m
		}
		return strings.Replace(m, val, "<redacted>", 1)
	})
	text = cgHighEntropyRe.ReplaceAllStringFunc(text, func(m string) string {
		if cgLooksRandom(m) {
			return "<redacted>"
		}
		return m
	})
	return text
}

// cgExcerpt redacts secrets then trims to the first 200 runes. Redacting
// before trimming avoids leaking a secret straddling the 200-rune cut.
func cgExcerpt(text string) string {
	red := cgRedactSecrets(text)
	r := []rune(red)
	if len(r) > 200 {
		r = r[:200]
	}
	return string(r)
}

type cgWarning struct {
	Ts         string `json:"ts"`
	SessionID  string `json:"session_id"`
	Cwd        string `json:"cwd"`
	Excerpt    string `json:"excerpt"`
	LastEditTs string `json:"last_edit_ts"`
}

// cgAppendWarning appends one JSON line to the warnings ledger in a single
// write (≤4KB records are atomic under O_APPEND).
func cgAppendWarning(w cgWarning) error {
	b, err := json.Marshal(w)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	f, err := os.OpenFile(cgWarningsPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(b)
	return err
}
