package core

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// freshSpool gives one test its own HOME, so the spool it reads back holds only
// its own records. Without it a repeat run (-count>1) appends to the previous
// run's file and every count assertion drifts upward.
func freshSpool(t *testing.T) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
}

// timingRecords reads back every handler_timing line the spool holds for one
// module, from the timing file only — asserting against that specific name is
// deliberate: if timings ever land back in events.jsonl this test goes red
// rather than silently passing on a shared file.
func timingRecords(t *testing.T, module string) []map[string]any {
	t.Helper()

	spoolDir := Cfg().GetSpoolDir()
	home, _ := os.UserHomeDir()
	if !strings.HasPrefix(spoolDir, home) {
		t.Fatalf("spool dir %q is outside the test HOME %q — refusing to assert against the real spool", spoolDir, home)
	}

	raw, err := os.ReadFile(filepath.Join(spoolDir, "handler-timings.jsonl"))
	if err != nil {
		t.Fatalf("spool file unreadable: %v", err)
	}

	var out []map[string]any
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("spool line is not valid JSON (interleaved write?): %q", line)
		}
		if rec["event_type"] == "handler_timing" && rec["module"] == module {
			out = append(out, rec)
		}
	}
	return out
}

func TestDispatchRecordsHandlerDuration(t *testing.T) {
	freshSpool(t)
	Reset()

	const slept = 25 * time.Millisecond
	Register("PreToolUse", Entry{
		Matcher:    "Bash",
		ModuleName: "timing_probe",
		Critical:   true,
		Handler: func(e, tn string, ti map[string]any, r string) HookResult {
			time.Sleep(slept)
			return Allow()
		},
	})

	Dispatch("PreToolUse", `{"tool_name":"Bash","tool_input":{"command":"ls"}}`)

	recs := timingRecords(t, "timing_probe")
	if len(recs) != 1 {
		t.Fatalf("expected exactly 1 timing record, got %d", len(recs))
	}
	rec := recs[0]

	// The assertion that matters: a real elapsed duration, not a zero
	// placeholder proving only that the recorder ran.
	got, ok := rec["duration_ms"].(float64)
	if !ok {
		t.Fatalf("duration_ms missing or not numeric: %#v", rec["duration_ms"])
	}
	if got < float64(slept.Milliseconds()) {
		t.Errorf("duration_ms %v is below the %v the handler actually slept", got, slept)
	}

	if rec["hook_event"] != "PreToolUse" {
		t.Errorf("hook_event = %v, want PreToolUse", rec["hook_event"])
	}
	if rec["tool_name"] != "Bash" {
		t.Errorf("tool_name = %v, want Bash", rec["tool_name"])
	}
}

// TestDispatchRecordsDeferrableHandlerDuration covers the second call site:
// the budget-gated loop is a separate code path from the critical one.
func TestDispatchRecordsDeferrableHandlerDuration(t *testing.T) {
	freshSpool(t)
	Reset()

	const slept = 15 * time.Millisecond
	Register("Stop", Entry{
		ModuleName: "timing_probe_deferrable",
		Handler: func(e, tn string, ti map[string]any, r string) HookResult {
			time.Sleep(slept)
			return Allow()
		},
	})

	Dispatch("Stop", `{}`)

	recs := timingRecords(t, "timing_probe_deferrable")
	if len(recs) != 1 {
		t.Fatalf("expected exactly 1 timing record, got %d", len(recs))
	}
	got, ok := recs[0]["duration_ms"].(float64)
	if !ok {
		t.Fatalf("duration_ms missing or not numeric: %#v", recs[0]["duration_ms"])
	}
	if got < float64(slept.Milliseconds()) {
		t.Errorf("duration_ms %v is below the %v the handler actually slept", got, slept)
	}
}

// The two tests above only bound the duration from below, which a cumulative
// window (measured from dispatch start rather than handler start) also
// satisfies — it is larger, never smaller. This one bounds it from above: the
// second handler must be attributed its own few milliseconds, not the slow
// handler's that ran before it in the same dispatch.
//
// Not covered here: a handler skipped for exceeding the phase-2 budget must
// leave no timing record at all. Dispatch reads the budget from the Cfg()
// singleton (5000ms), so provoking it means sleeping five seconds or adding a
// config seam. The skip path currently `continue`s before any recording, so the
// exposure is a future edit, not present behaviour — worth a test the day this
// package gains a way to vary the budget.
func TestHandlerDurationIsPerHandlerNotCumulative(t *testing.T) {
	freshSpool(t)
	Reset()

	const slow = 60 * time.Millisecond
	const fast = 2 * time.Millisecond

	sleeper := func(d time.Duration) Handler {
		return func(e, tn string, ti map[string]any, r string) HookResult {
			time.Sleep(d)
			return Allow()
		}
	}

	// Registration order is dispatch order within a phase.
	Register("PreToolUse", Entry{ModuleName: "timing_slow", Critical: true, Handler: sleeper(slow)})
	Register("PreToolUse", Entry{ModuleName: "timing_fast", Critical: true, Handler: sleeper(fast)})

	Dispatch("PreToolUse", `{"tool_name":"Bash","tool_input":{"command":"ls"}}`)

	recs := timingRecords(t, "timing_fast")
	if len(recs) != 1 {
		t.Fatalf("expected exactly 1 timing record for the fast handler, got %d", len(recs))
	}
	got, ok := recs[0]["duration_ms"].(float64)
	if !ok {
		t.Fatalf("duration_ms missing or not numeric: %#v", recs[0]["duration_ms"])
	}
	if got >= float64(slow.Milliseconds()) {
		t.Errorf("fast handler recorded %vms, at or above the %v the previous handler slept — the window starts at dispatch, not at this handler", got, slow)
	}
}

// TestConcurrentDispatchRecordsEveryHandler is what makes `go test -race` say
// something about the recorder: handlers themselves run sequentially inside one
// dispatch, so only concurrent dispatches exercise the shared spool file.
func TestConcurrentDispatchRecordsEveryHandler(t *testing.T) {
	freshSpool(t)
	Reset()

	Register("PreToolUse", Entry{
		ModuleName: "timing_probe_concurrent",
		Critical:   true,
		Handler: func(e, tn string, ti map[string]any, r string) HookResult {
			return Allow()
		},
	})

	const dispatches = 16
	var wg sync.WaitGroup
	for i := 0; i < dispatches; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			Dispatch("PreToolUse", `{"tool_name":"Bash","tool_input":{"command":"ls"}}`)
		}()
	}
	wg.Wait()

	if recs := timingRecords(t, "timing_probe_concurrent"); len(recs) != dispatches {
		t.Errorf("expected %d timing records from concurrent dispatches, got %d", dispatches, len(recs))
	}
}

func timingNamedHandler(_, _ string, _ map[string]any, _ string) HookResult { return Allow() }

// Five gates share the module name "stopgate"; the record names the handler so
// a slow one can be told from the others.
func TestTimingRecordNamesTheHandler(t *testing.T) {
	freshSpool(t)
	Reset()
	Register("PreToolUse", Entry{ModuleName: "timing_shared", Critical: true, Handler: timingNamedHandler})
	Dispatch("PreToolUse", `{"tool_name":"Bash","tool_input":{"command":"ls"}}`)
	recs := timingRecords(t, "timing_shared")
	if len(recs) != 1 || recs[0]["handler"] != "core.timingNamedHandler" {
		t.Fatalf("want the handler's name in the record, got %v", recs)
	}
}
