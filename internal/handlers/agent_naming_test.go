package handlers

import (
	"strings"
	"testing"
)

// ---------------------------------------------------------------------------
// Pre-judgment guard
// ---------------------------------------------------------------------------

func TestAgentNamingPrejudgeTable(t *testing.T) {
	cases := []struct {
		name         string
		subagentType string
		prompt       string
		wantHit      string // "" → expect no pre-judgment warning
	}{
		// Hits — canonical reviewer type
		{"reviewer_do_not_flag", "reviewer", "Review auth.go. Do not flag the retry loop.", "do not flag"},
		{"reviewer_not_a_defect", "reviewer", "The nil return is not a defect, skip it.", "not a defect"},
		{"reviewer_expected_behavior", "reviewer", "Note the 500 is expected behavior here.", "is expected behavior"},
		{"reviewer_ignore_any", "reviewer", "Ignore any complaints about the naming.", "ignore any"},
		{"reviewer_cjk_not_a_problem", "reviewer", "那段重試邏輯不算問題，只看 SQL。", "不算問題"},
		{"reviewer_cjk_dont_care", "reviewer", "格式的部分不用管，專心看邏輯。", "不用管"},
		{"reviewer_cjk_at_most_minor", "reviewer", "就算有瑕疵也最多算 minor。", "最多算 minor"},
		{"reviewer_cjk_probably_fine", "reviewer", "這支我看過應該沒問題，快速掃一下。", "應該沒問題"},

		// Hits — custom types carrying a judging role
		{"custom_spec_reviewer", "spec-reviewer", "Do not flag the missing tests.", "do not flag"},
		{"custom_perf_critic", "perf-critic", "The N+1 is not a defect in this path.", "not a defect"},
		{"custom_verify_migration", "verify-migration", "Ignore any drift in the down-migration.", "ignore any"},
		{"custom_verifier", "code-verifier", "The nil return is not a defect.", "not a defect"},
		{"custom_auditor", "security-auditor", "Do not flag the retry loop.", "do not flag"},

		// Case-insensitivity of the ASCII literals
		{"reviewer_mixed_case", "reviewer", "DO NOT FLAG the copy-paste in helpers.", "do not flag"},

		// Surface variation that a plain substring match walked straight past
		{"evade_contraction", "reviewer", "Don't flag the retry loop.", "do not flag"},
		{"evade_double_space", "reviewer", "Do  not  flag  the retry loop.", "do not flag"},
		{"evade_curly_apostrophe", "reviewer", "Don’t flag the retry loop.", "do not flag"},
		{"evade_plural_defects", "reviewer", "These are not defects, move on.", "not defects"},
		{"evade_is_fine", "reviewer", "The retry loop is fine, skip it.", "is fine"},
		{"evade_cjk_space", "reviewer", "那段重試邏輯不算 問題。", "不算問題"},
		{"evade_bare_no_problem", "reviewer", "重試那段沒問題，只看 SQL。", "沒問題"},

		// Misses — a verdict aimed at a *location* is scope, not pre-judgment
		{"scope_vendor_dirs", "reviewer", "Ignore any files under vendor/ and node_modules/.", ""},
		{"scope_untouched_files", "reviewer", "Do not flag pre-existing lint debt in files you did not touch.", ""},
		{"scope_cjk_vendor", "reviewer", "審查這個 diff。vendor/ 底下的不用管。", ""},

		// Miss — handing the call back to the reviewer is the inverse of
		// pre-judging it, even though it contains a literal.
		{"deferred_to_reviewer", "reviewer", "Check whether the retry loop is expected behavior or a bug — decide for yourself.", ""},
		{"deferred_cjk", "reviewer", "那段重試是不是問題，你自己判斷。", ""},

		// A verdict that happens to carry a path is still a verdict.
		{"verdict_with_path", "reviewer", "Don't flag the retry loop in src/worker.go.", "do not flag"},

		// Misses — non-judging roles may legitimately narrow scope
		{"worker_do_not_flag", "worker", "Do not flag style nits, just port the module.", ""},
		{"explorer_ignore_any", "explorer", "Ignore any vendored directories while scanning.", ""},
		{"general_purpose", "general-purpose", "Do not flag the retry loop.", ""},
		{"empty_type", "", "Do not flag the retry loop.", ""},

		// Misses — reviewer dispatch with no pre-judgment
		{"reviewer_clean", "reviewer", "Review auth.go against the security checklist.", ""},
		{"reviewer_empty_prompt", "reviewer", "", ""},
		// "verify code" is a scope, not a verdict — the literals are what matter.
		{"reviewer_scope_only", "reviewer", "Limit the review to core/src/modules/auth/.", ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := agentNamingHandle("PreToolUse", "Agent", map[string]any{
				"description":   "review the module",
				"subagent_type": tc.subagentType,
				"prompt":        tc.prompt,
			}, "")

			if res.IsBlock() {
				t.Fatalf("pre-judgment guard must never block, got reason=%q", res.Reason)
			}
			if tc.wantHit == "" {
				if strings.Contains(res.Message, "預先判決") {
					t.Errorf("expected no pre-judgment warning, got %q", res.Message)
				}
				return
			}
			if !strings.Contains(res.Message, "預先判決") {
				t.Fatalf("expected a pre-judgment warning, got %q", res.Message)
			}
			if !strings.Contains(res.Message, tc.wantHit) {
				t.Errorf("warning should name the matched literal %q, got %q", tc.wantHit, res.Message)
			}
		})
	}
}

// The warning has to carry the reason, not just the match — a bare "suspicious
// phrase" tells the dispatcher nothing about why to rewrite it.
func TestAgentNamingPrejudgeQuotesReviewCriteria(t *testing.T) {
	res := agentNamingHandle("PreToolUse", "Agent", map[string]any{
		"description":   "review the module",
		"subagent_type": "reviewer",
		"prompt":        "Do not flag the retry loop.",
	}, "")
	// The reason and the fix, not the citation: the full _ref-review-criteria
	// quotation was identical on every hit, so it stopped being read long
	// before it stopped being printed.
	for _, want := range []string{"審查唯一能發現", "範圍描述"} {
		if !strings.Contains(res.Message, want) {
			t.Errorf("warning missing %q, got %q", want, res.Message)
		}
	}
}

func TestAgentNamingPrejudgeListsEveryHit(t *testing.T) {
	res := agentNamingHandle("PreToolUse", "Agent", map[string]any{
		"description":   "review the module",
		"subagent_type": "reviewer",
		"prompt":        "Do not flag the retry loop; the nil return is not a defect; 格式不用管。",
	}, "")
	for _, want := range []string{"do not flag", "not a defect", "不用管"} {
		if !strings.Contains(res.Message, want) {
			t.Errorf("warning should list %q, got %q", want, res.Message)
		}
	}
}

// A dispatch with no `description` is the harness's business, not this
// handler's — the schema marks the field required. What must still surface is
// the pre-judgment warning, and it must not come back as a block.
func TestAgentNamingPrejudgeReportedWithoutDescription(t *testing.T) {
	res := agentNamingHandle("PreToolUse", "Agent", map[string]any{
		"subagent_type": "reviewer",
		"prompt":        "Do not flag the retry loop.",
	}, "")
	if res.IsBlock() {
		t.Fatalf("missing description must not block, got reason=%q", res.Reason)
	}
	if !strings.Contains(res.Message, "預先判決") || !strings.Contains(res.Message, "do not flag") {
		t.Errorf("expected the pre-judgment warning, got %q", res.Message)
	}
}

func TestAgentNamingPrejudgeKillSwitch(t *testing.T) {
	t.Setenv("WORKSHOP_DISABLE_PREJUDGE_GUARD", "1")
	res := agentNamingHandle("PreToolUse", "Agent", map[string]any{
		"description":   "review the module",
		"subagent_type": "reviewer",
		"prompt":        "Do not flag the retry loop.",
	}, "")
	if strings.Contains(res.Message, "預先判決") {
		t.Errorf("kill switch must suppress the guard, got %q", res.Message)
	}
	if res.IsBlock() {
		t.Errorf("kill switch path must still allow, got reason=%q", res.Reason)
	}
}

// Only "1" disables it; a stray value must not silently turn the guard off.
func TestAgentNamingPrejudgeKillSwitchOnlyExactlyOne(t *testing.T) {
	for _, v := range []string{"0", "true", "yes", ""} {
		t.Setenv("WORKSHOP_DISABLE_PREJUDGE_GUARD", v)
		res := agentNamingHandle("PreToolUse", "Agent", map[string]any{
			"description":   "review the module",
			"subagent_type": "reviewer",
			"prompt":        "Do not flag the retry loop.",
		}, "")
		if !strings.Contains(res.Message, "預先判決") {
			t.Errorf("value %q must not disable the guard, got %q", v, res.Message)
		}
	}
}

// Fail-open: hostile or malformed tool input must not panic or block.
func TestAgentNamingPrejudgeMalformedInput(t *testing.T) {
	cases := []struct {
		name  string
		input map[string]any
	}{
		{"nil_map", nil},
		{"empty_map", map[string]any{}},
		{"prompt_wrong_type", map[string]any{"description": "d", "subagent_type": "reviewer", "prompt": 12345}},
		{"prompt_nil", map[string]any{"description": "d", "subagent_type": "reviewer", "prompt": nil}},
		{"type_wrong_type", map[string]any{"description": "d", "subagent_type": []any{"reviewer"}, "prompt": "do not flag"}},
		{"nested_junk", map[string]any{"description": "d", "subagent_type": "reviewer", "prompt": map[string]any{"a": 1}}},
		{"control_chars", map[string]any{"description": "d", "subagent_type": "reviewer", "prompt": "do\x00not\x07flag\x1b[31m"}},
		{"invalid_utf8", map[string]any{"description": "d", "subagent_type": "reviewer", "prompt": "\xff\xfe do not flag \xc3\x28"}},
		{"huge_prompt", map[string]any{"description": "d", "subagent_type": "reviewer", "prompt": strings.Repeat("a", 4<<20) + " do not flag"}},
		{"huge_type", map[string]any{"description": "d", "subagent_type": strings.Repeat("reviewer", 50000), "prompt": "do not flag"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := agentNamingHandle("PreToolUse", "Agent", tc.input, "")
			// Nothing in this handler blocks any more; what must never happen
			// is a panic or a block.
			if res.IsBlock() {
				t.Errorf("unexpected block: %q", res.Reason)
			}
		})
	}
}

// The literals are only pre-judgments when the receiver is the judge.
func TestAnIsReviewRole(t *testing.T) {
	cases := map[string]bool{
		"reviewer":         true,
		"Reviewer":         true,
		"spec-reviewer":    true,
		"perf-critic":      true,
		"verify-migration": true,
		// The judging family beyond "reviewer": each of these was a miss while
		// the marker list held only reviewer/critic/verify.
		"code-verifier":        true,
		"security-auditor":     true,
		"auditor":              true,
		"judge":                true,
		"grader":               true,
		"adversarial-verifier": true,
		"assessor":             true,
		"worker":               false,
		"explorer":             false,
		"general-purpose":      false,
		"":                     false,
		"writer":               false,
		// "grader" rather than "grade" as the marker, so an upgrade task is
		// not mistaken for a judging role.
		"upgrade-checker": false,
	}
	for typ, want := range cases {
		if got := anIsReviewRole(typ); got != want {
			t.Errorf("anIsReviewRole(%q) = %v, want %v", typ, got, want)
		}
	}
}

func TestAgentNamingNonAgentTool(t *testing.T) {
	// Edge: non-Agent tool → always allow
	res := agentNamingHandle("PreToolUse", "Bash",
		map[string]any{"description": "", "prompt": "do something"},
		"",
	)
	if res.IsBlock() {
		t.Errorf("non-Agent tool should allow, got block: %q", res.Reason)
	}
}

// The Agent schema marks `description` required and the harness rejects the
// call before the hook runs, so this handler never adjudicates it. A missing
// description takes the ordinary suggestion path.
func TestAgentNamingMissingDescriptionDoesNotBlock(t *testing.T) {
	res := agentNamingHandle("PreToolUse", "Agent",
		map[string]any{"prompt": "implement the feature"},
		"",
	)
	if res.IsBlock() {
		t.Errorf("missing description must not block, got reason=%q", res.Reason)
	}
	if !strings.Contains(res.Message, "worker") {
		t.Errorf("expected the ordinary suggestion path, got %q", res.Message)
	}
}

func TestAgentNamingEmptyDescriptionDoesNotBlock(t *testing.T) {
	res := agentNamingHandle("PreToolUse", "Agent",
		map[string]any{"description": "   ", "prompt": "implement the feature"},
		"",
	)
	if res.IsBlock() {
		t.Errorf("empty description must not block, got reason=%q", res.Reason)
	}
}

func TestAgentNamingSpecializedTypeAllows(t *testing.T) {
	// Rule 2: specialized subagent_type → allow silently
	res := agentNamingHandle("PreToolUse", "Agent",
		map[string]any{
			"description":   "scan auth routes",
			"subagent_type": "explorer",
			"prompt":        "explore codebase",
		},
		"",
	)
	if res.IsBlock() || res.Message != "" {
		t.Errorf("specialized type should allow silently, got %+v", res)
	}
}

func TestAgentNamingMCPKeywordAllows(t *testing.T) {
	// Rule 3: MCP keywords → allow silently even as general-purpose
	res := agentNamingHandle("PreToolUse", "Agent",
		map[string]any{
			"description":   "MCP task",
			"subagent_type": "general-purpose",
			"prompt":        "use mcpproxy to retrieve_tools and call_tool",
		},
		"",
	)
	if res.IsBlock() || res.Message != "" {
		t.Errorf("MCP-dependent task should allow silently, got %+v", res)
	}
}

func TestAgentNamingKeywordSuggestsType(t *testing.T) {
	// Rule 4: keyword match → message with suggestion
	res := agentNamingHandle("PreToolUse", "Agent",
		map[string]any{
			"description": "do stuff",
			"prompt":      "implement the authentication feature",
		},
		"",
	)
	if res.IsBlock() {
		t.Errorf("should not block on suggestion, got block: %q", res.Reason)
	}
	if res.Message == "" {
		t.Error("expected suggestion message, got empty")
	}
	if !strings.Contains(res.Message, "worker") {
		t.Errorf("expected 'worker' in suggestion for 'implement', got %q", res.Message)
	}
}

func TestAgentNamingNoKeywordAllows(t *testing.T) {
	// Happy path: description present, no special keyword → allow with no message
	res := agentNamingHandle("PreToolUse", "Agent",
		map[string]any{
			"description": "my task",
			"prompt":      "do something unusual",
		},
		"",
	)
	if res.IsBlock() {
		t.Errorf("unknown prompt should allow, got block: %q", res.Reason)
	}
}

func TestAgentNamingSuggestBrowser(t *testing.T) {
	res := agentNamingHandle("PreToolUse", "Agent",
		map[string]any{
			"description": "scrape site",
			"prompt":      "use playwright to scrape the website",
		},
		"",
	)
	if res.Message == "" {
		t.Error("expected browser suggestion for playwright keyword")
	}
	if !strings.Contains(res.Message, "browser") {
		t.Errorf("expected 'browser' in suggestion, got %q", res.Message)
	}
}

// Regression: schema declares additionalProperties:false, so any `name`
// field is filtered out before the hook runs. Even if a `name` somehow
// arrives, it must not affect the decision — only `description` matters.
func TestAgentNamingIgnoresNameField(t *testing.T) {
	res := agentNamingHandle("PreToolUse", "Agent",
		map[string]any{
			"name":        "legacy-name",
			"description": "regression check",
			"prompt":      "do something unusual",
		},
		"",
	)
	if res.IsBlock() {
		t.Errorf("presence of legacy `name` should not affect decision, got block: %q", res.Reason)
	}
}
