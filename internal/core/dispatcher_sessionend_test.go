package core

import (
	"reflect"
	"testing"
)

func registerStopAndSessionEndRecorders(calls *[]string) {
	record := func(eventType, _ string, _ map[string]any, _ string) HookResult {
		*calls = append(*calls, eventType)
		return Allow()
	}
	Register("Stop", Entry{Handler: record})
	Register("SessionEnd", Entry{Handler: record})
	RegisterObserver("Stop", Observer{Before: func(eventType, _ string) { *calls = append(*calls, "observe:"+eventType) }})
}

// Claude Code already fired Stop at the end of the last turn; running the Stop
// handlers again at exit re-posted session_channel's "done:" message.
func TestDispatchClaudeSessionEndSkipsStopHandlers(t *testing.T) {
	Reset()
	t.Cleanup(Reset)
	var calls []string
	registerStopAndSessionEndRecorders(&calls)

	Dispatch("SessionEnd", `{}`)
	if want := []string{"SessionEnd"}; !reflect.DeepEqual(calls, want) {
		t.Errorf("handler events = %v, want %v", calls, want)
	}
}

func TestDispatchSessionEndRoutingByDialect(t *testing.T) {
	for _, tc := range []struct {
		dialect string
		want    []string
	}{
		{DialectClaude, []string{"SessionEnd"}},
		{DialectCodex, []string{"SessionEnd"}},
		{DialectKimi, []string{"SessionEnd"}},
		{DialectQwen, []string{"SessionEnd"}},
		{DialectGrok, []string{"SessionEnd"}},
		{DialectCopilot, []string{"SessionEnd"}},
		{DialectHermes, []string{"SessionEnd"}},
		{DialectAgy, []string{"observe:Stop", "Stop", "SessionEnd"}},
		{DialectOpencode, []string{"observe:Stop", "Stop", "SessionEnd"}},
		{DialectGemini, []string{"observe:Stop", "Stop", "SessionEnd"}},
	} {
		t.Run(tc.dialect, func(t *testing.T) {
			Reset()
			t.Cleanup(Reset)
			var calls []string
			registerStopAndSessionEndRecorders(&calls)
			DispatchDialect("sessionEnd", tc.dialect, `{}`)
			if !reflect.DeepEqual(calls, tc.want) {
				t.Errorf("handler events = %v, want %v", calls, tc.want)
			}
		})
	}
}

func TestDispatchStopDoesNotRunSessionEndHandler(t *testing.T) {
	Reset()
	t.Cleanup(Reset)
	called := false
	Register("SessionEnd", Entry{Handler: func(_, _ string, _ map[string]any, _ string) HookResult {
		called = true
		return Allow()
	}})
	Dispatch("Stop", `{}`)
	if called {
		t.Error("Stop dispatched a SessionEnd handler")
	}
}

func TestDispatchDialectGeminiSessionEndRunsSessionEndHandler(t *testing.T) {
	Reset()
	t.Cleanup(Reset)
	var got string
	Register("SessionEnd", Entry{Handler: func(eventType, _ string, _ map[string]any, _ string) HookResult {
		got = eventType
		return Allow()
	}})
	DispatchDialect("sessionEnd", DialectGemini, `{}`)
	if got != "SessionEnd" {
		t.Errorf("handler event = %q, want SessionEnd", got)
	}
}

func TestDispatchSessionEndObserverBracketsSessionEndHandler(t *testing.T) {
	Reset()
	t.Cleanup(Reset)
	var calls []string
	RegisterObserver("SessionEnd", Observer{
		Before: func(eventType, _ string) { calls = append(calls, "before:"+eventType) },
		After:  func(eventType, _ string, _ bool) { calls = append(calls, "after:"+eventType) },
	})
	Register("SessionEnd", Entry{Handler: func(eventType, _ string, _ map[string]any, _ string) HookResult {
		calls = append(calls, "handler:"+eventType)
		return Allow()
	}})
	Dispatch("SessionEnd", `{}`)
	if want := []string{"before:SessionEnd", "handler:SessionEnd", "after:SessionEnd"}; !reflect.DeepEqual(calls, want) {
		t.Errorf("observer/handler calls = %v, want %v", calls, want)
	}
}
