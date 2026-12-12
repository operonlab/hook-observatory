package core

import (
	"fmt"
	"log/slog"
	"maps"
	"time"
)

type treeNode interface{ run() }

// Sequence runs its children in order.
type Sequence struct{ Children []treeNode }

func (n Sequence) run() {
	for _, child := range n.Children {
		child.run()
	}
}

// Parallel waits for every child, including children that panic inside a handler.
type Parallel struct{ Children []treeNode }

func (n Parallel) run() {
	done := make(chan struct{}, len(n.Children))
	for _, child := range n.Children {
		go func(child treeNode) {
			defer func() { done <- struct{}{} }()
			child.run()
		}(child)
	}
	for range n.Children {
		<-done
	}
}

type treeSlot struct {
	entry    Entry
	result   HookResult
	duration time.Duration
	ran      bool
	skipped  bool
	late     bool
}

// Leaf owns one slot. No other leaf writes to that slot.
type Leaf struct {
	Entry                     Entry
	Slot                      int
	Slots                     []*treeSlot
	Event, ToolName, RawInput string
	ToolInput                 map[string]any
	Before                    func() (bool, bool)
}

func (n Leaf) run() {
	s := n.Slots[n.Slot]
	if n.Before != nil {
		ok, late := n.Before()
		if !ok {
			s.skipped, s.late = true, late
			return
		}
	}
	start := time.Now()
	s.result = safeCall(n.Entry.Handler, n.Entry.ModuleName, n.Event, n.ToolName, n.ToolInput, n.RawInput)
	s.duration, s.ran = time.Since(start), true
}

type phaseStats struct {
	handlers   int
	skipped    int
	handlerSum time.Duration
}

// runTreePhase renders the same output as runHandlerPhase whenever no handler
// is skipped. It differs on purpose when the deferrable budget runs out: a
// Parallel deferrable starts with the phase, so a slow handler ahead of it in
// registration order cannot make it skip (the sequential path would skip it and
// emit a hook-budget notice). Total wall time is never longer than sequential.
// Timing rows are written after the phase; if the host kills the process
// mid-phase, rows for handlers that had already finished are lost.
func runTreePhase(eventType string, criticals, deferrables []Entry, toolName string, toolInput map[string]any, rawInput string, budget time.Duration, deadline time.Time, acc *accumulator) phaseStats {
	build := func(entries []Entry, before func() (bool, bool)) (Parallel, []*treeSlot) {
		var slots []*treeSlot
		seq := Sequence{}
		par := Parallel{}
		for _, e := range entries {
			if !matches(e.Matcher, toolName) {
				continue
			}
			slot := len(slots)
			slots = append(slots, &treeSlot{entry: e})
			// Parallel leaves check too: they start at phase start, so the budget
			// always allows them, but the deadline may already be past if the
			// criticals ran long — the sequential path would skip them then.
			leaf := Leaf{Entry: e, Slot: slot, Event: eventType, ToolName: toolName, ToolInput: toolInput, RawInput: rawInput, Before: before}
			if e.Parallel {
				// Own top-level copy: a write to a shared map from two goroutines is
				// a runtime fatal error that safeCall's recover cannot catch.
				// ponytail: shallow, nested values are still shared; deep-copy if a
				// Parallel handler ever needs to mutate nested input.
				leaf.ToolInput = maps.Clone(toolInput)
				par.Children = append(par.Children, leaf)
			} else {
				seq.Children = append(seq.Children, leaf)
			}
		}
		// The slice is complete before any goroutine starts.
		for i, child := range seq.Children {
			leaf := child.(Leaf)
			leaf.Slots = slots
			seq.Children[i] = leaf
		}
		for i, child := range par.Children {
			leaf := child.(Leaf)
			leaf.Slots = slots
			par.Children[i] = leaf
		}
		if len(seq.Children) > 0 {
			par.Children = append([]treeNode{seq}, par.Children...)
		}
		return par, slots
	}
	critical, criticalSlots := build(criticals, nil)
	var phaseStart time.Time
	deferrable, deferrableSlots := build(deferrables, func() (bool, bool) {
		return deferrableMayStart(time.Now(), phaseStart, deadline, budget)
	})
	critical.run()
	phaseStart = time.Now()
	deferrable.run()

	stats := phaseStats{}
	pastDeadline := false
	// Merge and write timing on this goroutine, in registration order.
	for _, slots := range [][]*treeSlot{criticalSlots, deferrableSlots} {
		for _, slot := range slots {
			if slot.ran {
				acc.merge(slot.result)
				recordHandlerTiming(eventType, slot.entry, toolName, slot.duration)
				stats.handlers++
				stats.handlerSum += slot.duration
			} else if slot.skipped {
				stats.skipped++
				pastDeadline = pastDeadline || slot.late
			}
		}
	}
	if stats.skipped > 0 {
		slog.Warn("hook budget exceeded", "event", eventType, "tool", toolName, "skipped_handlers", stats.skipped, "budget_ms", budget.Milliseconds(), "past_deadline", pastDeadline)
		detail := fmt.Sprintf("預算 %dms", budget.Milliseconds())
		if pastDeadline {
			detail = "再跑會撞到這個事件的 hook 逾時"
		}
		acc.merge(Notice{Tag: "hook-budget", Level: LevelAlert, Scope: eventType, Head: fmt.Sprintf("%d 個 handler 逾時未跑", stats.skipped), Detail: detail}.Result())
	}
	return stats
}
