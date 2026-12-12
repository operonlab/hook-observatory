package core

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestClaudeSessionIDReadsHarnessName(t *testing.T) {
	t.Setenv("CLAUDE_SESSION_ID", "")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "sess-from-harness")

	if got := ClaudeSessionID(); got != "sess-from-harness" {
		t.Errorf("must read the name the harness actually sets; got %q", got)
	}
}

func TestClaudeSessionIDPrefersHarnessNameOverLegacy(t *testing.T) {
	// If both are set, the one the harness owns wins. The legacy name is a
	// compatibility shim, not a competing source of truth.
	t.Setenv("CLAUDE_CODE_SESSION_ID", "sess-harness")
	t.Setenv("CLAUDE_SESSION_ID", "sess-legacy")

	if got := ClaudeSessionID(); got != "sess-harness" {
		t.Errorf("harness name must win; got %q", got)
	}
}

func TestClaudeSessionIDFallsBackToLegacyName(t *testing.T) {
	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	t.Setenv("CLAUDE_SESSION_ID", "sess-legacy")

	if got := ClaudeSessionID(); got != "sess-legacy" {
		t.Errorf("legacy name must still resolve; got %q", got)
	}
}

func TestClaudeSessionIDEmptyWhenNeitherSet(t *testing.T) {
	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	t.Setenv("CLAUDE_SESSION_ID", "")

	if got := ClaudeSessionID(); got != "" {
		t.Errorf("no id available must read as empty, not as a placeholder; got %q", got)
	}
}

func TestClaudeSessionIDTrimsWhitespace(t *testing.T) {
	t.Setenv("CLAUDE_CODE_SESSION_ID", "  sess-padded \n")
	if got := ClaudeSessionID(); got != "sess-padded" {
		t.Errorf("a padded value must not produce a padded marker filename; got %q", got)
	}
}

// walkInternalSources visits every non-test .go file under internal/, which is
// the whole surface both gates below need to cover — handlers, core, and the
// voicenotify subpackage alike.
func walkInternalSources(t *testing.T, visit func(path, src string)) {
	t.Helper()
	err := filepath.Walk("..", func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() || !strings.HasSuffix(path, ".go") {
			return nil
		}
		if strings.HasSuffix(path, "_test.go") {
			return nil
		}
		b, readErr := os.ReadFile(path)
		if readErr != nil {
			return nil
		}
		visit(path, string(b))
		return nil
	})
	if err != nil {
		t.Fatalf("walk failed: %v", err)
	}
}

// TestNoRawSessionIDReads is what keeps this from coming back. Grepping the
// source is deliberate: the defect was seven independent copies of one lookup,
// so pinning the helper's behaviour alone would not stop an eighth from being
// written.
func TestNoRawSessionIDReads(t *testing.T) {
	var offenders []string
	walkInternalSources(t, func(path, src string) {
		// The helper itself is the one legitimate reader of both names.
		if strings.Contains(src, "func ClaudeSessionID()") {
			return
		}
		if strings.Contains(src, `os.Getenv("CLAUDE_SESSION_ID")`) ||
			strings.Contains(src, `os.Getenv("CLAUDE_CODE_SESSION_ID")`) {
			offenders = append(offenders, path)
		}
	})
	if len(offenders) > 0 {
		t.Errorf("session id must be read through core.ClaudeSessionID(), not os.Getenv directly.\n"+
			"Seven divergent copies of this lookup is what caused the original outage.\n"+
			"Offending files: %v", offenders)
	}
}

// TestPublicDefaultCredentialIsNotEmbedded guards the other half of the same
// incident: context_relay.go returned the literal "change-me-in-production"
// whenever SESSION_CHANNEL_KEY was unset, which on this machine was always.
// session_channel.go twenty files away already had the correct shape and even
// said so in a comment — "The public default credential must never be embedded
// in the hook binary" — while the other copy did exactly that.
//
// A string constant is enough for someone to reintroduce it, and anyone
// holding the binary can find it with a single grep, so the gate is on the
// source rather than on one function's return value.
func TestPublicDefaultCredentialIsNotEmbedded(t *testing.T) {
	var offenders []string
	walkInternalSources(t, func(path, src string) {
		if strings.Contains(src, "change-me-in-production") {
			offenders = append(offenders, path)
		}
	})
	if len(offenders) > 0 {
		t.Errorf("the public default credential must not be embedded: %v", offenders)
	}
}
