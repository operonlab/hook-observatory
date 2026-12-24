package core

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func treeTestSetup(t *testing.T) {
	t.Helper()
	freshSpool(t)
	Reset()
	t.Cleanup(Reset)
	t.Setenv("HOOK_OBS_TREE_EVENTS", "")
}

func treeRecords(t *testing.T) []map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(Cfg().GetSpoolDir(), "handler-timings.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var records []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var row map[string]any
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			t.Fatalf("invalid timing JSON: %s: %v", line, err)
		}
		records = append(records, row)
	}
	return records
}

func TestTreeEquivalentTwentySeeds(t *testing.T) {
	treeTestSetup(t)
	for seed := int64(0); seed < 20; seed++ {
		Reset()
		rng := rand.New(rand.NewSource(seed))
		for i := 0; i < 10; i++ {
			i := i
			delay := time.Duration(rng.Intn(31)) * time.Millisecond
			Register("TestEvt", Entry{ModuleName: "tree_equiv", Critical: i < 5, Parallel: i%2 == 0,
				Handler: func(_, _ string, _ map[string]any, _ string) HookResult {
					time.Sleep(delay)
					r := HookResult{Message: fmt.Sprintf("message-%d", i), MessageLevel: Level(i % 2), ModelContext: fmt.Sprintf("context-%d", i), Text: fmt.Sprintf("text-%d", i)}
					if i == 1 || i == 7 {
						r.Decision, r.Reason = "block", fmt.Sprintf("reason-%d", i)
					}
					if i == 3 {
						r.Decision = "approve"
					}
					if i == 2 || i == 8 {
						r.UpdatedInput = map[string]any{"value": i}
					}
					if i == 0 || i == 9 {
						r.SessionTitle = fmt.Sprintf("title-%d", i)
					}
					return r
				}})
		}
		raw := `{"tool_name":"Bash","tool_input":{"command":"true"}}`
		sequential := DispatchDialect("TestEvt", DialectClaude, raw)
		t.Setenv("HOOK_OBS_TREE_EVENTS", "TestEvt")
		tree := DispatchDialect("TestEvt", DialectClaude, raw)
		if tree != sequential {
			t.Fatalf("seed %d: sequential=%q tree=%q", seed, sequential, tree)
		}
		t.Setenv("HOOK_OBS_TREE_EVENTS", "")
	}
}

func TestTreeParallelWall(t *testing.T) {
	treeTestSetup(t)
	for i := 0; i < 4; i++ {
		Register("TestEvt", Entry{ModuleName: "tree_wall", Critical: true, Parallel: true,
			Handler: func(_, _ string, _ map[string]any, _ string) HookResult {
				time.Sleep(50 * time.Millisecond)
				return Allow()
			}})
	}
	t.Setenv("HOOK_OBS_TREE_EVENTS", "TestEvt")
	start := time.Now()
	DispatchDialect("TestEvt", DialectClaude, `{}`)
	treeWall := time.Since(start)
	t.Setenv("HOOK_OBS_TREE_EVENTS", "")
	start = time.Now()
	DispatchDialect("TestEvt", DialectClaude, `{}`)
	seqWall := time.Since(start)
	t.Logf("tree_wall_ms=%.3f seq_wall_ms=%.3f", float64(treeWall.Nanoseconds())/1e6, float64(seqWall.Nanoseconds())/1e6)
	if treeWall >= 120*time.Millisecond || seqWall < 200*time.Millisecond {
		t.Fatalf("unexpected wall times: tree=%v seq=%v", treeWall, seqWall)
	}
}

func TestTreeSequentialChain(t *testing.T) {
	treeTestSetup(t)
	var mu sync.Mutex
	var order []string
	for _, name := range []string{"A", "B", "C"} {
		name := name
		Register("TestEvt", Entry{Critical: true, Handler: func(_, _ string, _ map[string]any, _ string) HookResult {
			mu.Lock()
			order = append(order, name+" start")
			mu.Unlock()
			time.Sleep(time.Millisecond)
			mu.Lock()
			order = append(order, name+" end")
			mu.Unlock()
			return Allow()
		}})
	}
	t.Setenv("HOOK_OBS_TREE_EVENTS", "TestEvt")
	DispatchDialect("TestEvt", DialectClaude, `{}`)
	if got := strings.Join(order, ","); got != "A start,A end,B start,B end,C start,C end" {
		t.Fatal(got)
	}
}

func TestTreeBudgetWaitsForStartedParallel(t *testing.T) {
	treeTestSetup(t)
	var second, parallelDone bool
	entries := []Entry{
		{Handler: func(_, _ string, _ map[string]any, _ string) HookResult {
			time.Sleep(80 * time.Millisecond)
			return Allow()
		}},
		{Handler: func(_, _ string, _ map[string]any, _ string) HookResult { second = true; return Allow() }},
		{Parallel: true, Handler: func(_, _ string, _ map[string]any, _ string) HookResult {
			time.Sleep(120 * time.Millisecond)
			parallelDone = true
			return Message("parallel result")
		}},
	}
	acc := &accumulator{}
	stats := runTreePhase("TestEvt", nil, entries, "", nil, "", 50*time.Millisecond, time.Now().Add(time.Minute), acc)
	if second || !parallelDone || stats.skipped != 1 || stats.handlers != 2 {
		t.Fatalf("second=%v parallel=%v stats=%+v", second, parallelDone, stats)
	}
	if len(acc.Messages) != 2 || acc.Messages[0].Text != "parallel result" || !strings.Contains(acc.Messages[1].Text, "預算 50ms") {
		t.Fatalf("messages=%+v", acc.Messages)
	}
}

// A deferrable marked Parallel must still respect the event deadline: once the
// criticals have run past it, starting anything risks the host CLI killing the
// process mid-handler. Both modes must skip it the same way.
func TestTreeParallelDeferrableRespectsDeadline(t *testing.T) {
	treeTestSetup(t)
	for _, mode := range []string{"sequential", "tree"} {
		var ran bool
		var mu sync.Mutex
		entries := []Entry{{Parallel: true, Handler: func(_, _ string, _ map[string]any, _ string) HookResult {
			mu.Lock()
			ran = true
			mu.Unlock()
			return Message("late")
		}}}
		acc := &accumulator{}
		stats := dispatchPhase(mode, "TestEvt", nil, entries, "", nil, "", time.Second, time.Now().Add(-time.Second), acc)
		mu.Lock()
		got := ran
		mu.Unlock()
		if got || stats.skipped != 1 || stats.handlers != 0 {
			t.Fatalf("%s: ran=%v stats=%+v", mode, got, stats)
		}
		if len(acc.Messages) != 1 || !strings.Contains(acc.Messages[0].Text, "hook 逾時") {
			t.Fatalf("%s: messages=%+v", mode, acc.Messages)
		}
	}
}

func TestTreePanicAllowsOthers(t *testing.T) {
	treeTestSetup(t)
	acc := &accumulator{}
	stats := runTreePhase("TestEvt", []Entry{
		{Parallel: true, Handler: func(_, _ string, _ map[string]any, _ string) HookResult { panic("expected") }},
		{Parallel: true, Handler: func(_, _ string, _ map[string]any, _ string) HookResult { return Message("survived") }},
	}, nil, "", nil, "", time.Second, time.Now().Add(time.Minute), acc)
	if stats.handlers != 2 || len(acc.Messages) != 1 || acc.Messages[0].Text != "survived" {
		t.Fatalf("stats=%+v messages=%+v", stats, acc.Messages)
	}
}

func TestTreeModeAndTimingRows(t *testing.T) {
	treeTestSetup(t)
	for i := 0; i < 3; i++ {
		Register("TestEvt", Entry{ModuleName: "timing_tree", Critical: true, Parallel: i%2 == 0,
			Handler: func(_, _ string, _ map[string]any, _ string) HookResult { return Allow() }})
	}
	DispatchDialect("TestEvt", DialectClaude, `{}`)
	t.Setenv("HOOK_OBS_TREE_EVENTS", "TestEvt")
	DispatchDialect("TestEvt", DialectClaude, `{}`)
	rows := treeRecords(t)
	var handlers, dispatches int
	var modes []string
	for _, row := range rows {
		switch row["event_type"] {
		case "handler_timing":
			handlers++
		case "dispatch_timing":
			dispatches++
			modes = append(modes, row["mode"].(string))
		}
	}
	if handlers != 6 || dispatches != 2 || strings.Join(modes, ",") != "sequential,tree" {
		t.Fatalf("handlers=%d dispatches=%d modes=%v", handlers, dispatches, modes)
	}
}

func TestTreeConfigOverride(t *testing.T) {
	c := &Config{data: map[string]any{"dispatcher": map[string]any{"tree_events": []any{"TestEvt"}}}}
	t.Setenv("HOOK_OBS_TREE_EVENTS", "Other")
	if c.TreeEnabled("TestEvt") || !c.TreeEnabled("Other") {
		t.Fatal("environment must override YAML")
	}
	t.Setenv("HOOK_OBS_TREE_EVENTS", "")
	if c.TreeEnabled("TestEvt") {
		t.Fatal("empty environment must disable tree")
	}
	os.Unsetenv("HOOK_OBS_TREE_EVENTS")
	if !c.TreeEnabled("TestEvt") {
		t.Fatal("YAML event should enable tree")
	}
}

// Parallel handlers each get their own top-level toolInput map. A handler that
// wrote to a shared map would crash the whole hook process with a runtime
// "concurrent map writes" fatal error, which safeCall's recover cannot catch.
func TestTreeParallelLeavesDoNotShareToolInput(t *testing.T) {
	treeTestSetup(t)
	writer := func(key string) Handler {
		return func(_, _ string, in map[string]any, _ string) HookResult {
			for i := 0; i < 2000; i++ {
				in[key] = i
			}
			return Allow()
		}
	}
	input := map[string]any{"command": "ls"}
	acc := &accumulator{}
	runTreePhase("TestEvt", []Entry{
		{Parallel: true, Handler: writer("a")},
		{Parallel: true, Handler: writer("b")},
	}, nil, "", input, "", time.Second, time.Now().Add(time.Minute), acc)
	if len(input) != 1 {
		t.Fatalf("caller's toolInput changed: %v", input)
	}
}
