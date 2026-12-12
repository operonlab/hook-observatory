package handlers

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

// writeTemp drops source at dir/name and returns the path.
func idTestWrite(t *testing.T, dir, name, source string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(source), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func idTestEdit(path string) map[string]any {
	return map[string]any{"file_path": path}
}

// ===========================================================================
// The ruler, asserted before anything is measured with it
// ===========================================================================

// The headline requirement, and both halves pull in opposite directions.
// Flagging every slice would condemn the six correct ephemeral v4 sites in this
// project; flagging none restores the hole the whole exercise exists to close.
func TestIDDisciplineFlagsTruncatedV7AndLeavesV4Alone(t *testing.T) {
	source := `
import uuid
from uuid_utils import uuid7
from uuid_utils import uuid7 as mint_id
import uuid_utils

def truncated_hex():
    return uuid7().hex[:12]

def truncated_str():
    return str(uuid7())[:8]

def truncated_via_variable():
    raw = uuid7().hex
    return raw[:12]

def truncated_in_fstring():
    return f"rlm-in-{uuid7().hex[:8]}.txt"

def truncated_via_alias():
    return mint_id().hex[:12]

def truncated_via_module_attr():
    return uuid_utils.uuid7().hex[:16]

def truncated_explicit_start():
    return uuid7().hex[0:12]

def full_v7():
    return uuid7().hex

def ephemeral_v4():
    return uuid.uuid4().hex[:12]

def ephemeral_v4_short():
    return uuid.uuid4().hex[:8]

def unrelated_slice():
    parts = "a-b-c".split("-")
    return parts[:2]
`
	got := idDisciplineScan(source)
	gotForms := map[string]bool{}
	for _, s := range got {
		gotForms[s.Snippet] = true
	}

	mustFlag := []string{
		"return uuid7().hex[:12]",
		"return str(uuid7())[:8]",
		"return raw[:12]",
		`return f"rlm-in-{uuid7().hex[:8]}.txt"`,
		"return mint_id().hex[:12]",
		"return uuid_utils.uuid7().hex[:16]",
		"return uuid7().hex[0:12]",
	}
	for _, want := range mustFlag {
		if !gotForms[want] {
			t.Errorf("MISSED a truncated v7: %q\n"+
				"A detector that misses a spelling fails OPEN — the site using it "+
				"silently looks compliant, which is exactly how the first version "+
				"of the pytest gate reported 8 passed with a live offender present.",
				want)
		}
	}

	mustNotFlag := []string{
		"return uuid7().hex",
		"return uuid.uuid4().hex[:12]",
		"return uuid.uuid4().hex[:8]",
		"return parts[:2]",
	}
	for _, unwanted := range mustNotFlag {
		if gotForms[unwanted] {
			t.Errorf("FALSE POSITIVE on %q\n"+
				"uuid4().hex[:12] is correct at six sites in this project. A gate "+
				"that rejects the safe pattern gets switched off, and then the "+
				"hazardous one walks past too.", unwanted)
		}
	}

	if len(got) != len(mustFlag) {
		t.Errorf("flagged %d site(s), expected exactly %d: %+v", len(got), len(mustFlag), got)
	}
}

// The exclusion that decides whether this handler is trusted on day one.
//
// Measured across the whole repo on 2026-08-28, the only two files containing
// the hazardous text are the pytest gate's own fixtures and the rule document.
// Both spell it out in order to forbid it. If prose stops being masked, this
// handler's first act is to cry wolf at the anti-hazard material.
func TestIDDisciplineDoesNotFlagProseAboutTheHazard(t *testing.T) {
	source := `
"""Module docstring.

NEVER write uuid7().hex[:12] — the first 48 bits are a millisecond timestamp,
so str(uuid7())[:8] is constant for about 65 seconds.
"""
from uuid_utils import uuid7

# Do not "fix" this to uuid7().hex[:12]; see conventions.md.
BAD_PATTERN = "uuid7().hex[:12]"
ALSO_BAD = 'str(uuid7())[:8]'

def mint():
    """Return a full v7. Not uuid7().hex[:12], which collides."""
    return uuid7().hex
`
	if got := idDisciplineScan(source); len(got) != 0 {
		t.Fatalf("flagged %d site(s) in prose-only source: %+v\n"+
			"Docstrings, comments and string literals are talk ABOUT the "+
			"construct, not the construct. The two files in this repo that "+
			"contain this text are the gate's own fixtures and the rule doc.", len(got), got)
	}
}

// An unterminated quote must not swallow the rest of the file. If it did, a
// stray apostrophe anywhere above a real offender would make the scan report
// clean — a hole that fails in the flattering direction.
func TestIDDisciplineStrayQuoteDoesNotBlindTheScan(t *testing.T) {
	source := "from uuid_utils import uuid7\n" +
		"# don't let this apostrophe eat the file\n" +
		"def mint():\n" +
		"    return uuid7().hex[:12]\n"

	got := idDisciplineScan(source)
	if len(got) != 1 {
		t.Fatalf("expected 1 site after a stray apostrophe, got %d: %+v", len(got), got)
	}
	if got[0].Line != 4 {
		t.Errorf("reported line %d, expected 4 — line numbers must survive masking, "+
			"or the report sends the reader to the wrong place", got[0].Line)
	}
}

// ===========================================================================
// The handler: what it does with a file, and what it refuses to guess
// ===========================================================================

func TestIDDisciplineFiresOnEditWithFileAndLine(t *testing.T) {
	dir := t.TempDir()
	path := idTestWrite(t, dir, "models.py",
		"from uuid_utils import uuid7\n\n\ndef mint():\n    return uuid7().hex[:12]\n")

	res := idDisciplineHandle("PostToolUse", "Edit", idTestEdit(path), "")

	if res.IsBlock() {
		t.Fatalf("must not block: PostToolUse fires after the write, so a block "+
			"cannot prevent anything — it can only argue. Got: %q", res.Reason)
	}
	if res.ModelContext == "" {
		t.Fatal("no ModelContext: the model is the reader who can still fix the " +
			"file; a systemMessage alone reaches the operator only")
	}
	if !strings.Contains(res.ModelContext, "models.py:5") {
		t.Errorf("report does not name file:line, got:\n%s", res.ModelContext)
	}
	if !strings.Contains(res.ModelContext, "uuid.uuid4().hex[:12]") ||
		!strings.Contains(res.ModelContext, "`uuid7().hex`") {
		t.Errorf("report must offer both exits (short->v4, sortable->full v7), got:\n%s",
			res.ModelContext)
	}
	if res.Message == "" || res.MessageLevel != 1 { // core.LevelAlert
		t.Errorf("operator notice missing or not an alert: %q level=%d",
			res.Message, res.MessageLevel)
	}
}

// Every way the handler can fail to know the answer must come out as silence.
// "Could not tell" is not "violation" — a handler that warns on uncertainty
// trains people to ignore it.
func TestIDDisciplineFailsOpenOnEverythingItCannotJudge(t *testing.T) {
	dir := t.TempDir()
	hazard := "from uuid_utils import uuid7\ndef m():\n    return uuid7().hex[:12]\n"

	cases := []struct {
		name  string
		tool  string
		input map[string]any
	}{
		{"missing file", "Edit", idTestEdit(filepath.Join(dir, "gone.py"))},
		{"no file_path", "Edit", map[string]any{}},
		{"empty file_path", "Edit", map[string]any{"file_path": ""}},
		{"non-Edit tool", "Bash", idTestEdit(idTestWrite(t, dir, "a.py", hazard))},
		{"a directory", "Write", idTestEdit(dir)},
		{"not Python", "Write", idTestEdit(idTestWrite(t, dir, "notes.md", hazard))},
		{"test file by name", "Write", idTestEdit(idTestWrite(t, dir, "test_ids.py", hazard))},
		{"conftest", "Write", idTestEdit(idTestWrite(t, dir, "conftest.py", hazard))},
		{"under tests/", "Write", idTestEdit(idTestWrite(t, dir, "tests/thing.py", hazard))},
		{"vendored", "Write", idTestEdit(idTestWrite(t, dir, "node_modules/x.py", hazard))},
		{"virtualenv", "Write", idTestEdit(idTestWrite(t, dir, ".venv/x.py", hazard))},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := idDisciplineHandle("PostToolUse", tc.tool, tc.input, "")
			if res.IsBlock() || res.Message != "" || res.ModelContext != "" {
				t.Errorf("expected silence, got block=%v message=%q modelctx=%q",
					res.IsBlock(), res.Message, res.ModelContext)
			}
		})
	}
}

// A worktree is not a vendor tree. auto_format.go skips .worktrees; this
// handler must not, because rules/git-workflow.md makes a worktree the default
// place for every non-trivial change — skipping them switches the gate off in
// the one place the writing happens.
func TestIDDisciplineStillWatchesWorktrees(t *testing.T) {
	dir := t.TempDir()
	path := idTestWrite(t, dir, ".worktrees/feature/x/core/src/m.py",
		"from uuid_utils import uuid7\ndef m():\n    return uuid7().hex[:12]\n")

	res := idDisciplineHandle("PostToolUse", "Write", idTestEdit(path), "")
	if res.ModelContext == "" {
		t.Fatal("silent inside .worktrees — that is where the work happens")
	}
}

// The clean case has to be silent, or the gate is noise on every Python edit.
func TestIDDisciplineSaysNothingAboutCompliantSource(t *testing.T) {
	dir := t.TempDir()
	path := idTestWrite(t, dir, "ok.py", `
import uuid
from uuid_utils import uuid7

def identity():
    return uuid7().hex

def ephemeral():
    return uuid.uuid4().hex[:12]
`)
	res := idDisciplineHandle("PostToolUse", "Edit", idTestEdit(path), "")
	if res.Message != "" || res.ModelContext != "" {
		t.Fatalf("noise on compliant source: %q / %q", res.Message, res.ModelContext)
	}
}

// ===========================================================================
// Cost — the thing that decides whether a chokepoint is affordable
// ===========================================================================

// A chokepoint is paid for on every pass, so the price has to be measured
// rather than asserted. This is registered Critical (no 5s budget), which makes
// the measurement load-bearing rather than decorative.
func TestIDDisciplineCostPerEdit(t *testing.T) {
	dir := t.TempDir()

	// The overwhelmingly common shape: a real-sized Python file with no uuid7
	// anywhere, so the substring pre-filter ends the work.
	var body strings.Builder
	body.WriteString("import os\n")
	for i := 0; i < 400; i++ {
		fmt.Fprintf(&body, "def fn_%d(x):\n    return os.path.join(str(x), %q)\n", i, "seg")
	}
	clean := idTestWrite(t, dir, "clean.py", body.String())

	// The rare shape: same file, plus an offender, so the full scan runs.
	dirty := idTestWrite(t, dir, "dirty.py",
		"from uuid_utils import uuid7\n"+body.String()+"\ndef bad():\n    return uuid7().hex[:12]\n")

	measure := func(path string, n int) time.Duration {
		// Use the median of independent batches so a scheduler pause during one
		// batch does not turn a cheap handler into a false performance failure.
		costs := make([]time.Duration, 9)
		for batch := range costs {
			start := time.Now()
			for i := 0; i < n; i++ {
				idDisciplineHandle("PostToolUse", "Edit", idTestEdit(path), "")
			}
			costs[batch] = time.Since(start) / time.Duration(n)
		}
		sort.Slice(costs, func(i, j int) bool { return costs[i] < costs[j] })
		return costs[len(costs)/2]
	}

	const n = 200
	cleanCost := measure(clean, n)
	dirtyCost := measure(dirty, n)
	t.Logf("per-edit cost: clean (pre-filter exits) %v | with a full scan %v", cleanCost, dirtyCost)

	// Generous ceilings: the point is to catch an order-of-magnitude regression
	// (someone adding a subprocess or a repo walk), not to police jitter on a
	// loaded machine.
	if cleanCost > 5*time.Millisecond {
		t.Errorf("common path costs %v per edit, over the 5ms ceiling. This "+
			"handler is Critical and therefore exempt from the dispatcher "+
			"budget; that exemption is only defensible while it is this cheap.",
			cleanCost)
	}
	if dirtyCost > 25*time.Millisecond {
		t.Errorf("full scan costs %v, over the 25ms ceiling", dirtyCost)
	}
}
