package core

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func recordingEntry(order *[]string, name string, critical bool, res HookResult) Entry {
	return Entry{
		Critical: critical,
		Handler: func(_, _ string, _ map[string]any, _ string) HookResult {
			*order = append(*order, name)
			return res
		},
	}
}

func TestDispatchObserverBracketsEveryHandler(t *testing.T) {
	Reset()
	t.Cleanup(Reset)
	var order []string
	RegisterObserver("Stop", Observer{
		Before: func(_, _ string) { order = append(order, "before") },
		After:  func(_, _ string, blocked bool) { order = append(order, fmt.Sprintf("after:%v", blocked)) },
	})
	Register("Stop", recordingEntry(&order, "critical", true, Allow()))
	Register("Stop", recordingEntry(&order, "deferrable", false, Allow()))

	Dispatch("Stop", `{}`)

	if got, want := strings.Join(order, ","), "before,critical,deferrable,after:false"; got != want {
		t.Errorf("order = %s, want %s", got, want)
	}
}

func TestDispatchObserverAfterSeesBlock(t *testing.T) {
	Reset()
	t.Cleanup(Reset)
	var blocked []bool
	RegisterObserver("Stop", Observer{
		After: func(_, _ string, b bool) { blocked = append(blocked, b) },
	})
	Register("Stop", Entry{Critical: true, Handler: func(_, _ string, _ map[string]any, _ string) HookResult {
		return Block("keep going")
	}})

	Dispatch("Stop", `{}`)

	if len(blocked) != 1 || !blocked[0] {
		t.Errorf("After blocked flags = %v, want [true]", blocked)
	}
}

func TestDispatchObserverPanicDoesNotStopHandlers(t *testing.T) {
	Reset()
	t.Cleanup(Reset)
	var order []string
	RegisterObserver("Stop", Observer{
		Before: func(_, _ string) { panic("before exploded") },
		After:  func(_, _ string, _ bool) { panic("after exploded") },
	})
	Register("Stop", recordingEntry(&order, "gate", true, Block("nope")))

	out := Dispatch("Stop", `{}`)

	if strings.Join(order, ",") != "gate" {
		t.Errorf("handlers run = %v, want [gate]", order)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(out), &parsed); err != nil {
		t.Fatalf("output is not JSON after observer panics: %v (%q)", err, out)
	}
	if parsed["decision"] != "block" {
		t.Errorf("decision = %v, want block (observer panics must not swallow the gate's vote)", parsed["decision"])
	}
}
