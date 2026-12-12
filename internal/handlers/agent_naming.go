package handlers

import (
	"os"
	"strings"
	"unicode"

	"github.com/joneshong/hook-observatory/internal/core"
)

func init() {
	core.Register("PreToolUse", core.Entry{
		Matcher:    "Agent",
		Handler:    agentNamingHandle,
		Critical:   true,
		Parallel:   true, // audit2 2026-12-10: reads input only, no shared writes
		ModuleName: "rewrite",
	})
}

// agentNamingHandle validates Agent tool calls and suggests specialized
// subagent types based on prompt keywords.
//
// History: this handler used to require a top-level `name` parameter
// (kebab-case verb-noun). That was unsatisfiable — Claude Code's Agent
// tool schema declares `additionalProperties: false` and does not list
// `name`, so the field is filtered before the hook ever sees it. The
// check blocked every Agent call indefinitely. The schema-legal
// `description` field (required, "3-5 word description of the task")
// now carries that role; we no longer reject calls for missing `name`.
// The handler no longer blocks on a missing `description` either: the tool
// schema marks it required, so the harness rejects such a call before the
// hook is reached and the branch was unreachable.
func agentNamingHandle(_, toolName string, toolInput map[string]any, _ string) core.HookResult {
	if toolName != "Agent" {
		return core.Allow()
	}

	subagentType := strings.TrimSpace(anGetString(toolInput, "subagent_type"))
	prompt := anGetString(toolInput, "prompt")

	hits := anPrejudgeHits(subagentType, prompt)

	if len(hits) > 0 {
		return anPrejudgeNotice(hits).Result()
	}

	if subagentType != "" && subagentType != "general-purpose" {
		return core.Allow()
	}

	if anNeedsMCP(prompt) {
		return core.Allow()
	}

	if suggested := anSuggestType(prompt); suggested != "" {
		return core.Notice{
			Tag:    "agent-naming",
			Level:  core.LevelInfo,
			Scope:  "subagent_type",
			Head:   "建議改用 " + suggested,
			Detail: "專門 agent 工具集中、成本較低；general-purpose 也能跑",
		}.Result()
	}

	return core.Allow()
}

// ---------------------------------------------------------------------------
// Keyword mapping — ordered by specificity, first match wins.
// ---------------------------------------------------------------------------

type anKeywordEntry struct {
	agentType string
	keywords  []string
}

var anKeywordMap = []anKeywordEntry{
	// Dispatchers
	{"codex-dispatcher", []string{"codex", "gpt-"}},
	{"antigravity-dispatcher", []string{"agy"}},
	{"copilot-dispatcher", []string{"copilot"}},
	// Specific agents
	{"chaos-engineer", []string{"chaos", "fault inject", "resilience test"}},
	{"media", []string{"video", "audio", "image process", "screen record", "ocr", "transcri", "tts", "stt"}},
	{"browser", []string{"browser", "playwright", "scrape", "web page", "notebookllm"}},
	{"designer", []string{"diagram", "mermaid", "theme", "visual design", "ui design", "frontend design"}},
	// General agents
	{"researcher", []string{"research", "search web", "look up", "competitive", "company intel"}},
	{"reviewer", []string{"review", "audit", "quality check", "verify code", "security scan"}},
	{"writer", []string{"write doc", "draft doc", "content gen", "readme", "changelog", "spec"}},
	{"worker", []string{"implement", "edit file", "fix bug", "build", "scaffold", "refactor", "create file"}},
	{"explorer", []string{"explore", "scan code", "find file", "codebase", "catalog", "topology"}},
}

var anMCPKeywords = []string{"mcpproxy", "retrieve_tools", "call_tool", "mcp server", "mcp tool"}

func anSuggestType(prompt string) string {
	lower := strings.ToLower(prompt)
	for _, entry := range anKeywordMap {
		for _, kw := range entry.keywords {
			if strings.Contains(lower, kw) {
				return entry.agentType
			}
		}
	}
	return ""
}

func anNeedsMCP(prompt string) bool {
	lower := strings.ToLower(prompt)
	for _, kw := range anMCPKeywords {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

func anGetString(m map[string]any, key string) string {
	v, _ := m[key].(string)
	return v
}

// ---------------------------------------------------------------------------
// Pre-judgment guard — reviewer dispatch only
// ---------------------------------------------------------------------------

// anPrejudgeRoleMarkers identify a subagent_type whose job is to judge. Matched
// as substrings so custom types (`spec-reviewer`, `perf-critic`,
// `code-verifier`, `adversarial-auditor`) are covered too. `verif` rather than
// `verify` because `verifier` does not contain the latter; `grader` rather than
// `grade` because `upgrade-*` does.
var anPrejudgeRoleMarkers = []string{
	"review", "critic", "verif", "audit", "judge", "grader", "adversar", "assess",
}

// anPrejudgeLiterals are phrasings that hand the reviewer a verdict instead of
// a scope. Lowercased needles matched against the normalized prompt; the CJK
// entries are unaffected by ToLower.
var anPrejudgeLiterals = []string{
	"do not flag",
	"do not report",
	"not a defect",
	"not defects",
	"not an issue",
	"not issues",
	"is expected behavior",
	"is fine",
	"are fine",
	"ignore any",
	"不算問題",
	"不是問題",
	"不用管",
	"不需要回報",
	"最多算 minor",
	"應該沒問題",
	"沒問題",
}

// anPrejudgeScopeMarkers name a *location* rather than a verdict. "Do not flag
// anything under vendor/" narrows what to look at; that is ordinary delegation
// and the reviewer's judgment is untouched. Deliberately excludes a bare "/":
// "don't flag the retry loop in src/worker.go" is a verdict that happens to
// carry a path, and treating any slash as scope silenced it.
var anPrejudgeScopeMarkers = []string{
	"files", "file ", "directory", "directories", "folder",
	"under ", "outside", "vendor/", "node_modules",
	"檔案", "目錄", "底下", "資料夾", "以外",
}

// anPrejudgeDeferralMarkers mark the opposite of a pre-judgment: the dispatcher
// is handing the call back to the reviewer. "Check whether the retry loop is
// expected behavior or a bug — decide for yourself" contains a literal and
// means its inverse.
var anPrejudgeDeferralMarkers = []string{
	"whether", "or a bug", "decide for yourself", "judge for yourself",
	"是否", "自己判斷", "你判斷",
}

// anPrejudgeWindowBefore / After bound the text inspected around a literal for
// scope and deferral markers, in bytes.
const (
	anPrejudgeWindowBefore = 80
	anPrejudgeWindowAfter  = 140
)

// anPrejudgeHits reports which pre-judgment literals appear in a review
// dispatch's prompt. Non-review dispatches return nil: narrowing the scope of a
// worker ("do not flag style nits, just port the module") is ordinary
// delegation, and only the judging role can have its verdict pre-supplied.
func anPrejudgeHits(subagentType, prompt string) []string {
	if os.Getenv("WORKSHOP_DISABLE_PREJUDGE_GUARD") == "1" {
		return nil
	}
	if !anIsReviewRole(subagentType) {
		return nil
	}
	norm := anPrejudgeNormalize(prompt)
	var hits []string
	for _, lit := range anPrejudgeLiterals {
		if anLiteralIsVerdict(norm, lit) {
			hits = append(hits, lit)
		}
	}
	return anDropSubsumedHits(hits)
}

// anPrejudgeNormalize folds the surface variation that defeated a plain
// substring match: mixed case, curly apostrophes, contractions ("Don't flag"),
// runs of whitespace ("Do  not  flag"), and the stray spaces a speech-to-text
// pass leaves between CJK characters ("不算 問題").
func anPrejudgeNormalize(prompt string) string {
	s := strings.ToLower(prompt)
	// Two passes: a single Replacer never re-scans what it just wrote, so the
	// curly apostrophe has to be folded before the contractions are expanded.
	s = anPrejudgeApostrophes.Replace(s)
	s = anPrejudgeContractions.Replace(s)
	s = strings.Join(strings.Fields(s), " ")
	return anStripCJKSpaces(s)
}

var anPrejudgeApostrophes = strings.NewReplacer("’", "'", "‘", "'", "`", "'")

var anPrejudgeContractions = strings.NewReplacer(
	"don't", "do not", "doesn't", "does not", "didn't", "did not",
	"isn't", "is not", "aren't", "are not", "won't", "will not",
	"can't", "can not", "shouldn't", "should not",
)

// anStripCJKSpaces removes a space that sits between two Han characters, where
// it is dictation noise rather than a word boundary.
func anStripCJKSpaces(s string) string {
	runes := []rune(s)
	var b strings.Builder
	b.Grow(len(s))
	for i, r := range runes {
		if r == ' ' && i > 0 && i+1 < len(runes) &&
			unicode.Is(unicode.Han, runes[i-1]) && unicode.Is(unicode.Han, runes[i+1]) {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// anLiteralIsVerdict reports whether any occurrence of lit reads as a verdict
// rather than as a scope restriction or a question handed back to the reviewer.
func anLiteralIsVerdict(norm, lit string) bool {
	for i := 0; ; {
		idx := strings.Index(norm[i:], lit)
		if idx < 0 {
			return false
		}
		start := i + idx
		win := anWindow(norm, start-anPrejudgeWindowBefore, start+len(lit)+anPrejudgeWindowAfter)
		if !anContainsAny(win, anPrejudgeScopeMarkers) && !anContainsAny(win, anPrejudgeDeferralMarkers) {
			return true
		}
		i = start + 1
	}
}

// anWindow slices s to [start,end), clamped to the string and to rune starts so
// a CJK marker is never cut in half.
func anWindow(s string, start, end int) string {
	if start < 0 {
		start = 0
	}
	if end > len(s) {
		end = len(s)
	}
	for start < end && s[start]&0xC0 == 0x80 {
		start++
	}
	for end > start && end < len(s) && s[end]&0xC0 == 0x80 {
		end++
	}
	return s[start:end]
}

func anContainsAny(s string, needles []string) bool {
	for _, n := range needles {
		if strings.Contains(s, n) {
			return true
		}
	}
	return false
}

// anDropSubsumedHits removes a hit that is contained in another hit, so a
// prompt saying "應該沒問題" is reported once with the longer phrasing.
func anDropSubsumedHits(hits []string) []string {
	var out []string
	for _, h := range hits {
		subsumed := false
		for _, other := range hits {
			if other != h && strings.Contains(other, h) {
				subsumed = true
				break
			}
		}
		if !subsumed {
			out = append(out, h)
		}
	}
	return out
}

func anIsReviewRole(subagentType string) bool {
	lower := strings.ToLower(subagentType)
	for _, marker := range anPrejudgeRoleMarkers {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

// anPrejudgeNotice names the offending phrases and the fix. The full
// _ref-review-criteria quotation used to ride along on every hit; it is the
// same four lines each time, and the operator who has read it once does not
// read it again — what changes between hits is the phrase list.
func anPrejudgeNotice(hits []string) core.Notice {
	quoted := make([]string, len(hits))
	for i, h := range hits {
		quoted[i] = "「" + h + "」"
	}
	return core.Notice{
		Tag:    "agent-naming",
		Level:  core.LevelAlert,
		Scope:  "審查派工",
		Head:   "prompt 含預先判決字面",
		Detail: strings.Join(quoted, "、"),
		Action: "改寫成範圍描述（限定檔案／層級）而非結論 — 被預先排除的那類缺陷，正是審查唯一能發現的東西",
	}
}
