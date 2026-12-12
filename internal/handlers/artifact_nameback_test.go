package handlers

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/joneshong/hook-observatory/internal/core"
)

// anbFixtureRoots points the inventory at a throwaway tree so the assertions do
// not drift with whatever is really installed under ~/workshop and ~/.claude.
func anbFixtureRoots(t *testing.T) {
	t.Helper()
	base := t.TempDir()
	stations := filepath.Join(base, "stations")
	skills := filepath.Join(base, "skills")
	worktrees := filepath.Join(base, ".worktrees")

	for _, d := range []string{
		filepath.Join(stations, "hook-observatory"),
		filepath.Join(stations, "memvault"),
		filepath.Join(stations, "api"), // below the bare-name floor
		filepath.Join(skills, "cannibalize"),
		filepath.Join(skills, ".hidden-skill"),
		filepath.Join(worktrees, "fix", "hook-delivery"),
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("fixture mkdir %s: %v", d, err)
		}
	}
	// A plain file in a root must not be reported as a directory name.
	if err := os.WriteFile(filepath.Join(stations, "README-notadir.md"), []byte("x"), 0o644); err != nil {
		t.Fatalf("fixture write: %v", err)
	}

	prev := anbInventoryRoots
	anbInventoryRoots = func() []string { return []string{stations, skills, worktrees} }
	t.Cleanup(func() { anbInventoryRoots = prev })
}

func anbWriteArtifact(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "page.html")
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatalf("write artifact: %v", err)
	}
	return p
}

func TestArtifactNamebackTable(t *testing.T) {
	anbFixtureRoots(t)

	cases := []struct {
		name    string
		content string
		want    []string // substrings expected in the warning
		silent  bool     // expect Allow() with no message
	}{
		{
			name:    "tilde_path",
			content: `<p>see ~/workshop/stations/hook-observatory for details</p>`,
			want:    []string{"~/workshop/stations/hook-observatory", "hook-observatory"},
		},
		{
			name:    "absolute_home_path",
			content: `<code>/Users/someone/.claude/skills/cannibalize/SKILL.md</code>`,
			want:    []string{"/Users/someone/.claude/skills/cannibalize", "cannibalize"},
		},
		{
			name:    "worktree_path",
			content: `built in /Users/dev/workshop/.worktrees/fix/hook-delivery today`,
			want:    []string{"/Users/dev/workshop/.worktrees/fix/hook-delivery", "hook-delivery"},
		},
		{
			name:    "bare_compound_name",
			content: `<h1>How hook-observatory dispatches</h1>`,
			want:    []string{"hook-observatory"},
		},
		{
			// A compound name is distinctive enough to match case-insensitively;
			// title-case is exactly where a page puts its most visible strings.
			name:    "compound_name_title_case",
			content: `<h1>Hook-Observatory</h1><h2>Session-Channel</h2>`,
			want:    []string{"hook-observatory"},
		},
		{
			// Single words are the ordinary-English trap (capture, finance,
			// wizard). Alone on a page they say nothing about this machine.
			name:    "bare_single_word_alone_is_silent",
			content: `<h1>How memvault scores recall</h1>`,
			silent:  true,
		},
		{
			// Once the page has produced other local evidence, the single-word
			// names enrich a report that was already warranted.
			name:    "single_word_with_a_compound_hit",
			content: `memvault talks to hook-observatory via cannibalize`,
			want:    []string{"memvault", "hook-observatory", "cannibalize"},
		},
		{
			name:    "single_word_with_a_path_hit",
			content: `see ~/workshop/stations/x and how memvault scores recall`,
			want:    []string{"~/workshop/stations/x", "memvault"},
		},
		{
			name:    "no_local_names",
			content: `<h1>A page about distributed consensus</h1><p>Raft and Paxos.</p>`,
			silent:  true,
		},
		{
			// Boundary: an inventory name embedded in a longer identifier is a
			// different word, not a mention of the directory.
			name:    "substring_is_not_a_mention",
			content: `<p>the supermemvaults and hook-observatory-legacy-v2 projects</p>`,
			silent:  true,
		},
		{
			// Case-sensitive on purpose: "Api"/"Memvault" at a sentence start
			// is prose far more often than a directory reference.
			name:    "capitalized_is_not_a_mention",
			content: `<p>Memvault is a common English-looking word here.</p>`,
			silent:  true,
		},
		{
			name:    "short_name_below_floor",
			content: `<p>we expose an api for this</p>`,
			silent:  true,
		},
		{
			name:    "hidden_dir_not_reported",
			content: `<p>see hidden-skill for details</p>`,
			silent:  true,
		},
		{
			name:    "file_in_root_not_reported",
			content: `<p>README-notadir is here</p>`,
			silent:  true,
		},
		{
			name:    "empty_file",
			content: ``,
			silent:  true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := artifactNamebackHandle("PreToolUse", "Artifact",
				map[string]any{"file_path": anbWriteArtifact(t, tc.content)}, "")

			if res.IsBlock() {
				t.Fatalf("name-back must never block, got reason=%q", res.Reason)
			}
			if tc.silent {
				if res.Message != "" {
					t.Errorf("expected silence, got %q", res.Message)
				}
				return
			}
			if res.Message == "" {
				t.Fatalf("expected a name-back warning, got silence")
			}
			for _, want := range tc.want {
				if !strings.Contains(res.Message, want) {
					t.Errorf("warning missing %q, got %q", want, res.Message)
				}
			}
		})
	}
}

// The handler's whole contract is "list, do not classify". If it ever grows a
// verdict vocabulary, this test is the thing that should turn red.
func TestArtifactNamebackMakesNoJudgment(t *testing.T) {
	anbFixtureRoots(t)
	res := artifactNamebackHandle("PreToolUse", "Artifact",
		map[string]any{"file_path": anbWriteArtifact(t, "memvault and hook-observatory")}, "")

	for _, verdict := range []string{"sensitive", "secret", "leak", "洩漏", "風險", "建議移除"} {
		if strings.Contains(strings.ToLower(res.Message), strings.ToLower(verdict)) {
			t.Errorf("message must not classify; found %q in %q", verdict, res.Message)
		}
	}
	if !strings.Contains(res.Message, "不判斷敏感與否") {
		t.Errorf("message should state that it makes no judgment, got %q", res.Message)
	}
}

func TestArtifactNamebackKillSwitch(t *testing.T) {
	anbFixtureRoots(t)
	t.Setenv("WORKSHOP_DISABLE_ARTIFACT_NAMEBACK", "1")
	res := artifactNamebackHandle("PreToolUse", "Artifact",
		map[string]any{"file_path": anbWriteArtifact(t, "memvault ~/workshop/stations/memvault")}, "")
	if res.Message != "" || res.ModelContext != "" || res.IsBlock() {
		t.Errorf("kill switch must silence the handler, got %+v", res)
	}
}

func TestArtifactNamebackKillSwitchOnlyExactlyOne(t *testing.T) {
	anbFixtureRoots(t)
	for _, v := range []string{"0", "true", ""} {
		t.Setenv("WORKSHOP_DISABLE_ARTIFACT_NAMEBACK", v)
		res := artifactNamebackHandle("PreToolUse", "Artifact",
			map[string]any{"file_path": anbWriteArtifact(t, "hook-observatory mentioned here")}, "")
		if res.Message == "" {
			t.Errorf("value %q must not disable the handler", v)
		}
	}
}

// The report has to reach the model, not only the operator's UI: the handler is
// warn-only, so the publish proceeds either way, and the model is the only
// reader that can still rewrite the page in the same turn.
func TestArtifactNamebackReachesTheModel(t *testing.T) {
	anbFixtureRoots(t)
	res := artifactNamebackHandle("PreToolUse", "Artifact",
		map[string]any{"file_path": anbWriteArtifact(t, "see ~/workshop/stations/hook-observatory")}, "")
	if res.Message == "" {
		t.Fatalf("expected an operator message")
	}
	if res.ModelContext != res.Message {
		t.Errorf("report must also be delivered to the model, got ModelContext=%q", res.ModelContext)
	}
}

// Fail-open: every unreadable, wrong-shaped, or oversized input allows silently.
func TestArtifactNamebackFailOpen(t *testing.T) {
	anbFixtureRoots(t)

	dir := t.TempDir()
	unreadable := filepath.Join(dir, "locked.html")
	if err := os.WriteFile(unreadable, []byte("memvault"), 0o000); err != nil {
		t.Fatalf("write unreadable: %v", err)
	}

	cases := []struct {
		name  string
		tool  string
		input map[string]any
	}{
		{"wrong_tool", "Bash", map[string]any{"file_path": anbWriteArtifact(t, "memvault")}},
		{"nil_input", "Artifact", nil},
		{"empty_input", "Artifact", map[string]any{}},
		{"missing_file_path", "Artifact", map[string]any{"title": "x"}},
		{"blank_file_path", "Artifact", map[string]any{"file_path": "   "}},
		{"file_path_wrong_type", "Artifact", map[string]any{"file_path": 42}},
		{"file_path_nil", "Artifact", map[string]any{"file_path": nil}},
		{"file_path_is_list", "Artifact", map[string]any{"file_path": []any{"a", "b"}}},
		{"nonexistent_file", "Artifact", map[string]any{"file_path": filepath.Join(dir, "nope.html")}},
		{"file_path_is_dir", "Artifact", map[string]any{"file_path": dir}},
		{"unreadable_file", "Artifact", map[string]any{"file_path": unreadable}},
		{"path_traversal", "Artifact", map[string]any{"file_path": "../../../../etc/nonexistent-zzz"}},
		{"nul_in_path", "Artifact", map[string]any{"file_path": "/tmp/a\x00b.html"}},
		{"absurd_path", "Artifact", map[string]any{"file_path": "/" + strings.Repeat("x/", 5000)}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := artifactNamebackHandle("PreToolUse", tc.tool, tc.input, "")
			if res.IsBlock() {
				t.Errorf("must not block, got reason=%q", res.Reason)
			}
			if res.Message != "" {
				t.Errorf("must stay silent on an unusable input, got %q", res.Message)
			}
		})
	}
}

// A named pipe passed as file_path used to hang os.ReadFile forever. This
// handler is registered Critical, so no budget or watchdog would have cut it
// off: the whole hook process stalled and every other handler's output with it.
func TestArtifactNamebackNonRegularFileDoesNotBlockForever(t *testing.T) {
	anbFixtureRoots(t)
	fifo := filepath.Join(t.TempDir(), "page.html")
	if out, err := exec.Command("mkfifo", fifo).CombinedOutput(); err != nil {
		t.Skipf("mkfifo unavailable: %v (%s)", err, out)
	}

	done := make(chan core.HookResult, 1)
	go func() {
		done <- artifactNamebackHandle("PreToolUse", "Artifact",
			map[string]any{"file_path": fifo}, "")
	}()

	select {
	case res := <-done:
		if res.IsBlock() || res.Message != "" {
			t.Errorf("a non-regular file must fail open silently, got %+v", res)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("handler blocked on a FIFO — the hook process would hang")
	}
}

// Over the size cap is a design path, not a failure path: staying silent there
// is indistinguishable from "scanned and clean", which is the stronger claim.
func TestArtifactNamebackOversizeIsReportedNotSilent(t *testing.T) {
	anbFixtureRoots(t)
	oversized := filepath.Join(t.TempDir(), "big.html")
	if err := os.WriteFile(oversized, []byte(strings.Repeat("memvault ", (anbMaxFileBytes/9)+64)), 0o644); err != nil {
		t.Fatalf("write oversized: %v", err)
	}

	res := artifactNamebackHandle("PreToolUse", "Artifact",
		map[string]any{"file_path": oversized}, "")
	if res.IsBlock() {
		t.Fatalf("must not block, got %q", res.Reason)
	}
	for _, want := range []string{"超過掃描上限", "未掃描"} {
		if !strings.Contains(res.Message, want) {
			t.Errorf("oversize report missing %q, got %q", want, res.Message)
		}
	}
	if res.ModelContext == "" {
		t.Errorf("the oversize report must reach the model too")
	}
}

// The action decides whether anything is being published at all. Scanning a
// read/list call reported "the page you are about to publish" for a call that
// publishes nothing.
func TestArtifactNamebackActionGate(t *testing.T) {
	anbFixtureRoots(t)
	page := anbWriteArtifact(t, "see ~/workshop/stations/hook-observatory")

	fires := map[string]bool{
		"":             true,
		"publish":      true,
		"upload_asset": true,
		"read":         false,
		"list":         false,
		"watch":        false,
		"list_assets":  false,
		"read_asset":   false,
		"delete_asset": false,
		"status":       false,
	}
	for action, want := range fires {
		t.Run("action_"+action, func(t *testing.T) {
			input := map[string]any{"file_path": page}
			if action != "" {
				input["action"] = action
			}
			res := artifactNamebackHandle("PreToolUse", "Artifact", input, "")
			if got := res.Message != ""; got != want {
				t.Errorf("action %q: fired=%v, want %v (message %q)", action, got, want, res.Message)
			}
		})
	}
}

// upload_asset pushes a file, not a page — the wording has to match, and a
// binary asset carries no readable names at all.
func TestArtifactNamebackAssetWording(t *testing.T) {
	anbFixtureRoots(t)

	res := artifactNamebackHandle("PreToolUse", "Artifact", map[string]any{
		"action":    "upload_asset",
		"file_path": anbWriteArtifact(t, "notes about ~/workshop/stations/hook-observatory"),
	}, "")
	if strings.Contains(res.Message, "頁面") {
		t.Errorf("an asset upload must not be described as a page, got %q", res.Message)
	}

	png := filepath.Join(t.TempDir(), "shot.png")
	if err := os.WriteFile(png, []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a, 0x00, 0x01}, 0o644); err != nil {
		t.Fatalf("write png: %v", err)
	}
	res = artifactNamebackHandle("PreToolUse", "Artifact", map[string]any{
		"action": "upload_asset", "file_path": png,
	}, "")
	if res.Message != "" {
		t.Errorf("a binary asset must not produce a report, got %q", res.Message)
	}
}

// title / description / label are published as visibly as the page body — the
// browser tab, the gallery card, the version picker.
func TestArtifactNamebackScansPublishedMetadata(t *testing.T) {
	anbFixtureRoots(t)
	clean := anbWriteArtifact(t, "<h1>A page about distributed consensus</h1>")

	cases := map[string]string{
		"title":       "hook-observatory spool report",
		"description": "built in /Users/dev/workshop/.worktrees/fix/hook-delivery",
		"label":       "hook-observatory pass",
	}
	for field, value := range cases {
		t.Run(field, func(t *testing.T) {
			res := artifactNamebackHandle("PreToolUse", "Artifact",
				map[string]any{"file_path": clean, field: value}, "")
			if res.Message == "" {
				t.Errorf("%s is published too, but it was not scanned", field)
			}
		})
	}
}

// Hostile file contents: the handler reads bytes it did not produce.
func TestArtifactNamebackHostileContent(t *testing.T) {
	anbFixtureRoots(t)

	cases := []struct {
		name    string
		content string
	}{
		{"nul_bytes", "memvault\x00\x00\x00hook-observatory"},
		{"control_chars", "\x1b[31mmemvault\x07\x08\x0b\x0c"},
		{"invalid_utf8", "\xff\xfe\xfd memvault \xc3\x28 \xe2\x82"},
		{"binary_blob", string([]byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 0xff, 0x00})},
		{"very_long_single_line", strings.Repeat("/Users/a/b", 20000)},
		{"many_paths", strings.Repeat("~/workshop/stations/memvault\n", 5000)},
		{"regex_bait", strings.Repeat("~/", 50000)},
		{"crlf_soup", strings.Repeat("\r\n", 10000) + "memvault"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := artifactNamebackHandle("PreToolUse", "Artifact",
				map[string]any{"file_path": anbWriteArtifact(t, tc.content)}, "")
			if res.IsBlock() {
				t.Errorf("must not block on hostile content, got reason=%q", res.Reason)
			}
		})
	}
}

// A page that names hundreds of paths must produce a bounded message.
func TestArtifactNamebackCapsTheList(t *testing.T) {
	anbFixtureRoots(t)
	var sb strings.Builder
	for i := 0; i < 200; i++ {
		sb.WriteString("~/workshop/thing")
		sb.WriteString(itoa(i))
		sb.WriteString("\n")
	}
	res := artifactNamebackHandle("PreToolUse", "Artifact",
		map[string]any{"file_path": anbWriteArtifact(t, sb.String())}, "")
	if !strings.Contains(res.Message, "另有") {
		t.Errorf("expected a truncation notice, got %q", res.Message)
	}
	if n := strings.Count(res.Message, "~/workshop/thing"); n != anbMaxReported {
		t.Errorf("reported %d paths, want the cap of %d", n, anbMaxReported)
	}
}

// A missing inventory root contributes nothing rather than aborting the scan.
func TestArtifactNamebackMissingInventoryRoot(t *testing.T) {
	prev := anbInventoryRoots
	anbInventoryRoots = func() []string { return []string{"/nonexistent-zzz/stations", ""} }
	t.Cleanup(func() { anbInventoryRoots = prev })

	res := artifactNamebackHandle("PreToolUse", "Artifact",
		map[string]any{"file_path": anbWriteArtifact(t, "see ~/workshop/stations/memvault")}, "")
	if res.IsBlock() {
		t.Fatalf("must not block, got %q", res.Reason)
	}
	// Path detection is independent of the inventory, so it still fires.
	if !strings.Contains(res.Message, "~/workshop/stations/memvault") {
		t.Errorf("path detection should survive a missing inventory, got %q", res.Message)
	}
}

func TestAnbContainsToken(t *testing.T) {
	cases := []struct {
		content string
		name    string
		want    bool
	}{
		{"memvault", "memvault", true},
		{"the memvault store", "memvault", true},
		{"(memvault)", "memvault", true},
		{"/stations/memvault/x", "memvault", true},
		{"supermemvault", "memvault", false},
		{"memvaults", "memvault", false},
		{"memvault-legacy", "memvault", false},
		{"legacy_memvault", "memvault", false},
		{"", "memvault", false},
		{"nothing here", "memvault", false},
		// First occurrence fails the boundary, a later one passes.
		{"supermemvault and memvault", "memvault", true},
	}
	for _, tc := range cases {
		if got := anbContainsToken(tc.content, tc.name); got != tc.want {
			t.Errorf("anbContainsToken(%q, %q) = %v, want %v", tc.content, tc.name, got, tc.want)
		}
	}
}
