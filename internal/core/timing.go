package core

import (
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"time"
)

// timingsRotatedName is the single generation kept after a rotation of
// handler-timings.jsonl.
const timingsRotatedName = "handler-timings.jsonl.1"

// timingsMaxBytes is the size at which handler-timings.jsonl is rotated. It is
// a variable so tests can lower it.
var timingsMaxBytes int64 = 64 << 20

// recordHandlerTiming appends one JSONL line per handler invocation to its own
// spool file, NOT to the events.jsonl that handlers/observability.go writes hook
// events to. Sharing that file would drown it: one hook event fans out to a
// dozen handler rows, so every consumer counting events.jsonl lines (the
// dashboard's /api/stats, the spool drainer) would read instrumentation as
// traffic.
//
// Every error is logged and dropped: a hook must never fail because its own
// instrumentation could not be written.
//
// Open/append/close per line (rather than one long-lived handle) is deliberate —
// each hook event is its own OS process, so this inherits the single-write
// O_APPEND atomicity that concurrent writers of events.jsonl already rely on.
//
// ponytail: the write happens inside the phase-2 loop, so its cost is charged
// against that loop's budget clock and can in principle shift which handlers get
// budget-skipped. Measured at ~0.05-0.2ms per call against a 5000ms budget it is
// noise. Buffer the records and flush once after the loop if the budget ever
// drops near double digits, or if a profile shows the MkdirAll dominating.
func recordHandlerTiming(eventType string, e Entry, toolName string, dur time.Duration) {
	moduleName := e.ModuleName
	line, err := json.Marshal(map[string]any{
		"event_type": "handler_timing",
		"ts":         time.Now().UTC().Format("2006-01-02T15:04:05.000") + "Z",
		"module":     moduleName,
		// Several handlers share a module name (five gates are all "stopgate"),
		// so the module alone could not say which one took 9.6s of a Stop.
		"handler":    handlerName(e.Handler),
		"hook_event": eventType,
		"tool_name":  toolName,
		// Fractional milliseconds, not dur.Milliseconds(): sub-millisecond
		// handlers would all truncate to 0, making "fast" indistinguishable
		// from "never measured". The unit matches dispatcher blocking_budget_ms.
		"duration_ms": float64(dur.Nanoseconds()) / 1e6,
	})
	if err != nil {
		slog.Warn("handler timing not recorded", "module", moduleName, "err", err)
		return
	}
	appendTimingLine(line, moduleName)
}

func recordDispatchTiming(eventType, mode string, wall time.Duration, stats phaseStats) {
	line, err := json.Marshal(map[string]any{
		"event_type":     "dispatch_timing",
		"ts":             time.Now().UTC().Format("2006-01-02T15:04:05.000") + "Z",
		"hook_event":     eventType,
		"mode":           mode,
		"wall_ms":        float64(wall.Nanoseconds()) / 1e6,
		"handler_sum_ms": float64(stats.handlerSum.Nanoseconds()) / 1e6,
		"handlers":       stats.handlers,
		"skipped":        stats.skipped,
	})
	if err != nil {
		slog.Warn("dispatch timing not recorded", "err", err)
		return
	}
	appendTimingLine(line, "dispatch")
}

func appendTimingLine(line []byte, moduleName string) {
	spoolDir := Cfg().GetSpoolDir()
	if err := os.MkdirAll(spoolDir, 0o755); err != nil {
		slog.Warn("handler timing not recorded", "module", moduleName, "err", err)
		return
	}

	path := filepath.Join(spoolDir, "handler-timings.jsonl")
	// Rotate once the live file reaches the cap. Rename replaces any older
	// .1 file. A failed rename (another hook process just rotated) is ignored,
	// and the record is still appended.
	// ponytail: if several hook processes cross the cap together, each may
	// rename, and the newer .1 can overwrite an older one. This is timing
	// telemetry, so that is acceptable. Use a lock file if it stops being.
	if info, statErr := os.Stat(path); statErr == nil && info.Size() >= timingsMaxBytes {
		_ = os.Rename(path, filepath.Join(spoolDir, timingsRotatedName))
	}

	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		slog.Warn("handler timing not recorded", "module", moduleName, "err", err)
		return
	}
	defer f.Close()
	if _, err := f.Write(append(line, '\n')); err != nil {
		slog.Warn("handler timing not recorded", "module", moduleName, "err", err)
	}
}

// handlerName is the handler function's own name, package-qualified and without
// its import path: "handlers.confidenceGateHandle".
func handlerName(h Handler) string {
	if h == nil {
		return ""
	}
	fn := runtime.FuncForPC(reflect.ValueOf(h).Pointer())
	if fn == nil {
		return ""
	}
	name := fn.Name()
	if i := strings.LastIndex(name, "/"); i >= 0 {
		name = name[i+1:]
	}
	return name
}
