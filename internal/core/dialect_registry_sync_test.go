package core

// Sync lock to the L1 CLI canon (docs/architecture/agent-observability.md,
// design law #3: CLI name lists live only in libs/schemas/cli/v1/registry.json).
// The dialect constants are NOT a roster — they are the hook protocols this
// dispatcher speaks — but every dialect must still name a canon runtime_norm
// (or a sanctioned legacy) so a CLI renamed in the canon turns this RED here
// instead of silently orphaning its hook routing. Test-only: no runtime change.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// dialectLegacyExemptions are dialect names with no registry entry, each with a
// standing justification. gemini: the standalone CLI retired 2026-06-18 but the
// hook dialect stays for old installs (same sanctioned gap as the session.v1
// enum's NON_ROSETTA_NORMS).
var dialectLegacyExemptions = map[string]bool{
	DialectGemini: true,
}

func registryRuntimeNorms(t *testing.T) map[string]bool {
	t.Helper()
	// stations/hook-observatory/internal/core → workshop root is 4 levels up.
	libs := filepath.Join("..", "..", "..", "..", "libs")
	// The canon only exists in the upstream monorepo; the published subtree has
	// no libs/ at all. Inside the monorepo a missing file still fails below.
	if _, err := os.Stat(libs); os.IsNotExist(err) {
		t.Skip("not inside the upstream monorepo: no libs/ to check the dialects against")
	}
	path := filepath.Join(libs, "schemas", "cli", "v1", "registry.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("cannot read the L1 CLI canon at %s: %v (regenerate with `python3 -m cli_rosetta.cli export`)", path, err)
	}
	var doc struct {
		Entries []struct {
			RuntimeNorm string `json:"runtime_norm"`
		} `json:"entries"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("L1 CLI canon at %s is malformed: %v", path, err)
	}
	norms := make(map[string]bool, len(doc.Entries))
	for _, e := range doc.Entries {
		norms[e.RuntimeNorm] = true
	}
	if len(norms) == 0 {
		t.Fatalf("L1 CLI canon at %s yielded no runtime_norm values", path)
	}
	return norms
}

func TestDialectConstantsBackedByRegistryCanon(t *testing.T) {
	norms := registryRuntimeNorms(t)
	dialects := []string{
		DialectClaude, DialectGemini, DialectQwen,
		DialectAgy, DialectCopilot, DialectOpencode, DialectGrok,
	}
	for _, d := range dialects {
		if dialectLegacyExemptions[d] {
			if norms[d] {
				t.Errorf("dialect %q is exempted as legacy but now HAS a registry entry — drop the stale exemption", d)
			}
			continue
		}
		if !norms[d] {
			t.Errorf("dialect %q has no registry.json runtime_norm backing — either the CLI was renamed in the canon (update the dialect constant) or add a justified legacy exemption", d)
		}
	}
}

// Non-self-referential golden (EXP2a discipline from #53): the canon must
// actually contain the runtimes the dispatcher routes for — a gutted or
// mis-pathed registry.json must fail here, not pass vacuously.
func TestRegistryCanonGoldenSubset(t *testing.T) {
	norms := registryRuntimeNorms(t)
	for _, want := range []string{"claude", "codex", "agy", "copilot", "opencode", "qwen", "kimi", "pi", "hermes", "grok"} {
		if !norms[want] {
			t.Errorf("L1 canon lost runtime_norm %q — registry.json is gutted or the test path is wrong", want)
		}
	}
}
