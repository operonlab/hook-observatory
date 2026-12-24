package llmsandbox

import (
	"slices"
	"strings"
	"testing"
)

// TestChildEnvSilencesHooks pins the variables that keep the Haiku child's own
// hooks from announcing, naming itself, or stomping the parent pane's state.
func TestChildEnvSilencesHooks(t *testing.T) {
	t.Setenv("TMUX_PANE", "%7")
	t.Setenv("CLAUDE_VOICE", "1")
	env := ChildEnv()
	for _, want := range []string{
		"CLAUDE_VOICE=0", "CMUX_NO_NOTIFY=1", "CLAUDE_HEADLESS_NO_REGISTRY=1",
		"CLAUDE_SESSION_NAMER=0", "CTX_SUPERVISOR_LEVEL=off",
	} {
		if !slices.Contains(env, want) {
			t.Errorf("child env missing %s", want)
		}
	}
	for _, e := range env {
		if strings.HasPrefix(e, "TMUX_PANE=") {
			t.Errorf("child env must drop TMUX_PANE, got %s", e)
		}
		if e == "CLAUDE_VOICE=1" {
			t.Error("inherited CLAUDE_VOICE=1 must be overwritten")
		}
	}
}
