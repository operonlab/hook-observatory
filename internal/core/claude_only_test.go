package core

import "testing"

// Codex calls the hook with no --dialect flag, so it arrives as "claude" and
// only the payload gives it away. Both transcript paths below are from payloads
// captured on 2026-12-22 (plain codex, and codex under a prodex profile).
func TestClaudeOnlyEntriesSkipOtherCLIs(t *testing.T) {
	Reset()
	t.Cleanup(Reset)
	var fleet, handoff bool
	mark := func(ran *bool) Handler {
		return func(_, _ string, _ map[string]any, _ string) HookResult {
			*ran = true
			return Allow()
		}
	}
	Register("SessionStart", Entry{Handler: mark(&fleet), ClaudeOnly: true})
	Register("SessionStart", Entry{Handler: mark(&handoff)})

	for name, tc := range map[string]struct {
		dialect, raw string
		want         bool
	}{
		"claude code":                  {DialectClaude, `{"transcript_path":"/Users/x/.claude/projects/-Users-x/01a2.jsonl"}`, true},
		"claude, no path":              {DialectClaude, `{}`, true},
		"empty payload":                {DialectClaude, ``, true},
		"codex, no flag":               {DialectClaude, `{"transcript_path":"/Users/x/.codex/sessions/2026/12/22/rollout-2026-12-22T10-55-37-01a2.jsonl"}`, false},
		"codex via prodex":             {DialectClaude, `{"transcript_path":"/Users/x/.prodex/profiles/a/sessions/2026/12/22/rollout-2026-12-22T10-55-40-01a2.jsonl"}`, false},
		"codex flag":                   {DialectCodex, `{}`, false},
		"codex, null path":             {DialectClaude, `{"transcript_path":null}`, false},
		"grok flag":                    {DialectGrok, `{}`, false},
		"a project dir called rollout": {DialectClaude, `{"transcript_path":"/Users/x/.claude/projects/-Users-x-rollout-1/01a2.jsonl"}`, true},
	} {
		t.Run(name, func(t *testing.T) {
			fleet, handoff = false, false
			DispatchDialect("SessionStart", tc.dialect, tc.raw)
			if fleet != tc.want {
				t.Errorf("ClaudeOnly entry ran = %v, want %v", fleet, tc.want)
			}
			if !handoff {
				t.Error("an entry without ClaudeOnly must run everywhere")
			}
		})
	}
}
