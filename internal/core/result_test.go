package core

import (
	"strings"
	"testing"
)

func TestMergePriority(t *testing.T) {
	a := &accumulator{}
	a.merge(Approve())
	if a.Decision != "approve" {
		t.Fatalf("expected approve, got %q", a.Decision)
	}
	a.merge(Block("danger"))
	if a.Decision != "block" || a.Reason != "danger" {
		t.Fatalf("block must win over approve, got decision=%q reason=%q", a.Decision, a.Reason)
	}
	// Later approve must not override block
	a.merge(Approve())
	if a.Decision != "block" {
		t.Fatalf("approve must not override block, got %q", a.Decision)
	}
}

// Two critical Stop handlers can both block in the same dispatch (goal_gate's
// continuation + review_gate's uncommitted-changes veto). init() order inside
// package handlers is filename order, so the later block used to overwrite the
// earlier reason and the model never saw it. Reasons must accumulate.
func TestMergeBlockReasonsAccumulate(t *testing.T) {
	a := &accumulator{}
	a.merge(Block("first"))
	a.merge(Block("second"))
	if a.Decision != "block" {
		t.Fatalf("expected block, got %q", a.Decision)
	}
	if !strings.Contains(a.Reason, "first") || !strings.Contains(a.Reason, "second") {
		t.Fatalf("both reasons must survive the merge, got %q", a.Reason)
	}
}

// An empty reason must not inject blank separators into the merged text.
func TestMergeBlockReasonsSkipEmpty(t *testing.T) {
	a := &accumulator{}
	a.merge(HookResult{Decision: "block"})
	a.merge(Block("only"))
	if a.Reason != "only" {
		t.Fatalf("expected %q, got %q", "only", a.Reason)
	}
	a2 := &accumulator{}
	a2.merge(Block("only"))
	a2.merge(HookResult{Decision: "block"})
	if a2.Reason != "only" {
		t.Fatalf("expected %q, got %q", "only", a2.Reason)
	}
}

func TestMergeMessages(t *testing.T) {
	a := &accumulator{}
	a.merge(Message("one"))
	a.merge(Message("two"))
	if len(a.Messages) != 2 || a.Messages[0].Text != "one" || a.Messages[1].Text != "two" {
		t.Fatalf("messages not accumulated: %v", a.Messages)
	}
}

func TestMergePassthrough(t *testing.T) {
	a := &accumulator{}
	a.merge(TextResult("hello"))
	a.merge(TextResult("world"))
	if len(a.PassthroughParts) != 2 {
		t.Fatalf("passthrough parts not accumulated: %v", a.PassthroughParts)
	}
}

func TestMergeUpdatedInput(t *testing.T) {
	a := &accumulator{}
	a.merge(HookResult{UpdatedInput: map[string]any{"command": "rewritten"}})
	if a.UpdatedInput["command"] != "rewritten" {
		t.Fatalf("updated input not captured: %v", a.UpdatedInput)
	}
}
