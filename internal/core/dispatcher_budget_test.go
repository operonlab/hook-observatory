package core

import (
	"strings"
	"testing"
	"time"
)

func TestHookDeadlineLeavesABudgetBeforeTheTimeout(t *testing.T) {
	start := time.Unix(1000, 0)
	if got, want := hookDeadline(start, 20, 5*time.Second), start.Add(15*time.Second); !got.Equal(want) {
		t.Fatalf("20s timeout, 5s budget: got %v, want %v", got.Sub(start), want.Sub(start))
	}
	if got, want := hookDeadline(start, 120, 5*time.Second), start.Add(115*time.Second); !got.Equal(want) {
		t.Fatalf("120s timeout: got %v, want %v", got.Sub(start), want.Sub(start))
	}
	// A timeout shorter than two budgets keeps half of it for the handlers.
	if got, want := hookDeadline(start, 6, 5*time.Second), start.Add(3*time.Second); !got.Equal(want) {
		t.Fatalf("6s timeout: got %v, want %v", got.Sub(start), want.Sub(start))
	}
}

func TestDeferrableMayStart(t *testing.T) {
	phase := time.Unix(1000, 0)
	deadline := phase.Add(10 * time.Second)
	budget := 5 * time.Second
	cases := []struct {
		name         string
		now          time.Time
		ok, deadline bool
	}{
		{"inside the budget", phase.Add(4 * time.Second), true, false},
		{"past the budget", phase.Add(6 * time.Second), false, false},
		{"past the deadline", deadline.Add(time.Millisecond), false, true},
	}
	for _, c := range cases {
		ok, late := deferrableMayStart(c.now, phase, deadline, budget)
		if ok != c.ok || late != c.deadline {
			t.Errorf("%s: got (%v, %v), want (%v, %v)", c.name, ok, late, c.ok, c.deadline)
		}
	}
}

func sleepingEntry(name string, d time.Duration, critical bool, ran *[]string) Entry {
	return Entry{ModuleName: name, Critical: critical, Handler: func(_, _ string, _ map[string]any, _ string) HookResult {
		time.Sleep(d)
		*ran = append(*ran, name)
		return Allow()
	}}
}

func TestASlowGateDoesNotStarveTheDeferrables(t *testing.T) {
	freshSpool(t)
	var ran []string
	acc := &accumulator{}
	gate := sleepingEntry("gate", 40*time.Millisecond, true, &ran)
	notify := sleepingEntry("notify", 0, false, &ran)

	runHandlerPhase("SubagentStop", []Entry{gate}, []Entry{notify}, "", nil, "", 20*time.Millisecond, time.Now().Add(time.Minute), acc)

	if strings.Join(ran, ",") != "gate,notify" {
		t.Fatalf("the deferrable should run after a gate slower than the budget, ran %v", ran)
	}
	if len(acc.Messages) != 0 {
		t.Fatalf("nothing was skipped, yet: %v", acc.Messages)
	}
}

func TestDeferrablesStillStopAtTheirBudget(t *testing.T) {
	freshSpool(t)
	var ran []string
	acc := &accumulator{}
	slow := sleepingEntry("slow", 40*time.Millisecond, false, &ran)
	next := sleepingEntry("next", 0, false, &ran)

	runHandlerPhase("Stop", nil, []Entry{slow, next}, "", nil, "", 20*time.Millisecond, time.Now().Add(time.Minute), acc)

	if strings.Join(ran, ",") != "slow" {
		t.Fatalf("the second deferrable starts past the budget and is skipped, ran %v", ran)
	}
	if len(acc.Messages) != 1 || !strings.Contains(acc.Messages[0].Text, "預算 20ms") {
		t.Fatalf("want one budget alert, got %v", acc.Messages)
	}
}

func TestDeferrablesStopAtTheHookDeadline(t *testing.T) {
	freshSpool(t)
	var ran []string
	acc := &accumulator{}
	gate := sleepingEntry("gate", 0, true, &ran)
	notify := sleepingEntry("notify", 0, false, &ran)

	runHandlerPhase("Stop", []Entry{gate}, []Entry{notify}, "", nil, "", time.Minute, time.Now().Add(-time.Millisecond), acc)

	if strings.Join(ran, ",") != "gate" {
		t.Fatalf("past the deadline only the gate runs, ran %v", ran)
	}
	if len(acc.Messages) != 1 || !strings.Contains(acc.Messages[0].Text, "hook 逾時") {
		t.Fatalf("want one deadline alert, got %v", acc.Messages)
	}
}
